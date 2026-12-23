package authz

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

var (
	ErrDenied        = errors.New("权限不足")
	ErrInvalid       = errors.New("用户或授权参数无效")
	ErrConflict      = errors.New("用户名已存在，或操作会导致没有可用管理员")
	ErrNotFound      = errors.New("用户或资产不存在")
	ErrRemoveSelf    = errors.New("不能移除当前登录账户")
	ErrGrantConflict = errors.New("grants changed while editing")
)

// Service serializes local session admission with access changes. Every decision
// reads current database facts; no user role or grant is trusted from the client.
type Service struct {
	db     *sql.DB
	audit  *auth.Service
	ids    *idgen.Generator
	access sync.RWMutex
	mu     sync.Mutex
	active map[*lease]struct{}
}

type lease struct {
	user       *auth.User
	host       idgen.ID
	connection idgen.ID
	action     Action
	token      string
	check      func(context.Context) error
	ctx        context.Context
	cancel     context.CancelFunc
}

func NewService(db *sql.DB, audit *auth.Service, ids *idgen.Generator) *Service {
	return &Service{db: db, audit: audit, ids: ids, active: make(map[*lease]struct{})}
}

func (s *Service) IsAdmin(ctx context.Context, user *auth.User) (bool, error) {
	if user == nil || user.ID <= 0 {
		return false, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", user.ID).Scan(&ok)
	return ok, err
}

const visibleHosts = `
FROM users u CROSS JOIN hosts h
LEFT JOIN host_grants g ON g.user_id=u.id AND g.host_id=h.id
WHERE u.id=$1 AND u.enabled AND h.removed_at IS NULL
AND (u.role='admin' OR g.user_id IS NOT NULL)`

const visibleHostQuery = "SELECT h.id " + visibleHosts

// HostCapabilities is only a discovery hint. Operation admission must still
// check the exact target and action with CanPerformHost/CanUseSSH.
type HostCapabilities struct {
	View, DockerView, AgentTerminal, SSHTerminal bool
}

// HostCapabilitiesFor returns the union of current rights on the selected
// hosts in one read. An empty selection with all=false has no capabilities.
func (s *Service) HostCapabilitiesFor(ctx context.Context, user *auth.User, all bool, hosts []idgen.ID) (HostCapabilities, error) {
	var caps HostCapabilities
	if user == nil || user.ID <= 0 || !all && len(hosts) == 0 {
		return caps, nil
	}
	ids := make([]int64, len(hosts))
	for i, id := range hosts {
		ids[i] = int64(id)
	}
	err := s.db.QueryRowContext(ctx, `SELECT count(*)>0,
	COALESCE(bool_or(u.role='admin' OR g.docker_view),false),
    COALESCE(bool_or(u.role='admin' OR g.agent_terminal),false),
    COALESCE(bool_or(u.role='admin' OR EXISTS (
       SELECT 1 FROM ssh_connection_grants sg WHERE sg.user_id=u.id AND sg.host_id=h.id
    )),false) `+visibleHosts+`
	AND ($2 OR h.id=ANY($3::bigint[]))`, user.ID, all, ids).Scan(&caps.View, &caps.DockerView, &caps.AgentTerminal, &caps.SSHTerminal)
	return caps, err
}

func (s *Service) CanAccessHost(ctx context.Context, user *auth.User, host idgen.ID) (bool, error) {
	if user == nil || user.ID <= 0 || host <= 0 {
		return false, nil
	}
	var allowed bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS ("+visibleHostQuery+" AND h.id=$2)", user.ID, host).Scan(&allowed)
	return allowed, err
}

// VisibleHostIDs applies the host view policy in one read for aggregate views.
func (s *Service) VisibleHostIDs(ctx context.Context, user *auth.User) ([]idgen.ID, error) {
	if user == nil || user.ID <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, visibleHostQuery, user.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []idgen.ID
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		hosts = append(hosts, id)
	}
	return hosts, rows.Err()
}

func (s *Service) CanPerformHost(ctx context.Context, user *auth.User, host idgen.ID, action Action) (bool, error) {
	if user == nil || user.ID <= 0 || host <= 0 {
		return false, nil
	}
	switch action {
	case View:
		return s.CanAccessHost(ctx, user, host)
	case AgentTerminal, SSHTerminal, ManageSSH, VNCDesktop, RDPDesktop, DockerView, DockerLogs, DockerControl:
	default:
		return false, nil
	}
	return canPerformHost(ctx, s.db, user, host, action)
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func canPerformHost(ctx context.Context, query rowQuerier, user *auth.User, host idgen.ID, action Action) (bool, error) {
	var ok bool
	err := query.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM users u CROSS JOIN hosts h
LEFT JOIN host_grants g ON g.user_id=u.id AND g.host_id=h.id
WHERE u.id=$1 AND u.enabled AND h.id=$2 AND h.removed_at IS NULL
AND ($3 <> 'desktop.rdp' OR EXISTS (SELECT 1 FROM rdp_desktops d WHERE d.host_id=h.id))
AND ($3 <> 'desktop.vnc' OR EXISTS (SELECT 1 FROM vnc_desktops d WHERE d.host_id=h.id))
AND (u.role='admin' OR (g.user_id IS NOT NULL AND (
 $3='host.view'
 OR ($3='terminal.agent' AND g.agent_terminal)
 OR ($3='terminal.ssh' AND EXISTS (
    SELECT 1 FROM ssh_connection_grants sg WHERE sg.user_id=u.id AND sg.host_id=h.id
 ))
 OR ($3='desktop.vnc' AND EXISTS (SELECT 1 FROM vnc_connection_grants dg WHERE dg.user_id=u.id AND dg.host_id=h.id))
 OR ($3='desktop.rdp' AND EXISTS (SELECT 1 FROM rdp_connection_grants dg WHERE dg.user_id=u.id AND dg.host_id=h.id))
 OR ($3='docker.view' AND g.docker_view)
 OR ($3='docker.logs' AND g.docker_view AND g.docker_logs)
 OR ($3='docker.control' AND g.docker_view AND g.docker_control)
))))`, user.ID, host, string(action)).Scan(&ok)
	return ok, err
}

func (s *Service) SSHGrantCount(ctx context.Context, user, host idgen.ID) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM ssh_connection_grants
WHERE user_id=$1 AND host_id=$2`, user, host).Scan(&count)
	return count, err
}

func (s *Service) CanUseSSH(ctx context.Context, user *auth.User, host, connection idgen.ID) (bool, error) {
	if user == nil || user.ID <= 0 || host <= 0 || connection <= 0 {
		return false, nil
	}
	var allowed bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM users u CROSS JOIN ssh_connections c JOIN hosts h ON h.id=c.host_id
WHERE h.removed_at IS NULL AND u.id=$1 AND u.enabled AND c.host_id=$2 AND c.id=$3
AND (u.role='admin' OR EXISTS (
    SELECT 1 FROM ssh_connection_grants g
    WHERE g.user_id=u.id AND g.host_id=c.host_id AND g.connection_id=c.id
)))`, user.ID, host, connection).Scan(&allowed)
	return allowed, err
}

func (s *Service) validLease(ctx context.Context, l *lease) bool {
	var ok bool
	var err error
	if l.action == SSHTerminal {
		ok, err = s.CanUseSSH(ctx, l.user, l.host, l.connection)
	} else if desktopProtocol(l.action) != "" && l.connection > 0 {
		ok, err = s.CanUseDesktop(ctx, l.user, l.host, l.connection, l.action)
	} else {
		ok, err = s.CanPerformHost(ctx, l.user, l.host, l.action)
	}
	if err != nil || !ok {
		return false
	}
	if l.check != nil {
		return l.check(ctx) == nil
	}
	if l.token == "" {
		return false
	}
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions
WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>now())`, secrets.Hash(l.token), l.user.ID).Scan(&ok)
	return err == nil && ok
}

// BeginSession holds the admission read lock through remote startup, so a local
// revocation cannot commit between the final check and dispatch. The caller must
// stop its transport on context cancellation and invoke release on every exit.
func (s *Service) BeginSession(ctx context.Context, user *auth.User, host idgen.ID, action Action, token string, start func(context.Context) error) (context.Context, func(), error) {
	return s.beginSession(ctx, user, host, action, 0, token, nil, start)
}

func (s *Service) BeginSSHSession(ctx context.Context, user *auth.User, host, connection idgen.ID, token string, start func(context.Context) error) (context.Context, func(), error) {
	return s.beginSession(ctx, user, host, SSHTerminal, connection, token, nil, start)
}

func (s *Service) BeginDesktopSession(ctx context.Context, user *auth.User, host, connection idgen.ID, action Action, token string, start func(context.Context) error) (context.Context, func(), error) {
	if desktopProtocol(action) == "" || connection <= 0 {
		return nil, nil, ErrDenied
	}
	return s.beginSession(ctx, user, host, action, connection, token, nil, start)
}

// BeginGrantedSession applies the same host ACL and revocation monitoring to
// an independently authenticated grant. An absent validator never grants access.
func (s *Service) BeginGrantedSession(ctx context.Context, user *auth.User, host idgen.ID, action Action, connection idgen.ID, check func(context.Context) error, start func(context.Context) error) (context.Context, func(), error) {
	if check == nil {
		return nil, nil, ErrDenied
	}
	return s.beginSession(ctx, user, host, action, connection, "", check, start)
}

func (s *Service) beginSession(ctx context.Context, user *auth.User, host idgen.ID, action Action, connection idgen.ID, token string, check func(context.Context) error, start func(context.Context) error) (context.Context, func(), error) {
	s.access.RLock()
	defer s.access.RUnlock()
	sessionCtx, cancel := context.WithCancel(ctx)
	l := &lease{user: user, host: host, action: action, connection: connection, token: token, check: check, ctx: sessionCtx, cancel: cancel}
	checkCtx, checkCancel := context.WithTimeout(sessionCtx, 3*time.Second)
	valid := s.validLease(checkCtx, l)
	checkCancel()
	if !valid {
		cancel()
		return nil, nil, ErrDenied
	}
	if err := start(sessionCtx); err != nil {
		cancel()
		return nil, nil, err
	}
	s.mu.Lock()
	s.active[l] = struct{}{}
	s.mu.Unlock()
	release := func() {
		cancel()
		s.mu.Lock()
		delete(s.active, l)
		s.mu.Unlock()
	}
	go func() {
		defer release()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(sessionCtx, 3*time.Second)
				valid := s.validLease(checkCtx, l)
				stop()
				if !valid {
					return
				}
			}
		}
	}()
	return sessionCtx, release, nil
}

// RemoveHostAccess serializes asset removal with local session admission.
func (s *Service) RemoveHostAccess(host idgen.ID, remove func() error) error {
	s.access.Lock()
	defer s.access.Unlock()
	if err := remove(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for l := range s.active {
		if l.host == host {
			l.cancel()
		}
	}
	return nil
}

// Called after a committed access change while the admission write lock is held.
func (s *Service) recheck(user idgen.ID) {
	s.mu.Lock()
	leases := make([]*lease, 0, len(s.active))
	for l := range s.active {
		if l.user.ID == user {
			leases = append(leases, l)
		}
	}
	s.mu.Unlock()
	for _, l := range leases {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		valid := s.validLease(ctx, l)
		cancel()
		if !valid {
			l.cancel()
		}
	}
}

// CanManageSSHInTx rechecks permissions after network probing. The user row lock
// serializes the eventual config write with role/enable changes until commit.
func (s *Service) CanManageSSHInTx(ctx context.Context, tx *sql.Tx, user *auth.User, host idgen.ID) (bool, error) {
	if user == nil || user.ID <= 0 {
		return false, nil
	}
	var id idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 FOR SHARE", user.ID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return canPerformHost(ctx, tx, user, host, ManageSSH)
}
