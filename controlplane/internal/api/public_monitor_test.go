package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func publishedFixture(t *testing.T) (*sql.DB, *inventory.Store, *gin.Engine) {
	t.Helper()
	db := terminalTestDB(t)
	_, err := db.Exec(`
		INSERT INTO hosts(id,name,address) VALUES(1,'private asset','192.0.2.1'),(2,'hidden asset','192.0.2.2');
		INSERT INTO agents(id,host_id,credential_hash,last_seen_at) VALUES('agent-private',1,'fixture-a',now()),('agent-hidden',2,'fixture-b',now());
		UPDATE public_monitor_settings SET enabled=true;
		INSERT INTO public_monitor_nodes(host_id,public_key,public_name,position) VALUES(1,'fixture-public','First node',0);
		INSERT INTO agent_metric_latest(agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,uptime_seconds,details)
		VALUES('agent-private',now(),21,49,98,60,'{
			"system":{"os":"linux","hostname":"private-name"},
			"memory":{"total":"8192"},
			"load":{"load5":0.55,"load15":1.25},
			"disks":[{"total":"100","used":"70","mountpoint":"/private"},{"total":"300","used":"30"},{"used":"11","total":"10"}],
			"network_uplinks":{"bytes_sent":"400","send_rate":2}
		}'),
		      ('agent-hidden',now(),3,4,5,99,'{"network_uplinks":{"bytes_sent":"9000","send_rate":8}}');`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	inv := inventory.NewStore(db, ids)
	if err := inv.StartPublicMonitor(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inv.StopPublicMonitor)
	server := NewServer(inv, time.Hour, nil, nil, authz.AllowAll{}, false, 0, false).WithWebConsole(consoleFixture())
	engine := gin.New()
	server.Register(engine)
	return db, inv, engine
}

func TestPublicMonitorVisitorReadsWithoutDatabase(t *testing.T) {
	db, _, engine := publishedFixture(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The database is unavailable to the Panel for the entire visitor burst.
	endpoints := []struct {
		path   string
		status int
	}{
		{"/status", 200}, {"/status/fixture-public", 200}, {"/api/public/monitor", 200},
		{"/api/public/monitor/nodes/fixture-public", 200}, {"/api/public/monitor/nodes/agent-private", 404},
		{"/api/public/monitor/nodes/agent-hidden/history", 404}, {"/status/agent-hidden", 404},
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			for range 8 {
				for _, endpoint := range endpoints {
					reply := serveGet(engine, endpoint.path)
					if reply.Code != endpoint.status || !strings.Contains(reply.Header().Get("Cache-Control"), "no-store") {
						t.Errorf("%s returned %d, cache %q", endpoint.path, reply.Code, reply.Header().Get("Cache-Control"))
						return
					}
				}
			}
		})
	}
	group.Wait()
	response := serveGet(engine, "/api/public/monitor")
	var board struct {
		Nodes  []inventory.PublicNode
		Totals map[string]any
	}
	if err := json.Unmarshal(response.Body.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	if len(board.Nodes) != 1 || board.Nodes[0].Disk == nil || *board.Nodes[0].Disk != 25 ||
		board.Totals["bytes_sent"] != "400" || board.Totals["send_rate"] != float64(2) || board.Totals["recv_rate"] != nil {
		t.Fatalf("unexpected projection: %s", response.Body.String())
	}
	detail := serveGet(engine, "/api/public/monitor/nodes/fixture-public")
	var payload struct{ Node map[string]any }
	if err := json.Unmarshal(detail.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	facts := map[string]any{
		"system": "Linux", "load": []any{0.0, 0.55, 1.25},
		"memory_capacity": map[string]any{"used": "0", "total": "8192"},
		"disk_capacity":   map[string]any{"used": "100", "total": "400"},
	}
	for name, want := range facts {
		if !reflect.DeepEqual(payload.Node[name], want) || strings.Contains(response.Body.String(), `"`+name+`"`) {
			t.Errorf("detail-only field %s: got %v, want %v", name, payload.Node[name], want)
		}
	}
	for _, secret := range []string{"private", "192.0.2.", "hidden", "mountpoint", "hostname", "details", "agent_id", "host_id"} {
		if strings.Contains(response.Body.String(), secret) || strings.Contains(detail.Body.String(), secret) {
			t.Errorf("unexpected field or private value %q", secret)
		}
	}
}

func TestPublicMonitorDetailCommittedSamples(t *testing.T) {
	_, inv, engine := publishedFixture(t)
	publish := func(details *agentv1.HostDetails) map[string]any {
		t.Helper()
		before, _ := inv.PublicMonitorJSON("fixture-public")
		if err := inv.SaveMetrics(context.Background(), "agent-private", inventory.Metric{CPUUsage: 23, DiskUsage: 98, Details: details}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if data, _ := inv.PublicMonitorJSON("fixture-public"); string(data) != string(before) {
				var payload struct{ Node map[string]any }
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatal(err)
				}
				return payload.Node
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("committed sample never published")
		return nil
	}
	node := publish(&agentv1.HostDetails{
		System: &agentv1.SystemInfo{Os: "darwin"},
		Memory: &agentv1.MemoryStats{Used: 15, Total: 60},
		Disks:  []*agentv1.DiskStats{{Total: 1 << 63, Used: 1 << 62}, {Total: 1 << 63, Used: 1 << 62}, {Total: 1, Used: 10}},
		Load:   &agentv1.LoadStats{},
	})
	if node["system"] != "macOS" || node["disk"] != 50.0 || !reflect.DeepEqual(node["load"], []any{0.0, 0.0, 0.0}) ||
		!reflect.DeepEqual(node["disk_capacity"], map[string]any{"used": "9223372036854775808", "total": "18446744073709551616"}) ||
		!reflect.DeepEqual(node["memory_capacity"], map[string]any{"used": "15", "total": "60"}) {
		t.Fatalf("unexpected committed detail: %+v", node)
	}
	node = publish(&agentv1.HostDetails{
		System: &agentv1.SystemInfo{Os: "private-os", Hostname: "private-name"},
		Memory: &agentv1.MemoryStats{Used: 10, Total: 1},
		Disks:  []*agentv1.DiskStats{{Total: 0}, {Total: 1, Used: 2}},
	})
	for _, key := range []string{"system", "load", "memory_capacity", "disk_capacity", "disk"} {
		if _, exists := node[key]; exists {
			t.Errorf("missing current field %s survived: %v", key, node[key])
		}
	}
	inv.MonitorInventoryChanged()
	restored, _ := inv.PublicMonitorJSON("fixture-public")
	var startup struct{ Node map[string]any }
	if err := json.Unmarshal(restored, &startup); err != nil || !reflect.DeepEqual(startup.Node, node) {
		t.Fatalf("latest read differs from live sample: %s (%v)", restored, err)
	}
	history := serveGet(engine, "/api/public/monitor/nodes/fixture-public/history?hours=1")
	if history.Code != 200 || strings.Contains(history.Body.String(), "capacity") || strings.Contains(history.Body.String(), "load") {
		t.Fatalf("unexpected history: %s", history.Body.String())
	}
}

func TestPublicMonitorHistoryMountsAndRetention(t *testing.T) {
	db, inv, engine := publishedFixture(t)
	ctx := context.Background()
	// The first two samples share a bucket. An invalid reading breaks that
	// bucket's public disk; a genuinely empty filesystem is still zero.
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Hour)
	for _, sample := range []struct {
		delay int
		json  string
	}{
		{1, `{"disks":[{"total":"100","used":"85"}],"network_uplinks":{"send_rate":2}}`},
		{2, `{"disks":[{"total":"0","used":"8"}],"network_uplinks":{"send_rate":"NaN"}}`},
		{80, `{"disks":[{"total":"500"}]}`},
		{180, `{"disks":[{"total":"100","used":"70"},{"total":"300","used":"30"}],"network_uplinks":{"recv_rate":0}}`},
	} {
		var details agentv1.HostDetails
		if err := protojson.Unmarshal([]byte(sample.json), &details); err != nil {
			t.Fatal(err)
		}
		if err := inv.SaveMetrics(ctx, "agent-private", inventory.Metric{CPUUsage: 22, MemoryUsage: 55, DiskUsage: 98, UptimeSecs: 60, Details: &details}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE agent_metric_samples m SET sampled_at=$1 FROM agent_metric_latest l
WHERE m.agent_id='agent-private' AND l.agent_id=m.agent_id AND m.sampled_at=l.sampled_at`, base.Add(time.Duration(sample.delay)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(label string) {
		t.Helper()
		points, err := inv.PublicHistory(ctx, "fixture-public", base, base.Add(5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if len(points) != 3 {
			t.Fatalf("%s: got %d points", label, len(points))
		}
		if _, ok := points[0].Values["disk"]; ok {
			t.Fatalf("%s: missing disk was filled", label)
		}
		if value, ok := points[1].Values["disk"]; !ok || value != 0 {
			t.Fatalf("%s: missing real zero", label)
		}
		if len(points[0].Maximum) != 1 || points[0].Maximum["net_uplink_send"] != 2 || points[2].Values["disk"] != 25 || points[0].Values["net_uplink_send"] != 2 {
			t.Fatalf("%s: unexpected points %+v", label, points)
		}
		if value, ok := points[2].Values["net_uplink_recv"]; !ok || value != 0 {
			t.Fatalf("%s: missing zero uplink", label)
		}
		private, err := inv.History(ctx, 1, base, base.Add(5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range private {
			if p.Values["disk"] != 98 {
				t.Errorf("%s: private disk changed", label)
			}
			for _, key := range []string{"disk_mount", "partial_send", "partial_recv"} {
				if _, ok := p.Values[key]; ok {
					t.Errorf("private history leaked %s", key)
				}
			}
		}
	}
	check("raw")
	if err := inv.RetainHistory(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	check("rollup")
	_, err := db.Exec(`INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution,cpu_sum,cpu_min,cpu_max,cpu_count,
disk_sum,disk_min,disk_max,disk_count) VALUES('agent-private',$1,60,11,11,11,1,98,98,98,1)`, base.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := inv.PublicHistory(ctx, "fixture-public", base.Add(10*time.Minute), base.Add(12*time.Minute))
	if err != nil || len(legacy) != 1 {
		t.Fatalf("legacy read: %v, %d points", err, len(legacy))
	}
	if _, exists := legacy[0].Values["disk"]; exists {
		t.Fatal("legacy root disk was used as public disk")
	}
	if got := serveGet(engine, "/api/public/monitor/nodes/fixture-public/history?hours=721"); got.Code != http.StatusBadRequest {
		t.Errorf("unexpected window status %d", got.Code)
	}
}

func TestPublicMonitorWallpaperCache(t *testing.T) {
	f := newSelfPasswordFixture(t)
	admin, password, err := f.auth.CreateUserWithRole(t.Context(), "wallpaper-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, admin.Username, password, 200)
	_, err = f.db.Exec(`INSERT INTO public_monitor_wallpapers(slot,media_id,media_type,content)
		VALUES ('mobile','fixture','image/png',$1)`, appearanceHTTPPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	const preview = "/api/settings/public-monitor/wallpaper/fixture"
	const public = "/api/public/monitor/wallpaper/fixture"
	f.request(t, "GET", preview, nil, nil, "", 401)
	checkPrivateWallpaperCache(t, f, preview, cookie)
	response, _ := f.request(t, "GET", public, nil, nil, "", 404)
	if !strings.Contains(response.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("disabled publication must not be cached")
	}
	if _, err := f.db.Exec("UPDATE public_monitor_settings SET enabled=true"); err != nil {
		t.Fatal(err)
	}
	response, _ = f.request(t, "GET", public, nil, nil, "", 200)
	if response.Header.Get("Cache-Control") != "private, max-age=86400, immutable" || strings.Contains(response.Header.Get("Vary"), "Cookie") {
		t.Fatal("public wallpaper must be reusable independently of login")
	}
	if _, err := f.db.Exec("UPDATE public_monitor_settings SET enabled=false"); err != nil {
		t.Fatal(err)
	}
	_, headers := appearanceHTTPRequest(t, f, "GET", public, nil, "", nil, "*", "", 404)
	if !strings.Contains(headers.Get("Cache-Control"), "no-store") {
		t.Fatal("closing the public monitor must stop serving its wallpaper")
	}
}
