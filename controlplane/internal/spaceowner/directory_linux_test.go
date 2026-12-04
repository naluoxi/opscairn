//go:build linux

package spaceowner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestUsageSamplingCacheAndLinks(t *testing.T) {
	root := t.TempDir()
	backend := &DirectoryBackend{cfg: DirectoryConfig{DataDir: root}, state: ownerState{Spaces: map[string]spaceRecord{"alice": {UserKey: "alice", Capacity: 10}}}, usage: make(map[string]usageSample)}
	files := filepath.Join(backend.userDir("alice"), "files")
	staging := filepath.Join(backend.userDir("alice"), "uploads")
	for _, dir := range []string{files, staging} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(files, "data"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "partial"), []byte("ab"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, make([]byte, 100), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(files, "link")); err != nil {
		t.Fatal(err)
	}
	first, err := backend.Stats(context.Background(), "alice")
	if err != nil || first.UsedBytes != 3 || first.StagingBytes != 2 || first.QuotaEnforced || first.TotalBytes == 10 {
		t.Fatalf("sampling mixed soft limit, volume or symlink data: %+v %v", first, err)
	}
	if err := os.WriteFile(filepath.Join(files, "data"), make([]byte, 11), 0600); err != nil {
		t.Fatal(err)
	}
	cached, err := backend.Stats(context.Background(), "alice")
	if err != nil || cached.UsedBytes != 3 || !cached.UsageUpdatedAt.Equal(first.UsageUpdatedAt) {
		t.Fatal("unchanged TTL triggered another tree walk")
	}
	backend.InvalidateUsage("alice")
	fresh, err := backend.Stats(context.Background(), "alice")
	if err != nil || fresh.UsedBytes != 11 || !fresh.OverCapacity || fresh.AvailableBytes != 0 {
		t.Fatalf("invalidated sampling not refreshed: %+v %v", fresh, err)
	}
}

func TestDirectoryBackendRequiresDedicatedAccountImage(t *testing.T) {
	if _, err := NewDirectoryBackend(DirectoryConfig{DataDir: t.TempDir(), RuntimeDir: t.TempDir(), SMBPort: 1445}); err == nil {
		t.Fatal("normal process could manage system accounts")
	}
}

func TestPersonalFileOriginSurvivesPublishAndRename(t *testing.T) {
	b := DirectoryBackend{cfg: DirectoryConfig{DataDir: t.TempDir()}}
	user := "owner_test"
	root := b.userDir(user)
	for _, dir := range []string{"uploads", "files"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	staged := filepath.Join(root, "uploads", "fixture")
	if err := os.WriteFile(staged, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.saveOrigin(user, "1234", "uploads/fixture", 42); err != nil {
		t.Fatal(err)
	}
	published := filepath.Join(root, "files", "report")
	if err := os.Rename(staged, published); err != nil {
		t.Fatal(err)
	}
	if src, err := b.readOrigin(user, "1234", "files/report"); err != nil || src != 42 {
		t.Fatal("origin lost", src, err)
	}
	if err := os.Symlink(published, filepath.Join(root, "files", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.readOrigin(user, "1234", "files/link"); err == nil {
		t.Fatal("link accepted")
	}
	if err := os.WriteFile(staged, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, published); err != nil {
		t.Fatal(err)
	}
	if _, err := b.readOrigin(user, "1234", "files/report"); err == nil {
		t.Fatal("substituted inode accepted")
	}
	if src, err := b.readOrigin(user, "5678", "files/report"); err != nil || src != 0 {
		t.Fatal("new file inherited origin")
	}
	if src, err := b.readOrigin("other", "1234", "files/report"); err != nil || src != 0 {
		t.Fatal("origin crossed owner")
	}
}
