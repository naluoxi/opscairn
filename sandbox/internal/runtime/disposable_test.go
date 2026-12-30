package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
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
func TestDisposableOpenSandbox(t *testing.T) { disposable(t, false) }
func TestDisposableNetwork(t *testing.T)     { disposable(t, true) }
func disposable(t *testing.T, networkOnly bool) {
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
	blocks := 3
	if os.Getenv("OPSCAIRN_LARGE_FILE_TEST") == "1" {
		c.DiskGiB, c.TotalDiskGiB = 2, 4
		blocks = workspace.MaxTransferBytes / workspace.TransferChunk
	}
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
	if networkOnly {
		verifyNetworkModes(t, host, m, c, a, shell)
		return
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
	payload := bytes.Repeat([]byte{'x', 0, 255, 10}, workspace.TransferChunk/4)
	call(a, workspace.Request{Tool: "workspace_import", Path: "binary", Size: int64(len(payload) * blocks), Import: func(context.Context) ([]byte, error) { return payload, nil }})
	var chunks int
	call(a, workspace.Request{Tool: "workspace_export", Path: "binary", Limit: workspace.MaxTransferBytes, Export: func(_ context.Context, size int64, block []byte) error {
		if size != int64(len(payload)*blocks) || !bytes.Equal(block, payload) {
			return errors.New("invalid block")
		}
		chunks++
		return nil
	}})
	if chunks != blocks {
		t.Fatal("binary transfer mismatch")
	}
	t.Logf("%d byte binary round trip passed", blocks*len(payload))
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

func verifyNetworkModes(t *testing.T, host net.IP, m *Manager, c workspace.Config, id string, shell func(string, string) workspace.Result) {
	for _, port := range []int{7890, 9091} {
		ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: host, Port: port})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		// A synthetic HTTP proxy. Never forward user traffic or requests.
		server := &http.Server{ReadHeaderTimeout: 3 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.String() != "http://probe.invalid/check" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, "proxy-ok")
		})}
		defer server.Close()
		go server.Serve(ln)
		udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: host, Port: port})
		if err != nil {
			t.Fatal(err)
		}
		defer udp.Close()
		go func() {
			var buf [1]byte
			for {
				_, peer, err := udp.ReadFromUDP(buf[:])
				if err != nil {
					return
				}
				udp.WriteToUDP(buf[:], peer)
			}
		}()
	}
	for _, mode := range []string{"open", "restricted", "offline"} {
		t.Log(mode)
		n := &workspace.Network{Mode: mode}
		if mode != "offline" {
			n.Rules = []workspace.Rule{{IP: host.String(), Protocol: "tcp", Ports: "7890"}, {IP: host.String(), Protocol: "udp", Ports: "9091"}}
			n.Variables = []workspace.Variable{
				{Name: "NET_TEST", Value: "$(HOME) $$ " + mode},
				{Name: "http_proxy", Value: "http://" + host.String() + ":7890"},
			}
		}
		c.Network = n
		if err := m.Configure(c); err != nil {
			t.Fatal(err)
		}
		cmd := fmt.Sprintf(`python3 -I - <<'PY'
import socket,os,pathlib,urllib.request
host,mode='%s','%s'
assert os.getenv("NET_TEST")== (None if mode=="offline" else "$(HOME) $$ "+mode)
p=pathlib.Path('/workspace/net-proof')
if mode!='offline':
 assert urllib.request.urlopen("http://probe.invalid/check",timeout=3).read()==b'proxy-ok'
 print("HTTP proxy OK")
else: assert 'http_proxy' not in os.environ
if mode=='open':
 with socket.create_connection(('pypi.org',443),timeout=10) as s:
  p.write_text(s.getpeername()[0])
else:
 with socket.socket() as s:
  s.settimeout(2)
  assert s.connect_ex((p.read_text(),443))!=0
  print("direct IP blocked")
for kind in [socket.SOCK_STREAM,socket.SOCK_DGRAM]:
 for port in (7890,9091):
  with socket.socket(socket.AF_INET,kind) as s:
   s.settimeout(1)
   try:
    s.connect((host,port))
    if kind==socket.SOCK_DGRAM:
     s.send(b'x')
     assert s.recv(1)==b'x'
    ok=True
   except OSError: ok=False
   print(kind,port,ok,flush=True)
   assert ok==(mode!='offline' and ((kind==socket.SOCK_STREAM)==(port==7890)))
if mode=='open':
 opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
 for site in ['https://pypi.org/','https://deb.debian.org/']:
  print(site,opener.open(site,timeout=12).status)
else:
 try: socket.getaddrinfo('pypi.org',443)
 except OSError: pass
 else: raise AssertionError('DNS allowed')
PY`, host.String(), mode)
		r := shell(id, cmd)
		t.Log(string(r.Value))
		if r.ExitCode != 0 {
			t.Fatal("network mode check failed")
		}
	}
}
