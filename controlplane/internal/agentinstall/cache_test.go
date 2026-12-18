package agentinstall

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func cacheFixture(t *testing.T, dir string, fetch AssetFetcher) (*Service, Target) {
	t.Helper()
	target := Target{OS: "linux", Arch: "amd64", Filename: "opscairn-agent-v0.2.0-rc.2-linux-amd64.tar.gz", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("good"))), Size: 4}
	return &Service{settings: config.Enrollment{ArtifactsDir: dir}, manifest: Manifest{Version: "v0.2.0-rc.2", Targets: []Target{target}}, cache: &artifactCache{fetch: fetch, entries: make(map[string]*cacheEntry)}}, target
}

func prepareOnce(t *testing.T, s *Service, target Target) error {
	t.Helper()
	done := make(chan struct{})
	if ok, err := s.PrepareArtifact(t.Context(), target, func() { close(done) }); ok || err != nil {
		t.Fatalf("expected background preparation, got %v, %v", ok, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler was not notified")
	}
	ok, err := s.PrepareArtifact(t.Context(), target, func() {})
	if !ok && err == nil {
		t.Fatal("did not finish preparing")
	}
	return err
}

func TestSharedReleaseCache(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "v0.2.0-rc.2")
	var calls atomic.Int32
	gate := make(chan struct{})
	fetch := func(ctx context.Context, url string) (io.ReadCloser, error) {
		calls.Add(1)
		if url != "https://github.com/naluoxi/opscairn/releases/download/v0.2.0-rc.2/opscairn-agent-v0.2.0-rc.2-linux-amd64.tar.gz" {
			t.Errorf("unexpected URL %q", url)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("unbounded download")
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return io.NopCloser(strings.NewReader("good")), nil
	}
	s, target := cacheFixture(t, dir, fetch)
	bad := target
	bad.Filename = "../untrusted"
	if _, err := s.PrepareArtifact(t.Context(), bad, func() {}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("untrusted target")
	}
	if _, action := s.UpdateTarget("v0.2.0-rc.1", "linux", "amd64"); action != Upgrade || !s.Ready() || calls.Load() != 0 {
		t.Fatal("cold cache affected discovery")
	}
	done := make(chan struct{}, 32)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if ready, err := s.PrepareArtifact(t.Context(), target, func() { done <- struct{}{} }); ready || err != nil {
				t.Errorf("unexpected result %v %v", ready, err)
			}
		})
	}
	wg.Wait()
	path := filepath.Join(dir, target.Filename)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("visible before verification")
	}
	close(gate)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not notified")
	}
	if ok, err := s.PrepareArtifact(t.Context(), target, func() {}); !ok || err != nil || calls.Load() != 1 {
		t.Fatalf("ready=%v err=%v downloads=%d", ok, err, calls.Load())
	}
	// A fresh Panel can reuse a fully verified package without network access.
	restarted, _ := cacheFixture(t, dir, nil)
	if err := prepareOnce(t, restarted, target); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("evil"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	if f, _, err := s.OpenArtifact(target.Filename); err == nil {
		f.Close()
		t.Fatal("accepted corrupt file")
	}
	if err := prepareOnce(t, s, target); err != nil || calls.Load() != 2 {
		t.Fatal("cache repair", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "good" {
		t.Fatal("cache contents", err)
	}
}

func TestCacheDownloadFailures(t *testing.T) {
	for _, body := range []string{"timeout", "offline", "bad", "evil", "good+"} {
		t.Run(body, func(t *testing.T) {
			dir := t.TempDir()
			count := 0
			s, target := cacheFixture(t, dir, func(context.Context, string) (io.ReadCloser, error) {
				count++
				if count == 1 {
					if body == "timeout" {
						return nil, context.DeadlineExceeded
					}
					if body == "offline" {
						return nil, errors.New("offline")
					}
					return io.NopCloser(strings.NewReader(body)), nil
				}
				return io.NopCloser(strings.NewReader("good")), nil
			})
			if err := prepareOnce(t, s, target); !errors.Is(err, ErrUnavailable) {
				t.Fatal("invalid download accepted")
			}
			want := "integrity"
			if body == "timeout" {
				want = "timeout"
			} else if body == "offline" {
				want = "download"
			}
			if st := s.CacheStatus(); st.Failed != 1 || st.Bytes != 0 || st.Packages[0].State != want {
				t.Fatal(st)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
				t.Fatal("left partial file", entries, err)
			}
			if _, err := s.PrepareArtifact(t.Context(), target, func() {}); err == nil {
				t.Fatal("no retry delay")
			}
			s.cache.entries[target.Filename].retry = time.Now().Add(-time.Second)
			if err := prepareOnce(t, s, target); err != nil || count != 2 {
				t.Fatal("retry", err)
			}
		})
	}
}

func TestPrunePreservesActiveAndUnrelatedFiles(t *testing.T) {
	root := t.TempDir()
	s, target := cacheFixture(t, filepath.Join(root, "v0.2.0-rc.2"), nil)
	for _, tc := range []struct {
		tag            string
		recent, remove bool
	}{
		{"v0.1.0", false, true}, {"v0.1.1", false, false}, {"v0.2.0-rc.1", true, false},
		{"v0.2.0-rc.2", false, false}, {"v0.2.0", false, false},
	} {
		dir := filepath.Join(root, tc.tag)
		name := filepath.Join(dir, strings.Replace(target.Filename, s.manifest.Version, tc.tag, 1))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("good"), 0600); err != nil {
			t.Fatal(err)
		}
		if !tc.recent {
			if err := os.Chtimes(name, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
		}
		other := filepath.Join(dir, "notes")
		if err := os.WriteFile(other, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.PruneArtifacts(map[string]bool{"v0.1.1": true}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(name); os.IsNotExist(err) != tc.remove {
			t.Fatal("unexpected pruning", tc.tag, err)
		}
		if _, err := os.Stat(other); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManageReleaseCache(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	gate := make(chan struct{})
	s, target := cacheFixture(t, dir, func(ctx context.Context, _ string) (io.ReadCloser, error) {
		calls.Add(1)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return io.NopCloser(strings.NewReader("good")), nil
	})
	offline := target
	offline.Arch = "arm64"
	offline.Filename = strings.Replace(target.Filename, "amd64", "arm64", 1)
	offline.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("file")))
	s.manifest.Targets = append(s.manifest.Targets, offline)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(offline.Filename, "file")
	write("other", "keep")
	write(target.Filename, "evil")
	if st := s.CacheStatus(); st.Cached != 1 || st.Total != 2 || st.Bytes != 4 || st.Failed != 1 || st.Packages[1] != (CachedPackage{OS: "linux", Arch: "arm64", Size: 4, State: "cached"}) || calls.Load() != 0 {
		t.Fatal(st)
	}
	done := make(chan struct{}, 2)
	for range 2 {
		s.CacheAll(t.Context(), func() { done <- struct{}{} })
	}
	if st := s.CacheStatus(); st.Cached != 1 || st.Pending != 1 || st.Packages[0].State != "pending" {
		t.Fatal(st)
	}
	active := func() (map[string]bool, error) { return map[string]bool{offline.SHA256: true}, nil }
	if n, err := s.ClearCache(active); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	close(gate)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("download timeout")
	}
	if st := s.CacheStatus(); st.Cached != 2 || st.Bytes != 8 || st.Pending != 0 || calls.Load() != 1 {
		t.Fatal(st)
	}
	if _, err := s.ClearCache(func() (map[string]bool, error) { return nil, errors.New("db unavailable") }); err == nil || s.CacheStatus().Cached != 2 {
		t.Fatal("failed open")
	}
	n, err := s.ClearCache(func() (map[string]bool, error) {
		if ready, err := s.PrepareArtifact(t.Context(), target, func() {}); !ready || err != nil {
			t.Fatal("concurrent dispatch", err)
		}
		return nil, nil
	})
	if err != nil || n != 1 || s.CacheStatus().Cached != 1 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, target.Filename)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClearCache(active); err != nil || s.CacheStatus().Cached != 0 {
		t.Fatal("clear", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
}
