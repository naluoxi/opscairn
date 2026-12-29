//go:build linux

package filemanager

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func UploadSupported() bool { return true }

// Hash the open target using its original size so a growing file cannot
// prolong verification. Filesystem timestamps can coincide for equal-size edits.
func uploadTargetDigest(ctx context.Context, file *os.File, size int64) ([]byte, error) {
	hash := sha256.New()
	var buf [64 * 1024]byte
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		block := buf[:min(int64(len(buf)), size-offset)]
		if _, err := file.ReadAt(block, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, errChanged
			}
			return nil, err
		}
		hash.Write(block)
		offset += int64(len(block))
	}
	return hash.Sum(nil), nil
}

func (m *Manager) upload(ctx context.Context, request filemanagement.Request, source io.Reader, ready func() error) (filemanagement.Response, error) {
	if request.Size < 0 || request.Size > filemanagement.MaxUploadBytes || request.Content != "" || request.NewName != "" || request.Permissions != 0 || len(request.Version) > 8192 {
		return filemanagement.Response{}, errInvalid
	}
	dir, err := openDirectory(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer dir.file.Close()
	release, err := m.lock(ctx, filepath.Join(dir.path, dir.name))
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer release()
	var old unix.Stat_t
	var oldDigest []byte
	original, old, err := dir.open(unix.O_RDONLY)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return filemanagement.Response{}, err
	}
	if exists {
		defer original.Close()
		if !request.Overwrite {
			return filemanagement.Response{}, os.ErrExist
		}
		if old.Mode&unix.S_IFMT != unix.S_IFREG || old.Nlink != 1 {
			return filemanagement.Response{}, errMetadata
		}
		if err := plainMetadata(int(original.Fd())); err != nil {
			return filemanagement.Response{}, err
		}
		if request.Version != "" && request.Version != dir.view(old, nil, false).Version {
			return filemanagement.Response{}, errChanged
		}
		oldDigest, err = uploadTargetDigest(ctx, original, old.Size)
		if err != nil {
			return filemanagement.Response{}, err
		}
		if !dir.linked(old) {
			return filemanagement.Response{}, errChanged
		}
	} else if request.Version != "" {
		return filemanagement.Response{}, errChanged
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return filemanagement.Response{}, err
	}
	name := ".opscairn-upload-" + hex.EncodeToString(nonce[:])
	fd, err := unix.Openat(int(dir.file.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return filemanagement.Response{}, err
	}
	staged := os.NewFile(uintptr(fd), name)
	defer staged.Close()
	defer unix.Unlinkat(int(dir.file.Fd()), name, 0)
	if err := plainMetadata(fd); err != nil {
		return filemanagement.Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if err := ready(); err != nil {
		return filemanagement.Response{}, err
	}
	if _, err := io.CopyN(staged, source, request.Size); err != nil {
		return filemanagement.Response{}, err
	}
	var complete [1]byte
	if _, err := io.ReadFull(source, complete[:]); err != nil {
		return filemanagement.Response{}, err
	}
	if complete[0] != filemanagement.UploadComplete {
		return filemanagement.Response{}, errInvalid
	}
	expected := old
	if !exists {
		if err := unix.Fstat(fd, &expected); err != nil {
			return filemanagement.Response{}, err
		}
		// New uploads start private; the human permission editor can grant access.
		expected.Mode = expected.Mode&^07777 | 0600
	}
	if err := restoreMetadata(staged, expected); err != nil {
		return filemanagement.Response{}, err
	}
	if err := staged.Sync(); err != nil {
		return filemanagement.Response{}, err
	}
	var written unix.Stat_t
	if err := unix.Fstat(fd, &written); err != nil {
		return filemanagement.Response{}, err
	}
	if written.Size != request.Size {
		return filemanagement.Response{}, errMetadata
	}
	if exists {
		currentDigest, err := uploadTargetDigest(ctx, original, old.Size)
		if err != nil {
			return filemanagement.Response{}, err
		}
		if !bytes.Equal(oldDigest, currentDigest) {
			return filemanagement.Response{}, errChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if !dir.currentParent() || exists && !dir.linked(old) {
		return filemanagement.Response{}, errChanged
	}
	// Atomic publication does not make this final source-version check a CAS
	// against external writers. NOREPLACE does protect concurrent new targets.
	if exists {
		err = unix.Renameat(int(dir.file.Fd()), name, int(dir.file.Fd()), dir.name)
	} else {
		err = unix.Renameat2(int(dir.file.Fd()), name, int(dir.file.Fd()), dir.name, unix.RENAME_NOREPLACE)
	}
	if err != nil {
		return filemanagement.Response{}, err
	}
	if err := dir.file.Sync(); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	var after unix.Stat_t
	if err := unix.Fstatat(int(dir.file.Fd()), dir.name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	if after.Dev != written.Dev || after.Ino != written.Ino || after.Size != request.Size || after.Mode&07777 != expected.Mode&07777 || after.Uid != expected.Uid || after.Gid != expected.Gid {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return dir.view(after, nil, false), nil
}

// Data must be complete before restoring ownership and execution/special bits.
func restoreMetadata(staged *os.File, stat unix.Stat_t) error {
	fd := int(staged.Fd())
	if err := unix.Fchown(fd, int(stat.Uid), int(stat.Gid)); err != nil {
		return err
	}
	if err := unix.Fchmod(fd, uint32(stat.Mode&0o7777)); err != nil {
		return err
	}
	// chmod may succeed while the kernel clears unsupported permission bits.
	// Verify the actual staged inode before publishing, rather than trusting the
	// syscall's return value or reporting a changed mode as a successful save.
	var stagedStat unix.Stat_t
	if err := unix.Fstat(fd, &stagedStat); err != nil {
		return err
	}
	if stagedStat.Mode&0o7777 != stat.Mode&0o7777 || stagedStat.Uid != stat.Uid || stagedStat.Gid != stat.Gid {
		return errMetadata
	}
	if err := plainMetadata(fd); err != nil {
		return err
	}
	return nil
}
