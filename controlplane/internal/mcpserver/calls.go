package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

type invocation struct {
	grant        oauth.Grant
	work, id     idgen.ID
	handle, name string
	started      time.Time
	direct       bool
}

func (c *invocation) audit(outcome string, refs []aitools.Ref) auth.AuditDetail {
	g := c.grant
	detail := auth.UserAudit(g.Actor.ID, outcome, fmt.Sprintf("client_id=%s grant_id=%d work_id=%d call_id=%d duration_ms=%d", g.ClientID, g.ID, c.work, c.id, time.Since(c.started).Milliseconds()))
	detail.OperationID = fmt.Sprintf("exec:%d", c.id)
	detail.ResourceType, detail.ResourceName, detail.ExecutionLabel = "mcp_grant", g.ClientName, c.name
	for _, ref := range refs {
		switch ref.Kind {
		case "host", "docker_host":
			if detail.HostID != 0 && detail.HostID != ref.ID {
				detail.HostID = 0
				return detail
			}
			detail.HostID = ref.ID
		case "database":
			if detail.ConnectionID != 0 && detail.ConnectionID != ref.ID {
				detail.ConnectionID = 0
				return detail
			}
			detail.ConnectionID = ref.ID
		}
	}
	return detail
}

func (s *Server) start(ctx context.Context, g oauth.Grant, handle, name string) (invocation, error) {
	c := invocation{grant: g, handle: handle, name: name, id: s.ids.NewID(), started: time.Now()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	if handle == "" {
		c.handle, c.work = secrets.RandomHex(24), s.ids.NewID()
		_, err = tx.ExecContext(ctx, "INSERT INTO mcp_workspaces(id,grant_id,work_hash) VALUES($1,$2,$3)", c.work, g.ID, secrets.Hash(c.handle))
	} else {
		err = tx.QueryRowContext(ctx, "UPDATE mcp_workspaces SET touched_at=now() WHERE grant_id=$1 AND work_hash=$2 RETURNING id", g.ID, secrets.Hash(handle)).Scan(&c.work)
		if errors.Is(err, sql.ErrNoRows) {
			return c, aitools.ErrContextRevoked
		}
	}
	if err != nil {
		return c, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO mcp_tool_calls(id,work_id,tool,status) VALUES($1,$2,$3,'requested')", c.id, c.work, name); err != nil {
		return c, err
	}
	if err = s.audit.AuditEventInTx(ctx, tx, g.Actor.Username, "mcp.tool.start", fmt.Sprint(g.ID), c.audit("requested", nil)); err != nil {
		return c, err
	}
	return c, tx.Commit()
}

func (s *Server) finish(ctx context.Context, c invocation, out aitools.Outcome, status string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if out.Refs == nil {
		out.Refs = []aitools.Ref{}
	}
	refs, err := json.Marshal(out.Refs)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE mcp_tool_calls SET status=$2,resource_refs=$3,finished_at=now() WHERE id=$1", c.id, status, string(refs)); err != nil {
		return err
	}
	detail := c.audit(status, out.Refs)
	if c.direct {
		operation.ApplyExecutionReceipt(&detail, out.Data)
	}
	if err = s.audit.AuditEventInTx(ctx, tx, c.grant.Actor.Username, "mcp.tool.finish", fmt.Sprint(c.grant.ID), detail); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) check(ctx context.Context, g oauth.Grant, name string) error {
	live, err := s.grants.Check(ctx, g.ID)
	return checkLive(g, name, live, err)
}

func checkLive(g oauth.Grant, name string, live oauth.Grant, err error) error {
	// A tool may remain available under a different scope or a smaller
	// resource set. Do not return data computed with the old selectors.
	if err != nil || live.Actor.ID != g.Actor.ID || live.ClientID != g.ClientID || !authorized(live, name) ||
		!g.Permissions().Matches(live) {
		return aitools.ErrContextRevoked
	}
	return nil
}

func (s *Server) invoke(ctx context.Context, g oauth.Grant, t tool, raw json.RawMessage) *sdk.CallToolResult {
	handle, args, err := t.arguments(raw)
	if err != nil {
		return t.toolError(err)
	}
	if err = s.check(ctx, g, t.mcp.Name); err != nil {
		return t.toolError(err)
	}
	c, err := s.start(ctx, g, handle, t.mcp.Name)
	if err != nil {
		return t.toolError(err)
	}
	ctx = auth.WithAuditOperation(ctx, fmt.Sprintf("exec:%d", c.id))
	check := func(ctx context.Context) error { return s.check(ctx, g, c.name) }
	scoped := s.registry.Scoped(g, check)
	call := aitools.Call{ID: strconv.FormatInt(int64(c.id), 10), Name: t.action, Arguments: args}
	isRegistration := aitools.IsRegistrationTool(c.name)
	c.direct = !isRegistration && operation.IsExecutionTool(t.action)
	isMemory := aitools.IsMemoryTool(aitools.LatestExecutionVersion, c.name)
	var out aitools.Outcome
	switch {
	case isRegistration:
		out, err = s.registration.Execute(ctx, g.Actor, call, registration.Access{
			Check: check, AllowsHost: g.AllowsHost,
			CheckTx: func(ctx context.Context, tx *sql.Tx) error {
				live, err := s.grants.CheckTx(ctx, tx, g.ID)
				return checkLive(g, c.name, live, err)
			},
		})
	case certificateTool(c.name):
		out, err = s.certificateCall(ctx, c.grant, call)
	case c.name == "asset_list_execution_targets" && g.HasScope(oauth.SSHCertificateScope):
		out, err = s.sshTargets(ctx, c, call)
	case c.name == "asset_list" && certificateInventoryOnly(g):
		out, err = s.sshInventory(ctx, g, call, check)
	case isMemory:
		out, err = s.extensions.ExecuteMemory(ctx, g.Actor, call, g, check)
	case c.direct:
		out, err = s.direct(ctx, c, call)
	default:
		if call.Name == "list_assets_inventory" && !g.HasScope("monitor") {
			call.Name = "list_assets"
		}
		out, err = scoped.Execute(ctx, g.Actor, call)
	}
	status := "succeeded"
	switch {
	case errors.Is(err, aitools.ErrContextRevoked), errors.Is(err, authz.ErrDenied):
		status = "denied"
	case out.Stop || errors.Is(err, memory.ErrOutcomeUnknown) || errors.Is(err, operation.ErrOutcomeUnknown):
		status = "unknown"
	case err != nil || out.Failed:
		status = "failed"
	}
	if s.finish(ctx, c, out, status) != nil {
		return failure("unknown_outcome", "Could not record the outcome. Verify state before repeating an operation.")
	}
	if err != nil {
		return t.toolError(err)
	}
	if isRegistration {
		// Creation returns a receipt, not access to the new resource. Never
		// expand a limited selection or require it to include a brand-new ID.
		if err = check(ctx); err != nil {
			return t.toolError(err)
		}
		if out.Failed {
			return result(out.Data, true)
		}
	} else if isMemory {
		if check(ctx) != nil || s.extensions.CheckMemory(ctx, g.Actor, out.Refs, g) != nil {
			return t.toolError(aitools.ErrContextRevoked)
		}
	} else if err = scoped.Check(ctx, g.Actor, out.Refs); err != nil {
		return t.toolError(err)
	}
	return result(map[string]any{"work_id": c.handle, "data": out.Data}, out.Failed)
}

func (t tool) toolError(err error) *sdk.CallToolResult {
	switch {
	case errors.Is(err, sshgate.ErrConflict):
		return failure("key_conflict", "Use ssh_list_certificates to check whether this key has already been used. Never reuse a personal key.")
	case errors.Is(err, sshgate.ErrInvalid):
		return failure("invalid_arguments", "Use a fresh Ed25519 public key and the exact host and route. Check certificate lifetime limits.")
	case errors.Is(err, memory.ErrConflict):
		return failure("version_conflict", "Read the latest memory version and reconsider the change.")
	case errors.Is(err, memory.ErrOutcomeUnknown):
		return failure("outcome_unknown", "Verify the memory and its history before making another change.")
	case errors.Is(err, aitools.ErrInvalid):
		if t.mcp.Name == "asset_execute_shell" {
			return failure("invalid_arguments", shellArguments)
		}
		return failure("invalid_arguments", "Check the tool's input schema and required identifiers.")
	case errors.Is(err, aitools.ErrContextRevoked), errors.Is(err, authz.ErrDenied), errors.Is(err, sql.ErrNoRows), errors.Is(err, authz.ErrNotFound):
		return failure("access_denied", "This work or resource is unavailable to this client.")
	case errors.Is(err, operation.ErrOutcomeUnknown):
		return failure("outcome_unknown", "Outcome unknown. Check the original execution before taking further action.")
	case errors.Is(err, aitools.ErrResultTooLarge):
		return failure("result_too_large", "Narrow the query or request a smaller page.")
	default:
		if code := operation.ExecutionErrorCode(err); code != "execution_failed" && code != "approval_required" {
			if code == "invalid_execution_arguments" && t.mcp.Name == "asset_execute_shell" {
				return failure(code, shellArguments)
			}
			if code == "execution_invalid" {
				return failure(code, "Check the operation, original work_id and session_id.")
			}
			return failure(code, operation.ExecutionErrorMessage(err))
		}
		return failure("unavailable", "The operation could not be completed. Check the resource and grant.")
	}
}
