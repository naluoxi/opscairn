//go:build linux

package spaceowner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type DirectoryConfig struct {
	DataDir         string
	RuntimeDir      string
	AccountSeedDir  string
	SMBPort         int
	IsolatedRuntime bool
}

type spaceRecord struct {
	UserKey  string `json:"user_key"`
	GID      int    `json:"gid"`
	Capacity int64  `json:"capacity"`
}

type leaseRecord struct {
	UserKey  string `json:"user_key"`
	LeaseID  string `json:"lease_id"`
	Username string `json:"username"`
	Share    string `json:"share"`
	UID      int    `json:"uid"`
	Internal bool   `json:"internal"`
	Revoking bool   `json:"revoking"`
}

type ownerState struct {
	Spaces  map[string]spaceRecord `json:"spaces"`
	Leases  map[string]leaseRecord `json:"leases"`
	NextUID int                    `json:"next_uid"`
}

type usageSample struct {
	used, staging int64
	updated       time.Time
}

// DirectoryBackend uses only its container's managed account database. It
// requires no mounts, filesystem changes, Docker socket or privileged mode.
type DirectoryBackend struct {
	cfg          DirectoryConfig
	mu           sync.Mutex
	state        ownerState
	usage        map[string]usageSample
	desktopReady map[string]bool
	lockFile     *os.File
	smb          *exec.Cmd
	smbDone      chan struct{}
}

func NewDirectoryBackend(cfg DirectoryConfig) (*DirectoryBackend, error) {
	if !cfg.IsolatedRuntime || os.Geteuid() != 0 || !safeRoot(cfg.DataDir) || !safeRoot(cfg.RuntimeDir) || cfg.SMBPort < 1 || cfg.SMBPort > 65535 {
		return nil, ErrInvalid
	}
	if cfg.AccountSeedDir == "" {
		cfg.AccountSeedDir = "/usr/share/opscairn-spaceowner/accounts"
	}
	// The dedicated image installs these links at build time. A host invocation
	// cannot accidentally turn useradd into production account management.
	for _, name := range []string{"passwd", "group", "shadow", "gshadow"} {
		target, err := os.Readlink("/etc/" + name)
		if err != nil || target != filepath.Join(cfg.RuntimeDir, "accounts", name) {
			return nil, ErrInvalid
		}
	}
	b := &DirectoryBackend{cfg: cfg, state: ownerState{Spaces: make(map[string]spaceRecord), Leases: make(map[string]leaseRecord), NextUID: 200000}, usage: make(map[string]usageSample), desktopReady: make(map[string]bool)}
	for _, dir := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "users"), b.stateDir(), filepath.Join(b.stateDir(), "accounts"), filepath.Join(b.stateDir(), "accounts/etc"), b.ipcDir(), cfg.RuntimeDir} {
		if err := os.MkdirAll(dir, 0711); err != nil {
			return nil, ErrUnavailable
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return nil, ErrInvalid
		}
	}
	for _, dir := range []string{"samba", "samba/private", "samba/lock", "samba/cache"} {
		if err := os.MkdirAll(filepath.Join(b.stateDir(), dir), 0700); err != nil {
			return nil, ErrUnavailable
		}
	}
	lockFile, err := os.OpenFile(filepath.Join(b.stateDir(), "owner.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, ErrUnavailable
	}
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lockFile.Close()
		return nil, ErrConflict
	}
	b.lockFile = lockFile
	if err := b.prepareAccounts(); err != nil {
		lockFile.Close()
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(b.stateDir(), "state.json"))
	if err == nil {
		if json.Unmarshal(data, &b.state) != nil || b.state.Spaces == nil || b.state.Leases == nil || b.state.NextUID < 200000 {
			lockFile.Close()
			return nil, ErrUnavailable
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		lockFile.Close()
		return nil, ErrUnavailable
	}
	return b, nil
}

func safeRoot(name string) bool {
	return filepath.IsAbs(name) && filepath.Clean(name) != "/" && !strings.ContainsAny(name, "\r\n\t []%")
}

func (b *DirectoryBackend) stateDir() string { return filepath.Join(b.cfg.DataDir, "state") }
func (b *DirectoryBackend) ipcDir() string   { return filepath.Join(b.stateDir(), "ipc") }
func (b *DirectoryBackend) userDir(key string) string {
	return filepath.Join(b.cfg.DataDir, "users", spaceName(key))
}

func (b *DirectoryBackend) prepareAccounts() error {
	dir := filepath.Join(b.stateDir(), "accounts/etc")
	for _, name := range []string{"passwd", "group", "shadow", "gshadow"} {
		target := filepath.Join(dir, name)
		if info, err := os.Lstat(target); err == nil {
			if !info.Mode().IsRegular() {
				return ErrInvalid
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return ErrUnavailable
		}
		data, err := os.ReadFile(filepath.Join(b.cfg.AccountSeedDir, name))
		if err != nil {
			return ErrUnavailable
		}
		mode := os.FileMode(0644)
		if name == "shadow" || name == "gshadow" {
			mode = 0600
		}
		if err := os.WriteFile(target, data, mode); err != nil {
			return ErrUnavailable
		}
	}
	link := filepath.Join(b.cfg.RuntimeDir, "accounts")
	if target, err := os.Readlink(link); err == nil {
		if target == dir {
			return nil
		}
		if target != b.cfg.AccountSeedDir {
			return ErrConflict
		}
		if err := os.Remove(link); err != nil {
			return ErrUnavailable
		}
	}
	if err := os.Symlink(dir, link); err != nil {
		return ErrUnavailable
	}
	return nil
}

func command(ctx context.Context, input io.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdin = input
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("space owner command %s: %w", name, ErrUnavailable)
	}
	return strings.TrimSpace(string(out)), nil
}

func atomicFile(filename string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(filename), ".owner-*")
	if err != nil {
		return ErrUnavailable
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(data); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil || closeErr != nil || os.Rename(temp.Name(), filename) != nil {
		return ErrUnavailable
	}
	dir, err := os.Open(filepath.Dir(filename))
	if err != nil {
		return ErrUnavailable
	}
	defer dir.Close()
	return dir.Sync()
}

func (b *DirectoryBackend) saveLocked() error {
	data, err := json.MarshalIndent(b.state, "", "  ")
	if err != nil {
		return ErrUnavailable
	}
	return atomicFile(filepath.Join(b.stateDir(), "state.json"), data)
}

func accountEntry(filename, name string) ([]string, bool, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), ":")
		if len(parts) > 3 && parts[0] == name {
			return parts, true, nil
		}
	}
	return nil, false, scanner.Err()
}

func (b *DirectoryBackend) accountCommand(ctx context.Context, tool string, args ...string) error {
	_, err := command(ctx, nil, tool, append([]string{"--prefix", filepath.Join(b.stateDir(), "accounts")}, args...)...)
	return err
}

func (b *DirectoryBackend) groupLocked(ctx context.Context, rec spaceRecord) error {
	name := "ocg_" + spaceName(rec.UserKey)[:20]
	entry, exists, err := accountEntry(filepath.Join(b.stateDir(), "accounts/etc/group"), name)
	if err != nil {
		return err
	}
	if exists {
		if entry[2] != strconv.Itoa(rec.GID) {
			return ErrConflict
		}
		return nil
	}
	return b.accountCommand(ctx, "groupadd", "--gid", strconv.Itoa(rec.GID), name)
}

func (b *DirectoryBackend) EnsureSpace(ctx context.Context, userKey string, capacity int64) (Space, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, exists := b.state.Spaces[userKey]
	if !exists {
		gid := 200000
		for _, existing := range b.state.Spaces {
			gid = max(gid, existing.GID+1)
		}
		rec = spaceRecord{UserKey: userKey, GID: gid}
	}
	if err := b.groupLocked(ctx, rec); err != nil {
		return Space{}, err
	}
	for _, dir := range []string{b.userDir(userKey), filepath.Join(b.userDir(userKey), "files"), filepath.Join(b.userDir(userKey), "uploads")} {
		if err := os.MkdirAll(dir, 0770); err != nil {
			return Space{}, ErrStorageUnavailable
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return Space{}, ErrStorageUnavailable
		}
		if !info.IsDir() {
			return Space{}, ErrInvalid
		}
		if os.Chown(dir, 0, rec.GID) != nil || os.Chmod(dir, os.ModeSetgid|0770) != nil {
			return Space{}, ErrStorageUnavailable
		}
	}
	rec.Capacity = capacity
	b.state.Spaces[userKey] = rec
	if err := b.saveLocked(); err != nil {
		return Space{}, err
	}
	return b.statsLocked(ctx, rec)
}

func directoryUsage(ctx context.Context, root string) (int64, error) {
	var used int64
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil // SMB may rename or delete during this sampled walk.
		}
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if info.Size() > MaxCapacity-used {
				used = MaxCapacity
			} else {
				used += info.Size()
			}
		}
		return nil
	})
	return used, err
}

func (b *DirectoryBackend) statsLocked(ctx context.Context, rec spaceRecord) (Space, error) {
	sample := b.usage[rec.UserKey]
	if time.Since(sample.updated) >= 30*time.Second {
		used, err := directoryUsage(ctx, filepath.Join(b.userDir(rec.UserKey), "files"))
		if err != nil {
			return Space{}, ErrStorageUnavailable
		}
		staging, err := directoryUsage(ctx, filepath.Join(b.userDir(rec.UserKey), "uploads"))
		if err != nil {
			return Space{}, ErrStorageUnavailable
		}
		sample = usageSample{used: used, staging: staging, updated: time.Now().UTC()}
		b.usage[rec.UserKey] = sample
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(b.userDir(rec.UserKey), &stat); err != nil {
		return Space{}, ErrStorageUnavailable
	}
	return Space{UserKey: rec.UserKey, CapacityBytes: rec.Capacity, TotalBytes: int64(stat.Blocks) * stat.Bsize, AvailableBytes: max(int64(0), rec.Capacity-sample.used), UsedBytes: sample.used, FilesystemAvailableBytes: int64(stat.Bavail) * stat.Bsize, StagingBytes: sample.staging, OverCapacity: sample.used > rec.Capacity, UsageUpdatedAt: sample.updated}, nil
}

func (b *DirectoryBackend) Stats(ctx context.Context, userKey string) (Space, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, exists := b.state.Spaces[userKey]
	if !exists {
		return Space{}, ErrNotFound
	}
	return b.statsLocked(ctx, rec)
}

func (b *DirectoryBackend) InvalidateUsage(userKey string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.usage, userKey)
}

func (b *DirectoryBackend) writeConfigLocked() error {
	var config strings.Builder
	fmt.Fprintf(&config, `[global]
server role = standalone server
server min protocol = SMB2_02
server signing = mandatory
map to guest = never
restrict anonymous = 2
disable netbios = yes
smb ports = %d
load printers = no
printing = bsd
printcap name = /dev/null
log level = 0
passdb backend = tdbsam:%s
private dir = %s
state directory = %s
cache directory = %s
lock directory = %s
pid directory = %s
`, b.cfg.SMBPort, filepath.Join(b.stateDir(), "samba/private/passdb.tdb"), filepath.Join(b.stateDir(), "samba/private"), filepath.Join(b.stateDir(), "samba"), filepath.Join(b.stateDir(), "samba/cache"), filepath.Join(b.stateDir(), "samba/lock"), b.cfg.RuntimeDir)
	fmt.Fprintf(&config, "ncalrpc dir = %s\nlog file = %s\nenable core files = no\n", filepath.Join(b.cfg.RuntimeDir, "ncalrpc"), filepath.Join(b.cfg.RuntimeDir, "smb.log"))
	config.WriteString("interfaces = 127.0.0.1\nbind interfaces only = yes\n")
	keys := make([]string, 0, len(b.state.Leases))
	for key := range b.state.Leases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		lease := b.state.Leases[key]
		if lease.Revoking {
			continue
		}
		export := filepath.Join(b.userDir(lease.UserKey), "files")
		if lease.Internal {
			export = b.userDir(lease.UserKey)
		}
		fmt.Fprintf(&config, `
[%s]
path = %s
valid users = %s
force group = ocg_%s
read only = no
guest ok = no
browseable = no
create mask = 0660
force create mode = 0660
directory mask = 2770
force directory mode = 2770
follow symlinks = no
wide links = no
`, lease.Share, export, lease.Username, spaceName(lease.UserKey)[:20])
	}
	return atomicFile(filepath.Join(b.cfg.RuntimeDir, "smb.conf"), []byte(config.String()))
}

func (b *DirectoryBackend) reloadLocked(ctx context.Context) error {
	if err := b.writeConfigLocked(); err != nil {
		return err
	}
	if b.smb == nil {
		return nil
	}
	_, err := command(ctx, nil, "smbcontrol", "--configfile", filepath.Join(b.cfg.RuntimeDir, "smb.conf"), "smbd", "reload-config")
	return err
}

func (b *DirectoryBackend) CreateLease(ctx context.Context, lease Lease) (result error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, exists := b.state.Spaces[lease.UserKey]
	if !exists {
		return ErrNotFound
	}
	if _, exists, err := accountEntry(filepath.Join(b.stateDir(), "accounts/etc/passwd"), lease.Username); err != nil || exists {
		return ErrConflict
	}
	key := leaseKey(lease.UserKey, lease.LeaseID)
	uid := b.state.NextUID
	b.state.NextUID++
	b.state.Leases[key] = leaseRecord{UserKey: lease.UserKey, LeaseID: lease.LeaseID, Username: lease.Username, Share: lease.Share, UID: uid, Internal: lease.Internal}
	if err := b.saveLocked(); err != nil {
		delete(b.state.Leases, key)
		return err
	}
	defer func() {
		if result != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = b.removeLocked(cleanup, lease)
		}
	}()
	if err := b.accountCommand(ctx, "useradd", "--uid", strconv.Itoa(uid), "--no-user-group", "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", "--gid", strconv.Itoa(rec.GID), lease.Username); err != nil {
		return err
	}
	if _, err := command(ctx, strings.NewReader(lease.Password+"\n"+lease.Password+"\n"), "smbpasswd", "-c", filepath.Join(b.cfg.RuntimeDir, "smb.conf"), "-s", "-a", lease.Username); err != nil {
		return err
	}
	return b.reloadLocked(ctx)
}

func (b *DirectoryBackend) removeLocked(ctx context.Context, lease Lease) error {
	key := leaseKey(lease.UserKey, lease.LeaseID)
	record, exists := b.state.Leases[key]
	if !exists {
		return nil
	}
	record.Revoking = true
	b.state.Leases[key] = record
	if err := b.saveLocked(); err != nil {
		return err
	}
	if err := b.reloadLocked(ctx); err != nil {
		return err
	}
	if b.smb != nil {
		if _, err := command(ctx, nil, "smbcontrol", "--configfile", filepath.Join(b.cfg.RuntimeDir, "smb.conf"), "smbd", "close-share", lease.Share); err != nil {
			return err
		}
	}
	_, _ = command(ctx, nil, "smbpasswd", "-c", filepath.Join(b.cfg.RuntimeDir, "smb.conf"), "-d", lease.Username)
	_, _ = command(ctx, nil, "smbpasswd", "-c", filepath.Join(b.cfg.RuntimeDir, "smb.conf"), "-x", lease.Username)
	if _, exists, err := accountEntry(filepath.Join(b.stateDir(), "accounts/etc/passwd"), lease.Username); err != nil {
		return err
	} else if exists {
		if err := b.accountCommand(ctx, "userdel", lease.Username); err != nil {
			return err
		}
	}
	if record.Internal {
		// This private, non-exported staging object belongs only to this revoked
		// lease. Never remove files/ data or recursively clean arbitrary paths.
		if err := os.Remove(filepath.Join(b.userDir(record.UserKey), "uploads", record.LeaseID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ErrUnavailable
		}
		delete(b.usage, record.UserKey)
	}
	delete(b.state.Leases, key)
	if err := b.reloadLocked(ctx); err != nil {
		return err
	}
	return b.saveLocked()
}

func (b *DirectoryBackend) RemoveLease(ctx context.Context, lease Lease) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.removeLocked(ctx, lease)
}

func (b *DirectoryBackend) Start(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.writeConfigLocked(); err != nil {
		return err
	}
	for _, lease := range b.state.Leases {
		if err := b.removeLocked(ctx, Lease{UserKey: lease.UserKey, LeaseID: lease.LeaseID, Username: lease.Username, Share: lease.Share}); err != nil {
			return err
		}
	}
	if _, err := command(ctx, nil, "testparm", "--suppress-prompt", filepath.Join(b.cfg.RuntimeDir, "smb.conf")); err != nil {
		return err
	}
	b.smbDone = make(chan struct{})
	b.smb = exec.Command("smbd", "--foreground", "--no-process-group", "--configfile", filepath.Join(b.cfg.RuntimeDir, "smb.conf"))
	// Samba derives the IPC$ path from its own TMPDIR. Windows uses that
	// share during SMB discovery, after Samba switches to the lease UID.
	b.smb.Env = append(os.Environ(), "TMPDIR="+b.ipcDir())
	b.smb.Stdout, b.smb.Stderr = io.Discard, io.Discard
	if err := b.smb.Start(); err != nil {
		b.smb = nil
		return ErrUnavailable
	}
	go func() {
		_ = b.smb.Wait()
		close(b.smbDone)
	}()
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-startup.Done():
			_ = b.smb.Process.Kill()
			return ErrUnavailable
		case <-b.smbDone:
			return ErrUnavailable
		case <-ticker.C:
			conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(b.cfg.SMBPort)), 100*time.Millisecond)
			if err == nil {
				conn.Close()
				return nil
			}
		}
	}
}

func (b *DirectoryBackend) Done() <-chan struct{} { return b.smbDone }

func (b *DirectoryBackend) Close(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var result error
	if b.smb != nil {
		_ = b.smb.Process.Signal(syscall.SIGTERM)
		select {
		case <-b.smbDone:
		case <-ctx.Done():
			_ = b.smb.Process.Kill()
			result = ErrUnavailable
		}
	}
	if b.lockFile != nil {
		_ = b.lockFile.Close()
	}
	return result
}

// The private origin record is indexed by the SMB disk ID. Use the backing
// filesystem birth time to distinguish a reused inode. SMB clients can set
// their own visible creation time; it cannot remove the recorded origin.
type diskOrigin struct {
	Host  int64
	Inode uint64
	Born  unix.StatxTimestamp
}

func (b *DirectoryBackend) originIdentity(user, filename string) (unix.Statx_t, error) {
	var stat unix.Statx_t
	root, err := unix.Open(b.userDir(user), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return stat, ErrUnavailable
	}
	defer unix.Close(root)
	fd, err := unix.Openat2(root, filename, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return stat, ErrConflict
	}
	defer unix.Close(fd)
	err = unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_INO|unix.STATX_BTIME|unix.STATX_TYPE, &stat)
	if err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return stat, ErrUnavailable
	}
	return stat, nil
}

func (b *DirectoryBackend) saveOrigin(user, diskID, staged string, host int64) error {
	stat, err := b.originIdentity(user, staged)
	if err != nil {
		return err
	}
	record := diskOrigin{Host: host, Inode: stat.Ino, Born: stat.Btime}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	dir := filepath.Join(b.stateDir(), "origins", spaceName(user))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ErrUnavailable
	}
	return atomicFile(filepath.Join(dir, diskID), raw)
}

func (b *DirectoryBackend) readOrigin(user, diskID, filename string) (int64, error) {
	raw, err := os.ReadFile(filepath.Join(b.stateDir(), "origins", spaceName(user), diskID))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	var record diskOrigin
	if err != nil || json.Unmarshal(raw, &record) != nil || record.Host <= 0 {
		return 0, ErrUnavailable
	}
	stat, err := b.originIdentity(user, filename)
	if err != nil {
		return 0, err
	}
	if stat.Ino != record.Inode {
		return 0, ErrConflict
	}
	// An open SMB handle pins this inode during the check. If the filesystem
	// lacks birth time, retain the conservative origin on inode reuse.
	if stat.Mask&unix.STATX_BTIME != 0 && record.Born != (unix.StatxTimestamp{}) && stat.Btime != record.Born {
		return 0, nil
	}
	return record.Host, nil
}
