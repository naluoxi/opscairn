//go:build linux

package spaceowner

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
)

func (s *Service) DesktopPath(ctx context.Context, key string) (string, error) {
	if !validKey.MatchString(key) {
		return "", ErrInvalid
	}
	backend, ok := s.backend.(*DirectoryBackend)
	if !ok {
		return "", ErrStorageUnavailable
	}
	return backend.desktopPath(ctx, key)
}

func (b *DirectoryBackend) desktopPath(ctx context.Context, key string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.state.Spaces[key]; !ok {
		return "", ErrNotFound
	}
	user := b.userDir(key)
	files := filepath.Join(user, "files")
	if b.desktopReady[key] {
		return files, nil
	}

	// Keep the existing per-user groups. Give the one guacd user access to
	// files while uploads remains private until Samba publishes the staging file.
	if _, err := command(ctx, nil, "setfacl", "-m", "u:1000:--x", "--", user); err != nil {
		return "", ErrStorageUnavailable
	}
	if _, err := command(ctx, nil, "setfacl", "-d", "-m", "u:1000:rwx", "--", filepath.Join(user, "uploads")); err != nil {
		return "", ErrStorageUnavailable
	}
	err := filepath.WalkDir(files, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		// Old Owner containers could clear setgid while creating the export
		// root. Inherit the existing personal-space group on RDP writes.
		if info.Mode()&os.ModeSetgid == 0 {
			return os.Chmod(path, info.Mode()|os.ModeSetgid)
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrStorageUnavailable
	}
	// Uppercase X grants traversal on directories and preserves executable
	// entries. The physical walk leaves links and their targets alone.
	if _, err := command(ctx, nil, "setfacl", "-R", "-P", "-m", "u:1000:rwX,d:u:1000:rwx", "--", files); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrStorageUnavailable
	}
	b.desktopReady[key] = true
	return files, nil
}
