package agentinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// AssetFetcher uses the Panel's private GitHub download settings.
type AssetFetcher func(context.Context, string) (io.ReadCloser, error)

type artifactCache struct {
	fetch   AssetFetcher
	mu      sync.Mutex
	scan    sync.Mutex
	uses    uint64
	entries map[string]*cacheEntry
}

// An entry with neither a verified file nor a retry time is in flight.
// There is at most one entry per target in the embedded release manifest.
type cacheEntry struct {
	used     uint64
	verified os.FileInfo
	retry    time.Time
	failure  string
}

func (e *cacheEntry) pending() bool {
	return e != nil && e.verified == nil && e.retry.IsZero()
}

func (e *cacheEntry) matches(info os.FileInfo, size int64) bool {
	return e != nil && e.verified != nil && info != nil && os.SameFile(info, e.verified) &&
		info.Size() == size && info.ModTime() == e.verified.ModTime()
}

// PrepareArtifact starts a shared download and returns immediately. The
// scheduler rechecks authorization and host state when wake signals completion.
// No network calls or archive hashing block the scheduler's SQL transaction.
func (s *Service) PrepareArtifact(ctx context.Context, target Target, wake func()) (bool, error) {
	return s.prepareArtifact(ctx, target, wake, false)
}

func (s *Service) prepareArtifact(ctx context.Context, target Target, wake func(), manual bool) (bool, error) {
	c := s.cache
	if c == nil || !slices.Contains(s.manifest.Targets, target) {
		return false, ErrUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[target.Filename]; e != nil {
		switch {
		case e.verified != nil:
			info, err := os.Lstat(filepath.Join(s.settings.ArtifactsDir, target.Filename))
			if err == nil && e.matches(info, target.Size) {
				c.uses++
				e.used = c.uses
				return true, nil
			}
		case e.pending():
			return false, nil
		case !manual && time.Now().Before(e.retry):
			return false, ErrUnavailable
		}
	}
	e := new(cacheEntry)
	c.entries[target.Filename] = e
	go func() {
		timeout, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		info, err := s.prepare(timeout, target)
		c.mu.Lock()
		if err != nil {
			e.retry = time.Now().Add(time.Minute)
			e.failure = "download"
			var fileErr *os.PathError
			var linkErr *os.LinkError
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				e.failure = "timeout"
			case errors.Is(err, errPackageIntegrity):
				e.failure = "integrity"
			case errors.Is(err, ErrUnavailable), errors.As(err, &fileErr), errors.As(err, &linkErr):
				e.failure = "storage"
			}
		} else {
			e.verified = info
		}
		c.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			// Transport errors may contain proxy credentials or signed redirect URLs.
			log.Printf("[agent-update] could not prepare %s, check GitHub download settings and cache storage", target.Filename)
		}
		wake()
	}()
	return false, nil
}

var errPackageIntegrity = errors.New("agent package failed integrity check")

func (s *Service) prepare(ctx context.Context, t Target) (os.FileInfo, error) {
	dir := s.settings.ArtifactsDir
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, ErrUnavailable
	}
	if f, _, err := s.OpenArtifact(t.Filename); err == nil {
		defer f.Close()
		return f.Stat()
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrUnavailable) {
		return nil, err
	}
	if s.cache.fetch == nil {
		return nil, ErrUnavailable
	}
	body, err := s.cache.fetch(ctx, s.releaseURL(t.Filename))
	if err != nil {
		return nil, err
	}
	defer body.Close()
	tmp, err := os.CreateTemp(dir, ".partial-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(body, t.Size+1))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if n != t.Size || hex.EncodeToString(hash.Sum(nil)) != t.SHA256 {
		return nil, errPackageIntegrity
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(tmp.Name())
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, t.Filename)); err != nil {
		return nil, err
	}
	return info, nil
}

// PruneArtifacts only removes old release archives with a known package name.
// The scheduler supplies versions with unfinished or recent tasks. Never walk
// arbitrary subtrees of an administrator-provided cache directory.
func (s *Service) PruneArtifacts(keep map[string]bool) error {
	if s.cache == nil {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(s.settings.ArtifactsDir))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	prefix := "opscairn-agent-" + s.manifest.Version + "-"
	for _, entry := range dirs {
		tag := entry.Name()
		if !entry.IsDir() || keep[tag] || releaseAction(s.manifest.Version, tag) != Upgrade {
			continue
		}
		removed := false
		for _, target := range s.manifest.Targets {
			if !strings.HasPrefix(target.Filename, prefix) {
				continue
			}
			name := filepath.Join(tag, "opscairn-agent-"+tag+"-"+strings.TrimPrefix(target.Filename, prefix))
			info, err := root.Lstat(name)
			if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
				if err := root.Remove(name); err != nil && !os.IsNotExist(err) {
					return err
				}
				removed = true
			}
		}
		if removed {
			_ = root.Remove(tag) // Only succeeds if the directory is empty.
		}
	}
	return nil
}
