package personalspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"golang.org/x/sys/unix"
)

const darwinMaxMounts = 32

// Both mounting and unmounting may prompt for access to network volumes.
const darwinMountTimeout = 17 * time.Second

type darwinMountIdentity struct {
	FSID   unix.Fsid
	Source [sha256.Size]byte
}

type darwinRecord struct {
	DirectoryDevice int32
	DirectoryInode  uint64
	TemporaryRoot   bool
	Boot            unix.Timeval
	Identity        *darwinMountIdentity
}

type darwinManager struct {
	ctx     context.Context
	root    string
	state   string
	boot    unix.Timeval
	uid     int
	bin     string
	mu      sync.Mutex
	entries map[string]*darwinMount
}

type darwinMount struct {
	op       sync.Mutex // serializes mount, cleanup, and manifest writes
	mu       sync.Mutex // status, lease clock, and transport admission
	status   wire.Status
	record   *darwinRecord
	deadline time.Time
	listener net.Listener
	cancel   context.CancelFunc
	timer    *time.Timer
	stopping bool
}

// NetFS can deny mounts under Library/Application Support. Keep only the
// mount points outside the state directory, isolated by account and identity.
func darwinMountRoot(state string, uid int) string {
	key := sha256.Sum256([]byte(state))
	return filepath.Join("/private/var/tmp", fmt.Sprintf("opscairn-%d-%x", uid, key[:12]), wire.DarwinMountDir)
}

func ensureDarwinMountRoot(root string, uid int) error {
	if err := secureDirectory(filepath.Dir(root), 0700, uid); err != nil {
		return err
	}
	return secureDirectory(root, 0700, uid)
}

func newBackend(ctx context.Context, opts Options) (backend, error) {
	if !filepath.IsAbs(opts.StateDir) || filepath.Clean(opts.StateDir) != opts.StateDir {
		return nil, errors.New("invalid_personal_space_state_dir")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(opts.StateDir))
	if err != nil {
		return nil, err
	}
	state := filepath.Join(parent, filepath.Base(opts.StateDir))
	uid := os.Geteuid()
	root := darwinMountRoot(state, uid)
	if !wire.ValidDarwinPath(filepath.Join(root, strings.Repeat("a", 64)), strings.Repeat("a", 64)) {
		return nil, errors.New("invalid_personal_space_state_dir")
	}
	if err := secureDirectory(state, 0700, uid); err != nil {
		return nil, err
	}
	if err := ensureDarwinMountRoot(root, uid); err != nil {
		return nil, err
	}
	boot, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return nil, err
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	lock, err := privateFile(filepath.Join(state, "darwin.lock"), uid, false)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}
	m := &darwinManager{ctx: ctx, root: root, state: state, boot: *boot, uid: uid, bin: bin, entries: make(map[string]*darwinMount)}
	if err := m.recover(); err != nil {
		lock.Close()
		return nil, err
	}
	go m.maintain(lock)
	return m, nil
}

func (m *darwinManager) Start(ctx context.Context, mount wire.Mount, dial Dial) wire.Status {
	if mount.Validate(time.Now()) != nil || dial == nil {
		return failure(mount.ID, "invalid_mount")
	}
	if ctx.Err() != nil || m.ctx.Err() != nil {
		return failure(mount.ID, "cancelled")
	}
	m.mu.Lock()
	if old := m.entries[mount.ID]; old != nil {
		m.mu.Unlock()
		return old.snapshot()
	}
	for id, old := range m.entries {
		if old.snapshot().State == "unmounted" {
			delete(m.entries, id)
		}
	}
	if len(m.entries) >= darwinMaxMounts {
		m.mu.Unlock()
		return failure(mount.ID, "mount_limit")
	}
	// The system can purge unused temporary directories between leases.
	if err := ensureDarwinMountRoot(m.root, m.uid); err != nil {
		m.mu.Unlock()
		return failure(mount.ID, "unsafe_mount_path")
	}
	path := filepath.Join(m.root, mount.ID)
	entry := &darwinMount{status: wire.Status{ID: mount.ID, Path: path, State: "mounting", ExpiresAtUnix: mount.ExpiresAtUnix}}
	entry.op.Lock()
	m.entries[mount.ID] = entry
	m.mu.Unlock()
	defer entry.op.Unlock()

	current, err := darwinMountAt(path)
	if err != nil || current != nil || os.Mkdir(path, 0700) != nil {
		return entry.set("failed", "mount_path_in_use")
	}
	var directory unix.Stat_t
	if err := unix.Lstat(path, &directory); err != nil {
		return entry.set("failed", "mount_inspection_failed")
	}
	entry.record = &darwinRecord{DirectoryDevice: directory.Dev, DirectoryInode: directory.Ino, TemporaryRoot: true, Boot: m.boot}
	if err := m.save(mount.ID, entry.record); err != nil {
		return m.startFailed(entry, "state_write_failed")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return m.startFailed(entry, "listener_failed")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	flowCtx, cancel := context.WithCancel(m.ctx)
	entry.mu.Lock()
	if entry.stopping || ctx.Err() != nil || !time.Now().Before(time.Unix(mount.ExpiresAtUnix, 0)) {
		entry.mu.Unlock()
		cancel()
		listener.Close()
		return m.startFailed(entry, "cancelled")
	}
	entry.listener = listener
	entry.cancel = cancel
	entry.deadline = time.Now().Add(time.Until(time.Unix(mount.ExpiresAtUnix, 0)))
	entry.timer = time.AfterFunc(time.Until(entry.deadline), entry.expire)
	entry.mu.Unlock()
	context.AfterFunc(flowCtx, func() { _ = listener.Close() })
	go serveDarwinSMB(flowCtx, listener, dial)

	req := darwinMountRequest{ID: mount.ID, Share: mount.Share, Username: mount.Username, Password: mount.Password, Port: port, Expiry: mount.ExpiresAtUnix}
	command, stop := context.WithTimeout(ctx, darwinMountTimeout)
	stopOnRevoke := context.AfterFunc(flowCtx, stop)
	runErr := m.run(command, "mount", path, &req)
	commandErr := command.Err()
	stopOnRevoke()
	stop()

	current, err = darwinMountAt(path)
	if err != nil {
		entry.endLease()
		return entry.set("failed", "mount_result_unknown")
	}
	if current == nil {
		if commandErr != nil {
			entry.endLease()
			return entry.set("failed", "mount_result_unknown")
		}
		return m.startFailed(entry, "mount_failed")
	}
	if runErr != nil || !m.expectedMount(current, mount.Share, port) {
		entry.endLease()
		return entry.set("failed", "mount_result_unknown")
	}
	identity := darwinIdentity(current)
	entry.record.Identity = &identity
	if err := m.save(mount.ID, entry.record); err != nil {
		entry.endLease()
		return m.stopLocked(context.Background(), entry)
	}
	if current.Flags&darwinSMBFlags != darwinSMBFlags || flowCtx.Err() != nil || ctx.Err() != nil {
		entry.endLease()
		return m.stopLocked(context.Background(), entry)
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.stopping {
		return wire.Status{ID: mount.ID, Path: path, State: "unmounting", ExpiresAtUnix: mount.ExpiresAtUnix}
	}
	entry.status.State = "mounted"
	return entry.status
}

func (m *darwinManager) expectedMount(stat *unix.Statfs_t, share string, port int) bool {
	source := unix.ByteSliceToString(stat.Mntfromname[:])
	location, err := url.Parse("smb:" + source)
	return err == nil && location.Hostname() == "127.0.0.1" && location.Port() == strconv.Itoa(port) &&
		strings.EqualFold(location.Path, "/"+share) && m.nativeMount(stat)
}

func (m *darwinManager) nativeMount(stat *unix.Statfs_t) bool {
	return stat.Owner == uint32(m.uid) && unix.ByteSliceToString(stat.Fstypename[:]) == "smbfs"
}

func darwinIdentity(stat *unix.Statfs_t) darwinMountIdentity {
	return darwinMountIdentity{FSID: stat.Fsid, Source: sha256.Sum256([]byte(unix.ByteSliceToString(stat.Mntfromname[:])))}
}

func (m *darwinManager) run(ctx context.Context, action, path string, req *darwinMountRequest) error {
	cmd := exec.CommandContext(ctx, m.bin, "-internal-darwin-mount", action, path)
	if req != nil {
		body, err := json.Marshal(req)
		if err != nil {
			return err
		}
		cmd.Stdin = bytes.NewReader(body)
	}
	return cmd.Run()
}

func (e *darwinMount) snapshot() wire.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *darwinMount) set(state, code string) wire.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status.State, e.status.Code = state, code
	return e.status
}

func (e *darwinMount) expire() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !time.Now().Before(e.deadline) {
		e.endLeaseLocked()
	}
}

func (e *darwinMount) endLease() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.endLeaseLocked()
}

func (e *darwinMount) endLeaseLocked() {
	e.stopAdmissionLocked()
	if e.timer != nil {
		e.timer.Stop()
	}
	if e.cancel != nil {
		e.cancel()
	}
}

func (e *darwinMount) stopAdmissionLocked() {
	e.stopping = true
	if e.listener != nil {
		_ = e.listener.Close()
		e.listener = nil
	}
}

func (m *darwinManager) entry(id string) *darwinMount {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[id]
}

func (m *darwinManager) Status(id string) wire.Status {
	if e := m.entry(id); e != nil {
		return e.snapshot()
	}
	return failure(id, "mount_not_found")
}

func (m *darwinManager) Renew(ctx context.Context, id string, expiry int64) wire.Status {
	now := time.Now()
	remaining := time.Unix(expiry, 0).Sub(now)
	if remaining <= 0 || remaining > MaxLease {
		return failure(id, "invalid_expiry")
	}
	if ctx.Err() != nil || m.ctx.Err() != nil {
		return failure(id, "cancelled")
	}
	e := m.entry(id)
	if e == nil {
		return failure(id, "mount_not_found")
	}
	e.op.Lock()
	defer e.op.Unlock()
	previous := e.snapshot()
	if previous.State != "mounted" {
		return failure(id, "mount_not_active")
	}
	current, err := darwinMountAt(previous.Path)
	if err != nil || current == nil || !m.ownsMount(e, current) {
		e.endLease()
		return e.set("failed", "mount_identity_lost")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping || !time.Now().Before(e.deadline) || ctx.Err() != nil || m.ctx.Err() != nil {
		return failure(id, "mount_not_active")
	}
	e.deadline = now.Add(remaining)
	e.timer.Reset(time.Until(e.deadline))
	e.status.ExpiresAtUnix = expiry
	return e.status
}

func (m *darwinManager) Stop(ctx context.Context, id string) wire.Status {
	if !wire.ValidID(id) {
		return failure(id, "invalid_mount")
	}
	m.mu.Lock()
	e := m.entries[id]
	if e == nil {
		defer m.mu.Unlock()
		for _, root := range []string{m.root, filepath.Join(m.state, wire.DarwinMountDir)} {
			path := filepath.Join(root, id)
			if st, err := darwinMountAt(path); err != nil || st != nil {
				return failure(id, "mount_identity_mismatch")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return failure(id, "mount_path_in_use")
			}
		}
		return wire.Status{ID: id, State: "unmounted", Path: filepath.Join(m.root, id)}
	}
	m.mu.Unlock()
	// Existing authorized SMB flows stay open while normal unmount flushes.
	e.mu.Lock()
	e.stopAdmissionLocked()
	e.mu.Unlock()
	e.op.Lock()
	defer e.op.Unlock()
	return m.stopLocked(ctx, e)
}

func (m *darwinManager) startFailed(e *darwinMount, code string) wire.Status {
	e.endLease()
	if err := m.removeState(e); err != nil {
		return e.set("failed", "cleanup_pending")
	}
	return e.set("failed", code)
}

func (m *darwinManager) stopLocked(ctx context.Context, e *darwinMount) wire.Status {
	defer e.endLease()
	st := e.snapshot()
	if st.State == "unmounted" {
		return st
	}
	e.set("unmounting", "")
	current, err := darwinMountAt(st.Path)
	if err != nil {
		return e.set("failed", "mount_inspection_failed")
	}
	if current != nil {
		if !m.ownsMount(e, current) {
			return e.set("failed", "mount_identity_mismatch")
		}
		command, cancel := context.WithTimeout(ctx, darwinMountTimeout)
		err := m.run(command, "unmount", st.Path, nil)
		cancel()
		if current, inspectErr := darwinMountAt(st.Path); inspectErr != nil {
			return e.set("failed", "unmount_result_unknown")
		} else if current != nil {
			if !m.ownsMount(e, current) {
				return e.set("failed", "mount_identity_mismatch")
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == int(unix.EBUSY) {
				return e.set("busy", "mount_busy")
			}
			return e.set("failed", "unmount_result_unknown")
		}
	}
	if err := m.removeState(e); err != nil {
		return e.set("failed", "cleanup_pending")
	}
	return e.set("unmounted", "")
}

func (m *darwinManager) ownsMount(entry *darwinMount, stat *unix.Statfs_t) bool {
	r := entry.record
	return r != nil && r.Identity != nil && r.Boot == m.boot && m.nativeMount(stat) && *r.Identity == darwinIdentity(stat)
}

func (m *darwinManager) ownsPartition(path, source string) bool {
	id := filepath.Base(path)
	if !strings.Contains(source, "@127.0.0.1:") {
		return false
	}
	e := m.entry(id)
	if e == nil {
		return false
	}
	st := e.snapshot()
	return st.Path == path && st.State != "unmounted"
}

func (m *darwinManager) ids() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.entries))
	for id := range m.entries {
		ids = append(ids, id)
	}
	return ids
}

func (m *darwinManager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.entries {
		if entry.snapshot().State != "unmounted" {
			return true
		}
	}
	return false
}

func (m *darwinManager) StopAll(ctx context.Context) []wire.Status {
	ids := m.ids()
	for _, id := range ids {
		if e := m.entry(id); e != nil {
			e.endLease()
		}
	}
	statuses := make([]wire.Status, 0, len(ids))
	for _, id := range ids {
		statuses = append(statuses, m.Stop(ctx, id))
	}
	return statuses
}

func (m *darwinManager) maintain(lock *os.File) {
	defer lock.Close()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-m.ctx.Done():
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			m.StopAll(ctx)
			cancel()
			return
		case <-tick.C:
			for _, id := range m.ids() {
				if e := m.entry(id); e != nil {
					e.mu.Lock()
					retry := e.stopping && e.status.State != "unmounted"
					e.mu.Unlock()
					if retry {
						m.Stop(m.ctx, id)
					}
				}
			}
		}
	}
}

func serveDarwinSMB(ctx context.Context, listener net.Listener, dial Dial) {
	slots := make(chan struct{}, 16)
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				defer client.Close()
				if ctx.Err() != nil {
					return
				}
				stopClient := context.AfterFunc(ctx, func() { client.Close() })
				defer stopClient()
				server, err := dial(ctx)
				if err != nil {
					return
				}
				defer server.Close()
				stopServer := context.AfterFunc(ctx, func() { server.Close() })
				defer stopServer()
				tcpstream.Relay(client, server)
			}()
		default:
			_ = client.Close()
		}
	}
}

// Read the kernel mount table without performing I/O against a stale SMB share.
func darwinMountAt(path string) (*unix.Statfs_t, error) {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	for range 3 {
		buf := make([]unix.Statfs_t, count+8)
		count, err = unix.Getfsstat(buf, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		if count >= len(buf) {
			continue
		}
		for _, st := range buf[:count] {
			if unix.ByteSliceToString(st.Mntonname[:]) == path {
				return &st, nil
			}
		}
		return nil, nil
	}
	return nil, errors.New("mount_table_changed")
}

func (m *darwinManager) recordPath(id string) string {
	return filepath.Join(m.state, id+".darwin.json")
}

func (m *darwinManager) save(id string, record *darwinRecord) error {
	tmp, err := os.CreateTemp(m.state, ".darwin-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := json.NewEncoder(tmp).Encode(record); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), m.recordPath(id)); err != nil {
		return err
	}
	return syncDirectory(m.state)
}

func (m *darwinManager) recover() error {
	files, err := os.ReadDir(m.state)
	if err != nil {
		return err
	}
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".darwin.json")
		if !ok || !wire.ValidID(id) {
			continue
		}
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
			return errors.New("invalid_personal_space_manifest")
		}
		body, err := os.ReadFile(m.recordPath(id))
		if err != nil {
			return err
		}
		var record darwinRecord
		if json.Unmarshal(body, &record) != nil || record.DirectoryInode == 0 {
			return errors.New("invalid_personal_space_manifest")
		}
		root := m.root
		if !record.TemporaryRoot {
			// Older manifests refer to the original mount beside the state files.
			root = filepath.Join(m.state, wire.DarwinMountDir)
			if err := secureDirectory(root, 0700, m.uid); err != nil {
				return err
			}
		}
		m.entries[id] = &darwinMount{
			status: wire.Status{ID: id, Path: filepath.Join(root, id), State: "unmounting", Code: "cleanup_pending"},
			record: &record, stopping: true,
		}
	}
	return nil
}

func (m *darwinManager) removeState(e *darwinMount) error {
	st := e.snapshot()
	var directory unix.Stat_t
	err := unix.Lstat(st.Path, &directory)
	if err == nil {
		if e.record == nil || directory.Mode&unix.S_IFMT != unix.S_IFDIR || directory.Uid != uint32(m.uid) ||
			directory.Dev != e.record.DirectoryDevice || directory.Ino != e.record.DirectoryInode {
			return errors.New("mount_directory_mismatch")
		}
		// Never recursively delete a mount point or any files beneath it.
		if err := unix.Rmdir(st.Path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(m.recordPath(st.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	e.record = nil
	return nil
}
