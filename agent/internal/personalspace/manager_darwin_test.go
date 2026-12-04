package personalspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"golang.org/x/sys/unix"
)

func TestDarwinRecoveredMountPointCleanupChecksDirectoryIdentity(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, wire.DarwinMountDir)
	id := "00000000-0000-4000-a000-000000000000"
	path := filepath.Join(root, id)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		t.Fatal(err)
	}
	m := &darwinManager{ctx: context.Background(), state: dir, root: root, uid: os.Geteuid(), entries: make(map[string]*darwinMount)}
	record := darwinRecord{DirectoryDevice: stat.Dev, DirectoryInode: stat.Ino + 1}
	if err := m.save(id, &record); err != nil {
		t.Fatal(err)
	}
	if err := m.recover(); err != nil {
		t.Fatal(err)
	}
	if got := m.Stop(t.Context(), id); got.State != "failed" {
		t.Fatalf("wrong directory identity was accepted: %+v", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("unowned directory was removed:", err)
	}
	if _, err := os.Stat(m.recordPath(id)); err != nil {
		t.Fatal("pending manifest was removed:", err)
	}

	record.DirectoryInode = stat.Ino
	if err := m.save(id, &record); err != nil {
		t.Fatal(err)
	}
	if err := m.recover(); err != nil {
		t.Fatal(err)
	}
	if got := m.Stop(t.Context(), id); got.State != "unmounted" {
		t.Fatalf("known detached directory was not cleaned: %+v", got)
	}
	for _, name := range []string{path, m.recordPath(id)} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("%s remains after cleanup: %v", name, err)
		}
	}
}

func TestDarwinGracefulStopKeepsFlowsUntilLeaseEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := &darwinMount{cancel: cancel, deadline: time.Now().Add(time.Minute)}
	e.mu.Lock()
	e.stopAdmissionLocked()
	e.mu.Unlock()
	if ctx.Err() != nil {
		t.Fatal("graceful stop cancelled the existing flow before unmount")
	}
	e.endLease()
	if ctx.Err() == nil {
		t.Fatal("cleanup left its flow open")
	}
}
