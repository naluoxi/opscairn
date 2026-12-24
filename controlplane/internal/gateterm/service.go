// Package gateterm adapts an authenticated, preselected SSH access route to
// the same terminal transports and live host permissions as the Web terminal.
package gateterm

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

type Service struct {
	db     *sql.DB
	access *authz.Service
	hub    *agentapi.Hub
	saved  *sshaccess.Service
	audit  *auth.Service
}

func New(db *sql.DB, access *authz.Service, hub *agentapi.Hub, saved *sshaccess.Service, audit *auth.Service) *Service {
	return &Service{db: db, access: access, hub: hub, saved: saved, audit: audit}
}

// Target carries stable IDs from ssh_access_targets. A zero ConnectionID
// selects the exact Agent identity. Otherwise Binding is the SSH trust version.
type Target struct {
	HostID, ConnectionID idgen.ID
	Binding              string
}

func (s *Service) boundHost(ctx context.Context, target Target) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT host_name FROM ssh_access_targets
WHERE host_id=$1 AND COALESCE(ssh_connection_id,0)=$2 AND binding=$3`,
		target.HostID, target.ConnectionID, target.Binding).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", authz.ErrDenied
	}
	return name, err
}

type stream interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

type Terminal interface {
	stream
	SessionID() string
}

type terminal struct {
	stream
	sessionID string
	release   func()
	recordEnd func()
	once      sync.Once
	err       error
}

func (t *terminal) SessionID() string { return t.sessionID }

func (t *terminal) Close() error {
	t.once.Do(func() {
		if t.release != nil {
			t.release()
		}
		t.err = t.stream.Close()
		t.recordEnd()
	})
	return t.err
}

// begin applies exactly the same live Agent or saved SSH terminal lease
// to interactive sessions and forwarding. A caller must close an initialized
// transport on failure, including a grant revoked during remote startup.
func (s *Service) begin(ctx context.Context, actor *auth.User, target Target, validate, start func(context.Context) error) (context.Context, func(), error) {
	if actor == nil || actor.ID <= 0 || validate == nil || target.HostID <= 0 || target.ConnectionID < 0 || target.Binding == "" {
		return nil, nil, authz.ErrDenied
	}
	action := authz.AgentTerminal
	if target.ConnectionID != 0 {
		action = authz.SSHTerminal
	}
	check := func(ctx context.Context) error {
		if err := validate(ctx); err != nil {
			return err
		}
		_, err := s.boundHost(ctx, target)
		return err
	}
	session, release, err := s.access.BeginGrantedSession(ctx, actor, target.HostID, action, target.ConnectionID, check, start)
	if err != nil {
		return nil, nil, err
	}
	// A credential may be revoked during an upstream handshake.
	if err := s.verify(session, actor, target, validate); err != nil {
		release()
		return nil, nil, err
	}
	return session, release, nil
}

// verify also guards each incoming reverse connection before it can carry data.
func (s *Service) verify(ctx context.Context, actor *auth.User, target Target, validate func(context.Context) error) error {
	ctx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := validate(ctx); err != nil {
		return err
	}
	if _, err := s.boundHost(ctx, target); err != nil {
		return err
	}
	var allowed bool
	var err error
	if target.ConnectionID == 0 {
		allowed, err = s.access.CanPerformHost(ctx, actor, target.HostID, authz.AgentTerminal)
	} else {
		allowed, err = s.access.CanUseSSH(ctx, actor, target.HostID, target.ConnectionID)
	}
	if err != nil || !allowed {
		return authz.ErrDenied
	}
	return ctx.Err()
}

// Open requires both the gateway's live grant and the exact terminal ACL.
// ctx covers the whole session. The caller must Close on every exit, including
// EOF. Revocation also closes the transport if a client stops reading.
func (s *Service) Open(ctx context.Context, actor *auth.User, target Target, cols, rows int, validate func(context.Context) error) (Terminal, error) {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return nil, authz.ErrDenied
	}
	var t *terminal
	session, release, err := s.begin(ctx, actor, target, validate, func(ctx context.Context) error {
		if target.ConnectionID == 0 {
			var err error
			t, err = s.openAgent(ctx, actor, target, cols, rows)
			return err
		}
		if s.saved == nil {
			return authz.ErrDenied
		}
		remote, id, err := s.saved.OpenBoundTerminal(ctx, actor, target.HostID, target.ConnectionID, target.Binding, cols, rows)
		if err != nil {
			return err
		}
		t = &terminal{stream: remote, sessionID: id, recordEnd: func() { s.saved.RecordClose(actor, target.ConnectionID, id) }}
		return nil
	})
	if err != nil {
		if t != nil {
			t.Close()
		}
		return nil, err
	}
	t.release = release
	context.AfterFunc(session, func() { t.Close() })
	return t, nil
}

func (s *Service) openAgent(ctx context.Context, actor *auth.User, target Target, cols, rows int) (*terminal, error) {
	if s.hub == nil || s.audit == nil {
		return nil, authz.ErrDenied
	}
	name, err := s.boundHost(ctx, target)
	if err != nil {
		return nil, err
	}
	id := uuid.NewString()
	detail := auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", AgentID: target.Binding,
		HostID: target.HostID, SessionID: id, Cols: cols, Rows: rows,
		ResourceType: "asset", ResourceName: name, HostName: name, AgentName: name,
	}
	record := func(ctx context.Context, action, outcome string) error {
		auditCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		detail.Outcome = outcome
		return s.audit.AuditEvent(auditCtx, actor.Username, action, target.Binding, detail)
	}
	if err := record(ctx, "terminal.open.requested", "requested"); err != nil {
		return nil, err
	}
	remote, err := s.hub.OpenPTY(ctx, target.Binding, id, cols, rows)
	if err != nil {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			detail.ReasonCode = "agent_updating"
		}
		_ = record(context.Background(), "terminal.close", "failed")
		return nil, err
	}
	t := &terminal{stream: remote, sessionID: id, recordEnd: func() { _ = record(context.Background(), "terminal.close", "unknown") }}
	if err := record(ctx, "terminal.open.dispatched", "dispatched"); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}
