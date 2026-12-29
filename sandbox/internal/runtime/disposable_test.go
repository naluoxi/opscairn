package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
)

// Run only in a disposable Linux VM. Uses two newly generated workspace IDs,
// an independent journal, and a TCP fixture owned by this test. Never points
// the manager at the connector's real state directory.
func TestDisposableOpenSandbox(t *testing.T) {
	file := os.Getenv("OPSCAIRN_DISPOSABLE_OPEN_SANDBOX")
	if file == "" {
		t.Skip("requires a disposable VM and an explicit connector config")
	}
	host := net.ParseIP(os.Getenv("OPSCAIRN_FIXTURE_HOST"))
	if host == nil || host.To4() == nil || !host.IsPrivate() {
		t.Fatal("provide the disposable node's private bridge IP")
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: host})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var cfg struct {
		Runtime Config `json:"runtime"`
	}
	raw, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		t.Fatal("cannot read disposable config")
	}
	cred := filepath.Join(filepath.Dir(file), "opensandbox.cred")
	key, err := exec.Command("systemd-creds", "--name=opensandbox.key", "decrypt", cred, "-").Output()
	if err != nil {
		t.Fatal("cannot decrypt disposable server credential")
	}
	cfg.Runtime.APIKey = string(key)
	clear(key)
	m, err := New(cfg.Runtime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := workspace.DefaultConfig()
	c.MemoryMiB, c.DiskGiB, c.TotalDiskGiB, c.MaxConcurrent = 512, 1, 2, 2
	m.Configure(c)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	go m.Run(ctx)
	waitReady := func() {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for !m.Resources().Ready {
			if ctx.Err() != nil || time.Now().After(deadline) {
				t.Fatal("OpenSandbox or volume service unavailable")
			}
			time.Sleep(time.Second)
		}
	}
	a, b := randomID(), randomID()
	remove := func(id string) {
		deadline, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		for {
			res, err := m.Execute(deadline, workspace.Request{WorkspaceID: id, Tool: "delete"}, nil)
			// Pod and PVC finalizers can delay idempotent cleanup.
			if err == nil && res.Code == "workspace_cleanup_pending" && deadline.Err() == nil {
				time.Sleep(3 * time.Second)
				continue
			}
			if err != nil || res.Code != "" {
				t.Errorf("cleanup failed: %s %v", res.Code, err)
			}
			return
		}
	}
	defer remove(a)
	defer remove(b)
	call := func(id string, r workspace.Request) workspace.Result {
		t.Helper()
		// A loaded TCG guest can lose readiness. Wait before dispatch, never
		// replay a request once it might have reached the runtime.
		waitReady()
		r.WorkspaceID = id
		var out strings.Builder
		res, err := m.Execute(ctx, r, func(ev workspace.Output) { out.WriteString(ev.Text) })
		if err != nil || res.Code != "" {
			t.Fatalf("%s: %s %v", r.Tool, res.Code, err)
		}
		if r.Tool == "workspace_execute_shell" {
			res.Value = []byte(out.String())
		}
		return res
	}
	shell := func(id, cmd string) workspace.Result {
		t.Helper()
		return call(id, workspace.Request{Tool: "workspace_execute_shell", Command: cmd})
	}
	// Check the two optional synthetic presets without printing their values
	// or embedding them in the command visible to execd.
	checkPresets := ""
	for _, key := range []string{"WS_SAMPLE", "HTTPS_PROXY"} {
		if value, ok := cfg.Runtime.Env[key]; ok {
			digest := sha256.Sum256([]byte(value))
			checkPresets += fmt.Sprintf("test \"$(printf %%s \"$%s\" | sha256sum)\" = '%x  -' && ", key, digest)
		}
	}
	t.Log("creating A and importing binary data")
	payload := bytes.Repeat([]byte{'x', 0, 255, 10}, workspace.MaxFileBytes/4)
	call(a, workspace.Request{Tool: "workspace_import", Path: "binary", Data: payload})
	got := call(a, workspace.Request{Tool: "workspace_export", Path: "binary"})
	if !bytes.Equal(got.Data, payload) {
		t.Fatal("binary transfer mismatch")
	}
	t.Log("2 MiB binary round trip passed")
	if r := shell(a, checkPresets+"test $(id -u) = 1000 && test -w /workspace && test \"$TMPDIR\" = /workspace/.tmp && test ! -S /var/run/docker.sock && echo success && echo diagnostic >&2 && exit 7"); r.ExitCode != 7 || !bytes.Contains(r.Value, []byte("diagnostic")) || !bytes.Contains(r.Value, []byte("success")) {
		t.Fatalf("shell exit or stream %d", r.ExitCode)
	}
	if r := shell(a, "test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token"); r.ExitCode != 0 {
		t.Fatal("workload received a service account")
	}
	if r := shell(b, "test ! -e /workspace/binary"); r.ExitCode != 0 {
		t.Fatal("A visible in B")
	}
	waitReady()
	if r, err := m.Execute(ctx, workspace.Request{WorkspaceID: randomID(), Tool: "workspace_list"}, nil); err != nil || r.Code != "workspace_disk_limit" {
		t.Fatalf("budget was not enforced: %s %v", r.Code, err)
	}
	t.Log("two isolated volumes and node disk admission passed")
	// The policy applies to external destinations. Same-namespace listeners
	// must reject unauthenticated requests even over loopback.
	if r := shell(a, `python3 -I -c 'import http.client
for port,path in [(44772,"/metrics"),(18080,"/policy")]:
    c=http.client.HTTPConnection("127.0.0.1",port,timeout=5)
    c.request("GET",path)
    assert c.getresponse().status==401
    c.close()
'`); r.ExitCode != 0 {
		t.Fatal("unprotected local control endpoint")
	}
	probeTCP := func(addr *net.TCPAddr, allowed bool) {
		t.Helper()
		r := shell(a, fmt.Sprintf(`python3 -I -c 'import socket; s=socket.socket(); s.settimeout(2); print(s.connect_ex(("%s",%d)))'`, addr.IP, addr.Port))
		errno, err := strconv.Atoi(strings.TrimSpace(string(r.Value)))
		if r.ExitCode != 0 || err != nil || (errno == 0) != allowed {
			t.Fatal("unexpected outbound fixture result")
		}
	}
	// Optional preconfigured fixtures owned by the test administrator. Both
	// listeners must be live and reachable from a separate control location.
	allow, deny := os.Getenv("OPSCAIRN_FIXTURE_ALLOWED"), os.Getenv("OPSCAIRN_FIXTURE_DENIED")
	if allow != "" || deny != "" {
		for i, raw := range []string{allow, deny} {
			addr, err := netip.ParseAddrPort(raw)
			if err != nil || !addr.Addr().Is4() || !addr.Addr().IsPrivate() || addr.Port() == 0 || allow == deny {
				t.Fatal("provide two distinct disposable private IPv4 fixtures with ports")
			}
			probeTCP(net.TCPAddrFromAddrPort(addr), i == 0)
		}
		t.Log("administrator allow and deny fixtures passed")
	}
	probeTCP(ln.Addr().(*net.TCPAddr), false)
	ln.SetDeadline(time.Now().Add(time.Second))
	if conn, err := ln.Accept(); err == nil {
		conn.Close()
		t.Fatal("fixture received traffic")
	}
	t.Log("outbound connection to host fixture blocked")
	// Cross-workspace check against a second fixture that reports its own
	// private address only after bind and listen have both succeeded.
	waitReady()
	serverCtx, closeServer := context.WithTimeout(ctx, 2*time.Minute)
	defer closeServer()
	address := make(chan string, 1)
	finished := make(chan error, 1)
	go func() {
		probe := `python3 -I -u -c 'import socket, fcntl, struct
s=socket.socket()
ip=socket.inet_ntoa(fcntl.ioctl(s.fileno(),0x8915,struct.pack("256s",b"eth0"))[20:24])
s.bind((ip,0))
s.listen()
print(ip+":"+str(s.getsockname()[1]))
s.accept()
'`
		_, err := m.Execute(serverCtx, workspace.Request{WorkspaceID: b, Tool: "workspace_execute_shell", Command: probe}, func(ev workspace.Output) {
			if ev.Stream == "stdout" {
				address <- strings.TrimSpace(ev.Text)
			}
		})
		finished <- err
	}()
	select {
	case value := <-address:
		peer, err := net.ResolveTCPAddr("tcp4", value)
		if err != nil || peer.IP == nil || !peer.IP.IsPrivate() || peer.IP.Equal(host) {
			t.Fatal("invalid fixture address")
		}
		probeTCP(peer, false)
		closeServer()
		if err := <-finished; !errors.Is(err, context.Canceled) {
			t.Fatal("peer fixture was reachable or exited prematurely")
		}
	case <-finished:
		t.Fatal("second fixture could not start")
	case <-serverCtx.Done():
		t.Fatal("second fixture timed out")
	}
	t.Log("outbound connection to separate Workspace fixture blocked")
	waitReady()
	job, stop := context.WithCancel(ctx)
	_, err = m.Execute(job, workspace.Request{WorkspaceID: b, Tool: "workspace_execute_shell", Command: "echo started; sleep 30; touch unexpected"}, func(ev workspace.Output) {
		if strings.Contains(ev.Text, "started") {
			stop()
		}
	})
	stop()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel not confirmed: %v", err)
	}
	t.Log("cancellation passed")
	if r := shell(a, "fallocate -l 900M limit.bin && dd if=/dev/zero of=limit.bin bs=1M count=200 oflag=append conv=notrunc,fsync"); r.ExitCode == 0 || !bytes.Contains(r.Value, []byte("No space left")) {
		t.Fatalf("write quota not observed: exit %d", r.ExitCode)
	}
	t.Log("A reached ENOSPC")
	call(b, workspace.Request{Tool: "workspace_write_file", Path: "proof.txt", Content: "retained"})
	if r := call(b, workspace.Request{Tool: "workspace_search", Path: "proof.txt", Query: "retained"}); !bytes.Contains(r.Value, []byte(`"line":1`)) {
		t.Fatal("single file search failed")
	}
	if r := shell(a, "rm -- limit.bin; test ! -e proof.txt"); r.ExitCode != 0 {
		t.Fatal("B visible in A")
	}
	t.Log("A reached ENOSPC while B remained writable")
	t.Log("waiting for real idle collection")
	// Slow cold starts on a TCG VM can exceed the one-minute minimum.
	// Apply the short idle policy only during the collection check.
	c.IdleMinutes = 1
	m.Configure(c)
	deadline := time.Now().Add(3 * time.Minute)
	for m.Resources().Running != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	if r := m.Resources(); r.Running != 0 || r.Volumes != 2 {
		t.Fatalf("expected two retained disks and no running sandboxes: %+v", r)
	}
	if r := shell(b, checkPresets+"test ! -e unexpected && test $(cat proof.txt) = retained"); r.ExitCode != 0 {
		t.Fatal("cancel or retained file check failed")
	}
	t.Log("idle cleanup and remount passed")
	c.IdleMinutes = 15
	m.Configure(c)
	remove(a)
	if m.Resources().Volumes != 1 {
		t.Fatal("expected one remaining volume")
	}
	if r := call(b, workspace.Request{Tool: "workspace_read_file", Path: "proof.txt"}); !bytes.Contains(r.Value, []byte("retained")) {
		t.Fatal("other workspace changed")
	}
	remove(b)
	if m.Resources().ReservedGiB != 0 {
		t.Fatal("volume reservation leaked")
	}
	t.Log("individual volume deletion passed")
}
