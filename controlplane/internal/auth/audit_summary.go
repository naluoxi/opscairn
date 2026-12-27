package auth

import (
	"encoding/json"
	"strings"
	"time"
)

// The invoking tool supplies the name, the resource binding supplies the
// destination and the execution supplies the final result. Keep these choices
// independent: e.g. reading a failed job's result is itself a successful read.
type auditGroup struct {
	AuditOperationRecord
	key                              string
	facts, result                    AuditDetail
	label                            string
	lastActivity                     time.Time
	actionRank, factRank, resultRank int
}

func auditActionRank(action string) int {
	switch action {
	case "mcp.tool", "ai.tool":
		return 4
	case "files.transfer", "execution.file_undo":
		return 3
	case "execution", "database.sql", "database.transaction", "ssh_gateway.exec", "ssh_gateway.sftp", "ssh_gateway.forward", "ssh_gateway.listen", "ssh_gateway.reverse":
		return 2
	}
	return 1
}

func (g *auditGroup) add(event AuditRecord) {
	var d AuditDetail
	if err := json.Unmarshal(event.Detail, &d); err != nil {
		d.Outcome = "unknown"
	}
	action := operationAction(event.Action)
	if strings.HasPrefix(g.key, "event:") {
		action = event.Action
	}
	if g.actionRank == 0 {
		g.Detail = event.Detail
	}
	if rank := auditActionRank(action); rank > g.actionRank {
		g.Action, g.actionRank, g.Target, g.Actor = action, rank, event.Target, event.Actor
	}
	// Use a whole snapshot, not the source name with the destination host ID
	// from another step of a transfer. Prefer the last equally informative one.
	rank := 1
	switch {
	case action == "files.transfer" || action == "mcp.tool":
		rank = 5
	case d.ResourceName != "" && (d.HostID != 0 || d.ConnectionID != 0):
		rank = 4
	case d.ResourceName != "" || d.HostName != "":
		rank = 3
	case d.ResourceType != "" || d.ExecutionID != 0:
		rank = 2
	}
	if rank >= g.factRank && event.Action != "database.sql.cleanup" && event.Action != "database.transaction.cleanup" {
		g.facts, g.factRank = d, rank
	}
	if (action == "ai.tool" || action == "mcp.tool") && d.ExecutionLabel != "" {
		g.label = d.ExecutionLabel
	}
	priority, status := auditResult(event.Action, d)
	if priority != supplemental && event.Action != "database.sql.cancel_requested" {
		g.lastActivity = event.CreatedAt
	}
	if priority >= g.resultRank {
		g.result, g.resultRank, g.Status = d, priority, status
	}
}

func (g *auditGroup) summary() AuditOperationRecord {
	if strings.HasPrefix(g.key, "event:") || g.resultRank == supplemental && g.EventCount == 1 {
		// Keep standalone events intact, even if the associated execution
		// has already aged out of the log.
		g.Status = g.result.Outcome
		return g.AuditOperationRecord
	}
	if strings.Contains(g.key, "/transfer:") {
		g.Action = "files.transfer"
		if g.resultRank < businessResult && g.Status != "failed" && g.Status != "requested" {
			g.Status = "unknown"
		}
	}
	if g.EventCount > 1 {
		// A result may be delivered or consumed much later. The timeline
		// includes these events but the operation did not run that long.
		if !g.lastActivity.IsZero() {
			ms := g.lastActivity.Sub(g.StartedAt).Milliseconds()
			g.DurationMS = &ms
		}
		d := g.facts
		d.Outcome, d.ReasonCode, d.ChangeKind = g.result.Outcome, g.result.ReasonCode, g.result.ChangeKind
		if g.result.ExecutionID != 0 {
			d.ExecutionID = g.result.ExecutionID
		}
		if g.label != "" {
			d.ExecutionLabel = g.label
		}
		g.Detail, _ = json.Marshal(d)
	}
	return g.AuditOperationRecord
}

const (
	supplemental = iota
	request
	decision
	progress
	sessionEnd
	openFailure
	toolReceipt
	businessResult
	executionResult
)

// Higher priority wins, then the latest event within a priority. A tool
// receipt can precede a background completion; an audit about delivery or
// cleanup must never change the execution's outcome.
func auditResult(action string, d AuditDetail) (int, string) {
	status := d.Outcome
	if d.ChangeKind == "cancelled" {
		status = "cancelled"
	}
	switch action {
	case "database.sql.cleanup", "database.transaction.cleanup", "ai.execution.notification", "ai.execution.result_consumed":
		return supplemental, "unknown"
	case "ai.tool.start", "mcp.tool.start", "database.sql.cancel_requested":
		return request, status
	case "execution.policy.pending", "execution.review.ask", "execution.review.failed":
		return decision, "pending"
	case "execution.policy.allowed", "execution.approval.allowed", "execution.review.approved", "execution.private_input.request", "files.transfer.requested":
		return decision, "requested"
	case "execution.policy.denied", "execution.approval.denied", "execution.admission.denied", "ai.personal_access.denied":
		return businessResult, "denied"
	case "execution.completed", "execution.failed", "execution.cancelled", "execution.unknown", "execution.reconciled", "execution.file_undo.failed":
		return executionResult, status
	case "ai.tool.finish", "mcp.tool.finish":
		return toolReceipt, status
	case "database.sql.expired", "database.transaction.expired":
		return businessResult, "expired"
	case "database.transaction.committed", "database.transaction.rolled_back":
		if d.TransactionOutcome == "committed" || d.TransactionOutcome == "rolled_back" {
			return businessResult, d.TransactionOutcome
		}
		return businessResult, status
	case "execution.session.retired":
		if status == "succeeded" {
			return sessionEnd, "closed"
		}
		return sessionEnd, status
	case "terminal.close", "ssh.terminal.close", "rdp.close", "vnc.close", "gateway.close", "ssh_gateway.close":
		if status != "failed" && status != "denied" {
			return sessionEnd, "closed"
		}
	case "ssh_gateway.exec.close", "ssh_gateway.sftp.close", "ssh_gateway.listen.close", "ssh_gateway.forward.close", "ssh_gateway.reverse.close":
		return businessResult, status
	case "ssh.terminal.open.failed":
		return openFailure, "failed"
	case "rdp.open", "vnc.open", "gateway.open":
		if status == "failed" || status == "denied" {
			return openFailure, status
		}
	case "files.transfer.result":
		if d.ChangeKind == "partial" || d.ChangeKind == "skipped" {
			return businessResult, "partial"
		}
		return businessResult, status
	case "ai.docker.read.failed", "ai.docker.read.completed", "mcp.docker.read.failed", "mcp.docker.read.completed", "database.driver.install.denied", "database.driver.install.failed":
		if status == "failed" || status == "denied" {
			return businessResult, status
		}
	}
	return progress, status
}
