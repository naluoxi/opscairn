package operation

import (
	"context"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// DirectCall is supplied by a trusted transport after authentication. Check
// verifies the live grant, workspace, actor, scope and target. It must remain
// valid across token refreshes and after the HTTP request has returned.
type DirectCall struct {
	Actor                   *auth.User
	GrantID, WorkID, CallID idgen.ID
	Check                   func(context.Context, string, ResourceRef) error
}

// directAccess is immutable. Retained execution sessions carry their original
// scope so a file-only session cannot become a command shell.
type directAccess struct {
	DirectCall
	scope string
}

type executionOwner struct {
	actor        *auth.User
	token        string
	conversation idgen.ID
	direct       *directAccess
}

func panelOwner(actor *auth.User, token string, conversation idgen.ID) executionOwner {
	return executionOwner{actor: actor, token: token, conversation: conversation}
}

func (o executionOwner) login() string {
	if o.direct != nil {
		// Domain separation from the digests of browser login credentials.
		return "direct:" + secrets.Hash(fmt.Sprintf("%d:%d", o.direct.GrantID, o.direct.WorkID))
	}
	return secrets.Hash(o.token)
}

func (o executionOwner) conversationID() any {
	if o.direct != nil {
		return nil
	}
	return o.conversation
}

func (o executionOwner) owns(item *managedExecution) bool {
	if item == nil || item.owner != o.actor.ID || item.login != o.login() || item.conversation != o.conversation {
		return false
	}
	if item.direct == nil || o.direct == nil {
		return item.direct == o.direct
	}
	return o.direct.GrantID == item.direct.GrantID && o.direct.WorkID == item.direct.WorkID
}

func (o executionOwner) withScope(scope string) executionOwner {
	if o.direct != nil {
		o.direct = &directAccess{DirectCall: o.direct.DirectCall, scope: scope}
	}
	return o
}

func (d *directAccess) check(ctx context.Context, target ResourceRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d == nil || d.Check == nil || d.scope == "" || d.Check(ctx, d.scope, target) != nil {
		return authz.ErrDenied
	}
	if d.scope == "files.write" && d.Check(ctx, "files.read", target) != nil {
		return authz.ErrDenied
	}
	return nil
}

func (d *directAccess) databaseCheck(target ResourceRef) func(context.Context) error {
	return func(ctx context.Context) error { return d.check(ctx, target) }
}

func (s *ExecutionService) checkOwner(ctx context.Context, owner executionOwner, b executionBinding) error {
	if owner.direct == nil {
		return s.resource(ctx, owner.actor, owner.token, b)
	}
	if err := owner.direct.check(ctx, b.Resource); err != nil {
		return err
	}
	allowed, err := s.canAccessBinding(ctx, owner.actor, b)
	if err != nil || !allowed {
		return authz.ErrDenied
	}
	// The original target must still be present under the saved identity.
	switch {
	case b.SSH.ID != 0:
		if s.ssh == nil {
			return authz.ErrDenied
		}
		target, err := s.ssh.ExecutionTarget(ctx, owner.actor, b.Resource.ID, b.SSH.ID)
		if err != nil || target.Fingerprint != b.SSH.Fingerprint {
			return authz.ErrDenied
		}
	case b.AgentID != "":
		if s.hub == nil {
			return authz.ErrDenied
		}
		var active bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE id=$1 AND host_id=$2 AND revoked_at IS NULL)`, b.AgentID, b.Resource.ID).Scan(&active); err != nil || !active {
			return authz.ErrDenied
		}
	case b.DatabaseVersion != 0:
		var active bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM database_connections WHERE id=$1 AND version=$2 AND NOT archived)`, b.Resource.ID, b.DatabaseVersion).Scan(&active); err != nil || !active {
			return authz.ErrDenied
		}
	}
	return nil
}
