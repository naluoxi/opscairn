package fileaccess

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"github.com/pkg/sftp"
)

var ErrUnsupported = errors.New("此连接不支持该操作")
var ErrMetadata = errors.New("无法保留此文件的元数据，未执行替换")
var ErrUnconfirmed = errors.New("重试前请重新读取远端文件")

type Attributes struct {
	Path            string `json:"path"`
	Version         string `json:"version"`
	Permissions     uint32 `json:"permissions"`
	Directory       bool   `json:"directory"`
	RenameSupported bool   `json:"rename_supported"`
}

func nativeOperation(operation string) bool {
	switch operation {
	case "attributes", "read_text", "save_text", "rename", "chmod", "move_attributes", "move":
		return true
	}
	return false
}

func (s *Session) nativeRequest(request filemanagement.Request) (filemanagement.Response, error) {
	var response filemanagement.Response
	if deadline, ok := s.ctx.Deadline(); ok {
		_ = s.native.SetDeadline(deadline)
	}
	if err := json.NewEncoder(s.native).Encode(request); err != nil {
		return response, ErrUnconfirmed
	}
	if err := json.NewDecoder(io.LimitReader(s.native, filemanagement.MaxMessageBytes)).Decode(&response); err != nil {
		return response, ErrUnconfirmed
	}
	_, _ = s.native.Write([]byte{1})
	return response, nativeError(response.Error)
}

func nativeError(code string) error {
	switch code {
	case "":
		return nil
	case "invalid":
		return ErrInvalid
	case "changed":
		return ErrChanged
	case "permission", "read_only":
		return os.ErrPermission
	case "exists":
		return ErrNameExists
	case "not_found":
		return os.ErrNotExist
	case "unsupported":
		return ErrUnsupported
	case "cross_device":
		return ErrCrossDevice
	case "metadata":
		return ErrMetadata
	case "invalid_text":
		return ErrText
	default:
		return ErrUnconfirmed
	}
}

func permissions(mode os.FileMode) uint32 {
	value := uint32(mode.Perm())
	if mode&os.ModeSetuid != 0 {
		value |= 04000
	}
	if mode&os.ModeSetgid != 0 {
		value |= 02000
	}
	if mode&os.ModeSticky != 0 {
		value |= 01000
	}
	return value
}

func (s *Session) selected(filename string) (string, os.FileInfo, error) {
	if filename == "" || !validPath(filename) || !ValidName(path.Base(filename)) {
		return "", nil, ErrInvalid
	}
	parent, err := s.Client.RealPath(path.Dir(filename))
	if err != nil {
		return "", nil, err
	}
	canonical := path.Join(parent, path.Base(filename))
	info, err := s.Client.Lstat(canonical)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return "", nil, ErrInvalid
	}
	if _, ok := info.Sys().(*sftp.FileStat); !ok {
		return "", nil, ErrUnsupported
	}
	return canonical, info, nil
}

func metadataVersion(filename string, info os.FileInfo) string {
	stat := info.Sys().(*sftp.FileStat)
	return fmt.Sprintf("sftp-v1:%s:%o:%d:%d:%d:%d", filename, permissions(info.Mode()), info.Size(), info.ModTime().UnixNano(), stat.UID, stat.GID)
}

func (s *Session) Attributes(filename string) (*Attributes, error) {
	if s.native != nil {
		result, err := s.nativeRequest(filemanagement.Request{Operation: "attributes", Path: filename})
		if err != nil {
			return nil, err
		}
		return &Attributes{Path: result.Path, Version: result.Version, Permissions: result.Permissions, Directory: result.Directory, RenameSupported: true}, nil
	}
	canonical, info, err := s.selected(filename)
	if err != nil {
		return nil, err
	}
	return &Attributes{Path: canonical, Version: metadataVersion(canonical, info), Permissions: permissions(info.Mode()), Directory: info.IsDir()}, nil
}

func (s *Session) Rename(filename, name, version string) (string, error) {
	if !ValidName(name) || version == "" {
		return "", ErrInvalid
	}
	// SFTP v3 RENAME is not a portable atomic no-replace operation. Never fall
	// back to check-then-rename or shell commands which could clobber a race winner.
	if s.native == nil {
		return "", ErrUnsupported
	}
	result, err := s.nativeRequest(filemanagement.Request{Operation: "rename", Path: filename, NewName: name, Version: version})
	if err == nil {
		s.target.auditDetail.DestinationPath = result.Path
	}
	return result.Path, err
}

func (s *Session) Chmod(filename, version string, mode uint32) (*Attributes, error) {
	if mode > 07777 || version == "" {
		return nil, ErrInvalid
	}
	if s.native != nil {
		result, err := s.nativeRequest(filemanagement.Request{Operation: "chmod", Path: filename, Version: version, Permissions: mode})
		if err != nil {
			return nil, err
		}
		s.target.auditDetail.PreviousMode = modeString(result.PreviousPermissions)
		s.target.auditDetail.Mode = fmt.Sprintf("%04o", result.Permissions)
		return &Attributes{Path: result.Path, Version: result.Version, Permissions: result.Permissions, Directory: result.Directory, RenameSupported: true}, nil
	}
	canonical, info, err := s.selected(filename)
	if err != nil {
		return nil, err
	}
	old := permissions(info.Mode())
	if version != metadataVersion(canonical, info) {
		return nil, ErrChanged
	}
	if old&07000 != mode&07000 {
		return nil, ErrInvalid
	}
	file, err := s.Client.Open(canonical)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	linked, err := s.Client.Lstat(canonical)
	if err != nil {
		return nil, err
	}
	if !sameFileFacts(info, opened) || !sameFileFacts(info, linked) {
		return nil, ErrChanged
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	s.target.auditDetail.PreviousMode = fmt.Sprintf("%04o", old)
	s.target.auditDetail.Mode = fmt.Sprintf("%04o", mode)
	// FSETSTAT addresses this open handle. SFTP exposes no inode identity and the
	// initial open/check still has a race with external path or symlink changes.
	if err := file.Chmod(os.FileMode(mode)); err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, ErrUnconfirmed
	}
	linked, err = s.Client.Lstat(canonical)
	if err != nil || !sameFileFacts(after, linked) || permissions(after.Mode()) != mode {
		return nil, ErrUnconfirmed
	}
	return &Attributes{Path: canonical, Version: metadataVersion(canonical, after), Permissions: mode, Directory: after.IsDir()}, nil
}

func modeString(value *uint32) string {
	if value == nil {
		return ""
	}
	return fmt.Sprintf("%04o", *value)
}

// SaveText delegates to the Agent for in-place edits. SFTP stages a sibling
// and rechecks the original version before an atomic rename.
// Neither SFTP nor the native path claims atomic content CAS against external
// writers. SFTP also cannot inspect hard links, ACLs or extended attributes.
func (s *Session) SaveText(filename, version, content string) (*TextFile, error) {
	if version == "" {
		return nil, ErrInvalid
	}
	if !validText([]byte(content)) {
		return nil, ErrText
	}
	if s.native != nil {
		result, err := s.nativeRequest(filemanagement.Request{Operation: "save_text", Path: filename, Version: version, Content: content})
		if err != nil {
			return nil, err
		}
		return &TextFile{Path: result.Path, Version: result.Version, Content: result.Content, Size: idgen.Long(result.Size)}, nil
	}
	if _, ok := s.Client.HasExtension("posix-rename@openssh.com"); !ok {
		return nil, ErrUnsupported
	}
	current, err := s.ReadText(filename)
	if err != nil {
		return nil, err
	}
	if current.Version != version {
		return nil, ErrChanged
	}
	if current.Content == content {
		return current, nil
	}
	canonical, info, err := s.selected(current.Path)
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*sftp.FileStat)
	temporary := path.Join(path.Dir(canonical), ".opscairn-edit-"+uuid.NewString())
	file, err := s.Client.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return nil, err
	}
	published := false
	defer func() {
		file.Close()
		if !published {
			_ = s.Client.Remove(temporary)
		}
	}()
	if err := file.Chmod(0600); err != nil {
		return nil, err
	}
	if _, err := io.Copy(file, strings.NewReader(content)); err != nil {
		return nil, err
	}
	if err := file.Chown(int(stat.UID), int(stat.GID)); err != nil {
		return nil, ErrMetadata
	}
	if err := file.Chmod(os.FileMode(permissions(info.Mode()))); err != nil {
		return nil, ErrMetadata
	}
	staged, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stagedStat, ok := staged.Sys().(*sftp.FileStat)
	if !ok || stagedStat.UID != stat.UID || stagedStat.GID != stat.GID || permissions(staged.Mode()) != permissions(info.Mode()) {
		return nil, ErrMetadata
	}
	if _, ok := s.Client.HasExtension("fsync@openssh.com"); ok {
		if err := file.Sync(); err != nil {
			return nil, err
		}
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	before, err := s.ReadText(canonical)
	if err != nil {
		return nil, err
	}
	if before.Version != version {
		return nil, ErrChanged
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.Client.PosixRename(temporary, canonical); err != nil {
		return nil, ErrUnconfirmed
	}
	published = true
	result, err := s.ReadText(canonical)
	if err != nil || result.Content != content {
		return nil, ErrUnconfirmed
	}
	return result, nil
}

var ErrCrossDevice = errors.New("跨文件系统移动不受支持，源文件保留")

func (s *Session) MoveAttributes(filename string) (*Attributes, error) {
	if s.native == nil {
		return nil, ErrUnsupported
	}
	result, err := s.nativeRequest(filemanagement.Request{Operation: "move_attributes", Path: filename})
	if err != nil {
		return nil, err
	}
	return &Attributes{Path: result.Path, Version: result.Version, Directory: result.Directory}, nil
}

func (s *Session) Move(filename, destination, version string) (string, error) {
	if s.native == nil {
		return "", ErrUnsupported
	}
	result, err := s.nativeRequest(filemanagement.Request{Operation: "move", Path: filename, Destination: destination, Version: version})
	if err == nil {
		s.target.auditDetail.DestinationPath = result.Path
	}
	return result.Path, err
}
