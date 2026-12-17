package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

type inventoryDockerHub struct {
	response dockermanagement.Response
	request  dockermanagement.Request
	calls    atomic.Int32
	block    bool
	updating bool
}

func (h *inventoryDockerHub) Updating(string) bool           { return h.updating }
func (h *inventoryDockerHub) SupportsDockerRead(string) bool { return true }
func (h *inventoryDockerHub) OpenDocker(ctx context.Context, _ string) (net.Conn, error) {
	h.calls.Add(1)
	left, right := net.Pipe()
	go func() {
		defer right.Close()
		_ = json.NewDecoder(right).Decode(&h.request)
		if h.block {
			<-ctx.Done()
			return
		}
		_ = json.NewEncoder(right).Encode(h.response)
		var ack [1]byte
		_, _ = right.Read(ack[:])
	}()
	return left, nil
}

func TestAIInventoryPermissionsFreshnessAndBounds(t *testing.T) {
	f, _, host, api := newRDPFixture(t)
	ctx := context.Background()
	admin, _, _ := f.auth.CreateUserWithRole(ctx, "inventory-admin", "admin")
	member, password, _ := f.auth.CreateUser(ctx, "inventory-member")
	denied, _, _ := f.auth.CreateUser(ctx, "inventory-denied")
	cookie := f.login(t, member.Username, password, 200)
	grant := authz.Grant{HostID: host}
	if err := f.access.SetHostGrant(ctx, admin, member.ID, grant, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash,last_seen_at) VALUES('inventory-agent',$1,'fixture',now())`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE hosts SET smart_enabled=true WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	hub := &inventoryDockerHub{response: dockermanagement.Response{Done: true, SampledAt: time.Now().UTC().Format(time.RFC3339Nano)}}
	for i := 0; i < 60; i++ {
		hub.response.Containers = append(hub.response.Containers, dockermanagement.Container{ID: fmt.Sprintf("%064x", i+1), Name: strings.Repeat("名", 300), Image: "private-image-secret", State: "running", Health: "healthy"})
	}
	reads := operation.NewReadService(f.access, f.auth, nil).WithDocker(api.inventory, hub)
	registry := aitools.New(api.inventory, f.access, nil, reads, time.Minute)
	call := func(actor *auth.User, name, arguments string) (aitools.Outcome, error) {
		return registry.Execute(ctx, actor, aitools.Call{Name: name, Arguments: json.RawMessage(arguments), SessionToken: cookie.Value})
	}
	args := fmt.Sprintf(`{"host_id":"%d"}`, host)
	if _, err := call(member, "asset_docker_read", args); !errors.Is(err, aitools.ErrContextRevoked) || hub.calls.Load() != 0 {
		t.Fatal("asset view incorrectly granted Docker access", err)
	}
	grant.DockerView = true
	if err := f.access.SetHostGrant(ctx, admin, member.ID, grant, true); err != nil {
		t.Fatal(err)
	}
	if _, err := call(denied, "asset_docker_read", args); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("cross-user access", err)
	}
	if _, err := call(member, "asset_docker_read", `{"host_id":"987654321"}`); !errors.Is(err, aitools.ErrContextRevoked) || hub.calls.Load() != 0 {
		t.Fatal("cross-asset access", err)
	}
	hub.updating = true
	blocked, err := call(member, "asset_docker_read", args)
	if err != nil || !strings.Contains(string(blocked.Data), `"agent_updating"`) || hub.calls.Load() != 0 {
		t.Fatalf("Docker during upgrade: %s %v", blocked.Data, err)
	}
	hub.updating = false
	before, err := call(member, "list_assets_inventory", `{}`)
	if err != nil || strings.Contains(string(before.Data), strings.Repeat("名", 3)) || !strings.Contains(string(before.Data), `"known_count":null`) || hub.calls.Load() != 0 {
		t.Fatal("asset summary queried Engine or invented counts", err)
	}
	out, err := call(member, "asset_docker_read", args)
	if err != nil || len(out.Data) > aitools.MaxResultBytes || !strings.Contains(string(out.Data), `"next_offset":25`) || strings.Contains(string(out.Data), "private-image-secret") || hub.request.Operation != "query" {
		t.Fatal("bounded Docker projection", err)
	}
	if err := registry.Check(ctx, member, out.Refs); err != nil {
		t.Fatal(err)
	}
	countBeforeSummary := hub.calls.Load()
	summary, err := call(member, "list_assets_inventory", `{}`)
	if err != nil || !strings.Contains(string(summary.Data), `"known_count":60`) || hub.calls.Load() != countBeforeSummary {
		t.Fatal("cached overview contacted Engine or lost count", err)
	}
	hub.response.SampledAt = time.Now().Add(-45 * time.Second).UTC().Format(time.RFC3339Nano)
	out, err = call(member, "asset_docker_read", args)
	if err != nil || !strings.Contains(string(out.Data), `"stale":true`) {
		t.Fatal("expired successful sample incorrectly marked fresh", err)
	}
	hub.response.SampledAt = time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := call(member, "asset_docker_read", fmt.Sprintf(`{"host_id":"%d","operation":"stop"}`, host)); !errors.Is(err, aitools.ErrInvalid) {
		t.Fatal("model supplied a mutation operation", err)
	}
	grant.DockerView = false
	_ = f.access.SetHostGrant(ctx, admin, member.ID, grant, true)
	if err := registry.Check(ctx, member, out.Refs); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("persisted Docker context survived permission revocation")
	}
	grant.DockerView = true
	_ = f.access.SetHostGrant(ctx, admin, member.ID, grant, true)
	id := strings.Repeat("b", 64)
	value := "9007199254740993"
	at, expires := time.Now().UTC(), time.Now().UTC().Add(time.Hour)
	snapshot := diskhealth.Snapshot{Status: "ok", Backend: "private-backend", SampledAt: at, PolicyRevision: 1, Disks: []diskhealth.Disk{{ID: id, IdentityQuality: "serial_hash", Status: "ok", Health: "healthy", Serial: "private-serial", Path: "/private-path", SampledAt: &at, ExpiresAt: &expires, TemperatureAt: &at, TemperatureExpiresAt: &expires, Metrics: map[string]diskhealth.Value{"media_errors": {Value: &value, Status: "ok", Unit: "private-unit", Source: "private-source"}}, SelfTest: diskhealth.SelfTest{Result: "private-result"}}}}
	raw, _ := json.Marshal(snapshot)
	if err := api.inventory.SaveSmart(ctx, "inventory-agent", raw); err != nil {
		t.Fatal(err)
	}
	count := hub.calls.Load()
	out, err = call(member, "asset_smart_read", args)
	if err != nil || !strings.Contains(string(out.Data), value) || strings.Contains(string(out.Data), "private-") || count != hub.calls.Load() {
		t.Fatal("SMART projection or hardware isolation", err)
	}
	if _, err := call(denied, "asset_smart_read", args); !errors.Is(err, aitools.ErrContextRevoked) {
		t.Fatal("SMART ACL", err)
	}
	if _, err := call(member, "asset_smart_history", fmt.Sprintf(`{"host_id":"%d","device_id":"%s","minutes":60}`, host, strings.Repeat("c", 64))); err != nil {
		t.Fatal("missing history", err)
	}
	if _, err := f.db.Exec(`UPDATE agents SET last_seen_at=now()-interval '1 day' WHERE id='inventory-agent'`); err != nil {
		t.Fatal(err)
	}
	out, err = call(member, "asset_smart_read", args)
	if err != nil || !strings.Contains(string(out.Data), `"stale":true`) || !strings.Contains(string(out.Data), `"agent_online":false`) {
		t.Fatal("offline cache freshness", err)
	}
	out, err = call(member, "asset_docker_read", args)
	if err != nil || !strings.Contains(string(out.Data), `"known_count":null`) || hub.calls.Load() != count {
		t.Fatal("offline query invented empty Engine", err)
	}
	_, _ = f.db.Exec(`UPDATE agents SET last_seen_at=now() WHERE id='inventory-agent'`)
	hub.block = true
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = registry.Execute(short, member, aitools.Call{Name: "asset_docker_read", Arguments: json.RawMessage(args), SessionToken: cookie.Value})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("timeout lost", err)
	}
}
