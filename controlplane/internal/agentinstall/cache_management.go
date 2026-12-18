package agentinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

type CachedPackage struct {
	OS    string `json:"os"`
	Arch  string `json:"arch"`
	Size  int64  `json:"size"`
	State string `json:"state"`
}

type CacheStatus struct {
	Bytes    int64           `json:"bytes"`
	Packages []CachedPackage `json:"packages"`
	Version  string          `json:"version"`
	Total    int             `json:"total"`
	Cached   int             `json:"cached"`
	Pending  int             `json:"pending"`
	Failed   int             `json:"failed"`
	Retained int             `json:"retained,omitempty"`
}

func (s *Service) CacheEnabled() bool { return s != nil && s.cache != nil }

// CacheStatus never starts a download. Verify files on first sight (including
// offline imports), then reuse the fingerprint until the file changes.
func (s *Service) CacheStatus() CacheStatus {
	if !s.CacheEnabled() {
		return CacheStatus{}
	}
	c := s.cache
	c.scan.Lock()
	defer c.scan.Unlock()
	status := CacheStatus{Version: s.manifest.Version, Total: len(s.manifest.Targets)}
	for _, t := range s.manifest.Targets {
		state := s.packageState(t)
		status.Packages = append(status.Packages, CachedPackage{OS: t.OS, Arch: t.Arch, Size: t.Size, State: state})
		switch state {
		case "cached":
			status.Cached++
			status.Bytes += t.Size
		case "pending":
			status.Pending++
		case "missing":
		default:
			status.Failed++
		}
	}
	return status
}

func (s *Service) packageState(t Target) string {
	c := s.cache
	c.mu.Lock()
	e := c.entries[t.Filename]
	if e.pending() {
		c.mu.Unlock()
		return "pending"
	}
	var failure string
	if e != nil {
		failure = e.failure
	}
	c.mu.Unlock()
	info, err := os.Lstat(filepath.Join(s.settings.ArtifactsDir, t.Filename))
	if err == nil && e.matches(info, t.Size) {
		return "cached"
	}
	if err == nil {
		f, _, err := s.OpenArtifact(t.Filename)
		if err == nil {
			defer f.Close()
			verified, err := f.Stat()
			if err != nil {
				return "storage"
			}
			c.mu.Lock()
			if c.entries[t.Filename] == e {
				c.entries[t.Filename] = &cacheEntry{verified: verified}
			}
			c.mu.Unlock()
			return "cached"
		}
		if failure != "" {
			return failure
		}
		if errors.Is(err, ErrUnavailable) {
			return "integrity"
		}
		return "storage"
	}
	if failure != "" {
		return failure
	}
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	return "storage"
}

// ProbeAsset selects a known gzip archive from this release, never a URL from the caller.
func (s *Service) ProbeAsset() (string, int64) {
	if s.CacheEnabled() {
		for _, t := range s.manifest.Targets {
			if t.OS == "linux" {
				return s.releaseURL(t.Filename), t.Size
			}
		}
	}
	return "", 0
}

// CacheAll joins existing downloads and allows a deliberate retry after the
// administrator fixes connectivity. Each job has its own three-minute deadline.
func (s *Service) CacheAll(ctx context.Context, wake func()) {
	if !s.CacheEnabled() {
		return
	}
	for _, t := range s.manifest.Targets {
		s.prepareArtifact(ctx, t, wake, true)
	}
}

// ClearCache serializes with inventory scans. Record a generation before the
// database read so a newly dispatched transfer is protected even if it wasn't
// in the task snapshot. Never hold the scheduler's mutex across SQL.
func (s *Service) ClearCache(active func() (map[string]bool, error)) (int, error) {
	if !s.CacheEnabled() {
		return 0, ErrUnavailable
	}
	c := s.cache
	c.scan.Lock()
	defer c.scan.Unlock()
	c.mu.Lock()
	before := c.uses
	c.mu.Unlock()
	keep, err := active()
	if err != nil {
		return 0, err
	}
	dir := s.settings.ArtifactsDir
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil || !info.IsDir() {
		return 0, ErrUnavailable
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	retained := 0
	for _, t := range s.manifest.Targets {
		e := c.entries[t.Filename]
		if e.pending() || (e != nil && e.used > before) {
			retained++
			continue
		}
		info, err := root.Lstat(t.Filename)
		if os.IsNotExist(err) {
			delete(c.entries, t.Filename)
			continue
		}
		if err != nil {
			return retained, err
		}
		if keep[t.SHA256] || !info.Mode().IsRegular() {
			retained++
			continue
		}
		if err := root.Remove(t.Filename); err != nil && !os.IsNotExist(err) {
			return retained, err
		}
		delete(c.entries, t.Filename)
	}
	return retained, nil
}
