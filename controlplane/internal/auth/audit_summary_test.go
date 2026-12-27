package auth

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAuditOperationResults(t *testing.T) {
	type phase struct{ action, outcome, change string }
	start := phase{"ai.tool.start", "dispatched", ""}
	done := phase{"ai.tool.finish", "succeeded", ""}
	for _, tc := range []struct {
		name, action, status string
		phases               []phase
	}{
		{"waiting", "ai.tool", "pending", []phase{start, {"execution.policy.pending", "requested", ""}}},
		{"allowed only", "execution", "requested", []phase{{"execution.approval.allowed", "succeeded", ""}}},
		{"rejected", "ai.tool", "denied", []phase{start, {"execution.approval.denied", "denied", ""}, {"ai.tool.finish", "failed", ""}}},
		{"running", "mcp.tool", "dispatched", []phase{{"mcp.tool.start", "requested", ""}, {"mcp.tool.finish", "dispatched", ""}}},
		{"cancelled", "ai.tool", "cancelled", []phase{start, {"execution.cancelled", "unknown", "cancelled"}, done}},
		{"failed but delivered", "ai.tool", "failed", []phase{start, {"execution.failed", "failed", ""}, done, {"ai.execution.result_consumed", "succeeded", ""}}},
		{"reconciled", "execution", "succeeded", []phase{{"execution.unknown", "unknown", ""}, {"execution.reconciled", "succeeded", ""}}},
		{"container result", "ai.tool", "failed", []phase{start, {"ai.docker.read.completed", "failed", ""}, done}},
		{"cleanup warning", "database.sql", "succeeded", []phase{{"database.sql.succeeded", "succeeded", ""}, {"database.sql.cleanup", "unknown", ""}}},
		{"timeout", "database.transaction", "expired", []phase{{"database.transaction.expired", "succeeded", ""}, {"database.transaction.cleanup", "unknown", ""}}},
		{"undo", "execution.file_undo", "succeeded", []phase{{"execution.file_undo.dispatched", "dispatched", ""}, {"execution.completed", "succeeded", ""}}},
		{"close", "terminal", "closed", []phase{{"terminal.open.dispatched", "dispatched", ""}, {"terminal.close", "unknown", ""}}},
		{"lost session", "execution.session", "unknown", []phase{{"execution.session.opening", "requested", ""}, {"execution.session.retired", "unknown", ""}}},
		{"standalone notice", "ai.execution.notification", "succeeded", []phase{{"ai.execution.notification", "succeeded", ""}}},
		{"failed before close", "rdp", "failed", []phase{{"rdp.open", "failed", ""}, {"rdp.close", "succeeded", ""}}},
		{"partial", "files.transfer", "partial", []phase{{"files.transfer.requested", "requested", ""}, {"files.asset_copy_read.completed", "succeeded", ""}, {"files.transfer.result", "failed", "partial"}}},
		{"skipped", "files.transfer", "partial", []phase{{"files.transfer.result", "succeeded", "skipped"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := auditGroup{AuditOperationRecord: AuditOperationRecord{EventCount: len(tc.phases)}}
			for _, p := range tc.phases {
				detail := AuditDetail{Outcome: p.outcome, ChangeKind: p.change}
				if p.action == "ai.tool.start" {
					detail.ExecutionLabel = "asset_execute_shell"
				}
				raw, _ := json.Marshal(detail)
				g.add(AuditRecord{Action: p.action, Actor: "test", Detail: raw, CreatedAt: time.Now()})
			}
			result := g.summary()
			if result.Action != tc.action || result.Status != tc.status {
				t.Fatalf("got %s %s", result.Action, result.Status)
			}
			if tc.phases[0] == start {
				var detail AuditDetail
				if json.Unmarshal(result.Detail, &detail) != nil || detail.ExecutionLabel != "asset_execute_shell" {
					t.Error("lost tool identity")
				}
			}
		})
	}
}

func TestAuditDelayedNotificationDoesNotExtendExecution(t *testing.T) {
	start := time.Unix(100, 0)
	g := auditGroup{AuditOperationRecord: AuditOperationRecord{StartedAt: start, EventCount: 3}}
	g.add(AuditRecord{Action: "execution.dispatched", CreatedAt: start, Detail: json.RawMessage(`{"outcome":"dispatched"}`)})
	g.add(AuditRecord{Action: "execution.completed", CreatedAt: start.Add(time.Second), Detail: json.RawMessage(`{"outcome":"succeeded"}`)})
	g.add(AuditRecord{Action: "ai.execution.result_consumed", CreatedAt: start.Add(time.Hour), Detail: json.RawMessage(`{"outcome":"succeeded"}`)})
	if got := g.summary(); got.DurationMS == nil || *got.DurationMS != 1000 {
		t.Fatal("late delivery should not count as execution time")
	}
}
