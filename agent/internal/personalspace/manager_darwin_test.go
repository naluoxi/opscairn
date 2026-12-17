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

func TestDarwinMountRoot(t *testing.T) {
	const state = "/Users/example/Library/Application Support/OpsCairn Agent/state/personal-space"
	root := darwinMountRoot(state, 501)
	if filepath.Dir(filepath.Dir(root)) != "/private/var/tmp" || filepath.Base(root) != wire.DarwinMountDir {
		t.Fatalf("unexpected mount root %q", root)
	}
	if root == darwinMountRoot(state, 502) || root == darwinMountRoot(state+"-other", 501) {
		t.Fatal("mount root shared across users or identities")
	}
}

func TestDarwinMountRootRecreatedButNeverFollowsSymlinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(dir, "private")
	root := filepath.Join(parent, wire.DarwinMountDir)
	uid := os.Geteuid()
	if err := ensureDarwinMountRoot(root, uid); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := ensureDarwinMountRoot(root, uid); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dir, "moved")
	if err := os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, parent); err != nil {
		t.Fatal(err)
	}
	if err := ensureDarwinMountRoot(root, uid); err == nil {
		t.Fatal("accepted a replaced mount root")
	}
}

func TestDarwinRecoveredMountPointCleanupChecksDirectoryIdentity(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		name := "legacy"
		if temporary {
			name = "temporary"
		}
		t.Run(name, func(t *testing.T) { testDarwinMountCleanup(t, temporary) })
	}
}

func testDarwinMountCleanup(t *testing.T, temporary bool) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, wire.DarwinMountDir)
	m := &darwinManager{
		ctx: context.Background(), state: dir, root: filepath.Join(dir, "new", wire.DarwinMountDir),
		uid: os.Geteuid(), entries: make(map[string]*darwinMount),
	}
	if temporary {
		root = m.root
	}
	id := "00000000-0000-4000-a000-000000000000"
	path := filepath.Join(root, id)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		t.Fatal(err)
	}
	record := darwinRecord{DirectoryDevice: stat.Dev, DirectoryInode: stat.Ino + 1, TemporaryRoot: temporary}
	if err := m.save(id, &record); err != nil {
		t.Fatal(err)
	}
	if err := m.recover(); err != nil {
		t.Fatal(err)
	}
	if m.Status(id).Path != path || !m.ownsPartition(path, "//user@127.0.0.1:1234/space") {
		t.Fatal("recovered mount lost its original path")
	}
	manager := &Manager{backend: m}
	if !manager.Busy() {
		t.Fatal("pending recovery must block automatic updates")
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
	if manager.Busy() {
		t.Fatal("completed cleanup still blocks automatic updates")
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
