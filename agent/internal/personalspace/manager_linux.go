//go:build linux

package personalspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"golang.org/x/sys/unix"
)

const (
	mountRoot      = "/mnt/opscairn"
	maxMounts      = 32
	maxFlows       = 16
	commandTimeout = 20 * time.Second
	retryInterval  = 5 * time.Second
)

type mountIdentity struct {
	ID     int    `json:"mount_id"`
	Path   string `json:"path"`
	Source string `json:"source"`
	Type   string `json:"type"`
	Port   int    `json:"port"`
}

type manifest struct {
	Version   int           `json:"version"`
	ID        string        `json:"id"`
	Mount     mountIdentity `json:"mount"`
	Expiry    int64         `json:"expires_at_unix"`
	Device    uint64        `json:"directory_device"`
	Inode     uint64        `json:"directory_inode"`
	Scope     string        `json:"mount_namespace"`
	Namespace uint64        `json:"namespace_inode,omitempty"`
}

// Narrow system boundaries permit tests without mounting or changing the host.
type dependencies struct {
	root       string
	run        func(context.Context, string, ...string) error
	inspect    func(string) (*mountIdentity, error)
	lookPath   func(string) (string, error)
	uid        int
	privileged bool
	interval   time.Duration
	commandTTL time.Duration
	scope      string
}

type linuxManager struct {
	mu             sync.Mutex
	entries        map[string]*mountEntry
	ctx            context.Context
	state          string
	lock           *os.File
	deps           dependencies
	namespaceOnce  sync.Once
	namespaceReady bool
}

type mountEntry struct {
	op       sync.Mutex
	mu       sync.Mutex
	status   wire.Status
	manifest manifest
	deadline time.Time
	listener net.Listener
	flowCtx  context.Context
	cancel   context.CancelFunc
	flows    map[net.Conn]bool // true for connections relayed to the Owner
	stopping bool
	wake     chan struct{}
}

func newBackend(ctx context.Context, opts Options) (backend, error) {
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	var namespace unix.Stat_t
	if err != nil || unix.Stat("/proc/self/ns/mnt", &namespace) != nil {
		return nil, errors.New("personal_space_namespace_unavailable")
	}
	return newLinuxManager(ctx, opts, dependencies{
		root: mountRoot, run: runCommand, inspect: inspectMount,
		lookPath: systemCommand, uid: os.Geteuid(),
		privileged: os.Geteuid() == 0,
		interval:   retryInterval, commandTTL: commandTimeout,
		scope: strings.TrimSpace(string(bootID)) + ":" + strconv.FormatUint(namespace.Ino, 10),
	})
}

func newLinuxManager(ctx context.Context, opts Options, deps dependencies) (*linuxManager, error) {
	if opts.StateDir == "" || !filepath.IsAbs(opts.StateDir) || filepath.Clean(opts.StateDir) != opts.StateDir || strings.ContainsAny(opts.StateDir, ",\r\n\x00") {
		return nil, errors.New("invalid_personal_space_state_dir")
	}
	if err := secureDirectory(opts.StateDir, 0700, deps.uid); err != nil {
		return nil, fmt.Errorf("personal_space_state_dir: %w", err)
	}
	lock, err := privateFile(filepath.Join(opts.StateDir, "manager.lock"), deps.uid, false)
	if err != nil {
		return nil, errors.New("personal_space_state_lock")
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("personal_space_state_in_use")
	}
	m := &linuxManager{ctx: ctx, state: opts.StateDir, lock: lock, deps: deps, entries: make(map[string]*mountEntry)}
	if err := m.recover(); err != nil {
		lock.Close()
		return nil, err
	}
	go m.maintain()
	return m, nil
}

func (m *linuxManager) entry(id string) *mountEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[id]
}

func (e *mountEntry) snapshot() wire.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *mountEntry) set(state, code string) wire.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status.State, e.status.Code = state, code
	return e.status
}

func (m *linuxManager) Status(id string) wire.Status {
	if e := m.entry(id); e != nil {
		return e.snapshot()
	}
	return failure(id, "mount_not_found")
}

func (m *linuxManager) ownsPartition(path, source string) bool {
	if filepath.Dir(path) != m.deps.root || !strings.HasPrefix(source, "//127.0.0.1/") {
		return false
	}
	e := m.entry(filepath.Base(path))
	return e != nil && e.snapshot().Path == path
}

func (m *linuxManager) Start(ctx context.Context, mount wire.Mount, dial Dial) wire.Status {
	return m.start(ctx, mount, dial, nil)
}

func (m *linuxManager) start(ctx context.Context, mount wire.Mount, dial Dial, namespace *os.File) wire.Status {
	if err := mount.Validate(time.Now()); err != nil || dial == nil {
		return failure(mount.ID, "invalid_mount")
	}
	if m.ctx.Err() != nil || ctx.Err() != nil {
		return failure(mount.ID, "cancelled")
	}
	m.mu.Lock()
	if old := m.entries[mount.ID]; old != nil {
		m.mu.Unlock()
		return old.snapshot()
	}
	if len(m.entries) >= maxMounts {
		for id, old := range m.entries {
			if old.snapshot().State == "unmounted" {
				delete(m.entries, id)
				break
			}
		}
	}
	if len(m.entries) >= maxMounts {
		m.mu.Unlock()
		return failure(mount.ID, "mount_limit")
	}
	e := &mountEntry{
		status:   wire.Status{ID: mount.ID, State: "mounting", Path: filepath.Join(m.deps.root, mount.ID), ExpiresAtUnix: mount.ExpiresAtUnix},
		deadline: time.Now().Add(time.Until(time.Unix(mount.ExpiresAtUnix, 0))),
		flows:    make(map[net.Conn]bool),
		wake:     make(chan struct{}, 1),
	}
	m.entries[mount.ID] = e
	m.mu.Unlock()
	e.op.Lock()
	defer e.op.Unlock()
	if !m.deps.privileged {
		return e.set("failed", "root_required")
	}
	mountBin, err := m.deps.lookPath("mount.cifs")
	if err != nil {
		return e.set("failed", "cifs_utils_missing")
	}
	if _, err := m.deps.lookPath("umount"); err != nil {
		return e.set("failed", "umount_missing")
	}
	if err := secureDirectory(m.deps.root, 0755, m.deps.uid); err != nil {
		return e.set("failed", "unsafe_mount_path")
	}
	var namespaceInode uint64
	var directory unix.Stat_t
	if namespace != nil {
		var err error
		namespaceInode, err = m.pinNamespace(mount.ID, namespace)
		if err != nil {
			return e.set("failed", "mount_namespace_unavailable")
		}
		e.mu.Lock()
		e.status.Path = m.deps.root
		e.manifest.Namespace = namespaceInode
		e.mu.Unlock()
	}
	if current, err := m.inspectEntry(ctx, e); err != nil || current != nil {
		if namespaceInode != 0 && m.unpinNamespace(mount.ID, namespaceInode) == nil {
			e.manifest.Namespace = 0
			e.mu.Lock()
			e.status.Path = filepath.Join(m.deps.root, mount.ID)
			e.mu.Unlock()
		}
		return e.set("failed", "mount_path_in_use")
	}
	if namespace == nil {
		// An existing directory without our manifest belongs to somebody else.
		if err := os.Mkdir(e.status.Path, 0700); err != nil {
			return e.set("failed", "mount_path_in_use")
		}
		if err := unix.Lstat(e.status.Path, &directory); err != nil {
			return e.set("failed", "unsafe_mount_path")
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		if namespaceInode != 0 {
			_ = m.unpinNamespace(mount.ID, namespaceInode)
		} else {
			_ = os.Remove(e.status.Path)
		}
		return e.set("failed", "listener_failed")
	}
	e.mu.Lock()
	e.listener = listener
	e.flowCtx, e.cancel = context.WithCancel(m.ctx)
	port := listener.Addr().(*net.TCPAddr).Port
	e.manifest = manifest{Version: 1, ID: mount.ID, Expiry: mount.ExpiresAtUnix, Device: uint64(directory.Dev), Inode: directory.Ino, Scope: m.deps.scope, Namespace: namespaceInode, Mount: mountIdentity{
		Path: e.status.Path, Source: "//127.0.0.1/" + mount.Share, Type: "cifs", Port: port,
	}}
	e.mu.Unlock()
	if err := m.save(e.manifest); err != nil {
		e.closeFlows()
		_ = m.removeState(e)
		return e.set("failed", "state_write_failed")
	}
	credentialPath := filepath.Join(m.state, mount.ID+".credentials")
	credentials, err := privateFile(credentialPath, m.deps.uid, true)
	if err != nil {
		e.closeFlows()
		return e.set("failed", "credentials_failed")
	}
	_, err = fmt.Fprintf(credentials, "username=%s\npassword=%s\n", mount.Username, mount.Password)
	if err == nil {
		err = credentials.Sync()
	}
	closeErr := credentials.Close()
	if err == nil {
		err = closeErr
	}
	defer os.Remove(credentialPath)
	if err != nil {
		e.closeFlows()
		return e.set("failed", "credentials_failed")
	}
	e.mu.Lock()
	stopped := e.stopping || !time.Now().Before(e.deadline)
	e.mu.Unlock()
	if stopped || ctx.Err() != nil || m.ctx.Err() != nil {
		e.closeFlows()
		return m.stopLocked(context.Background(), e)
	}
	go m.accept(e, dial)
	go m.expire(e)
	commandCtx, cancel := context.WithTimeout(ctx, m.deps.commandTTL)
	stopCancel := context.AfterFunc(m.ctx, cancel)
	options := fmt.Sprintf("credentials=%s,port=%d,vers=3.0,cache=strict,nosuid,nodev,noexec,uid=0,gid=0,forceuid,forcegid,file_mode=0600,dir_mode=0700,nounix", credentialPath, port)
	runErr := m.runEntry(commandCtx, e, mountBin, e.manifest.Mount.Source, e.status.Path, "-o", options)
	commandErr := commandCtx.Err()
	stopCancel()
	cancel()
	current, inspectErr := m.inspectEntry(ctx, e)
	if inspectErr != nil {
		e.closeFlows()
		return e.set("failed", "mount_result_unknown")
	}
	if current == nil {
		e.closeFlows()
		if commandErr != nil {
			return e.set("failed", "mount_result_unknown")
		}
		_ = m.removeState(e)
		if runErr != nil {
			return e.set("failed", "mount_failed")
		}
		return e.set("failed", "mount_not_confirmed")
	}
	if !sameMount(e.manifest.Mount, *current, false) {
		e.closeFlows()
		return e.set("failed", "mount_identity_mismatch")
	}
	e.manifest.Mount = *current
	if err := m.save(e.manifest); err != nil {
		e.closeAdmission()
		e.set("unmounting", "state_write_failed")
		return m.stopLocked(ctx, e)
	}
	e.mu.Lock()
	expired := !time.Now().Before(e.deadline)
	stopping := e.stopping
	e.mu.Unlock()
	if runErr != nil || ctx.Err() != nil || m.ctx.Err() != nil || expired || stopping {
		e.closeFlows()
		return m.stopLocked(context.Background(), e)
	}
	return e.set("mounted", "")
}

func (m *linuxManager) Renew(ctx context.Context, id string, expiry int64) wire.Status {
	e := m.entry(id)
	if e == nil {
		return failure(id, "mount_not_found")
	}
	e.op.Lock()
	defer e.op.Unlock()
	now := time.Now()
	remaining := time.Unix(expiry, 0).Sub(now)
	if ctx.Err() != nil || m.ctx.Err() != nil {
		return failure(id, "cancelled")
	}
	if remaining <= 0 || remaining > MaxLease {
		return failure(id, "invalid_expiry")
	}
	e.mu.Lock()
	if e.status.State != "mounted" || e.stopping || !now.Before(e.deadline) {
		e.mu.Unlock()
		return failure(id, "mount_not_active")
	}
	e.mu.Unlock()
	updated := e.manifest
	updated.Expiry = expiry
	if err := m.save(updated); err != nil {
		return failure(id, "state_write_failed")
	}
	e.mu.Lock()
	// An expiry that occurred while persisting the renewal wins. A completed
	// write to the manifest must never resurrect a stopped listener or flow.
	if e.stopping || !time.Now().Before(e.deadline) {
		e.mu.Unlock()
		return failure(id, "mount_not_active")
	}
	e.manifest = updated
	e.status.ExpiresAtUnix = expiry
	e.deadline = now.Add(remaining)
	status := e.status
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
	return status
}

func (m *linuxManager) expire(e *mountEntry) {
	for {
		e.mu.Lock()
		deadline, stopping := e.deadline, e.stopping
		e.mu.Unlock()
		if stopping {
			return
		}
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-m.ctx.Done():
			timer.Stop()
			return
		case <-e.wake:
			timer.Stop()
		case <-timer.C:
			// Recheck under the same mutex as Renew's completed deadline update.
			// Stop flows immediately even if a mount command still holds op.
			e.mu.Lock()
			expired := !time.Now().Before(e.deadline)
			if expired {
				e.stopping = true
			}
			e.mu.Unlock()
			if expired {
				e.closeTransport(true)
				e.op.Lock()
				m.stopLocked(context.Background(), e)
				e.op.Unlock()
			}
			if expired {
				return
			}
		}
	}
}

func (e *mountEntry) closeAdmission() {
	e.mu.Lock()
	e.stopping = true
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *mountEntry) closeFlows() {
	e.closeTransport(false)
}

// Keep the same loopback endpoint to reject CIFS reconnects while a verified
// mount remains busy. All existing Owner connections are closed either way.
func (e *mountEntry) closeTransport(rejectReconnects bool) {
	e.closeAdmission()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !rejectReconnects && e.listener != nil {
		_ = e.listener.Close()
		e.listener = nil
	}
	if e.cancel != nil {
		e.cancel()
	}
	for conn, relayed := range e.flows {
		if relayed || !rejectReconnects {
			_ = conn.Close()
		}
	}
}

func (m *linuxManager) Stop(ctx context.Context, id string) wire.Status {
	m.mu.Lock()
	e := m.entries[id]
	if e == nil {
		// Serialize the observation with Start's registration of this ID. This
		// acknowledges actual absence, not an assumption that dispatch failed.
		status := m.confirmAbsent(id)
		m.mu.Unlock()
		return status
	}
	m.mu.Unlock()
	// Stop new admission before waiting for another mount operation.
	e.closeAdmission()
	e.op.Lock()
	defer e.op.Unlock()
	return m.stopLocked(ctx, e)
}

func (m *linuxManager) confirmAbsent(id string) wire.Status {
	if !wire.ValidID(id) {
		return failure(id, "invalid_mount")
	}
	path := filepath.Join(m.deps.root, id)
	current, err := m.deps.inspect(path)
	if err != nil {
		return failure(id, "mount_inspection_failed")
	}
	if current != nil {
		return failure(id, "mount_identity_mismatch")
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return wire.Status{ID: id, State: "unmounted", Path: path}
	} else if err != nil {
		return failure(id, "mount_inspection_failed")
	}
	return failure(id, "mount_path_in_use")
}

func (m *linuxManager) stopLocked(ctx context.Context, e *mountEntry) wire.Status {
	e.closeAdmission()
	if e.snapshot().State == "unmounted" {
		return e.snapshot()
	}
	e.set("unmounting", "")
	current, err := m.inspectEntry(ctx, e)
	if err != nil {
		e.closeFlows()
		return e.set("failed", "mount_inspection_failed")
	}
	if current != nil {
		if e.manifest.Scope != m.deps.scope || e.manifest.Mount.ID == 0 || !sameMount(e.manifest.Mount, *current, true) {
			e.closeFlows()
			return e.set("failed", "mount_identity_mismatch")
		}
		umountBin, err := m.deps.lookPath("umount")
		if err != nil {
			e.closeFlows()
			return e.set("failed", "umount_missing")
		}
		commandCtx, cancel := context.WithTimeout(ctx, m.deps.commandTTL)
		// The path was verified against mountinfo. Avoid stat or helper calls
		// into CIFS after revocation has closed the SMB transport.
		err = m.runEntry(commandCtx, e, umountBin, "-c", "-i", e.status.Path)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			// Keep compatibility with umount implementations without these flags.
			_ = m.runEntry(commandCtx, e, umountBin, e.status.Path)
		}
		cancel()
		current, err = m.inspectEntry(ctx, e)
		if err != nil {
			e.closeFlows()
			return e.set("failed", "unmount_result_unknown")
		}
		if current != nil {
			if !sameMount(e.manifest.Mount, *current, true) {
				e.closeFlows()
				return e.set("failed", "mount_identity_mismatch")
			}
			e.closeTransport(m.ctx.Err() == nil)
			return e.set("busy", "mount_busy")
		}
	}
	e.closeFlows()
	if e.manifest.ID == "" {
		return e.set("unmounted", "")
	}
	if err := m.removeState(e); err != nil {
		return e.set("failed", "state_cleanup_failed")
	}
	return e.set("unmounted", "")
}

func (m *linuxManager) StopAll(ctx context.Context) []wire.Status {
	m.mu.Lock()
	ids := make([]string, 0, len(m.entries))
	for id, e := range m.entries {
		e.closeAdmission()
		ids = append(ids, id)
	}
	m.mu.Unlock()
	statuses := make([]wire.Status, 0, len(ids))
	for _, id := range ids {
		statuses = append(statuses, m.Stop(ctx, id))
	}
	return statuses
}

func (m *linuxManager) maintain() {
	ticker := time.NewTicker(m.deps.interval)
	defer ticker.Stop()
	defer m.lock.Close()
	for {
		select {
		case <-m.ctx.Done():
			ctx, cancel := context.WithTimeout(context.Background(), m.deps.commandTTL)
			m.StopAll(ctx)
			m.releaseNamespaceRoot()
			cancel()
			return
		case <-ticker.C:
			m.mu.Lock()
			entries := make([]*mountEntry, 0, len(m.entries))
			for _, e := range m.entries {
				entries = append(entries, e)
			}
			m.mu.Unlock()
			for _, e := range entries {
				e.mu.Lock()
				stop := e.status.State == "busy"
				id := e.status.ID
				e.mu.Unlock()
				if stop {
					m.Stop(context.Background(), id)
				}
			}
		}
	}
}

func (m *linuxManager) accept(e *mountEntry, dial Dial) {
	e.mu.Lock()
	listener := e.listener
	e.mu.Unlock()
	if listener == nil {
		return
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		e.mu.Lock()
		if e.listener != listener || len(e.flows) >= maxFlows {
			e.mu.Unlock()
			conn.Close()
			continue
		}
		relay := !e.stopping && time.Now().Before(e.deadline)
		e.flows[conn] = relay
		e.mu.Unlock()
		go func() {
			defer func() {
				conn.Close()
				e.mu.Lock()
				delete(e.flows, conn)
				e.mu.Unlock()
			}()
			if !relay {
				rejectCIFSReconnect(conn)
				return
			}
			ctx, cancel := context.WithCancel(e.flowCtx)
			defer cancel()
			dialTimeout := time.AfterFunc(10*time.Second, cancel)
			remote, err := dial(ctx)
			dialTimeout.Stop()
			if err != nil {
				return
			}
			defer remote.Close()
			stop := context.AfterFunc(e.flowCtx, func() { conn.Close(); remote.Close() })
			defer stop()
			done := make(chan struct{}, 2)
			copyHalf := func(dst, src net.Conn) {
				_, copyErr := io.Copy(dst, src)
				if half, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = half.CloseWrite()
				} else {
					_ = dst.Close()
				}
				if copyErr != nil {
					conn.Close()
					remote.Close()
				}
				done <- struct{}{}
			}
			go copyHalf(remote, conn)
			go copyHalf(conn, remote)
			<-done
			<-done
		}()
	}
}

func runCommand(ctx context.Context, executable string, args ...string) error {
	// Do not retain or expose mount.cifs stderr, which may include credentials.
	command := exec.CommandContext(ctx, executable, args...)
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return command.Run()
}

func systemCommand(name string) (string, error) {
	for _, directory := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		path := filepath.Join(directory, name)
		var stat unix.Stat_t
		if err := unix.Stat(path, &stat); err == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG && stat.Mode&0111 != 0 && stat.Mode&0022 == 0 && stat.Uid == 0 {
			return path, nil
		}
	}
	return "", exec.ErrNotFound
}

func sameMount(expected, actual mountIdentity, requireID bool) bool {
	// Some CIFS kernels omit port from mountinfo even for a custom mount port.
	// In that case the port is unverified; retain the other identity checks.
	portMatches := expected.Port == 0 || actual.Port == 0 || expected.Port == actual.Port
	return (!requireID || expected.ID == actual.ID) && actual.ID > 0 &&
		expected.Path == actual.Path && expected.Source == actual.Source && actual.Type == "cifs" && portMatches
}

func inspectMount(path string) (*mountIdentity, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readMountInfo(file, path)
}

func readMountInfo(reader io.Reader, path string) (*mountIdentity, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var found *mountIdentity
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		separator := -1
		for i, field := range fields {
			if field == "-" {
				separator = i
				break
			}
		}
		if separator < 6 || separator+3 >= len(fields) {
			return nil, errors.New("invalid_mountinfo")
		}
		if unescapeMount(fields[4]) != path {
			continue
		}
		if found != nil {
			return nil, errors.New("stacked_mount")
		}
		id, err := strconv.Atoi(fields[0])
		if err != nil || id <= 0 {
			return nil, errors.New("invalid_mountinfo")
		}
		identity := &mountIdentity{ID: id, Path: path, Source: unescapeMount(fields[separator+2]), Type: fields[separator+1]}
		for _, option := range strings.Split(fields[separator+3], ",") {
			if value, ok := strings.CutPrefix(option, "port="); ok {
				identity.Port, err = strconv.Atoi(value)
				if err != nil {
					return nil, errors.New("invalid_mountinfo")
				}
			}
		}
		found = identity
	}
	return found, scanner.Err()
}

func unescapeMount(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}

func (m *linuxManager) save(record manifest) error {
	file, err := os.CreateTemp(m.state, ".manifest-")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer os.Remove(temp)
	if err := json.NewEncoder(file).Encode(record); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, filepath.Join(m.state, record.ID+".json")); err != nil {
		return err
	}
	return syncDirectory(m.state)
}

func (m *linuxManager) removeState(e *mountEntry) error {
	if e.manifest.Namespace != 0 {
		if err := m.unpinNamespace(e.status.ID, e.manifest.Namespace); err != nil {
			return err
		}
	} else if err := m.removeMountDirectory(e); err != nil {
		return err
	}
	for _, suffix := range []string{".credentials", ".json"} {
		path := filepath.Join(m.state, e.status.ID+suffix)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return syncDirectory(m.state)
}

func (m *linuxManager) removeMountDirectory(e *mountEntry) error {
	var directory unix.Stat_t
	if err := unix.Lstat(e.status.Path, &directory); err == nil {
		if err := directoryPath(e.status.Path, 0700, m.deps.uid, false); err != nil {
			return err
		}
		if uint64(directory.Dev) != e.manifest.Device || directory.Ino != e.manifest.Inode {
			return errors.New("mount_directory_changed")
		}
		if err := os.Remove(e.status.Path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *linuxManager) recover() error {
	files, err := os.ReadDir(m.state)
	if err != nil {
		return err
	}
	for _, item := range files {
		id, ok := strings.CutSuffix(item.Name(), ".json")
		if !ok {
			continue
		}
		if !wire.ValidID(id) || len(m.entries) >= maxMounts {
			return errors.New("invalid_personal_space_manifest")
		}
		file, err := privateFile(filepath.Join(m.state, item.Name()), m.deps.uid, false)
		if err != nil {
			return errors.New("unsafe_personal_space_manifest")
		}
		var record manifest
		decoder := json.NewDecoder(io.LimitReader(file, 4097))
		decoder.DisallowUnknownFields()
		err = decoder.Decode(&record)
		var extra any
		endErr := decoder.Decode(&extra)
		file.Close()
		if err != nil || endErr != io.EOF || record.Version != 1 || record.ID != id ||
			!m.validManifestPath(id, record) || record.Mount.Type != "cifs" ||
			!strings.HasPrefix(record.Mount.Source, "//127.0.0.1/") || record.Mount.Port < 0 || record.Mount.Port > 65535 || (record.Mount.ID == 0 && record.Mount.Port == 0) {
			return errors.New("invalid_personal_space_manifest")
		}
		credentialPath := filepath.Join(m.state, id+".credentials")
		if _, err := os.Lstat(credentialPath); err == nil {
			credential, err := privateFile(credentialPath, m.deps.uid, false)
			if err != nil {
				return errors.New("unsafe_personal_space_credentials")
			}
			credential.Close()
			if err := os.Remove(credentialPath); err != nil {
				return errors.New("personal_space_credentials_cleanup_failed")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return errors.New("personal_space_credentials_cleanup_failed")
		}
		if record.Namespace != 0 && record.Scope != m.deps.scope {
			// A reboot loses the private namespace and its bind pin.
			if err := m.forgetExpiredNamespace(record); err != nil {
				return err
			}
			continue
		}
		e := &mountEntry{status: wire.Status{ID: id, Path: record.Mount.Path, ExpiresAtUnix: record.Expiry}, manifest: record, stopping: true}
		m.entries[id] = e
		// A pre-mount manifest with no recorded mount ID cannot prove ownership
		// of an existing mount after a crash. stopLocked leaves that mount alone.
		m.stopLocked(context.Background(), e)
	}
	pins, err := os.ReadDir(m.namespaceRoot())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, item := range pins {
		id, pin := strings.CutSuffix(item.Name(), ".namespace")
		if !pin || !wire.ValidID(id) || m.entries[id] != nil {
			continue
		}
		// START records the manifest before running mount.cifs. An orphan
		// pin therefore never reached CIFS, or was already cleaned up.
		if err := m.unpinNamespace(id, 0); err != nil {
			return err
		}
	}
	return nil
}

func (m *linuxManager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Completed entries remain available for status queries until eviction.
	for _, entry := range m.entries {
		if entry.snapshot().State != "unmounted" {
			return true
		}
	}
	return false
}
