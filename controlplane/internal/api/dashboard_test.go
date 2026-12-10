package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func TestDashboardTrafficAndStoragePermissions(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := t.Context()
	admin, adminPassword, err := f.auth.CreateUserWithRole(ctx, "dashboard-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, readerPassword, err := f.auth.CreateUser(ctx, "dashboard-reader")
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := f.login(t, admin.Username, adminPassword, 200)
	readerCookie := f.login(t, reader.Username, readerPassword, 200)
	if _, err := f.db.Exec(`
INSERT INTO hosts(id,name) VALUES(8101,'Visible'),(8102,'Hidden'),(8103,'Missing');
INSERT INTO agents(id,host_id,credential_hash) VALUES('visible',8101,'v'),('hidden',8102,'h'),('missing',8103,'m')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,8101),($1,8103)", reader.ID); err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Truncate(15 * time.Minute)
	at := end.Add(-5 * time.Minute)
	if _, err := f.db.Exec(`
INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,net_uplink_send,net_uplink_recv,net_sent_bytes,net_received_bytes,net_interval_start) VALUES
  (1,'visible',$1::timestamptz,1,1,1,10,20,20,40,$1::timestamptz-interval '2 seconds'),
  (2,'visible',$1::timestamptz-interval '4 seconds',1,1,1,14,22,28,44,$1::timestamptz-interval '6 seconds'),
  (3,'hidden',$1,1,1,1,99,100,9000,12000,$1::timestamptz-interval '2 seconds'),
  (4,'missing',$1,1,1,1,NULL,NULL,NULL,NULL,NULL)
`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`
INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution,cpu_count,net_uplink_send_sum,net_uplink_recv_sum,net_uplink_send_count,net_uplink_recv_count,net_sent_bytes,net_received_bytes,net_observation_count,net_interval_start)
VALUES('visible',$1,60,1,8,16,1,1,16,32,1,$1::timestamptz)
`, end.Add(-20*time.Hour)); err != nil {
		t.Fatal(err)
	}
	path := "/api/dashboard/traffic"
	f.request(t, http.MethodGet, path, nil, nil, "", http.StatusUnauthorized)
	read := func(cookie *http.Cookie) inventory.DashboardTraffic {
		t.Helper()
		res, body := f.request(t, http.MethodGet, path, nil, cookie, "", http.StatusOK)
		var result inventory.DashboardTraffic
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		if res.Header.Get("Cache-Control") != "private, no-store" || result.End.Sub(result.Start) != 24*time.Hour {
			t.Fatalf("unexpected window/header: %+v %s", result.End, res.Header.Get("Cache-Control"))
		}
		return result
	}
	shared := read(adminCookie) // Warm the per-host cache with hidden traffic.
	if len(shared.Ranking) != 2 || shared.Ranking[0].HostID != 8102 || shared.Points[len(shared.Points)-1].Values["net_uplink_send"] != 111 {
		t.Fatalf("wrong administrator aggregate: %+v", shared)
	}
	restricted := read(readerCookie)
	if len(restricted.Ranking) != 1 || restricted.Ranking[0].HostID != 8101 ||
		restricted.Ranking[0].Sent != "64" || restricted.Ranking[0].Received != "116" {
		t.Fatalf("wrong reader ranking: %+v", restricted.Ranking)
	}
	if len(restricted.Points) != 2 || restricted.Points[0].NetworkBytes.Sent != "16" ||
		restricted.Points[1].NetworkBytes.Sent != "48" || restricted.Points[1].Values["net_uplink_send"] != 12 {
		t.Fatalf("wrong reader network series: %+v", restricted.Points)
	}
	if _, err := f.db.Exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=8101", reader.ID); err != nil {
		t.Fatal(err)
	}
	after := read(readerCookie)
	if len(after.Ranking) != 0 || len(after.Points) != 1 || len(after.Points[0].Values) != 0 {
		t.Fatalf("retained data after grant removal: %+v", after)
	}

	storagePath := "/api/dashboard/storage"
	f.request(t, http.MethodGet, storagePath, nil, nil, "", http.StatusUnauthorized)
	_, body := f.request(t, http.MethodGet, storagePath, nil, adminCookie, "", http.StatusOK)
	var adminStorage dashboardStorage
	if err := json.Unmarshal(body, &adminStorage); err != nil {
		t.Fatal(err)
	}
	if adminStorage.Database == nil || adminStorage.Database.UsedBytes == nil || *adminStorage.Database.UsedBytes <= 0 {
		t.Fatalf("missing real Panel database size: %s", body)
	}
	_, body = f.request(t, http.MethodGet, fmt.Sprintf("%s?user_id=%d", storagePath, admin.ID), nil, readerCookie, "", http.StatusOK)
	var readerStorage dashboardStorage
	if err := json.Unmarshal(body, &readerStorage); err != nil || readerStorage.Database != nil || readerStorage.PersonalSpace.State != "disabled" {
		t.Fatalf("incorrect storage visibility: %s (%v)", body, err)
	}
}

func TestDashboardTrafficSlidesCachedBuckets(t *testing.T) {
	const quarterHour = 15 * time.Minute
	db := terminalTestDB(t)
	s := inventory.NewStore(db, nil)
	ctx := t.Context()
	end := time.Now().UTC().Truncate(quarterHour)
	start := end.Add(-24 * time.Hour)
	if _, err := db.Exec(`
INSERT INTO hosts(id,name) VALUES (90,'dashboard');
INSERT INTO agents(id,host_id,credential_hash) VALUES('dashboard-agent',90,'unused')`); err != nil {
		t.Fatal(err)
	}
	add := func(id int, sampled, interval time.Time, sent int) {
		t.Helper()
		if _, err := db.Exec(`
INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage,net_uplink_send,net_uplink_recv,net_sent_bytes,net_received_bytes,net_interval_start)
VALUES($1,'dashboard-agent',$2,0,0,0,1,2,$3,$3,$4)`, id, sampled, sent, interval); err != nil {
			t.Fatal(err)
		}
	}
	add(1, start.Add(time.Minute), start, 1000)
	boundary := start.Add(quarterHour)
	add(2, boundary.Add(time.Second), boundary.Add(-time.Minute), 100)
	add(3, boundary.Add(4*time.Second), boundary.Add(time.Second), 10)
	initial, err := s.DashboardTraffic(ctx, []idgen.ID{90}, end)
	if err != nil || len(initial.Ranking) != 1 || initial.Ranking[0].Sent != "1110" {
		t.Fatalf("initial traffic: %+v %v", initial, err)
	}
	add(4, end.Add(3*time.Second), end, 7)
	next, err := s.DashboardTraffic(ctx, []idgen.ID{90}, end.Add(quarterHour))
	if err != nil || len(next.Ranking) != 1 || next.Ranking[0].Sent != "17" {
		t.Fatalf("slid traffic: %+v %v", next, err)
	}
	if len(next.Points) != 3 || next.Points[1].NetworkBytes.Sent != "10" || next.Points[1].NetworkBytes.Complete ||
		next.Points[2].NetworkBytes.Sent != "7" || !next.Points[2].NetworkBytes.Complete {
		t.Fatalf("rolled trend contains wrong byte parts: %+v", next.Points)
	}
}
