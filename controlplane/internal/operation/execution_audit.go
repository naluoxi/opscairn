package operation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// BindExecutionAudit links events to the original tool even when a different
// call retrieves a retained result. MCP uses the call ID as the operation ID.
func BindExecutionAudit(detail auth.AuditDetail, operation, tool idgen.ID) auth.AuditDetail {
	detail.ExecutionID = operation
	detail.OperationID = executionAuditID(operation, tool)
	return detail
}

func executionAuditID(operation, tool idgen.ID) string {
	if tool > 0 {
		return fmt.Sprintf("tool:%d", tool)
	}
	return fmt.Sprintf("exec:%d", operation)
}

// A query or cancellation is its own call. Its target can be a different
// execution and must never be used as the audit group for this request.
func callAudit(ctx context.Context, actor idgen.ID, outcome, note string) auth.AuditDetail {
	detail := auth.UserAudit(actor, outcome, note)
	detail.OperationID = auth.AuditOperation(ctx)
	return detail
}

// Only names from the saved resource binding are copied. In particular, the
// preview name for registration may contain unvalidated model input.
func bindingAudit(detail auth.AuditDetail, b executionBinding) auth.AuditDetail {
	if b.ID > 0 {
		detail.SessionID = fmt.Sprint(b.ID)
	}
	switch b.Resource.Kind {
	case "host":
		detail.ResourceType, detail.HostID = "asset", b.Resource.ID
		detail.ResourceName, detail.HostName = b.Name, b.Name
		if b.SSH.ID > 0 {
			detail.ConnectionID, detail.ConnectionName = b.SSH.ID, b.SSH.Name
		}
	case "database":
		detail.ResourceType, detail.ConnectionID = "database_connection", b.Resource.ID
		detail.ResourceName, detail.ConnectionName = b.Name, b.Name
	}
	return detail
}

// ApplyExecutionReceipt projects only server-generated IDs and execution
// state into the audit. Never log command text or result payloads.
func ApplyExecutionReceipt(detail *auth.AuditDetail, data json.RawMessage) {
	var receipt struct {
		ExecutionID idgen.ID `json:"execution_id"`
		Running     bool     `json:"running"`
		Status      string   `json:"status"`
		Session     struct {
			ID idgen.ID `json:"id"`
		} `json:"session"`
	}
	if json.Unmarshal(data, &receipt) == nil {
		switch {
		case receipt.Running:
			detail.Outcome = "dispatched"
		case receipt.Status == "cancelled", receipt.Status == "unknown":
			// Cancellation confirms that execution stopped, not which effects took place.
			state := auth.CompletionAudit(detail.ActorID, receipt.Status, detail.Context)
			detail.Outcome, detail.ChangeKind = state.Outcome, state.ChangeKind
		}
		if receipt.ExecutionID > 0 {
			detail.ExecutionID = receipt.ExecutionID
		}
		if receipt.Session.ID > 0 {
			detail.SessionID = fmt.Sprint(receipt.Session.ID)
		}
	}
}
