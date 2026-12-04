package fileaccess

import (
	"errors"
	"os"
	"path"
	"strings"
)

// RemoveTree enumerates without following leaf links, then removes children
// before their parents. SFTP has no atomic tree deletion or external-writer lock.
func (s *Session) RemoveTree(filename string) error {
	if !strings.HasPrefix(filename, "/") || path.Clean(filename) != filename || filename == "/" || strings.Contains(path.Base(filename), ":") {
		return ErrInvalid
	}
	type entry struct {
		name string
		info os.FileInfo
	}
	root, err := s.Client.Lstat(filename)
	if err != nil {
		return err
	}
	items := []entry{{filename, root}}
	for i := 0; i < len(items); i++ {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		item := items[i]
		if strings.Count(strings.TrimPrefix(item.name, filename), "/") >= 64 {
			return ErrInvalid
		}
		if !item.info.IsDir() {
			continue
		}
		current, err := s.Client.Lstat(item.name)
		if err != nil {
			return err
		}
		if !current.IsDir() {
			return ErrChanged
		}
		children, err := s.Client.ReadDir(item.name)
		if err != nil {
			return err
		}
		for _, child := range children {
			if !ValidName(child.Name()) {
				return ErrInvalid
			}
			items = append(items, entry{path.Join(item.name, child.Name()), child})
			if len(items) > MaxEntries {
				return ErrInvalid
			}
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		item := items[i]
		for parent := path.Dir(item.name); len(parent) >= len(filename) && parent != "/"; parent = path.Dir(parent) {
			info, err := s.Client.Lstat(parent)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return ErrChanged
			}
		}
		current, err := s.Client.Lstat(item.name)
		if err != nil {
			return err
		}
		if current.Mode().Type() != item.info.Mode().Type() || current.Size() != item.info.Size() && !current.IsDir() || !current.ModTime().Equal(item.info.ModTime()) && !current.IsDir() {
			return ErrChanged
		}
		if current.IsDir() {
			err = s.Client.RemoveDirectory(item.name)
		} else {
			err = s.Client.Remove(item.name)
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return ErrChanged
			}
			return err
		}
	}
	return nil
}
