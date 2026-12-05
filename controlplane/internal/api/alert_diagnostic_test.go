package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

// Isolated database regression only. These boundary records are not the
// real-service/browser acceptance, which uses CT161 Agent-generated events.
func TestAlertDiagnosticAuthorizationAndHistoricalWindow(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(966)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "diagnostic-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, password, err := audit.CreateUser(ctx, "diagnostic-reader")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, reader.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	inv := inventory.NewStore(db, ids)
	alerts := monitoralerts.NewService(db, ids, access, audit, nil)
	registry := aitools.New(inv, access, nil, nil, time.Minute).WithAlerts(alerts)
	chat := aichat.New(db, ids, vault, access, audit).WithTools(registry)
	t.Cleanup(chat.Close)
	key := "unused-isolated-model-key"
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "diagnostic model", Protocol: "responses", BaseURL: "http://127.0.0.1:1/v1",
		Model: "unused", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 1024,
		CacheMode: "default", Enabled: true, APIKey: &key,
	})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO hosts(id,name) VALUES(901,'diagnostic host')")
	exec("INSERT INTO host_grants(user_id,host_id) VALUES($1,901)", reader.ID)
	exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES('diagnostic-source',901,'unused'),('replacement-source',901,'unused-other')`)
	// Use an offset representation, then compare the exact UTC instants.
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Microsecond)
	start, end := at.Add(-6*time.Minute), at.Add(time.Microsecond)
	exec(`INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at)
VALUES(910,901,'diagnostic host','diagnostic-source','cpu',1,90,80,60,'active',$1)`, at)
	exec(`INSERT INTO monitor_alert_events(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at)
VALUES(911,910,901,'diagnostic host','diagnostic-source','cpu','firing','threshold_exceeded',95,90,80,60,1,$1,$1)`, at.In(time.FixedZone("UTC+08", 8*3600)))
	for _, sample := range []struct {
		agent string
		at    time.Time
		value float64
	}{
		{"diagnostic-source", start.Add(-time.Microsecond), 99},
		{"diagnostic-source", start, 10},
		{"diagnostic-source", at, 20},
		{"diagnostic-source", end, 99},
		{"replacement-source", at.Add(-time.Second), 99},
	} {
		exec(`INSERT INTO agent_metric_samples(id,agent_id,sampled_at,cpu_usage,memory_usage,disk_usage) VALUES($1,$2,$3,$4,10,10)`, ids.NewID(), sample.agent, sample.at, sample.value)
	}
	// Buckets crossing either edge must not bring outside samples into the exact event window.
	for _, bucket := range []time.Time{start.Add(-30 * time.Second), end.Add(-30 * time.Second)} {
		exec(`INSERT INTO agent_metric_rollups(agent_id,bucket_at,resolution,cpu_sum,cpu_count,cpu_min,cpu_max)
VALUES('diagnostic-source',$1,60,99,1,99,99)`, bucket)
	}
	call := aitools.Call{Name: "alert_get_context", Arguments: json.RawMessage(`{"event_id":"911"}`)}
	result, err := registry.Execute(ctx, reader, call)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Window  struct{ Start, End time.Time } `json:"window"`
		Event   monitoralerts.Event            `json:"event"`
		History struct {
			Values map[string]struct {
				Mean    float64 `json:"mean"`
				Samples int     `json:"samples"`
			} `json:"values"`
		} `json:"history"`
	}
	if err := json.Unmarshal(result.Data, &data); err != nil {
		t.Fatal(err)
	}
	if !data.Window.Start.Equal(start) || !data.Window.End.Equal(end) || !data.Event.OccurredAt.Equal(at) || data.History.Values["cpu"].Mean != 15 || data.History.Values["cpu"].Samples != 2 {
		t.Fatalf("event time/source/boundaries were changed: %s", result.Data)
	}
	if !bytes.Contains(result.Data, []byte(`"cpu":"%"`)) || !bytes.Contains(result.Data, []byte(`"recovery":"\u003c= recovery_threshold"`)) {
		t.Fatalf("diagnosis lost explicit metric units or recovery comparison: %s", result.Data)
	}
	exec(`INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at,closed_at,close_reason)
SELECT 914,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,'recovered',$1,$1::timestamptz+interval '1 hour','recovered' FROM monitor_alert_incidents WHERE id=910`, at.Add(-31*24*time.Hour))
	exec(`INSERT INTO monitor_alert_events(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at)
SELECT 912,914,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,$1,$1 FROM monitor_alert_events WHERE id=911`, at.Add(-31*24*time.Hour))
	old, err := registry.Execute(ctx, reader, aitools.Call{Name: "alert_get_context", Arguments: json.RawMessage(`{"event_id":"912"}`)})
	if err != nil || !bytes.Contains(old.Data, []byte(`"history_status":"outside_retention"`)) || !bytes.Contains(old.Data, []byte(`"history":null`)) {
		t.Fatalf("expired history became zero or a recent window: %s %v", old.Data, err)
	}
	exec("UPDATE hosts SET smart_enabled=true WHERE id=901")
	device := strings.Repeat("c", 64)
	exact := "18446744073709551616"
	sampled, expires := time.Now().UTC(), time.Now().UTC().Add(time.Hour)
	snapshot := diskhealth.Snapshot{
		Status: "ok", PolicyRevision: 1, SampledAt: sampled,
		Disks: []diskhealth.Disk{{
			ID: device, Serial: "private-serial", Path: "/private-path", Status: "ok", Health: "warning",
			IdentityQuality: "serial", SampledAt: &sampled, ExpiresAt: &expires, FullHealth: "warning",
			Metrics:     map[string]diskhealth.Value{"media_errors": {Value: &exact, Status: "ok", Unit: "private-unit", Source: "private-source"}},
			FullMetrics: map[string]diskhealth.Value{"media_errors": {Value: &exact, Status: "ok", Unit: "private-unit", Source: "private-source"}},
		}},
	}
	raw, _ := json.Marshal(snapshot)
	if err := inv.SaveSmart(ctx, "diagnostic-source", raw); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO monitor_alert_incidents(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at,device_id)
SELECT 915,host_id,host_name,agent_id,'smart_media_errors',rule_version,threshold,recovery_threshold,hold_seconds,state,$1,$2 FROM monitor_alert_incidents WHERE id=910`, time.Now().UTC(), device)
	exec(`INSERT INTO monitor_alert_events(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at,device_id)
SELECT 913,915,host_id,host_name,agent_id,'smart_media_errors',phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,$1,$1,$2 FROM monitor_alert_events WHERE id=911`, time.Now().UTC(), device)
	smart, err := registry.Execute(ctx, reader, aitools.Call{Name: "alert_get_context", Arguments: json.RawMessage(`{"event_id":"913"}`)})
	if err != nil || !bytes.Contains(smart.Data, []byte(exact)) || !bytes.Contains(smart.Data, []byte(`"family":"full"`)) || bytes.Contains(smart.Data, []byte("private-")) {
		t.Fatalf("SMART diagnosis lost exact values/family or exposed free text: %s %v", smart.Data, err)
	}
	router := gin.New()
	NewServer(inv, time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithAI(chat).WithMonitoringAlerts(alerts, nil).Register(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	request := func(path, body, origin string, expected int) []byte {
		t.Helper()
		req, _ := http.NewRequest("POST", server.URL+path, bytes.NewBufferString(body))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var payload json.RawMessage
		if json.NewDecoder(res.Body).Decode(&payload) != nil || res.StatusCode != expected {
			t.Fatalf("diagnostic HTTP: %d %s", res.StatusCode, payload)
		}
		return payload
	}
	body := fmt.Sprintf(`{"model_id":"%d"}`, model)
	path := "/api/alerts/events/911/ai"
	request(path, body, "https://unrelated.invalid", 403)
	request(path, fmt.Sprintf(`{"model_id":"%d","actor_id":"1"}`, model), "", 400)
	var conversation aichat.Conversation
	if err := json.Unmarshal(request(path, body, "", 201), &conversation); err != nil || conversation.ToolVersion != 10 {
		t.Fatal("diagnosis was not a read-only conversation", err)
	}
	// Store the same real registry refs that the runtime persists after a tool.
	refs, _ := json.Marshal(result.Refs)
	exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES(920,$1,$2,'diagnose 911','completed')`, conversation.ID, reader.ID)
	exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs) VALUES(921,920,'event','alert_get_context','completed','',$1)`, refs)
	exec("DELETE FROM host_grants WHERE user_id=$1", reader.ID)
	if _, err := registry.Execute(ctx, reader, call); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("revoked event remained readable: %v", err)
	}
	if err := chat.CheckConversation(ctx, reader, conversation.ID); err != nil {
		t.Fatalf("owner lost the original diagnostic conversation: %v", err)
	}
	request(path, body, "", 403)
	request("/api/alerts/events/999/ai", body, "", 403)
}
