package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// The execution service owns the transport, including any continuing jobs.
// Check the grant again on each dispatch, result read and lifetime check.
// The callback must not capture a bearer token or a request context.
func (s *Server) direct(ctx context.Context, c invocation, call aitools.Call) (aitools.Outcome, error) {
	g := c.grant
	listTargets := call.Name == "list_execution_targets"
	check := func(ctx context.Context, scope string, ref operation.ResourceRef) error {
		live, err := s.grants.Check(ctx, g.ID)
		if err != nil || live.Actor.ID != g.Actor.ID || live.ClientID != g.ClientID {
			return aitools.ErrContextRevoked
		}
		// Only the read-only gateway lookup can substitute registration for
		// shell scope. Apply the same host selector and live account checks.
		gatewayLookup := listTargets && scope == "shell" && ref.Kind == "host" && registrationTargets(live)
		if !live.HasScope(scope) && !gatewayLookup {
			return aitools.ErrContextRevoked
		}
		switch ref.Kind {
		case "host":
			if !live.AllowsHost(ref.ID) {
				return aitools.ErrContextRevoked
			}
		case "database":
			if !live.AllowsDatabase(ref.ID) {
				return aitools.ErrContextRevoked
			}
		default:
			if ref.Kind != "" || ref.ID != 0 || scope != "shell" {
				return aitools.ErrContextRevoked
			}
		}
		var exists bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM mcp_workspaces WHERE id=$1 AND grant_id=$2)", c.work, g.ID).Scan(&exists); err != nil || !exists {
			return aitools.ErrContextRevoked
		}
		return nil
	}
	out, err := s.executions.ExecuteDirect(ctx, operation.DirectCall{
		Actor: g.Actor, GrantID: g.ID, WorkID: c.work, CallID: c.id, Check: check,
	}, call.Name, call.Arguments)
	result := aitools.Outcome{Data: out.Data, Stop: out.Stop, Failed: out.Failed}
	for _, ref := range out.Refs {
		result.Refs = append(result.Refs, aitools.Ref(ref))
	}
	return result, err
}

// Only the server-generated execution and session identifiers are projected
// into ordinary audit records. Never log command text or result payloads.
func executionAudit(detail *auth.AuditDetail, data json.RawMessage) {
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
