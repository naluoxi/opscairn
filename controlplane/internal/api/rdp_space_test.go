package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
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

func TestRDPAutomaticSpaceFallbackIsFailClosed(t *testing.T) {
	for _, test := range []struct {
		name     string
		storage  rdpTestStorage
		fallback bool
	}{
		{name: "disabled", fallback: true},
		{name: "storage-unavailable", storage: rdpTestStorage{statsErr: spaceowner.ErrStorageUnavailable}, fallback: true},
		{name: "drive-unavailable", storage: rdpTestStorage{driveErr: spaceowner.ErrStorageUnavailable}, fallback: true},
		{name: "invalid-directory", storage: rdpTestStorage{driveErr: spaceowner.ErrInvalid}},
		{name: "denied", storage: rdpTestStorage{driveErr: authz.ErrDenied}},
		{name: "unknown", storage: rdpTestStorage{statsErr: errors.New("unknown local storage error")}},
		{name: "database-error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire := newRDPWireFixture(t)
			f, vault, host, api := newRDPFixture(t, wire.address)
			ctx := context.Background()
			actor, password, err := f.auth.CreateUserWithRole(ctx, "rdp-space-admin", "admin")
			if err != nil {
				t.Fatal(err)
			}
			cookie := f.login(t, actor.Username, password, 200)
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			tlsConfig, certificatePin := rdpTestIdentity(t)
			go func() {
				for {
					c, e := listener.Accept()
					if e != nil {
						return
					}
					go serveRDPCertificate(c, tlsConfig)
				}
			}()
			target := authz.RDPTarget{Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "test-account", CertificateSHA256: certificatePin}
			if err := f.access.SetRDPTarget(ctx, actor, host, &target, vault.Seal(rdpPasswordAAD(host, target), []byte("synthetic-rdp-only-password"))); err != nil {
				t.Fatal(err)
			}
			if test.name != "disabled" {
				api.WithPersonalSpace(personalspace.New(f.db, test.storage, nil, f.auth, f.access, inventory.NewStore(f.db, f.ids), config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 10 << 30}, 1))
			}
			if test.name == "database-error" {
				if _, err := f.db.Exec("ALTER TABLE personal_spaces RENAME TO personal_spaces_unavailable"); err != nil {
					t.Fatal(err)
				}
			}
			deadline, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			ws, _, err := websocket.Dial(deadline, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/ws/rdp/"+fmt.Sprint(host), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {f.server.URL}, "Cookie": {cookie.String()}}})
			if err != nil {
				t.Fatal("authorized transport admission failed")
			}
			defer ws.CloseNow()
			reader := guacamole.NewReader(websocket.NetConn(deadline, ws, websocket.MessageText))
			in, err := reader.Read()
			if err != nil {
				t.Fatal("missing startup result")
			}
			if test.fallback {
				if in[0] != "" {
					t.Fatal("known storage failure blocked desktop")
				}
				status, err := reader.Read()
				if err != nil || len(status) != 2 || status[0] != "opscairn-space-status" || status[1] != "unavailable" {
					t.Fatal("missing explicit unmapped notice")
				}
				wire.mu.Lock()
				path, connected := wire.drives[1]
				wire.mu.Unlock()
				if !connected || path != "" {
					t.Fatal("fallback did not connect without a personal drive")
				}
			} else {
				if in[0] != "error" {
					t.Fatal("security or unknown error incorrectly downgraded")
				}
				wire.mu.Lock()
				opened := len(wire.active)
				wire.mu.Unlock()
				if opened != 0 {
					t.Fatal("invalid space reached guacd")
				}
			}
		})
	}
}
