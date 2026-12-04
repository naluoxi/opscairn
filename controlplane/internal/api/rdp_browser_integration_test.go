package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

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
)

// This opt-in process serves the actual API to an external browser. Its control
// files exist only in a disposable client container, not in production routes.
func TestRDPRealBrowserFixture(t *testing.T) {
	if os.Getenv("OPSCAIRN_RDP_REAL_BROWSER") != "1" {
		t.Skip("requires approved real Windows target and isolated storage/DB")
	}
	var secret struct {
		Password string `json:"password"`
	}
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil || json.Unmarshal(body, &secret) != nil || secret.Password == "" {
		t.Fatal("private credential unavailable")
	}
	clear(body)
	f, vault, host, api := newRDPFixture(t, guacamole.DaemonAddress, "127.0.0.1:18081")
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
	api.WithPersonalSpace(space).
		WithSettings(systemsettings.New(f.db, f.auth).WithPersonalSpaceDefault(10 << 30)).
		WithSSH(sshaccess.NewService(f.db, f.ids, vault, f.access, f.auth)).
		WithDatabase(dbworkspace.New(f.db, f.ids, vault, f.access, f.auth))
	ctx := context.Background()
	admin, adminPassword, err := f.auth.CreateUserWithRole(ctx, "rdp-browser-admin", "admin")
	if err != nil {
		t.Fatal("fixture admin unavailable")
	}
	target := authz.RDPTarget{Address: "127.0.0.1", Port: 13389, Username: "ATRI", Domain: "ATRI-4060PC", CertificateSHA256: "4ed84b915bcc7f41b1c6aebb2c98c6b6b5c7d46ca58531d218ac463e9fbd18a9"}
	encrypted := vault.Seal(rdpPasswordAAD(host, target), []byte(secret.Password))
	secret.Password = ""
	if err := f.access.SetRDPTarget(ctx, admin, host, &target, encrypted); err != nil {
		t.Fatal("fixture target unavailable")
	}
	if _, err := f.db.Exec("UPDATE hosts SET name='ATRI RDP 实机验收' WHERE id=$1", host); err != nil {
		t.Fatal(err)
	}
	type login struct {
		Username string `json:"username"`
		Password string `json:"password"`
		UserID   string `json:"user_id"`
	}
	receipt := map[string]any{"api": "http://127.0.0.1:18081", "host_id": fmt.Sprint(host), "real_windows": true, "admin": login{admin.Username, adminPassword, fmt.Sprint(admin.ID)}}
	users := make(map[string]*auth.User)
	for _, side := range []string{"a", "b"} {
		user, password, err := f.auth.CreateUser(ctx, "rdp-browser-"+side)
		if err != nil {
			t.Fatal("fixture user unavailable")
		}
		users[side] = user
		if err := f.access.SetHostGrant(ctx, admin, user.ID, authz.Grant{HostID: host, RDPDesktop: true}, true); err != nil {
			t.Fatal("fixture grant failed")
		}
		if side == "a" {
			key := "u" + fmt.Sprint(user.ID)
			if _, err := owner.EnsureSpace(ctx, key, 10<<30); err != nil {
				t.Fatal("fixture Panel storage unavailable")
			}
			value := "synthetic-browser-owner-" + side
			if _, err := owner.Upload(ctx, key, "/only-user-"+side+".txt", false, int64(len(value)), strings.NewReader(value)); err != nil {
				t.Fatal("fixture file unavailable")
			}
		}
		receipt[side] = login{user.Username, password, fmt.Sprint(user.ID)}
	}
	data, _ := json.Marshal(receipt)
	if err := os.WriteFile("/tmp/browser-private.json", data, 0600); err != nil {
		t.Fatal(err)
	}
	clear(data)
	t.Log("real Windows browser fixture ready")
	for deadline := time.Now().Add(70 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		data, err := os.ReadFile("/tmp/control.json")
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal("fixture control unavailable")
		}
		_ = os.Remove("/tmp/control.json")
		var command struct {
			Action string `json:"action"`
			Side   string `json:"side"`
		}
		if json.Unmarshal(data, &command) != nil {
			t.Fatal("invalid fixture control")
		}
		switch command.Action {
		case "stop":
			assertSelfPasswordAuditSafe(t, f.db, adminPassword)
			return
		case "revoke", "grant":
			user := users[command.Side]
			if user == nil {
				t.Fatal("invalid fixture user")
			}
			enabled := command.Action == "grant"
			if err := f.access.SetHostGrant(ctx, admin, user.ID, authz.Grant{HostID: host, RDPDesktop: enabled}, true); err != nil {
				t.Fatal("fixture grant control failed")
			}
		case "bad-certificate", "restore-certificate":
			copy := target
			if command.Action == "bad-certificate" {
				copy.CertificateSHA256 = strings.Repeat("ab", 32)
			}
			if err := f.access.SetRDPTarget(ctx, admin, host, &copy, encrypted); err != nil {
				t.Fatal("fixture certificate control failed")
			}
		default:
			t.Fatal("invalid fixture control action")
		}
		if err := os.WriteFile("/tmp/control-done", []byte(command.Action), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("real browser fixture timed out")
}
