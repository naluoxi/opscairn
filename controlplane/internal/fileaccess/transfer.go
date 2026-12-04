package fileaccess

import (
	"context"
	"errors"
	"io"
	"os"
	"path"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

var ErrCopyPublishUnsupported = errors.New("目标 SFTP 服务不支持安全发布新文件（缺少硬链接能力）")

func (s *Session) CopySource(filename string) (*sftp.File, os.FileInfo, error) {
	if filename == "" || !validPath(filename) {
		return nil, nil, ErrInvalid
	}
	info, err := s.Client.Lstat(filename)
	if err != nil {
		return nil, nil, err
	}
	if !IsRegular(info) || info.Size() < 0 || info.Size() > MaxSize {
		return nil, nil, ErrInvalid
	}
	file, opened, err := s.Download(filename)
	if err == nil && opened.Size() > MaxSize {
		file.Close()
		return nil, nil, ErrInvalid
	}
	return file, opened, err
}

// CopyInto stages SFTP writes under a temporary name. The hardlink operation
// publishes the completed inode atomically and refuses an existing destination.
func (s *Session) CopyInto(ctx context.Context, filename string, source io.Reader, size int64) (int64, error) {
	if s.native != nil {
		return s.Upload(filename, source, size, false)
	}
	if !validPath(filename) || !ValidName(path.Base(filename)) || size < 0 || size > MaxSize {
		return 0, ErrInvalid
	}
	if _, ok := s.Client.HasExtension("hardlink@openssh.com"); !ok {
		return 0, ErrCopyPublishUnsupported
	}
	parent, err := s.Client.RealPath(path.Dir(filename))
	if err != nil {
		return 0, err
	}
	filename = path.Join(parent, path.Base(filename))
	if _, err := s.Client.Lstat(filename); err == nil {
		return 0, ErrNameExists
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	temp := path.Join(parent, ".opscairn-upload-"+uuid.NewString())
	file, err := s.Client.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return 0, err
	}
	defer s.Client.Remove(temp)
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return 0, err
	}
	count, err := io.Copy(file, io.LimitReader(source, size+1))
	if err != nil {
		return count, err
	}
	if count != size {
		return count, ErrInvalid
	}
	if _, ok := s.Client.HasExtension("fsync@openssh.com"); ok {
		if err := file.Sync(); err != nil {
			return count, err
		}
	}
	staged, err := file.Stat()
	if err != nil || !staged.Mode().IsRegular() || staged.Size() != size {
		return count, ErrChanged
	}
	if err := file.Close(); err != nil {
		return count, err
	}
	if err := ctx.Err(); err != nil {
		return count, err
	}
	if err := s.Client.Link(temp, filename); err != nil {
		var status *sftp.StatusError
		if errors.As(err, &status) {
			if _, statErr := s.Client.Lstat(filename); statErr == nil {
				return count, ErrNameExists
			}
			return count, err
		}
		// A lost reply cannot prove whether the name was published.
		return count, ErrUnconfirmed
	}
	info, err := s.Client.Lstat(filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return count, ErrUnconfirmed
	}
	return count, nil
}

// CheckCopyDirectory walks the exact directory components on the authorized
// SFTP connection. A symlink must not redirect an AI list or transfer.
func (s *Session) CheckCopyDirectory(directory string) error {
	if !validCopyLocation(directory, false, true) || s.Client == nil {
		return ErrInvalid
	}
	for current := directory; current != "/"; current = path.Dir(current) {
		info, err := s.Client.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() || fileMode(info)&os.ModeSymlink != 0 {
			return ErrInvalid
		}
	}
	return nil
}
