package fileaccess

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/pkg/sftp"
)

var ErrConfirmationRequired = errors.New("文件属性变化需要用户确认，未替换原文件")

type FileProperties struct {
	UID         uint32 `json:"uid"`
	GID         uint32 `json:"gid"`
	Permissions uint32 `json:"permissions"`
}

type sftpSnapshot struct {
	info       os.FileInfo
	hash       string
	properties FileProperties
}

func (s *Session) snapshot(filename string) (*sftpSnapshot, error) {
	before, err := s.Client.Lstat(filename)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > MaxSize {
		return nil, ErrInvalid
	}
	file, err := s.Client.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameFileFacts(before, opened) {
		return nil, ErrChanged
	}
	digest := sha256.New()
	count, err := io.Copy(digest, io.LimitReader(file, MaxSize+1))
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	linked, err := s.Client.Lstat(filename)
	if err != nil {
		return nil, err
	}
	if count != opened.Size() || !sameFileFacts(opened, after) || !sameFileFacts(opened, linked) {
		return nil, ErrChanged
	}
	stat, ok := opened.Sys().(*sftp.FileStat)
	if !ok {
		return nil, ErrUnsupported
	}
	return &sftpSnapshot{info: opened, hash: hex.EncodeToString(digest.Sum(nil)), properties: FileProperties{UID: stat.UID, GID: stat.GID, Permissions: permissions(opened.Mode())}}, nil
}

func sameSnapshot(left, right *sftpSnapshot) bool {
	return left != nil && right != nil && left.hash == right.hash && sameFileFacts(left.info, right.info)
}

type StagedUpload struct {
	session   *Session
	Path      string `json:"path"`
	temporary string
	original  *sftpSnapshot
	staged    *sftpSnapshot
	size      int64
}

func (p *StagedUpload) Size() int64 { return p.size }

func (p *StagedUpload) Properties() (FileProperties, FileProperties) {
	return p.original.properties, p.staged.properties
}

// StageUpload retains this already-authorized SFTP session only when a complete
// replacement needs an explicit property-difference decision. No target changes
// are made until Commit; a permission setter error alone is not a hard failure.
func (s *Session) StageUpload(filename string, source io.Reader, size int64, overwrite bool) (int64, *StagedUpload, error) {
	if filename == "" || !validPath(filename) || size < 0 || size > MaxSize || !ValidName(path.Base(filename)) {
		return 0, nil, ErrInvalid
	}
	canonical, err := s.Client.RealPath(path.Dir(filename))
	if err != nil {
		return 0, nil, err
	}
	filename = path.Join(canonical, path.Base(filename))
	info, err := s.Client.Lstat(filename)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return 0, nil, err
	}
	// New files use the existing exclusive-create transfer. It cannot overwrite
	// a race winner and has no old properties to restore or downgrade.
	if !exists {
		n, err := s.Upload(filename, source, size, false)
		return n, nil, err
	}
	if !overwrite {
		return 0, nil, ErrExists
	}
	if !info.Mode().IsRegular() {
		return 0, nil, ErrInvalid
	}
	if _, ok := s.Client.HasExtension("posix-rename@openssh.com"); !ok {
		return 0, nil, ErrUnsupported
	}
	original, err := s.snapshot(filename)
	if err != nil {
		return 0, nil, err
	}
	temporary := path.Join(canonical, ".opscairn-upload-"+uuid.NewString())
	file, err := s.Client.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return 0, nil, err
	}
	retained := false
	defer func() {
		file.Close()
		if !retained {
			_ = s.Client.Remove(temporary)
		}
	}()
	if err := file.Chmod(0600); err != nil {
		return 0, nil, err
	}
	digest := sha256.New()
	count, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(source, size+1))
	if err != nil {
		return count, nil, err
	}
	if count != size {
		return count, nil, ErrInvalid
	}
	// Setters may fail or silently clear bits. Decisions use actual readback,
	// never presumed attributes, and never hide data-transfer or read failures.
	_ = file.Chown(int(original.properties.UID), int(original.properties.GID))
	_ = file.Chmod(os.FileMode(original.properties.Permissions))
	if _, ok := s.Client.HasExtension("fsync@openssh.com"); ok {
		if err := file.Sync(); err != nil {
			return count, nil, err
		}
	}
	if err := file.Close(); err != nil {
		return count, nil, err
	}
	staged, err := s.snapshot(temporary)
	if err != nil {
		return count, nil, err
	}
	if staged.hash != hex.EncodeToString(digest.Sum(nil)) || staged.info.Size() != size {
		return count, nil, ErrChanged
	}
	current, err := s.snapshot(filename)
	if err != nil {
		return count, nil, err
	}
	if !sameSnapshot(original, current) {
		return count, nil, ErrChanged
	}
	prepared := &StagedUpload{session: s, Path: filename, temporary: temporary, original: original, staged: staged, size: size}
	if original.properties == staged.properties {
		changed, err := prepared.Commit()
		if changed && err == nil {
			retained = true
			return count, prepared, nil
		}
		return count, nil, err
	}
	retained = true
	return count, prepared, nil
}

// Verify invalidates the old decision if either the target or the staged
// content changed. A pure attribute change returns fresh measured properties.
func (p *StagedUpload) Verify() (bool, error) {
	if err := p.session.ctx.Err(); err != nil {
		return false, err
	}
	current, err := p.session.snapshot(p.Path)
	if err != nil {
		return false, err
	}
	if !sameSnapshot(p.original, current) {
		return false, ErrChanged
	}
	staged, err := p.session.snapshot(p.temporary)
	if err != nil {
		return false, err
	}
	if staged.hash != p.staged.hash || staged.info.Size() != p.size {
		return false, ErrChanged
	}
	changed := !sameSnapshot(p.staged, staged)
	p.staged = staged
	return changed, nil
}

// RecordConfirmation persists the exact measured property decision before any
// rename. It contains no content or digest and grants no additional OS rights.
func (p *StagedUpload) RecordConfirmation() error {
	target := p.session.target
	target.auditDetail.ChangeKind = "file_properties_confirmed"
	target.auditDetail.PreviousOwnerUID = &p.original.properties.UID
	target.auditDetail.PreviousOwnerGID = &p.original.properties.GID
	target.auditDetail.OwnerUID = &p.staged.properties.UID
	target.auditDetail.OwnerGID = &p.staged.properties.GID
	target.auditDetail.PreviousMode = modeString(&p.original.properties.Permissions)
	target.auditDetail.Mode = modeString(&p.staged.properties.Permissions)
	ctx, cancel := context.WithTimeout(p.session.ctx, 5*time.Second)
	defer cancel()
	if err := p.session.service.record(ctx, p.session.actor, target, "upload_properties.requested", p.Path); err != nil {
		return auth.ErrAuditUnavailable
	}
	return nil
}

func (p *StagedUpload) Commit() (bool, error) {
	changed, err := p.Verify()
	if err != nil || changed {
		return changed, err
	}
	if err := p.session.Client.PosixRename(p.temporary, p.Path); err != nil {
		return false, ErrUnconfirmed
	}
	p.temporary = ""
	after, err := p.session.snapshot(p.Path)
	if err != nil || after.hash != p.staged.hash || after.properties != p.staged.properties {
		return false, ErrUnconfirmed
	}
	if p.original.properties != after.properties {
		p.session.target.auditDetail.ChangeKind = "file_properties_confirmed"
	}
	p.session.target.auditDetail.PreviousOwnerUID = &p.original.properties.UID
	p.session.target.auditDetail.PreviousOwnerGID = &p.original.properties.GID
	p.session.target.auditDetail.OwnerUID = &after.properties.UID
	p.session.target.auditDetail.OwnerGID = &after.properties.GID
	p.session.target.auditDetail.PreviousMode = modeString(&p.original.properties.Permissions)
	p.session.target.auditDetail.Mode = modeString(&after.properties.Permissions)
	return false, nil
}

func (p *StagedUpload) Cancel() error {
	if p.temporary == "" {
		return nil
	}
	err := p.session.Client.Remove(p.temporary)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		p.temporary = ""
		return nil
	}
	return ErrUnconfirmed
}
