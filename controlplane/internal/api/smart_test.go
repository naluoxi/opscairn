package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func TestSmartCurrentAuthorizationAndStorage(t *testing.T) {
	f, _, host, api := newRDPFixture(t)
	ctx := context.Background()
	admin, password, _ := f.auth.CreateUserWithRole(ctx, "smart-test-admin", "admin")
	member, memberPassword, _ := f.auth.CreateUser(ctx, "smart-test-member")
	denied, deniedPassword, _ := f.auth.CreateUser(ctx, "smart-test-denied")
	_ = password
	memberCookie := f.login(t, member.Username, memberPassword, 200)
	deniedCookie := f.login(t, denied.Username, deniedPassword, 200)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	agentID := "smart-test-agent"
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES($1,$2,'synthetic-smart-credential-hash')`, agentID, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE hosts SET smart_enabled=TRUE WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	zero := "0"
	snapshot := diskhealth.Snapshot{Status: "ok", Backend: "/usr/sbin/smartctl", SampledAt: time.Now(), PolicyRevision: 1, Disks: []diskhealth.Disk{{ID: strings.Repeat("a", 64), Health: "healthy", Status: "ok", Metrics: map[string]diskhealth.Value{"media_errors": {Value: &zero, Status: "ok"}}}}}
	data, _ := json.Marshal(snapshot)
	if err := api.inventory.SaveSmart(ctx, agentID, data); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/hosts/%d/smart", host)
	f.request(t, "GET", path, nil, deniedCookie, "", 403)
	_, body := f.request(t, "GET", path, nil, memberCookie, "", 200)
	if !strings.Contains(string(body), `"value":"0"`) {
		t.Fatal("real zero was lost or coerced")
	}
	f.request(t, "GET", path+"/"+strings.Repeat("b", 64)+"/raw", nil, memberCookie, "", 404)
	f.request(t, "GET", path+"/"+strings.Repeat("a", 64)+"/raw", nil, deniedCookie, "", 403)
	f.request(t, "GET", path+"/"+strings.Repeat("a", 64)+"/raw", nil, memberCookie, "", 503)
	var auditPairs int
	if err := f.db.QueryRow(`SELECT count(DISTINCT detail->>'outcome') FROM audit_logs
        WHERE action='smart.raw.read' AND detail ? 'operation_id' GROUP BY detail->>'operation_id'`).Scan(&auditPairs); err != nil || auditPairs != 2 {
		t.Fatal("SMART raw read failure lost its request audit", err)
	}
	if err := api.inventory.SaveSmart(ctx, agentID, []byte(`{}`)); err == nil {
		t.Fatal("malformed collection status overwrote latest")
	}
	snapshot.Status = "partial"
	data, _ = json.Marshal(snapshot)
	if err := api.inventory.SaveSmart(ctx, agentID, data); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM agent_disk_health_latest WHERE agent_id=$1`, agentID).Scan(&count); err != nil || count != 1 {
		t.Fatal("current phase unexpectedly stored history", err)
	}
	if _, err := f.db.Exec(`UPDATE agents SET revoked_at=now() WHERE id=$1`, agentID); err != nil {
		t.Fatal(err)
	}
	_, body = f.request(t, "GET", path, nil, memberCookie, "", 200)
	if strings.Contains(string(body), `"healthy"`) {
		t.Fatal("revoked Agent leaked old SMART state")
	}
}

func TestSmartAssetSwitchRejectsRawAndStaleUploads(t *testing.T) {
	f, _, host, api := newRDPFixture(t)
	ctx := context.Background()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "smart-switch-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, admin.Username, password, 200)
	agentID := "smart-switch-agent"
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES($1,$2,'synthetic-smart-switch-hash')`, agentID, host); err != nil {
		t.Fatal(err)
	}
	snapshot := diskhealth.Snapshot{Status: "ok", PolicyRevision: 1, Disks: []diskhealth.Disk{}}
	data, _ := json.Marshal(snapshot)
	if err := api.inventory.SaveSmart(ctx, agentID, data); err != nil {
		t.Fatal(err)
	}
	var count int
	_ = f.db.QueryRow(`SELECT count(*) FROM agent_disk_health_latest WHERE agent_id=$1`, agentID).Scan(&count)
	if count != 0 {
		t.Fatal("disabled asset persisted upload")
	}
	path := fmt.Sprintf("/api/hosts/%d", host)
	f.request(t, "GET", path+"/smart/"+strings.Repeat("a", 64)+"/raw", nil, cookie, "", 409)
	f.request(t, "PUT", path, []byte(`{"name":"smart switch","smart_enabled":true}`), cookie, f.server.URL, 200)
	enabled, revision, err := api.inventory.SmartPolicy(ctx, agentID)
	if err != nil || !enabled || revision != 2 {
		t.Fatal("enable did not persist version", err, revision)
	}
	snapshot.PolicyRevision = revision
	data, _ = json.Marshal(snapshot)
	if err := api.inventory.SaveSmart(ctx, agentID, data); err != nil {
		t.Fatal(err)
	}
	f.request(t, "PUT", path, []byte(`{"name":"smart switch","smart_enabled":false}`), cookie, f.server.URL, 200)
	enabled, revision, err = api.inventory.SmartPolicy(ctx, agentID)
	if err != nil || enabled || revision != 3 {
		t.Fatal("disable did not persist version")
	}
	f.request(t, "GET", path+"/smart/"+strings.Repeat("a", 64)+"/raw", nil, cookie, "", 409)
	if err := api.inventory.SaveSmart(ctx, agentID, data); err != nil {
		t.Fatal(err)
	}
	var saved []byte
	if err := f.db.QueryRow(`SELECT snapshot FROM agent_disk_health_latest WHERE agent_id=$1`, agentID).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var previous diskhealth.Snapshot
	_ = json.Unmarshal(saved, &previous)
	if previous.PolicyRevision != 2 {
		t.Fatal("old result changed saved snapshot")
	}
}
