package sandboxapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type ManagedVolume struct {
	workspace.Volume
	Conversation idgen.ID `json:"conversation_id"`
	Title        string   `json:"title"`
	Username     string   `json:"username"`
	Owned        bool     `json:"owned"`
	Archived     bool     `json:"archived"`
}

// Resolve ownership in the Panel. The node sees only random mapping IDs.
// A mapping alone is not evidence that a volume has ever been prepared.
func (s *Service) Inventory(ctx context.Context, actor *auth.User, chat idgen.ID) ([]ManagedVolume, error) {
	out := []ManagedVolume{}
	if actor == nil {
		return nil, authz.ErrDenied
	}
	if chat == 0 {
		if err := s.settings.CheckAdmin(ctx, actor); err != nil {
			return nil, err
		}
	}
	// A replacement connector must never receive the retired node's mapping
	// IDs. Bind this read to the connection before looking up the mappings.
	n := s.readyNode()
	rows, err := s.db.QueryContext(ctx, `SELECT v.workspace_id,c.id,c.user_id=$1,c.archived,u.username,
 CASE WHEN c.user_id=$1 THEN c.title ELSE '' END
 FROM ai_workspace_volumes v JOIN ai_conversations c ON c.id=v.conversation_id
 JOIN users u ON u.id=c.user_id
 JOIN users a ON a.id=$1 AND a.enabled
 WHERE ($2::bigint=0 AND a.role='admin') OR (c.id=$2 AND c.user_id=$1)
 ORDER BY c.updated_at DESC,c.id DESC`, actor.ID, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]ManagedVolume{}
	var ids []string
	for rows.Next() {
		var v ManagedVolume
		if err = rows.Scan(&v.WorkspaceID, &v.Conversation, &v.Owned, &v.Archived, &v.Username, &v.Title); err != nil {
			return nil, err
		}
		ids = append(ids, v.WorkspaceID)
		byID[v.WorkspaceID] = v
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}
	if n == nil {
		return nil, ErrOffline
	}
	for len(ids) > 0 {
		page := ids[:min(100, len(ids))]
		ids = ids[len(page):]
		res, err := s.call(ctx, n, workspace.Request{Tool: "inventory", IDs: page}, nil, nil)
		if err != nil {
			return nil, err
		}
		var volumes []workspace.Volume
		if res.Code != "" || json.Unmarshal(res.Value, &volumes) != nil {
			return nil, ErrUnknown
		}
		for _, item := range volumes {
			v, ok := byID[item.WorkspaceID]
			if !ok {
				return nil, ErrUnknown
			}
			delete(byID, item.WorkspaceID)
			v.Volume = item
			v.WorkspaceID = ""
			out = append(out, v)
		}
	}
	return out, nil
}

type Management struct {
	Action   string `json:"action"`
	Instance string `json:"instance"`
	Revision string `json:"revision"`
	Path     string `json:"path"`
	After    string `json:"after"`
}

// Unlike Execute, never insert mappings or allow a caller-specified tool,
// command or volume path. Administrator privileges only extend lifecycle access.
func (s *Service) Manage(ctx context.Context, actor *auth.User, chat idgen.ID, admin bool, in Management, export func(context.Context, int64, []byte) error) (workspace.Result, error) {
	var empty workspace.Result
	if actor == nil || chat <= 0 || len(in.Instance) != 32 {
		return empty, authz.ErrDenied
	}
	req := workspace.Request{Instance: in.Instance, Revision: in.Revision}
	switch in.Action {
	case "release", "pin", "unpin", "remove", "remove_pinned":
		if len(in.Revision) != 32 {
			return empty, authz.ErrDenied
		}
		req.Tool = in.Action
	case "browse", "preview", "download":
		if admin {
			return empty, authz.ErrDenied
		}
		req.Path = in.Path
		switch in.Action {
		case "browse":
			req.Tool = "browse"
			req.After = in.After
		case "preview":
			req.Tool = "workspace_read_file"
		case "download":
			req.Tool = "workspace_export"
			req.Export = export
			req.Limit = workspace.MaxTransferBytes
		}
	default:
		return empty, authz.ErrDenied
	}
	if !req.ValidTransfer() {
		return empty, authz.ErrDenied
	}
	n := s.readyNode()
	if n == nil {
		return empty, ErrOffline
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	var guard string
	err = tx.QueryRowContext(ctx, `SELECT v.workspace_id,v.pin_guard
 FROM ai_workspace_volumes v JOIN ai_conversations c ON c.id=v.conversation_id
 JOIN users a ON a.id=$1 AND a.enabled
 JOIN ai_workspace_node n ON n.identity=$3
 WHERE c.id=$2 AND (($4 AND a.role='admin') OR (NOT $4 AND c.user_id=$1))
 FOR UPDATE OF v`, actor.ID, chat, n.identity, admin).Scan(&req.WorkspaceID, &guard)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, authz.ErrDenied
	}
	if err != nil {
		return empty, err
	}
	// Commit the confirmation requirement BEFORE pinning, including if the
	// result is lost. Never clear a newer pin on a delayed acknowledgement.
	previous := guard
	if in.Action == "pin" {
		guard = secrets.RandomHex(16)
		if _, err = tx.ExecContext(ctx, "UPDATE ai_workspace_volumes SET pin_guard=$2 WHERE workspace_id=$1", req.WorkspaceID, guard); err != nil {
			return empty, err
		}
	}
	action := "ai.workspace." + in.Action
	target := fmt.Sprint(chat)
	if err = s.audit.AuditEventInTx(ctx, tx, actor.Username, action, target, auth.UserAudit(actor.ID, "requested", "")); err != nil {
		return empty, err
	}
	if err = tx.Commit(); err != nil {
		return empty, err
	}
	// Order dispatch against conversation deletion, exactly as for tool calls.
	lock, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer lock.Rollback()
	var locked string
	if err = lock.QueryRowContext(ctx, "SELECT workspace_id FROM ai_workspace_volumes WHERE workspace_id=$1 AND conversation_id=$2 FOR SHARE", req.WorkspaceID, chat).Scan(&locked); err != nil {
		return empty, authz.ErrDenied
	}
	res, err := s.call(ctx, n, req, nil, lock)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	detail := auth.UserAudit(actor.ID, "succeeded", "")
	if err != nil {
		detail.Outcome = "unknown"
	} else if res.Code == "workspace_cleanup_pending" {
		detail.Outcome, detail.ReasonCode = "dispatched", "cleanup_pending"
	} else if res.Code != "" {
		detail.Outcome = "failed"
	}
	// Once a confirmed removal is journaled, the connector finishes it even
	// after a restart. Do not carry its pin over to the next volume.
	removing := in.Action == "remove_pinned" || in.Action == "remove"
	clearGuard := err == nil && (res.Code == "" && in.Action == "unpin" ||
		removing && (res.Code == "" || res.Code == "workspace_cleanup_pending"))
	// Only definite refusals can restore the previous guard. A disconnected
	// or timed-out pin may already be durable on the node.
	refused := err == nil && (res.Code == "workspace_busy" || res.Code == "workspace_changed" || res.Code == "workspace_concurrency_limit" || res.Code == "workspace_invalid_request")
	if clearGuard || in.Action == "pin" && refused {
		next := ""
		if !clearGuard {
			next = previous
		}
		_, err = s.db.ExecContext(finish, `UPDATE ai_workspace_volumes SET pin_guard=$3 WHERE workspace_id=$1 AND pin_guard=$2`, req.WorkspaceID, guard, next)
		if err != nil {
			detail.Outcome = "unknown"
		}
	}
	auditErr := s.audit.AuditEvent(finish, actor.Username, action, target, detail)
	if err == nil && auditErr != nil {
		err = ErrUnknown
	}
	return res, err
}
