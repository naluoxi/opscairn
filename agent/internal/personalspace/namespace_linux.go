//go:build linux

package personalspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"golang.org/x/sys/unix"
)

const namespaceMountSource = "opscairn-personal-space-ns"

func (m *linuxManager) namespaceUsable() bool {
	m.namespaceOnce.Do(func() { m.namespaceReady = m.prepareNamespaceRoot() })
	return m.namespaceReady
}

func (m *linuxManager) prepareNamespaceRoot() bool {
	if os.Geteuid() != 0 {
		return false
	}
	nsenter, err := systemCommand("nsenter")
	if err != nil {
		return false
	}
	if _, err := systemCommand("cat"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if runCommand(ctx, nsenter, "--mount=/proc/self/ns/mnt", "--", "/bin/true") != nil {
		return false
	}
	root := m.namespaceRoot()
	if secureDirectory(root, 0700, m.deps.uid) != nil {
		return false
	}
	current, err := inspectMount(root)
	if err != nil {
		return false
	}
	// Linux rejects pinning a mount namespace below a shared mount. Use a
	// dedicated private tmpfs to keep pins across an Agent process restart.
	if current != nil {
		return current.Type == "tmpfs" && current.Source == namespaceMountSource && unix.Mount("", root, "", unix.MS_PRIVATE, "") == nil
	}
	if unix.Mount(namespaceMountSource, root, "tmpfs", unix.MS_NODEV|unix.MS_NOSUID|unix.MS_NOEXEC, "mode=0700,size=64k") != nil {
		return false
	}
	if unix.Mount("", root, "", unix.MS_PRIVATE, "") != nil {
		_ = unix.Unmount(root, 0)
		return false
	}
	return true
}

func (m *linuxManager) namespaceRoot() string {
	return filepath.Join(m.state, ".namespaces")
}

func (m *linuxManager) releaseNamespaceRoot() {
	root := m.namespaceRoot()
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		return
	}
	current, err := inspectMount(root)
	if err == nil && current != nil && current.Type == "tmpfs" && current.Source == namespaceMountSource {
		_ = unix.Unmount(root, 0)
	}
}

func (m *linuxManager) namespacePath(id string) string {
	return filepath.Join(m.namespaceRoot(), id+".namespace")
}

// A private bind pin lets the Agent verify and clean up even after the PTY
// exits or the Agent restarts. The terminal's descriptor avoids PID reuse.
func (m *linuxManager) pinNamespace(id string, namespace *os.File) (uint64, error) {
	var ns, host unix.Stat_t
	if unix.Fstat(int(namespace.Fd()), &ns) != nil || unix.Stat("/proc/self/ns/mnt", &host) != nil ||
		ns.Ino == host.Ino {
		return 0, errors.New("invalid_mount_namespace")
	}
	path := m.namespacePath(id)
	pin, err := privateFile(path, m.deps.uid, true)
	if err != nil {
		return 0, err
	}
	_ = pin.Close()
	if err := unix.Mount(fmt.Sprintf("/proc/self/fd/%d", namespace.Fd()), path, "", unix.MS_BIND, ""); err != nil {
		_ = os.Remove(path)
		return 0, err
	}
	return ns.Ino, nil
}

func (m *linuxManager) openNamespace(id string, inode uint64) (*os.File, error) {
	fd, err := unix.Open(m.namespacePath(id), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	var fs unix.Statfs_t
	if unix.Fstat(fd, &stat) != nil || unix.Fstatfs(fd, &fs) != nil {
		_ = unix.Close(fd)
		return nil, errors.New("mount_namespace_inspection_failed")
	}
	if fs.Type != unix.NSFS_MAGIC {
		_ = unix.Close(fd)
		// Only the private, empty bind target can remain after reboot/unpin.
		if stat.Mode == unix.S_IFREG|0600 && stat.Size == 0 && int(stat.Uid) == m.deps.uid {
			return nil, os.ErrNotExist
		}
		return nil, errors.New("unsafe_mount_namespace_pin")
	}
	if inode != 0 && stat.Ino != inode {
		_ = unix.Close(fd)
		return nil, errors.New("mount_namespace_changed")
	}
	return os.NewFile(uintptr(fd), "mount-namespace"), nil
}

func (m *linuxManager) unpinNamespace(id string, inode uint64) error {
	path := m.namespacePath(id)
	namespace, err := m.openNamespace(id, inode)
	if err == nil {
		_ = namespace.Close()
		if err := unix.Unmount(path, 0); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *linuxManager) namespaceCommand(ctx context.Context, e *mountEntry, executable string, args ...string) (*exec.Cmd, *os.File, error) {
	if e.manifest.Scope != "" && e.manifest.Scope != m.deps.scope {
		return nil, nil, errors.New("mount_namespace_scope_changed")
	}
	nsenter, err := m.deps.lookPath("nsenter")
	if err != nil {
		return nil, nil, err
	}
	namespace, err := m.openNamespace(e.status.ID, e.manifest.Namespace)
	if err != nil {
		return nil, nil, err
	}
	command := exec.CommandContext(ctx, nsenter, append([]string{"--mount=/proc/self/fd/3", "--", executable}, args...)...)
	command.ExtraFiles = []*os.File{namespace}
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return command, namespace, nil
}

func (m *linuxManager) inspectEntry(ctx context.Context, e *mountEntry) (*mountIdentity, error) {
	if e.manifest.Namespace == 0 {
		return m.deps.inspect(e.status.Path)
	}
	ctx, cancel := context.WithTimeout(ctx, m.deps.commandTTL)
	defer cancel()
	cat, err := m.deps.lookPath("cat")
	if err != nil {
		return nil, err
	}
	command, namespace, err := m.namespaceCommand(ctx, e, cat, "/proc/self/mountinfo")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer namespace.Close()
	output, err := command.Output()
	if err != nil {
		return nil, err
	}
	return readMountInfo(bytes.NewReader(output), e.status.Path)
}

func (m *linuxManager) runEntry(ctx context.Context, e *mountEntry, executable string, args ...string) error {
	if e.manifest.Namespace == 0 {
		return m.deps.run(ctx, executable, args...)
	}
	command, namespace, err := m.namespaceCommand(ctx, e, executable, args...)
	if err != nil {
		return err
	}
	defer namespace.Close()
	return command.Run()
}

func (m *linuxManager) validManifestPath(id string, record manifest) bool {
	if record.Namespace != 0 {
		return record.Mount.Path == m.deps.root && record.Inode == 0
	}
	return record.Mount.Path == filepath.Join(m.deps.root, id) && record.Inode != 0
}

func (m *linuxManager) forgetExpiredNamespace(record manifest) error {
	ns, err := m.openNamespace(record.ID, record.Namespace)
	if err == nil {
		_ = ns.Close()
		return errors.New("mount_namespace_scope_changed")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return m.removeState(&mountEntry{manifest: record, status: wire.Status{ID: record.ID, Path: record.Mount.Path}})
}
