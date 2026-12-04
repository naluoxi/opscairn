package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/alertnotify"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

// Local synthetic observations exercise the real API/UI without creating disk
// faults or installing an Agent on any user device. No auth bypass is enabled.
func TestSmartHistoryBrowserFixture(t *testing.T) {
	out := os.Getenv("OPSCAIRN_SMART_HISTORY_FIXTURE")
	if out == "" {
		t.Skip("opt-in local browser fixture")
	}
	f, vault, host, api := newRDPFixture(t)
	ctx := context.Background()
	alerts := monitoralerts.NewService(f.db, f.ids, f.access, f.auth, nil)
	api.WithMonitoringAlerts(alerts, alertnotify.New(f.db, vault, f.auth, f.ids)).WithSettings(systemsettings.New(f.db, f.auth))
	admin, password, err := f.auth.CreateUserWithRole(ctx, "smart-history-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, err := f.auth.CreateUser(ctx, "smart-history-member")
	if err != nil {
		t.Fatal(err)
	}
	denied, deniedPassword, err := f.auth.CreateUser(ctx, "smart-history-denied")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE hosts SET name='SMART 历史验收',smart_enabled=true WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash,last_seen_at) VALUES('smart-history-agent',$1,'unused',clock_timestamp())`, host); err != nil {
		t.Fatal(err)
	}
	device := strings.Repeat("a", 64)
	store := inventory.NewStore(f.db, f.ids)
	for i := 0; i < 16; i++ {
		at := time.Now().Add(time.Duration(-300+i*15) * time.Second)
		expires := at.Add(time.Hour)
		temp := fmt.Sprint(48 + i)
		counter := fmt.Sprint(1844674407370955161 + i)
		metrics := map[string]diskhealth.Value{
			"temperature":     {Value: &temp, Status: "ok", Unit: "°C"},
			"media_errors":    {Value: &counter, Status: "ok", Unit: "count"},
			"remaining_life":  {Value: strPtr("18"), Status: "ok", Unit: "%"},
			"available_spare": {Value: strPtr("9"), Status: "ok", Unit: "%"},
		}
		d := diskhealth.Disk{
			ID:                   device,
			IdentityQuality:      "serial",
			Path:                 "/dev/nvme0",
			Model:                "Synthetic NVMe",
			Serial:               "synthetic-not-history",
			Protocol:             "NVMe",
			Media:                "nvme",
			Status:               "ok",
			Health:               "healthy",
			FullHealth:           "healthy",
			TemperatureStatus:    "ok",
			SampledAt:            &at,
			TemperatureAt:        &at,
			ExpiresAt:            &expires,
			TemperatureExpiresAt: &expires,
			Metrics:              metrics,
			FullMetrics:          metrics,
			SelfTest:             diskhealth.SelfTest{Status: "ok", Outcome: "passed"},
		}
		snapshot := diskhealth.Snapshot{PolicyRevision: 1, SamplingVersion: strings.Repeat("b", 64), Status: "ok", SampledAt: at, Disks: []diskhealth.Disk{d}}
		raw, _ := json.Marshal(snapshot)
		if err := store.SaveSmart(ctx, "smart-history-agent", raw); err != nil {
			t.Fatal(err)
		}
	}
	// Spread receipt times deterministically for visual QA; production timestamps
	// are database clocks and cannot be supplied by an uploader.
	if _, err := f.db.Exec(`UPDATE disk_health_samples SET received_at=observed_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := alerts.UpdateRule(ctx, admin, monitoralerts.RuleInput{Kind: monitoralerts.SmartTemperature, Version: 1, Enabled: true, Threshold: 60, RecoveryThreshold: 55}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE monitor_alert_rules SET updated_at=now()-interval '1 hour' WHERE kind='smart_temperature'`); err != nil {
		t.Fatal(err)
	}
	if err := alerts.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	receipt := map[string]any{
		"api":             f.server.URL,
		"host_id":         fmt.Sprint(host),
		"device_id":       device,
		"username":        admin.Username,
		"password":        password,
		"member_username": member.Username,
		"member_password": memberPassword,
		"denied_username": denied.Username,
		"denied_password": deniedPassword,
	}
	raw, _ := json.Marshal(receipt)
	if err := os.WriteFile(out, raw, 0600); err != nil {
		t.Fatal("cannot write private receipt")
	}
	clear(raw)
	t.Log("isolated SMART history browser fixture ready")
	for i := 0; i < 1800; i++ {
		if _, err := os.Stat(out + ".stop"); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("browser fixture timed out")
}

func strPtr(s string) *string { return &s }

func TestSmartFullHistoryPagination(t *testing.T) {
	f, _, host, _ := newRDPFixture(t)
	admin, _, err := f.auth.CreateUserWithRole(t.Context(), "smart-pages-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, password, err := f.auth.CreateUser(t.Context(), "smart-pages-member")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, member.Username, password, 200)
	nvme, sata := seedSmartTemperature(t, f.db, host, time.Now().UTC())
	// Put a tie across the first cursor and a full-sampling gap in the first
	// mixed page. The fixture already includes temperature-only gaps.
	if _, err := f.db.Exec(`UPDATE disk_health_samples SET received_at=(SELECT received_at FROM disk_health_samples WHERE id=21440) WHERE id=21400;
UPDATE disk_health_samples SET family='gap', disk=jsonb_set(disk,'{family}','"gap"') WHERE id=12629`); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/hosts/%d/smart", host)
	path := base + "/" + nvme + "/history?limit=30&family=full"
	f.request(t, "GET", path, nil, nil, "", 401)
	f.request(t, "GET", path, nil, cookie, "", 403)
	if err := f.access.SetHostGrant(t.Context(), admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	readPage := func(path string) (inventory.SmartHistoryPage, string) {
		t.Helper()
		response, body := f.request(t, "GET", path, nil, cookie, "", 200)
		if response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("SMART history was cacheable")
		}
		var page inventory.SmartHistoryPage
		if err := json.Unmarshal(body, &page); err != nil || page.Items == nil {
			t.Fatalf("invalid history page: %v", err)
		}
		return page, string(body)
	}
	first, _ := readPage(path)
	if len(first.Items) != 30 || first.Next == "" {
		t.Fatalf("first page had %d rows, next=%t", len(first.Items), first.Next != "")
	}
	secondURL := path + "&cursor=" + url.QueryEscape(first.Next)
	second, response := readPage(secondURL)
	if _, retry := readPage(secondURL); response != retry {
		t.Fatal("retry changed the cursor result")
	}
	if len(second.Items) != 30 || second.Next == "" || !first.Items[29].ReceivedAt.Equal(second.Items[0].ReceivedAt) {
		t.Fatal("second page lost the timestamp tie at the boundary")
	}
	last, _ := readPage(path + "&cursor=" + url.QueryEscape(second.Next))
	if len(last.Items) != 6 || last.Next != "" {
		t.Fatalf("last page had %d rows, next=%t", len(last.Items), last.Next != "")
	}
	for i, item := range append(append(first.Items, second.Items...), last.Items...) {
		if item.Family != "full" || int(item.ID) != 22600-i*40 {
			t.Fatalf("row %d: got %s/%v; expected full/%d", i, item.Family, item.ID, 22600-i*40)
		}
	}
	if sparse, _ := readPage(base + "/" + sata + "/history?limit=30&family=full"); len(sparse.Items) != 1 || sparse.Next != "" {
		t.Fatal("sparse history did not end after its only snapshot")
	}
	if empty, _ := readPage(base + "/" + strings.Repeat("c", 64) + "/history?limit=30&family=full"); len(empty.Items) != 0 || empty.Next != "" {
		t.Fatal("empty history returned items or another cursor")
	}
	mixed, _ := readPage(base + "/" + nvme + "/history?limit=60")
	families := make(map[string]bool)
	for _, item := range mixed.Items {
		families[item.Family] = true
	}
	if !families["full"] || !families["temperature"] || !families["gap"] {
		t.Fatalf("default history lost its mixed records: %v", families)
	}
	f.request(t, "GET", base+"/"+nvme+"/history?family=unknown", nil, cookie, "", 400)
	f.request(t, "GET", path+"&cursor=invalid", nil, cookie, "", 400)
	if err := f.access.SetHostGrant(t.Context(), admin, member.ID, authz.Grant{HostID: host}, false); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", secondURL, nil, cookie, "", 403)
}

func TestSmartHistoryHTTPCurrentGrantAndBoundaries(t *testing.T) {
	f, _, host, api := newRDPFixture(t)
	ctx := context.Background()
	admin, _, err := f.auth.CreateUserWithRole(ctx, "smart-history-http-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, password, err := f.auth.CreateUser(ctx, "smart-history-http-reader")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, member.Username, password, 200)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE hosts SET smart_enabled=true WHERE id=$1;`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES('smart-http-history-agent',$1,'unused')`, host); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute)
	expires := time.Now().Add(time.Hour)
	temp := "42"
	d := diskhealth.Disk{
		ID:                   strings.Repeat("a", 64),
		IdentityQuality:      "serial",
		Status:               "ok",
		Health:               "healthy",
		FullHealth:           "healthy",
		TemperatureStatus:    "ok",
		SampledAt:            &at,
		ExpiresAt:            &expires,
		TemperatureAt:        &at,
		TemperatureExpiresAt: &expires,
		Serial:               "private-history-serial",
		Model:                "private-model",
		Path:                 "/dev/private",
		Metrics:              map[string]diskhealth.Value{"temperature": {Value: &temp, Status: "ok"}},
	}
	raw, _ := json.Marshal(diskhealth.Snapshot{PolicyRevision: 1, Status: "ok", SampledAt: at, Disks: []diskhealth.Disk{d}})
	if err := api.inventory.SaveSmart(ctx, "smart-http-history-agent", raw); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/hosts/%d/smart", host)
	f.request(t, "GET", base+"/devices", nil, cookie, "", 200)
	_, body := f.request(t, "GET", base+"/"+d.ID+"/history", nil, cookie, "", 200)
	for _, secret := range []string{d.Serial, d.Model, d.Path} {
		if strings.Contains(string(body), secret) {
			t.Fatal("history leaked device metadata")
		}
	}
	f.request(t, "GET", base+"/invalid/history", nil, cookie, "", 400)
	f.request(t, "GET", base+"/"+d.ID+"/history?limit=201", nil, cookie, "", 400)
	f.request(t, "GET", base+"/"+d.ID+"/history?cursor=invalid", nil, cookie, "", 400)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, false); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", base+"/devices", nil, cookie, "", 403)
	f.request(t, "GET", base+"/"+d.ID+"/history", nil, cookie, "", 403)
}
