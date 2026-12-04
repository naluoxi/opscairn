package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/guacamole"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

type rdpWireFixture struct {
	mu      sync.Mutex
	active  map[int]net.Conn
	closed  map[int]bool
	drives  map[int]string
	keys    atomic.Int64
	invalid atomic.Bool
	address string
}

// A deterministic Guacamole peer, not an RDP server. Real TCP below checks the
// registered target binding; these tests do not assert NLA or Windows behavior.
func newRDPWireFixture(t *testing.T) *rdpWireFixture {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &rdpWireFixture{active: make(map[int]net.Conn), closed: make(map[int]bool), drives: make(map[int]string), address: listener.Addr().String()}
	handle := func(conn net.Conn, serial int) {
		defer func() {
			conn.Close()
			f.mu.Lock()
			defer f.mu.Unlock()
			delete(f.active, serial)
			f.closed[serial] = true
		}()
		reader := guacamole.NewReader(conn)
		if in, e := reader.Read(); e != nil || len(in) != 2 || in[0] != "select" || in[1] != "rdp" {
			return
		}
		args := []string{"args", "VERSION_1_5_0", "hostname", "port", "username", "password", "ignore-cert", "cert-fingerprints", "enable-drive", "drive-path"}
		if guacamole.Write(conn, args...) != nil {
			return
		}
		for i := 0; i < 4; i++ {
			if _, e := reader.Read(); e != nil {
				return
			}
		}
		in, e := reader.Read()
		if e != nil || len(in) != 10 || in[0] != "connect" {
			return
		}
		if in[2] != "127.0.0.1" || in[3] == "" || in[4] != "test-account" || in[6] != "false" || !strings.HasPrefix(in[7], "sha256:") {
			f.invalid.Store(true)
			return
		}
		if (in[8] == "true") != (in[9] != "") {
			f.invalid.Store(true)
			return
		}
		f.mu.Lock()
		f.drives[serial] = in[9]
		f.mu.Unlock()
		upstream, err := net.DialTimeout("tcp4", net.JoinHostPort(in[2], in[3]), time.Second)
		if err != nil {
			f.invalid.Store(true)
			return
		}
		defer upstream.Close()
		in = nil // Never retain or log the decrypted test credential.
		_ = guacamole.Write(conn, "ready", "fixture")
		_ = guacamole.Write(conn, "size", "0", "1024", "768")
		img := image.NewRGBA(image.Rect(0, 0, 1024, 768))
		draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{28, 37, 49, 255}}, image.Point{}, draw.Src)
		d := font.Drawer{Dst: img, Src: image.White, Face: basicfont.Face7x13, Dot: fixed.P(40, 55)}
		d.DrawString("RDP SYNTHETIC TEST FIXTURE - not a Windows desktop")
		var pngBytes bytes.Buffer
		_ = png.Encode(&pngBytes, img)
		_ = guacamole.Write(conn, "img", "0", "12", "0", "image/png", "0", "0")
		_ = guacamole.Write(conn, "blob", "0", base64.StdEncoding.EncodeToString(pngBytes.Bytes()))
		_ = guacamole.Write(conn, "end", "0")
		_ = guacamole.Write(conn, "sync", "1")
		for {
			in, e := reader.Read()
			if e != nil {
				return
			}
			if in[0] == "key" {
				f.keys.Add(1)
			}
			if in[0] == "disconnect" {
				return
			}
		}
	}
	go func() {
		for serial := 1; ; serial++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.active[serial] = conn
			f.mu.Unlock()
			go handle(conn, serial)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, conn := range f.active {
			conn.Close()
		}
	})
	return f
}

func dialRDPFixture(t *testing.T, f *selfPasswordFixture, host string, cookie *http.Cookie) (*websocket.Conn, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(f.server.URL, "http:", "ws:", 1)+"/api/ws/rdp/"+host, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {f.server.URL}, "Cookie": {cookie.String()}}, Subprotocols: []string{"guacamole"}})
	if err != nil {
		t.Fatal("authorized RDP WebSocket failed")
	}
	t.Cleanup(func() { ws.CloseNow() })
	_, first, err := ws.Read(ctx)
	if err != nil {
		t.Fatal("RDP protocol did not reach a display")
	}
	// The tunnel UUID uses the reserved empty opcode; parse its fixed framing.
	text := string(first)
	if !strings.HasPrefix(text, "0.,36.") {
		t.Fatal("RDP session UUID not received")
	}
	id := strings.TrimSuffix(strings.TrimPrefix(text, "0.,36."), ";")
	return ws, id
}

type rdpTestStorage struct {
	*spaceowner.Service
	root     string
	statsErr error
	driveErr error
}

func (s rdpTestStorage) Stats(_ context.Context, key string) (spaceowner.Space, error) {
	return spaceowner.Space{UserKey: key, CapacityBytes: 10 << 30}, s.statsErr
}

func (s rdpTestStorage) DesktopPath(_ context.Context, key string) (string, error) {
	return filepath.Join(s.root, key, "files"), s.driveErr
}

func TestRDPForwardAdmitsOneConnectionAndClosesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	upstream, target := net.Pipe()
	defer upstream.Close()
	defer target.Close()
	port, err := forwardRDP(ctx, upstream)
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("127.0.0.1:%d", port)
	client, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(5 * time.Second)
	for _, conn := range []net.Conn{client, target} {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Write([]byte("rdp")); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 3)
	if _, err := io.ReadFull(target, payload); err != nil || string(payload) != "rdp" {
		t.Fatalf("registered target received %q, error %v", payload, err)
	}
	if extra, err := net.DialTimeout("tcp4", address, time.Second); err == nil {
		extra.Close()
		t.Fatal("relay admitted a second client")
	}
	cancel()
	for _, conn := range []net.Conn{client, target} {
		if _, err := conn.Read(payload); err != io.EOF {
			t.Fatalf("canceled relay stayed open: %v", err)
		}
	}
}

func TestRDPWebSocketRevocationAndTwoUsers(t *testing.T) {
	wire := newRDPWireFixture(t)
	f, vault, host, api := newRDPFixture(t, wire.address)
	root := t.TempDir()
	api.WithPersonalSpace(personalspace.New(f.db, rdpTestStorage{root: root}, nil, f.auth, f.access,
		inventory.NewStore(f.db, f.ids), config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 10 << 30}, 1))
	ctx := context.Background()
	admin, _, _ := f.auth.CreateUserWithRole(ctx, "rdp-owner-admin", "admin")
	a, pa, _ := f.auth.CreateUser(ctx, "rdp-a")
	b, pb, _ := f.auth.CreateUser(ctx, "rdp-b")
	ca := f.login(t, a.Username, pa, 200)
	cb := f.login(t, b.Username, pb, 200)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	tlsConfig, certificatePin := rdpTestIdentity(t)
	var dials atomic.Int64
	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			dials.Add(1)
			go serveRDPCertificate(c, tlsConfig)
		}
	}()
	target := authz.RDPTarget{Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "test-account", CertificateSHA256: certificatePin}
	if err := f.access.SetRDPTarget(ctx, admin, host, &target, vault.Seal(rdpPasswordAAD(host, target), []byte("synthetic-rdp-only-password"))); err != nil {
		t.Fatal(err)
	}
	for _, user := range []*auth.User{a, b} {
		if err := f.access.SetHostGrant(ctx, admin, user.ID, authz.Grant{HostID: host, RDPDesktop: true}, true); err != nil {
			t.Fatal(err)
		}
	}
	wa, ida := dialRDPFixture(t, f, fmt.Sprint(host), ca)
	wb, idb := dialRDPFixture(t, f, fmt.Sprint(host), cb)
	wire.mu.Lock()
	driveA, driveB := wire.drives[1], wire.drives[2]
	wire.mu.Unlock()
	if ida == idb || dials.Load() != 4 || wire.invalid.Load() ||
		driveA != filepath.Join(root, "u"+fmt.Sprint(a.ID), "files") ||
		driveB != filepath.Join(root, "u"+fmt.Sprint(b.ID), "files") {
		t.Fatal("session, authorized target or personal drive binding failed")
	}
	if err := f.access.SetHostGrant(ctx, admin, a.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		wire.mu.Lock()
		closed := wire.closed[1]
		other := wire.closed[2]
		wire.mu.Unlock()
		if other {
			t.Fatal("revocation closed another user")
		}
		if closed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	wire.mu.Lock()
	closed := wire.closed[1]
	wire.mu.Unlock()
	if !closed {
		t.Fatal("revoked transport not closed")
	}
	_ = wa.CloseNow()
	writeCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err := wb.Write(writeCtx, websocket.MessageText, []byte("3.key,2.65,1.1;")); err != nil {
		t.Fatal("unrelated session no longer usable")
	}
	deadline = time.Now().Add(time.Second)
	for wire.keys.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if wire.keys.Load() == 0 {
		t.Fatal("independent session did not accept authorized input")
	}
	// Connection-changing instructions are rejected and close only this session.
	if err := wb.Write(writeCtx, websocket.MessageText, []byte("4.argv,1.0,10.text/plain,9.drive-path;")); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		wire.mu.Lock()
		closed = wire.closed[2]
		wire.mu.Unlock()
		if closed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !closed {
		t.Fatal("browser parameter injection did not close transport")
	}
	assertSelfPasswordAuditSafe(t, f.db, "synthetic-rdp-only-password")
}

func TestRDPBrowserFixture(t *testing.T) {
	out := os.Getenv("OPSCAIRN_RDP_BROWSER_RECEIPT")
	if out == "" {
		t.Skip("opt-in isolated browser fixture")
	}
	wire := newRDPWireFixture(t)
	f, vault, host, api := newRDPFixture(t, wire.address)
	ctx := context.Background()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "rdp-qa-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, _ := f.auth.CreateUser(ctx, "rdp-qa-member")
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, RDPDesktop: true, SSHTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	_, _ = f.db.Exec("UPDATE hosts SET name='RDP 模拟目标' WHERE id=$1", host)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	tlsConfig, certificatePin := rdpTestIdentity(t)
	changedConfig, _ := rdpTestIdentity(t)
	var currentCertificate atomic.Pointer[tls.Config]
	currentCertificate.Store(tlsConfig)
	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			go serveRDPCertificate(c, currentCertificate.Load())
		}
	}()
	target := authz.RDPTarget{Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "test-account", CertificateSHA256: certificatePin}
	if err := f.access.SetRDPTarget(ctx, admin, host, &target, vault.Seal(rdpPasswordAAD(host, target), []byte("synthetic-rdp-only-password"))); err != nil {
		t.Fatal(err)
	}
	api.WithPersonalSpace(personalspace.New(f.db, rdpTestStorage{statsErr: spaceowner.ErrStorageUnavailable}, nil, f.auth, f.access, inventory.NewStore(f.db, f.ids), config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 10 << 30}, 1))
	api.WithSettings(systemsettings.New(f.db, f.auth)).WithDatabase(dbworkspace.New(f.db, f.ids, vault, f.access, f.auth))
	receipt := map[string]any{"api": f.server.URL, "username": admin.Username, "password": password, "member_username": member.Username, "member_password": memberPassword, "host_id": fmt.Sprint(host), "synthetic": true}
	if keyPath := os.Getenv("OPSCAIRN_TEST_SSH_KEY"); keyPath != "" {
		key, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatal("approved SSH key unavailable")
		}
		sshService := sshaccess.NewService(f.db, f.ids, vault, f.access, f.auth)
		api.WithSSH(sshService)
		connection, err := sshService.Create(ctx, admin, host, sshaccess.CreateRequest{Name: "CT161 身份验证", Address: os.Getenv("OPSCAIRN_TEST_SSH_HOST"), Port: 22, Username: "root", AuthType: "ssh_private_key", PrivateKey: string(key)})
		clear(key)
		if err != nil {
			t.Fatal("approved SSH fixture unavailable")
		}
		receipt["ssh_connection_id"] = fmt.Sprint(connection.ID)
	}
	data, _ := json.Marshal(receipt)
	if err := os.WriteFile(out, data, 0600); err != nil {
		t.Fatal("cannot write private browser fixture receipt")
	}
	t.Log("isolated synthetic RDP browser fixture ready")
	for i := 0; i < 1800; i++ {
		if command, err := os.ReadFile(out + ".command"); err == nil {
			_ = os.Remove(out + ".command")
			switch strings.TrimSpace(string(command)) {
			case "certificate-b":
				currentCertificate.Store(changedConfig)
			case "certificate-a":
				currentCertificate.Store(tlsConfig)
			case "ssh-change":
				_, err = f.db.Exec("UPDATE ssh_connections SET host_key_sha256=$1,trust_version=gen_random_uuid() WHERE host_id=$2", "SHA256:"+strings.Repeat("A", 43), host)
				if err != nil {
					t.Fatal("fixture pin change failed")
				}
			}
		}
		if _, err := os.Stat(out + ".done"); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("browser fixture timed out")
}
