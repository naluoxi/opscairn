//go:build linux

package personalspace

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"golang.org/x/sys/unix"
)

const testID = "0123456789abcdef0123456789abcdef"

type fakeSystem struct {
	mu         sync.Mutex
	mounts     map[string]mountIdentity
	commands   [][]string
	busy       bool
	mountError bool
	omitPort   bool
	credential string
	private    bool
}

func (f *fakeSystem) inspect(path string) (*mountIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if mount, ok := f.mounts[path]; ok {
		return &mount, nil
	}
	return nil, nil
}

func (f *fakeSystem) run(_ context.Context, command string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, append([]string{command}, args...))
	if command == "/test/mount.cifs" {
		if f.mountError {
			return errors.New("failure including secret-password")
		}
		identity := mountIdentity{ID: 88, Source: args[0], Path: args[1], Type: "cifs"}
		for _, option := range strings.Split(args[3], ",") {
			if value, ok := strings.CutPrefix(option, "port="); ok && !f.omitPort {
				identity.Port, _ = strconv.Atoi(value)
			}
			if value, ok := strings.CutPrefix(option, "credentials="); ok {
				contents, err := os.ReadFile(value)
				if err != nil {
					return err
				}
				info, err := os.Stat(value)
				if err != nil {
					return err
				}
				f.private = info.Mode().Perm() == 0600
				f.credential = string(contents)
			}
		}
		f.mounts[args[1]] = identity
		return nil
	}
	if f.busy {
		return errors.New("busy")
	}
	delete(f.mounts, args[len(args)-1])
	return nil
}

func testManager(t *testing.T) (*linuxManager, *fakeSystem, context.CancelFunc) {
	t.Helper()
	base := ownedTempDir(t)
	fs := &fakeSystem{mounts: make(map[string]mountIdentity)}
	ctx, cancel := context.WithCancel(context.Background())
	m, err := newLinuxManager(ctx, Options{StateDir: filepath.Join(base, "state")}, dependencies{
		root: filepath.Join(base, "mounts"), uid: os.Geteuid(), run: fs.run,
		privileged: true,
		inspect:    fs.inspect, lookPath: func(name string) (string, error) { return "/test/" + name, nil },
		interval: 10 * time.Millisecond, commandTTL: time.Second,
		scope: "test-namespace",
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		// The manager closes its state lock after shutdown cleanup has ended.
		waitFor(t, func() bool {
			_, err := m.lock.Stat()
			return errors.Is(err, os.ErrClosed)
		})
	})
	return m, fs, cancel
}

func ownedTempDir(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	if directoryPath(path, 0700, os.Geteuid(), false) == nil {
		return path
	}
	// Some managed executors map /tmp's owner to nobody. Keep the production
	// ancestor checks intact and use a private fixture under the owned workspace.
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path, err = os.MkdirTemp(workingDirectory, ".personalspace-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
	})
	if err := directoryPath(path, 0700, os.Geteuid(), false); err != nil {
		t.Fatal(err)
	}
	return path
}

func testMount() wire.Mount {
	return wire.Mount{ID: testID, Share: "space-a", Username: "user-a", Password: "secret-password", ExpiresAtUnix: time.Now().Add(time.Minute).Unix()}
}

func unusedDial(context.Context) (net.Conn, error) { return nil, errors.New("unused") }

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}

func TestMountCredentialsAndNormalUnmount(t *testing.T) {
	m, fs, _ := testManager(t)
	status := m.Start(context.Background(), testMount(), unusedDial)
	if status.State != "mounted" || status.Path != filepath.Join(m.deps.root, testID) {
		t.Fatalf("start: %+v", status)
	}
	fs.mu.Lock()
	private, credential := fs.private, fs.credential
	commands := append([][]string(nil), fs.commands...)
	fs.mu.Unlock()
	if !private || credential != "username=user-a\npassword=secret-password\n" {
		t.Fatal("credentials were not provided in a private file")
	}
	for _, command := range commands {
		if strings.Contains(strings.Join(command, " "), "secret-password") {
			t.Fatal("password leaked into argv")
		}
	}
	options := make(map[string]bool)
	for _, option := range strings.Split(commands[0][4], ",") {
		options[option] = true
	}
	for _, option := range []string{"uid=0", "gid=0", "forceuid", "forcegid", "file_mode=0600", "dir_mode=0700", "nounix", "nosuid", "nodev", "noexec"} {
		if !options[option] {
			t.Fatalf("root isolation option missing: %s", option)
		}
	}
	for _, option := range []string{"noperm", "file_mode=0777", "dir_mode=0777"} {
		if options[option] {
			t.Fatalf("unsafe local access option: %s", option)
		}
	}
	if _, err := os.Stat(filepath.Join(m.state, testID+".credentials")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credentials retained: %v", err)
	}
	info, err := os.Stat(filepath.Join(m.state, testID+".json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("manifest is not private: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(m.state, testID+".json"))
	if err != nil || strings.Contains(string(manifestBytes), "secret-password") {
		t.Fatal("password retained in ownership manifest")
	}
	if status := m.Stop(context.Background(), testID); status.State != "unmounted" {
		t.Fatalf("stop: %+v", status)
	}
	if _, err := os.Stat(status.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mount directory retained: %v", err)
	}
}

func TestMountWithoutKernelPortPersistsIdentityAndUnmounts(t *testing.T) {
	m, fs, _ := testManager(t)
	fs.omitPort = true
	status := m.Start(context.Background(), testMount(), unusedDial)
	if status.State != "mounted" {
		t.Fatalf("start without kernel port: %+v", status)
	}
	contents, err := os.ReadFile(filepath.Join(m.state, testID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded manifest
	if err := json.Unmarshal(contents, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Mount.ID != 88 || recorded.Mount.Port != 0 {
		t.Fatalf("kernel identity was not persisted: %+v", recorded.Mount)
	}
	if status := m.Stop(context.Background(), testID); status.State != "unmounted" {
		t.Fatalf("stop without kernel port: %+v", status)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.mounts) != 0 || len(fs.commands) != 2 || fs.commands[1][0] != "/test/umount" {
		t.Fatal("mount was not normally unmounted")
	}
}

func TestValidationAndPrerequisitesFailWithoutCommands(t *testing.T) {
	t.Run("invalid parameters", func(t *testing.T) {
		m, fs, _ := testManager(t)
		for _, change := range []func(*wire.Mount){
			func(v *wire.Mount) { v.ID = "../foreign" },
			func(v *wire.Mount) { v.Share = "a/b" },
			func(v *wire.Mount) { v.Password = "secret\noptions=bad" },
			func(v *wire.Mount) { v.ExpiresAtUnix = time.Now().Add(11 * time.Minute).Unix() },
		} {
			mount := testMount()
			change(&mount)
			if status := m.Start(context.Background(), mount, unusedDial); status.Code != "invalid_mount" {
				t.Fatalf("invalid request accepted: %+v", status)
			}
		}
		if len(fs.commands) != 0 {
			t.Fatal("invalid request ran a command")
		}
	})
	for _, check := range []struct{ name, code string }{{"root", "root_required"}, {"utility", "cifs_utils_missing"}} {
		t.Run(check.name, func(t *testing.T) {
			m, fs, _ := testManager(t)
			if check.name == "root" {
				m.deps.privileged = false
			} else {
				m.deps.lookPath = func(string) (string, error) { return "", errors.New("missing") }
			}
			if status := m.Start(context.Background(), testMount(), unusedDial); status.Code != check.code {
				t.Fatalf("prerequisite: %+v", status)
			}
			if len(fs.commands) != 0 {
				t.Fatal("prerequisite failure ran a command")
			}
		})
	}
}

func TestForeignMountAndSymlinkAreNeverUnmounted(t *testing.T) {
	for _, kind := range []string{"foreign_mount", "symlink", "existing_directory"} {
		t.Run(kind, func(t *testing.T) {
			m, fs, _ := testManager(t)
			if err := os.Mkdir(m.deps.root, 0755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(m.deps.root, testID)
			switch kind {
			case "foreign_mount":
				fs.mounts[path] = mountIdentity{ID: 99, Path: path, Source: "//foreign/share", Type: "cifs", Port: 445}
			case "symlink":
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			case "existing_directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if status := m.Start(context.Background(), testMount(), unusedDial); status.State != "failed" {
				t.Fatalf("foreign path accepted: %+v", status)
			}
			m.Stop(context.Background(), testID)
			if len(fs.commands) != 0 {
				t.Fatal("foreign path caused a system command")
			}
			if kind != "foreign_mount" {
				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("foreign path was removed: %v", err)
				}
			}
		})
	}
}

func TestBusyStopsFlowsAndRetriesNormalUnmount(t *testing.T) {
	m, fs, _ := testManager(t)
	manager := &Manager{backend: m}
	dialled := make(chan context.Context, 1)
	peerDone := make(chan struct{})
	dialCount := 0
	var dialMu sync.Mutex
	dial := func(ctx context.Context) (net.Conn, error) {
		dialMu.Lock()
		defer dialMu.Unlock()
		dialCount++
		if dialCount != 1 {
			return nil, errors.New("unexpected second dial")
		}
		local, peer := net.Pipe()
		dialled <- ctx
		go func() {
			defer close(peerDone)
			defer peer.Close()
			_, _ = io.Copy(io.Discard, peer)
		}()
		return local, nil
	}
	if status := m.Start(context.Background(), testMount(), dial); status.State != "mounted" {
		t.Fatalf("start: %+v", status)
	}
	if !manager.Busy() {
		t.Fatal("an active mount must block automatic updates")
	}
	e := m.entry(testID)
	e.mu.Lock()
	address := e.listener.Addr().String()
	e.mu.Unlock()
	client, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var flowContext context.Context
	select {
	case flowContext = <-dialled:
	case <-time.After(time.Second):
		t.Fatal("flow not dialled")
	}
	if flowContext.Err() != nil {
		t.Fatal("dial context cancelled immediately after connection")
	}
	fs.mu.Lock()
	fs.busy = true
	fs.mu.Unlock()
	drainedBeforeCancel := make(chan bool, 1)
	m.deps.run = func(ctx context.Context, command string, args ...string) error {
		if command == "/test/umount" {
			select {
			case drainedBeforeCancel <- flowContext.Err() == nil:
			default:
			}
		}
		return fs.run(ctx, command, args...)
	}
	if status := m.Stop(context.Background(), testID); status.State != "busy" || status.Code != "mount_busy" {
		t.Fatalf("busy: %+v", status)
	}
	if !manager.Busy() {
		t.Fatal("a pending unmount must block automatic updates")
	}
	if !<-drainedBeforeCancel {
		t.Fatal("normal unmount cancelled existing flows before attempting to drain")
	}
	select {
	case <-flowContext.Done():
	case <-time.After(time.Second):
		t.Fatal("busy mount retained the old authenticated flow")
	}
	select {
	case <-peerDone:
	case <-time.After(time.Second):
		t.Fatal("old flow remained open")
	}
	reconnect, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer reconnect.Close()
	if err := reconnect.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var request [4 + 64 + 36 + 2]byte
	binary.BigEndian.PutUint32(request[:4], uint32(len(request)-4))
	copy(request[4:8], "\xfeSMB")
	binary.LittleEndian.PutUint16(request[8:10], 64)
	binary.LittleEndian.PutUint64(request[28:36], 19)
	binary.LittleEndian.PutUint16(request[68:70], 36)
	binary.LittleEndian.PutUint16(request[70:72], 1)
	binary.LittleEndian.PutUint16(request[104:106], 0x0300)
	if _, err := reconnect.Write(request[:]); err != nil {
		t.Fatal(err)
	}
	var response [4 + 64 + 9]byte
	if _, err := io.ReadFull(reconnect, response[:]); err != nil {
		t.Fatal(err)
	}
	if string(response[4:8]) != "\xfeSMB" || binary.LittleEndian.Uint32(response[12:16]) != 0xc00000bb ||
		binary.LittleEndian.Uint64(response[28:36]) != 19 {
		t.Fatalf("reconnect was not denied: %x", response)
	}
	binary.LittleEndian.PutUint16(request[16:18], 1) // SMB2 SESSION_SETUP
	if _, err := reconnect.Write(request[:]); err != nil {
		t.Fatal(err)
	}
	if n, err := reconnect.Read(response[:]); n != 0 || (!errors.Is(err, io.EOF) && !errors.Is(err, unix.ECONNRESET)) {
		t.Fatalf("revoked transport accepted a session setup: n=%d err=%v", n, err)
	}
	dialMu.Lock()
	gotDialCount := dialCount
	dialMu.Unlock()
	if gotDialCount != 1 {
		t.Fatal("revoked CIFS reconnect reached the Owner dialer")
	}
	fs.mu.Lock()
	fs.busy = false
	fs.mu.Unlock()
	waitFor(t, func() bool { return m.Status(testID).State == "unmounted" })
	if manager.Busy() {
		t.Fatal("a completed unmount still blocks automatic updates")
	}
	if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		conn.Close()
		t.Fatal("loopback endpoint remained open after confirmed unmount")
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, command := range fs.commands[1:] {
		if len(command) != 4 || command[0] != "/test/umount" || command[1] != "-c" || command[2] != "-i" {
			t.Fatalf("unmount used force/lazy or another command: %v", command)
		}
	}
}

func TestRenewalBoundedAndExpiryStopsMount(t *testing.T) {
	m, _, _ := testManager(t)
	if status := m.Start(context.Background(), testMount(), unusedDial); status.State != "mounted" {
		t.Fatal(status)
	}
	if status := m.Renew(context.Background(), testID, time.Now().Add(11*time.Minute).Unix()); status.Code != "invalid_expiry" {
		t.Fatal(status)
	}
	closedBeforeUnmount := make(chan bool, 1)
	baseRun := m.deps.run
	m.deps.run = func(ctx context.Context, command string, args ...string) error {
		if command == "/test/umount" {
			closedBeforeUnmount <- m.entry(testID).flowCtx.Err() != nil
		}
		return baseRun(ctx, command, args...)
	}
	expiry := time.Now().Add(2 * time.Second).Unix()
	if status := m.Renew(context.Background(), testID, expiry); status.State != "mounted" || status.ExpiresAtUnix != expiry {
		t.Fatal(status)
	}
	waitFor(t, func() bool { return m.Status(testID).State == "unmounted" })
	if !<-closedBeforeUnmount {
		t.Fatal("expired mount retained flows while unmount was running")
	}
	if status := m.Renew(context.Background(), testID, time.Now().Add(time.Minute).Unix()); status.Code != "mount_not_active" {
		t.Fatalf("renew resurrected mount: %+v", status)
	}
}

func TestRecoveryOnlyUnmountsRecordedIdentity(t *testing.T) {
	for _, identity := range []string{"matching", "foreign", "pending", "different_namespace"} {
		t.Run(identity, func(t *testing.T) {
			m, fs, cancel := testManager(t)
			if status := m.Start(context.Background(), testMount(), unusedDial); status.State != "mounted" {
				t.Fatal(status)
			}
			e := m.entry(testID)
			e.closeFlows()
			// Simulate process death: retain the on-disk manifest and kernel mount,
			// while preventing this test process's shutdown from cleaning them.
			m.mu.Lock()
			delete(m.entries, testID)
			m.mu.Unlock()
			cancel()
			waitFor(t, func() bool { _, err := m.lock.Stat(); return errors.Is(err, os.ErrClosed) })
			if identity == "pending" {
				e.manifest.Mount.ID = 0
				if err := m.save(e.manifest); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(m.state, testID+".credentials"), []byte("password=old-secret\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if identity == "different_namespace" {
				e.manifest.Scope = "another-boot-or-namespace"
				if err := m.save(e.manifest); err != nil {
					t.Fatal(err)
				}
			}
			fs.mu.Lock()
			fs.commands = nil
			if identity == "foreign" {
				foreign := fs.mounts[e.status.Path]
				foreign.ID++
				fs.mounts[e.status.Path] = foreign
			}
			fs.mu.Unlock()
			ctx, stop := context.WithCancel(context.Background())
			recovered, err := newLinuxManager(ctx, Options{StateDir: m.state}, m.deps)
			if err != nil {
				stop()
				t.Fatal(err)
			}
			defer func() {
				stop()
				waitFor(t, func() bool { _, err := recovered.lock.Stat(); return errors.Is(err, os.ErrClosed) })
			}()
			if identity == "matching" {
				if got := recovered.Status(testID); got.State != "unmounted" {
					t.Fatalf("recovery: %+v", got)
				}
			} else {
				if got := recovered.Status(testID); got.Code != "mount_identity_mismatch" {
					t.Fatalf("foreign identity: %+v", got)
				}
				fs.mu.Lock()
				commands := len(fs.commands)
				fs.mu.Unlock()
				if commands != 0 {
					t.Fatal("recovery touched an unproven mount")
				}
			}
			if _, err := os.Stat(filepath.Join(m.state, testID+".credentials")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("crashed mount credentials retained")
			}
		})
	}
}

func TestMountInfoIdentityAndStacking(t *testing.T) {
	input := "88 2 0:75 / /mnt/opscairn/a rw - cifs //127.0.0.1/share rw,vers=3.0,port=43210\n"
	mount, err := readMountInfo(strings.NewReader(input), "/mnt/opscairn/a")
	if err != nil || mount == nil || mount.Port != 43210 || mount.ID != 88 || mount.Source != "//127.0.0.1/share" {
		t.Fatalf("mountinfo: %+v %v", mount, err)
	}
	if _, err := readMountInfo(strings.NewReader(input+input), "/mnt/opscairn/a"); err == nil {
		t.Fatal("stacked mount was not rejected")
	}
}

func TestMountInfoWithoutPort(t *testing.T) {
	// Captured from the real Debian acceptance guest after mount.cifs port=45657.
	input := "148 27 0:39 / /mnt/opscairn/95a80ad4-c8c4-4235-ba07-5e2444249497 rw,nosuid,nodev,noexec,relatime shared:59 - cifs " +
		"//127.0.0.1/ocs_6103ad43aae43a0dbd190dbf rw,vers=3.0,cache=strict,username=ocl_6103ad43aae43a0dbd190dbf," +
		"uid=0,forceuid,gid=0,forcegid,addr=127.0.0.1,file_mode=0600,dir_mode=0700,soft,nounix,serverino,mapposix," +
		"rsize=4194304,wsize=4194304,bsize=1048576,echo_interval=60,actimeo=1,closetimeo=1\n"
	path := "/mnt/opscairn/95a80ad4-c8c4-4235-ba07-5e2444249497"
	actual, err := readMountInfo(strings.NewReader(input), path)
	if err != nil || actual == nil || actual.Port != 0 || actual.ID != 148 {
		t.Fatalf("mountinfo without port: %+v %v", actual, err)
	}
	expected := mountIdentity{ID: 148, Path: path, Source: "//127.0.0.1/ocs_6103ad43aae43a0dbd190dbf", Type: "cifs", Port: 45657}
	if !sameMount(expected, *actual, true) {
		t.Fatal("omitted port rejected an otherwise matching recorded mount")
	}
	actual.Port = 445
	if sameMount(expected, *actual, true) {
		t.Fatal("different exposed ports were accepted")
	}
	expected.Port = 0
	if !sameMount(expected, *actual, true) {
		t.Fatal("unrecorded port rejected an otherwise matching mount")
	}
	expected.ID = 0
	if sameMount(expected, *actual, true) {
		t.Fatal("pending mount identity was accepted for recovery")
	}
}

func TestUnknownStopConfirmsAbsenceWithoutTouchingForeignPaths(t *testing.T) {
	for _, kind := range []string{"absent", "foreign_mount", "existing_directory", "inspection_error", "invalid_id"} {
		t.Run(kind, func(t *testing.T) {
			m, fs, _ := testManager(t)
			id := testID
			path := filepath.Join(m.deps.root, id)
			expectedState, expectedCode := "failed", ""
			switch kind {
			case "absent":
				expectedState = "unmounted"
			case "foreign_mount":
				fs.mounts[path] = mountIdentity{ID: 99, Path: path, Source: "//foreign/share", Type: "cifs", Port: 445}
				expectedCode = "mount_identity_mismatch"
			case "existing_directory":
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
				expectedCode = "mount_path_in_use"
			case "inspection_error":
				m.deps.inspect = func(string) (*mountIdentity, error) { return nil, errors.New("inspection failed") }
				expectedCode = "mount_inspection_failed"
			case "invalid_id":
				id = "../foreign"
				expectedCode = "invalid_mount"
				m.deps.inspect = func(string) (*mountIdentity, error) {
					t.Error("invalid ID reached the inspector")
					return nil, nil
				}
			}
			status := m.Stop(context.Background(), id)
			if status.State != expectedState || status.Code != expectedCode {
				t.Fatalf("unknown stop: %+v", status)
			}
			if kind == "existing_directory" {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("foreign directory was removed: %v", err)
				}
			}
			if kind == "foreign_mount" && fs.mounts[path].ID != 99 {
				t.Fatal("foreign mount was changed")
			}
			if len(fs.commands) != 0 {
				t.Fatal("unknown stop ran a system command")
			}
		})
	}
}

func TestMountFailureDoesNotLeakDiagnosticOrRemoveForeignFiles(t *testing.T) {
	m, fs, _ := testManager(t)
	fs.mountError = true
	status := m.Start(context.Background(), testMount(), unusedDial)
	if status.State != "failed" || status.Code != "mount_failed" || strings.Contains(status.Code, "secret") {
		t.Fatalf("mount failure: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(m.state, testID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed unsuccessful mount retained its manifest")
	}
}

func TestCleanupRefusesPopulatedOrReplacedDirectory(t *testing.T) {
	for _, kind := range []string{"populated", "replaced"} {
		t.Run(kind, func(t *testing.T) {
			m, _, _ := testManager(t)
			status := m.Start(context.Background(), testMount(), unusedDial)
			if status.State != "mounted" {
				t.Fatal(status)
			}
			if kind == "populated" {
				if err := os.WriteFile(filepath.Join(status.Path, "user-file"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(status.Path, status.Path+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(status.Path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if got := m.Stop(context.Background(), testID); got.Code != "state_cleanup_failed" {
				t.Fatalf("unsafe directory removed: %+v", got)
			}
			if !m.busy() {
				t.Fatal("unresolved cleanup must block automatic updates")
			}
			if _, err := os.Stat(status.Path); err != nil {
				t.Fatalf("unsafe directory removed: %v", err)
			}
		})
	}
}

func TestStateDirectoryRejectsSymlinkAndMountOptionDelimiter(t *testing.T) {
	base := ownedTempDir(t)
	link := filepath.Join(base, "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(base, "state,guest"), filepath.Join(base, "state\nother")} {
		if _, err := newBackend(context.Background(), Options{StateDir: path}); err == nil {
			t.Fatalf("unsafe state directory accepted: %q", path)
		}
	}
}
