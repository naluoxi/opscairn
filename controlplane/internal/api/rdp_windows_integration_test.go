package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/guacamole"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
)

// Requires explicit real-target authorization and disposable storage/DB resources.
// The credential file is supplied outside the repository; no secret is logged.
func TestRDPRealWindowsFixture(t *testing.T) {
	path := os.Getenv("OPSCAIRN_RDP_WINDOWS_CREDENTIAL")
	if path == "" {
		t.Skip("requires approved Windows target and isolated resources")
	}
	var secret struct {
		Password string `json:"password"`
	}
	body, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(body, &secret) != nil || secret.Password == "" {
		t.Fatal("private fixture credential unavailable")
	}
	clear(body)
	f, vault, host, api := newRDPFixture(t, guacamole.DaemonAddress)
	dataDir := os.Getenv("OPSCAIRN_RDP_TEST_DATA_DIR")
	if dataDir == "" {
		t.Fatal("isolated Panel storage directory required")
	}
	owner, stop, err := spaceowner.StartLocal(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	stopGuacd, err := guacamole.StartDaemon(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopGuacd)
	space := personalspace.New(f.db, owner, nil, f.auth, f.access, inventory.NewStore(f.db, f.ids), config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 10 << 30}, 1)
	api.WithPersonalSpace(space)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "rdp-real-fixture", "admin")
	if err != nil {
		t.Fatal("fixture user unavailable")
	}
	member, memberPassword, err := f.auth.CreateUser(ctx, "rdp-real-member")
	if err != nil {
		t.Fatal("fixture member unavailable")
	}
	cookie := f.login(t, member.Username, memberPassword, 200)
	target := authz.RDPTarget{Address: "127.0.0.1", Port: 13389, Username: "ATRI", Domain: "ATRI-4060PC", CertificateSHA256: "4ed84b915bcc7f41b1c6aebb2c98c6b6b5c7d46ca58531d218ac463e9fbd18a9"}
	if err := f.access.SetRDPTarget(ctx, admin, host, &target, vault.Seal(rdpPasswordAAD(host, target), []byte(secret.Password))); err != nil {
		t.Fatal("fixture target unavailable")
	}
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host, RDPDesktop: true}, true); err != nil {
		t.Fatal("fixture RDP grant failed")
	}
	secret.Password = ""
	if _, err := space.DesktopPath(ctx, member); err != nil {
		t.Fatal("isolated drive path unavailable", err)
	}
	id := "u" + fmt.Sprint(member.ID)
	if _, err := owner.EnsureSpace(ctx, id, 10<<20); err != nil {
		t.Fatal("isolated Panel storage unavailable")
	}
	side := os.Getenv("OPSCAIRN_RDP_FIXTURE_SIDE")
	if side != "a" && side != "b" {
		t.Fatal("fixture side must be explicit")
	}
	content := "synthetic-owner-rdp-product-fixture-" + side
	if _, err := owner.Upload(ctx, id, "/only-user-"+side+".txt", false, int64(len(content)), strings.NewReader(content)); err != nil {
		t.Fatal("fixture marker upload failed")
	}
	if _, err := owner.Upload(ctx, id, "/rdp-fixture.txt", false, int64(len(content)), strings.NewReader(content)); err != nil {
		t.Fatal("synthetic fixture upload failed")
	}
	headers := http.Header{}
	headers.Set("Cookie", cookie.String())
	headers.Set("Origin", f.server.URL)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/ws/rdp/"+fmt.Sprint(host)+"?space=1", &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal("real RDP admission failed")
	}
	defer ws.CloseNow()
	stream := websocket.NetConn(ctx, ws, websocket.MessageText)
	reader := guacamole.NewReader(stream)
	drawn := false
	for {
		in, e := reader.Read()
		if e != nil || in[0] == "error" {
			t.Fatal("real RDP first display frame unavailable", guacamole.ErrorCode(e))
		}
		if in[0] == "img" || in[0] == "png" || in[0] == "rect" || in[0] == "cfill" {
			drawn = true
		}
		if drawn && in[0] == "sync" {
			_ = guacamole.Write(stream, "sync", in[1])
			break
		}
	}
	transportDone := make(chan struct{})
	go func() {
		defer close(transportDone)
		for {
			in, e := reader.Read()
			if e != nil {
				return
			}
			if in[0] == "sync" {
				_ = guacamole.Write(stream, "sync", in[1])
			}
		}
	}()
	t.Log("real Windows NLA, certificate pin, local personal-space drive and browser transport first frame passed")
	if err := os.WriteFile("/tmp/real-rdp-ready", []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	// A separately authorized limited task in the Windows RDP session reads the
	// synthetic source and writes back through RDPDR. This is not a mock.
	writeback := false
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		body, _, e := owner.Download(ctx, id, "/rdp-writeback.txt")
		if e == nil {
			data, e := io.ReadAll(body)
			body.Close()
			if e == nil && strings.TrimSpace(string(data)) == content {
				writeback = true
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !writeback {
		t.Fatal("real RDPDR writeback not observed")
	}
	t.Log("real Windows RDPDR read and Panel-volume writeback passed")
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal("fixture revoke failed")
	}
	select {
	case <-transportDone:
	case <-time.After(5 * time.Second):
		t.Fatal("real RDP transport remained after revoke")
	}
	t.Log("real RDP revoke disconnected the active transport")
	closed := false
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='rdp.close' AND detail->>'outcome'='succeeded'").Scan(&count); err == nil && count > 0 {
			closed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !closed {
		t.Fatal("RDP cleanup success audit not observed")
	}
	t.Log("RDP cleanup success audit persisted")
	assertSelfPasswordAuditSafe(t, f.db, password, memberPassword)
}
