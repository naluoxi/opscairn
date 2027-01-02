package dbworkspace

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// ExecutionSession is separate from browser-owned workspace transactions.
// Operation owns the handle and admits each action for the original owner.
type ExecutionSession struct {
	ID         idgen.ID
	service    *Service
	actor      *auth.User
	login      string
	connection Connection
	core       *executionDatabaseSession
	ctx        context.Context
	cancel     context.CancelFunc
	live       atomic.Bool
	once       sync.Once
	initialize sync.Mutex
	release    func()
}

func (s *Service) OpenExecutionSession(ctx context.Context, actor *auth.User, token string, connection idgen.ID) (*ExecutionSession, error) {
	return s.OpenExecutionSessionAtVersion(ctx, actor, token, connection, 0)
}

// OpenExecutionSessionAtVersion binds an Operation's saved engine and target to
// the exact connection version sealed before its open approval/dispatch.
func (s *Service) OpenExecutionSessionAtVersion(ctx context.Context, actor *auth.User, token string, connection idgen.ID, expectedVersion idgen.Long) (*ExecutionSession, error) {
	return s.openExecutionSession(ctx, actor, token, nil, 0, connection, expectedVersion)
}

// OpenDirectExecutionSession retains a live grant with the pinned connection.
// Only callers holding the returned handle can operate this session.
func (s *Service) OpenDirectExecutionSession(ctx context.Context, actor *auth.User, check func(context.Context) error, connection idgen.ID, expectedVersion idgen.Long) (*ExecutionSession, error) {
	if expectedVersion <= 0 {
		return nil, ErrInvalid
	}
	return s.openExecutionSession(ctx, actor, "", &directGrant{check}, 0, connection, expectedVersion)
}

func (s *Service) OpenConversationSession(ctx context.Context, actor *auth.User, token string, conversation, connection idgen.ID, version idgen.Long) (*ExecutionSession, error) {
	if conversation <= 0 || actor == nil || token == "" || !s.valid(ctx, actor, connection, version, secrets.Hash(token), true) {
		return nil, authz.ErrDenied
	}
	return s.openExecutionSession(ctx, actor, token, nil, conversation, connection, version)
}

func (s *Service) openExecutionSession(ctx context.Context, actor *auth.User, token string, grant *directGrant, conversation, connection idgen.ID, expectedVersion idgen.Long) (*ExecutionSession, error) {
	// The persistent session can execute writes and own a read-write transaction.
	// Standalone reads run through QueryReadOnly.
	c, err := s.connection(ctx, actor, connection, true)
	if err != nil {
		return nil, err
	}
	if expectedVersion != 0 && c.Version != expectedVersion {
		return nil, ErrConflict
	}
	if c.JDBCDriverID != "" && c.Engine != "postgres" && !isMySQL(c.Engine) && c.Engine != "oracle" {
		return nil, ErrJDBCAdmission
	}
	if c.Engine != "postgres" && !((isMySQL(c.Engine) || c.Engine == "oracle") && c.JDBCDriverID != "") {
		return nil, ErrQueryCapability
	}
	c.bindExecution(token, grant, true)
	c.conversation = conversation
	if !s.validConnection(ctx, actor, c) {
		return nil, authz.ErrDenied
	}
	release, err := s.slot(ctx)
	if err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(context.Background())
	item := &ExecutionSession{ID: s.ids.NewID(), service: s, actor: actor, login: c.sessionHash, connection: c, ctx: lifetime, cancel: cancel, release: release}
	item.live.Store(true)
	item.initialize.Lock()
	s.mu.Lock()
	if s.userDatabaseUsageLocked(actor.ID) >= 2 {
		s.mu.Unlock()
		release()
		cancel()
		item.initialize.Unlock()
		return nil, ErrBusy
	}
	s.executionSessions[item.ID] = item
	s.mu.Unlock()
	fail := func(err error) (*ExecutionSession, error) {
		item.initialize.Unlock()
		item.Close()
		return nil, err
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.execution.open", fmt.Sprint(item.ID), executionRequestAudit(ctx, actor, c, fmt.Sprint(connection))); err != nil {
		return fail(err)
	}
	if grant != nil && !s.validConnection(ctx, actor, c) {
		return fail(authz.ErrDenied)
	}
	db, err := s.open(lifetime, c)
	if err != nil {
		return fail(remoteError(err))
	}
	item.core, err = openExecutionDatabaseSessionForEngine(lifetime, db, c.Engine)
	if err != nil {
		db.Close()
		return fail(err)
	}
	item.initialize.Unlock()
	go func() {
		defer db.Close()
		defer item.Close()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(lifetime, 3*time.Second)
				valid := item.live.Load() && s.validConnection(checkCtx, actor, c)
				stop()
				if !valid {
					return
				}
			}
		}
	}()
	return item, nil
}

func (s *ExecutionSession) valid(ctx context.Context, actor *auth.User, token string) bool {
	c := s.connection
	if c.direct != nil || !s.live.Load() || actor == nil || s.actor.ID != actor.ID || token == "" {
		return false
	}
	if c.conversation == 0 {
		return secrets.Hash(token) == s.login && s.service.validConnection(ctx, actor, c)
	}
	// Operation holds the conversation-scoped handle. Check the caller's own
	// login as well as the lifetime of the original physical connection.
	return s.service.valid(ctx, actor, c.ID, c.Version, secrets.Hash(token), true) && s.service.validConnection(ctx, actor, c)
}

func (s *ExecutionSession) Snapshot() (uint64, string) {
	s.core.op.Lock()
	defer s.core.op.Unlock()
	state := "active"
	if !s.core.valid() {
		state = "lost"
	} else if s.core.failed {
		state = "failed"
	} else if s.core.tx != nil || s.core.mysql != nil && s.core.mysql.manual || s.core.oracle != nil && s.core.oracle.connection.manual {
		state = "transaction"
	}
	return s.core.revision, state
}

func (s *ExecutionSession) Apply(ctx context.Context, actor *auth.User, token, action, statement string, revision uint64) (Result, uint64, string, error) {
	return s.applyWithSQLFacts(ctx, actor, token, action, statement, revision, "", false)
}

// ApplyFullAccessSQL is selected only by the server after consuming a Full
// access Operation. It has no request flag and retains the same saved-resource
// authorization, login, pinned connection, revision and audit checks.
func (s *ExecutionSession) ApplyFullAccessSQL(ctx context.Context, actor *auth.User, token, statement string, revision uint64) (Result, uint64, string, error) {
	return s.applyWithSQLFacts(ctx, actor, token, "execute", statement, revision, "", true)
}

// ApplyWithSQLFacts is the AI execution entry point after Operation admission.
// A SQL fingerprint is mandatory for execute and cannot authorize another SQL.
func (s *ExecutionSession) ApplyWithSQLFacts(ctx context.Context, actor *auth.User, token, action, statement string, revision uint64, fingerprint string) (Result, uint64, string, error) {
	if action == "execute" && fingerprint == "" {
		return Result{}, revision, "", ErrConflict
	}
	return s.applyWithSQLFacts(ctx, actor, token, action, statement, revision, fingerprint, false)
}

func (s *ExecutionSession) applyWithSQLFacts(ctx context.Context, actor *auth.User, token, action, statement string, revision uint64, fingerprint string, fullAccess bool) (Result, uint64, string, error) {
	if !s.valid(ctx, actor, token) {
		s.Close()
		return Result{}, 0, "lost", authz.ErrDenied
	}
	return s.apply(ctx, actor, action, statement, revision, fingerprint, fullAccess)
}

func (s *ExecutionSession) ApplyDirect(ctx context.Context, action, statement string, revision uint64) (Result, uint64, string, error) {
	if s.connection.direct == nil || !s.live.Load() || !s.service.validConnection(ctx, s.actor, s.connection) {
		s.Close()
		return Result{}, 0, "lost", authz.ErrDenied
	}
	return s.apply(ctx, s.actor, action, statement, revision, "", true)
}

func (s *ExecutionSession) apply(ctx context.Context, actor *auth.User, action, statement string, revision uint64, fingerprint string, useDatabaseRole bool) (Result, uint64, string, error) {
	var result Result
	if action == "execute" && s.connection.Engine == "postgres" {
		if err := postgresWorkspaceAdmission(s.connection, statement); err != nil {
			revision, state := s.Snapshot()
			return result, revision, state, err
		}
	}
	if err := s.service.audit.AuditEvent(ctx, actor.Username, "database.execution."+action, fmt.Sprint(s.ID), executionRequestAudit(ctx, actor, s.connection, "")); err != nil {
		return result, 0, "", err
	}
	if action != "rollback" {
		if err := s.service.checkGateway(ctx, s.connection); err != nil {
			revision, state := s.Snapshot()
			return result, revision, state, err
		}
	}
	if s.connection.direct != nil && !s.service.validConnection(ctx, actor, s.connection) {
		s.Close()
		return result, 0, "lost", authz.ErrDenied
	}
	var err error
	var state string
	switch action {
	case "execute":
		if useDatabaseRole {
			result, revision, err = s.core.executeWithDatabaseRole(ctx, statement, revision)
		} else if fingerprint != "" {
			result, revision, err = s.core.executeWithSQLFacts(ctx, statement, fingerprint)
		} else {
			result, revision, err = s.core.execute(ctx, statement)
		}
	case "begin":
		revision, err = s.core.begin(ctx)
	case "commit", "rollback":
		state, err = s.core.end(ctx, revision, action == "commit")
	default:
		err = ErrInvalid
	}
	if state == "" {
		revision, state = s.Snapshot()
	}
	return result, revision, state, err
}

func (s *ExecutionSession) Close() {
	s.cancel()
	s.once.Do(func() {
		s.initialize.Lock()
		defer s.initialize.Unlock()
		s.live.Store(false)
		s.cancel()
		if s.core != nil {
			s.core.close()
		}
		s.release()
		s.service.mu.Lock()
		delete(s.service.executionSessions, s.ID)
		s.service.mu.Unlock()
	})
}

func (s *Service) closeExecutionSessions() {
	s.mu.Lock()
	items := make([]*ExecutionSession, 0, len(s.executionSessions))
	for _, item := range s.executionSessions {
		items = append(items, item)
	}
	s.mu.Unlock()
	for _, item := range items {
		item.Close()
	}
}
