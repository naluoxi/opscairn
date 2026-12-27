package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func TestAuditOperationsSnapshotAndTimeline(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(947)
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, time.Hour, 4, ids)
	admin, pw, err := svc.CreateUserWithRole(ctx, "audit-operations", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Authenticate(ctx, admin.Username, pw)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), svc, authz.NewService(db, svc, ids), false, time.Hour, false).Register(router)
	request := func(path string, status int, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/audit-logs"+path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: got HTTP %d expected %d", path, w.Code, status)
		}
		if out != nil && (w.Header().Get("Cache-Control") != "private, no-store" || json.Unmarshal(w.Body.Bytes(), out) != nil) {
			t.Fatal("invalid audit response")
		}
	}
	type page = auth.AuditOperationPage[auth.AuditOperationRecord]
	list := func(extra string) page {
		t.Helper()
		var p page
		request("?actor=fixture&"+extra, 200, &p)
		return p
	}
	_, err = db.Exec(`INSERT INTO audit_logs(id,actor,action,target,detail,created_at) VALUES
 (1,'fixture','database.sql.prepared','9','{"version":1,"outcome":"requested","execution_id":"123","resource_type":"database_connection","resource_name":"pg_1"}',now()),
 (2,'fixture','database.sql.dispatched','9','{"version":1,"outcome":"dispatched","execution_id":"456"}',now()),
 (3,'fixture','database.sql.dispatched','9','{"version":1,"outcome":"dispatched","execution_id":"123"}',now()),
 (4,'fixture','database.sql.succeeded','123','{"version":1,"outcome":"succeeded","execution_id":"123"}',now()),
 (5,'fixture','database.sql.dispatched','9','{"version":1,"outcome":"dispatched"}',now()),
 (6,'fixture','database.sql.succeeded','9','{"version":1,"outcome":"succeeded"}',now())`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO audit_logs(id,actor,action,target,detail) VALUES
 (7,'fixture','database.sql.failed','456','{"version":1,"outcome":"failed","execution_id":"456"}'),
 (8,'fixture','database.sql.failed','10','{"version":1,"outcome":"failed","execution_id":"10"}')`); err != nil {
		t.Fatal(err)
	}
	first := list("page=1&limit=2")
	if first.Total != 4 || len(first.Items) != 2 || first.Items[0].ID != 6 || first.Items[1].ID != 5 || first.Snapshot == "" {
		t.Fatalf("unrelated events merged: %+v", first)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	second := list("page=2&limit=2&snapshot=" + first.Snapshot)
	if second.Total != 4 || len(second.Items) != 2 || second.Items[0].ID != 4 || second.Items[0].EventCount != 3 || second.Items[1].Status != "dispatched" {
		t.Fatalf("snapshot shifted: %+v", second)
	}
	var events auth.AuditOperationPage[auth.AuditRecord]
	request("/2/events?page=1&snapshot="+first.Snapshot, 200, &events)
	if events.Total != 1 || events.Items[0].Action != "database.sql.dispatched" {
		t.Fatal("timeline ignored snapshot")
	}
	request("/4/events?page=2&limit=2&snapshot="+first.Snapshot, 200, &events)
	if events.Total != 3 || len(events.Items) != 1 || events.Items[0].ID != 4 {
		t.Fatal("unstable timeline order")
	}
	refreshed := list("page=1&limit=2")
	if refreshed.Total != 5 || refreshed.Items[1].Status != "failed" || refreshed.Items[1].EventCount != 2 {
		t.Fatalf("late completion not picked up: %+v", refreshed)
	}
	filtered := list("page=1&action=database.sql&target=123&resource_type=database_connection&resource_name=pg_1")
	if filtered.Total != 1 || filtered.Items[0].EventCount != 3 || filtered.Items[0].Status != "succeeded" {
		t.Fatal("filter cut the group")
	}
	if empty := list("page=1&action=database.sql&resource_name=pg%25"); empty.Total != 0 || empty.Items == nil {
		t.Fatal("unescaped resource filter")
	}
	if last := list("page=100&limit=2"); last.Page != 3 || len(last.Items) != 1 {
		t.Fatal("out of range page not clamped")
	}
	// Adjacent failed logins have no shared identity. The two successful
	// commands share a gateway login but have separate stream IDs.
	_, err = db.Exec(`INSERT INTO audit_logs(id,actor,action,target,detail,created_at) VALUES
 (11,'fixture','ssh_gateway.login','ssh','{"version":1,"outcome":"denied"}',now()),
 (12,'fixture','ssh_gateway.login','ssh','{"version":1,"outcome":"denied"}',now()),
 (13,'fixture','ssh_gateway.login','s','{"version":1,"session_id":"s","outcome":"succeeded"}',now()),
 (14,'fixture','ssh_gateway.exec.open','s','{"version":1,"session_id":"s","outcome":"requested","context":"source=local stream=00000000-0000-0000-0000-000000000001"}',now()),
 (15,'fixture','ssh_gateway.exec.open','s','{"version":1,"session_id":"s","outcome":"requested","context":"source=local stream=00000000-0000-0000-0000-000000000002"}',now()),
 (16,'fixture','ssh_gateway.exec.close','s','{"version":1,"session_id":"s","outcome":"succeeded","context":"source=local stream=00000000-0000-0000-0000-000000000002 exit=0"}',now()),
 (17,'fixture','ssh_gateway.exec.close','s','{"version":1,"session_id":"s","outcome":"succeeded","context":"source=local stream=00000000-0000-0000-0000-000000000001 exit=0"}',now()),
 (18,'fixture','ssh_gateway.close','s','{"version":1,"session_id":"s","outcome":"succeeded"}',now())`)
	if err != nil {
		t.Fatal(err)
	}
	gateway := list("page=1&source=ssh_gateway")
	if gateway.Total != 5 || len(gateway.Items) != 5 || gateway.Items[3].Action != "ssh_gateway.login" || gateway.Items[4].Status != "denied" {
		t.Fatal("gateway login attempts must stay independent")
	}
	if sessions := list("page=1&action=ssh_gateway.session"); sessions.Total != 1 || sessions.Items[0].Status != "closed" {
		t.Fatal("failed login must not appear as a session")
	}
	request("/17/events?page=1&snapshot="+gateway.Snapshot, 200, &events)
	if events.Total != 2 || events.Items[0].ID != 14 || events.Items[1].ID != 17 {
		t.Fatal("interleaved streams mixed across commands")
	}
	for _, path := range []string{"?page=0", "?page=1&cursor=abc", "?page=1&snapshot=invalid", "/0/events", "/4/events?limit=101", "/4/events?snapshot=bad"} {
		request(path, 400, nil)
	}
	if _, err = db.Exec("UPDATE users SET role='user' WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"?page=1&snapshot=" + first.Snapshot, "/4/events", "/options?view=operations"} {
		request(path, 403, nil)
	}
}
