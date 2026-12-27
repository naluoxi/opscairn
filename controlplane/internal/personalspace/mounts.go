package personalspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	shared "github.com/naluoxi/opscairn/proto/personalspace"
)

const mountTTL = 2 * time.Minute

// CleanupPending carries an observable cleanup result without adding a mount
// reference or extending authorization. A later retry must call Attach again.
type CleanupPending struct{ Status shared.Status }

func (*CleanupPending) Error() string { return "mount_cleanup_pending" }
func cleanupStatus(e *mountEntry) shared.Status {
	st := e.status
	if st.State != "busy" && st.State != "failed" && st.State != "unmounting" {
		st.State = "unmounting"
	}
	st.Code = "cleanup_pending"
	return st
}
func (s *Service) findMountLocked(actorID idgen.ID, agent string) *mountEntry {
	var found *mountEntry
	for _, e := range s.mounts {
		if e.user.ID != actorID || e.agent != agent {
			continue
		}
		if found == nil || (!found.stopping && e.stopping) || (e.stopping && e.status.State == "busy") {
			found = e
		}
	}
	return found
}

// MountStatus is read-only; callers provide the authenticated user's ID.
func (s *Service) MountStatus(actorID idgen.ID, agent string) (shared.Status, bool) {
	if s == nil || actorID <= 0 {
		return shared.Status{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.findMountLocked(actorID, agent)
	if e == nil {
		return shared.Status{}, false
	}
	if e.stopping {
		return cleanupStatus(e), true
	}
	return e.status, true
}

type mountEntry struct {
	op             sync.Mutex
	id, agent      string
	user           *auth.User
	host           idgen.ID
	refs           map[string]*Reference
	status         shared.Status
	ctx            context.Context
	cancel         context.CancelFunc
	next           time.Time
	expires        time.Time
	stopping       bool
	revision       uint64
	admitted       bool
	cleanupToken   string
	cleanupAction  authz.Action
	rebuild        bool
	manual         bool
	attempted      bool
	assetDisabled  bool
	terminalID     string
	agentTerminal  bool
	hasLeaseDigest bool
	leaseDigest    [32]byte
}

// Reference belongs to a browser connection. A reconnect replaces only the same
// authenticated login's opaque reference; an old socket cannot release it.
type Reference struct {
	service    *Service
	entry      *mountEntry
	key, token string
	action     authz.Action
	until      time.Time // zero while its socket remains attached
	updates    chan shared.Status
}

func (r *Reference) Updates() <-chan shared.Status { return r.updates }

func (r *Reference) Status() shared.Status {
	r.service.mu.Lock()
	defer r.service.mu.Unlock()
	if r.entry.manual && r.entry.refs[r.key] != r && !r.entry.stopping && !r.entry.assetDisabled {
		return shared.Status{ID: r.entry.id, State: "unmounted"}
	}
	return r.entry.referenceStatus()
}

// referenceStatus is read under the service mutex. Cleanup retains the
// Agent's result, while the terminal must stop presenting a revoked mount.
func (e *mountEntry) referenceStatus() shared.Status {
	if !e.manual || !e.stopping {
		return e.status
	}
	if e.status.State != "unmounted" {
		return cleanupStatus(e)
	}
	st := e.status
	if e.assetDisabled {
		st.Code = ErrAssetMountDisabled.Error()
	}
	return st
}

var ErrAssetMountDisabled = errors.New("asset_mount_disabled")

// Called under the service mutex before creating a mount entry or dispatching
// anything. Explicit mounts stay scoped to the originating terminal.
func (s *Service) selectMountLocked(actorID idgen.ID, agent, terminalID string, explicit bool) *mountEntry {
	if !explicit {
		return s.findMountLocked(actorID, agent)
	}
	for _, e := range s.mounts {
		if e.user.ID == actorID && e.agent == agent && e.terminalID == terminalID && e.status.State != "unmounted" {
			return e
		}
	}
	return nil
}

func (s *Service) checkAssetMount(ctx context.Context, host idgen.ID) error {
	var allowed bool
	if err := s.db.QueryRowContext(ctx, "SELECT allow_personal_space_mount FROM hosts WHERE id=$1", host).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrAssetMountDisabled
	}
	return nil
}

func (r *Reference) Release(explicit bool) {
	s := r.service
	s.mu.Lock()
	if r.entry.refs[r.key] == r && !r.entry.assetDisabled {
		r.entry.revision++
		r.entry.cleanupToken, r.entry.cleanupAction = r.token, r.action
		if explicit {
			delete(r.entry.refs, r.key)
			if r.entry.manual && len(r.entry.refs) == 0 {
				r.entry.stopping = true
			}
		} else {
			r.until = time.Now().Add(time.Duration(s.config.DisconnectGraceSeconds) * time.Second)
		}
		r.entry.next = time.Time{}
	}
	s.mu.Unlock()
	s.launchMount(r.entry)
}

func (s *Service) Attach(ctx context.Context, actor *auth.User, host idgen.ID, agent, token, browserRef string, action authz.Action) (*Reference, error) {
	return s.attach(ctx, actor, host, agent, token, browserRef, action, false)
}

// AttachTerminal binds an explicit mount to the server-generated terminal ID.
func (s *Service) AttachTerminal(ctx context.Context, actor *auth.User, host idgen.ID, agent, token, sessionID string) (*Reference, error) {
	return s.attach(ctx, actor, host, agent, token, sessionID, authz.AgentTerminal, true)
}

func (s *Service) attach(ctx context.Context, actor *auth.User, host idgen.ID, agent, token, browserRef string, action authz.Action, explicit bool) (*Reference, error) {
	if !s.Enabled() {
		return nil, ErrDisabled
	}
	if _, err := uuid.Parse(browserRef); err != nil || token == "" || actor == nil || actor.ID <= 0 || !mountAction(action) {
		return nil, authz.ErrDenied
	}
	resolved, err := s.auth.ResolveSession(ctx, token)
	if err != nil || resolved.ID != actor.ID {
		return nil, authz.ErrDenied
	}
	if err := s.mountAuthorized(ctx, resolved, host, agent, action); err != nil {
		return nil, err
	}
	if action == authz.VNCDesktop {
		return nil, errors.New("agent_mount_unsupported")
	}
	if st, ok := s.MountStatus(resolved.ID, agent); ok && !explicit && st.Code == "cleanup_pending" {
		return nil, &CleanupPending{Status: st}
	}
	if s.hub.Updating(agent) {
		return nil, agentapi.ErrAgentUpdating
	}
	if !s.hub.SupportsPersonalMount(agent) {
		return nil, errors.New("agent_mount_unsupported")
	}
	if explicit {
		if err := s.checkAssetMount(ctx, host); err != nil {
			return nil, err
		}
	}
	hash := sha256.Sum256([]byte(token + "\x00" + browserRef + "\x00" + string(action)))
	key := hex.EncodeToString(hash[:])
	s.mu.Lock()
	if s.closing || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, errors.New("personal_space_closed")
	}
	e := s.selectMountLocked(resolved.ID, agent, browserRef, explicit)
	if e == nil {
		if len(s.mounts) >= 128 {
			s.mu.Unlock()
			return nil, errors.New("mount_limit")
		}
		lifetime, cancel := context.WithCancel(s.ctx)
		id := uuid.NewString()
		e = &mountEntry{id: id, agent: agent, user: resolved, host: host, refs: make(map[string]*Reference), ctx: lifetime, cancel: cancel, status: shared.Status{ID: id, State: "mounting"}}
		e.manual = explicit
		if explicit {
			e.terminalID = browserRef
			e.agentTerminal = action == authz.AgentTerminal
		}
		s.mounts[id] = e
	}
	previous := e.refs[key]
	if e.stopping {
		st := cleanupStatus(e)
		s.mu.Unlock()
		return nil, &CleanupPending{Status: st}
	}
	if len(e.refs) >= 256 && (previous == nil || previous.until.IsZero()) {
		s.mu.Unlock()
		return nil, errors.New("mount_reference_limit")
	}
	r := s.referenceLocked(e, key, token, action)
	s.mu.Unlock()
	s.launchMount(e)
	return r, nil
}

// A copied tab may share sessionStorage. Only a detached reference can be
// replaced; simultaneous sockets each retain their own reference.
func (s *Service) referenceLocked(e *mountEntry, key, token string, action authz.Action) *Reference {
	if old := e.refs[key]; old != nil && old.until.IsZero() {
		key += "-" + uuid.NewString()
	}
	r := &Reference{service: s, entry: e, key: key, token: token, action: action, updates: make(chan shared.Status, 1)}
	e.refs[key] = r
	e.revision++
	e.next = time.Time{}
	r.updates <- e.status
	return r
}

func mountAction(action authz.Action) bool {
	return action == authz.AgentTerminal || action == authz.VNCDesktop
}

func (s *Service) mountAuthorized(ctx context.Context, actor *auth.User, host idgen.ID, agent string, action authz.Action) error {
	if !mountAction(action) {
		return authz.ErrDenied
	}
	actual, err := s.inventory.HostIDByAgent(ctx, agent)
	if err != nil {
		return err
	}
	if actual != host {
		return authz.ErrDenied
	}
	allowed, err := s.access.CanPerformHost(ctx, actor, host, action)
	if err != nil {
		return err
	}
	if !allowed {
		return authz.ErrDenied
	}
	return nil
}

func (s *Service) authorizeMountReference(ctx context.Context, actor *auth.User, e *mountEntry, action authz.Action) error {
	if err := s.mountAuthorized(ctx, actor, e.host, e.agent, action); err != nil {
		return err
	}
	if e.manual {
		if err := s.checkAssetMount(ctx, e.host); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) authorizedReferences(ctx context.Context, e *mountEntry) error {
	for attempt := 0; attempt < 2; attempt++ {
		s.mu.Lock()
		refs := make([]*Reference, 0, len(e.refs))
		for _, r := range e.refs {
			refs = append(refs, r)
		}
		stopping, expires, token, action, revision := e.stopping, e.expires, e.cleanupToken, e.cleanupAction, e.revision
		assetDisabled := e.assetDisabled
		s.mu.Unlock()
		if assetDisabled {
			return ErrAssetMountDisabled
		}
		if stopping {
			if token == "" || !time.Now().Before(expires) {
				return authz.ErrDenied
			}
			actor, err := s.auth.ResolveSession(ctx, token)
			if err != nil || actor.ID != e.user.ID {
				return authz.ErrDenied
			}
			return s.authorizeMountReference(ctx, actor, e, action)
		}
		for _, r := range refs {
			s.mu.Lock()
			current := e.refs[r.key] == r && (r.until.IsZero() || time.Now().Before(r.until))
			s.mu.Unlock()
			if !current {
				continue
			}
			actor, err := s.auth.ResolveSession(ctx, r.token)
			if err != nil || actor.ID != e.user.ID {
				continue
			}
			err = s.authorizeMountReference(ctx, actor, e, r.action)
			if errors.Is(err, ErrAssetMountDisabled) {
				return err
			}
			if err == nil {
				s.mu.Lock()
				current = e.refs[r.key] == r && !e.stopping && (r.until.IsZero() || time.Now().Before(r.until))
				s.mu.Unlock()
				if current {
					return nil
				}
			}
		}
		s.mu.Lock()
		changed := e.revision != revision
		s.mu.Unlock()
		if !changed {
			return authz.ErrDenied
		}
	}
	return authz.ErrDenied
}

func (s *Service) saveStatus(ctx context.Context, e *mountEntry, st shared.Status) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO personal_space_mounts(id,user_id,host_id,agent_id,node_id,state,path,code,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT(id) DO UPDATE SET state=EXCLUDED.state,path=EXCLUDED.path,code=EXCLUDED.code,expires_at=EXCLUDED.expires_at,updated_at=now()`, e.id, e.user.ID, e.host, e.agent, s.node, st.State, st.Path, st.Code, time.Unix(st.ExpiresAtUnix, 0))
	return err
}

func (s *Service) notifyMount(e *mountEntry, st shared.Status) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, stopping := e.status.State, e.stopping
	e.status = st
	e.notifyReferences()
	return previous, stopping
}

func (e *mountEntry) notifyReferences() {
	st := e.referenceStatus()
	for _, r := range e.refs {
		select {
		case r.updates <- st:
		default:
			select {
			case <-r.updates:
			default:
			}
			select {
			case r.updates <- st:
			default:
			}
		}
	}
}

func (s *Service) publish(e *mountEntry, st shared.Status) {
	previous, stopping := s.notifyMount(e, st)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	persisted := st
	if e.manual && !e.admitted && st.Code == "agent_updating" {
		// Recovery only needs cleanup records for possibly dispatched mounts.
		persisted.State = "unmounted"
	}
	if err := s.saveStatus(ctx, e, persisted); err != nil {
		log.Printf("[personal-space] cleanup status persistence failed mount=%s", e.id)
	}
	if previous != st.State {
		action, outcome := "", ""
		switch st.State {
		case "mounted":
			action, outcome = "mount.result", "succeeded"
		case "unmounted":
			action, outcome = "unmount.result", "succeeded"
		case "busy":
			action, outcome = "unmount.result", "busy"
		case "failed":
			action, outcome = "mount.result", "failed"
			if stopping {
				action = "unmount.result"
			}
		}
		if action != "" {
			auditCtx, auditCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer auditCancel()
			if err := s.recordMount(auditCtx, e.user, e.id, action, e.host, e.agent, st.Path, outcome, st.Code); err != nil {
				log.Printf("[personal-space] mount result audit failed mount=%s", e.id)
			}
		}
	}
}

// observeLease keeps only an in-memory digest. Renewing an expiry preserves the
// current mount; changed SMB credentials require a confirmed unmount first.
func (e *mountEntry) observeLease(lease spaceowner.Lease) bool {
	digest := sha256.Sum256([]byte(lease.Share + "\x00" + lease.Username + "\x00" + lease.Password))
	if e.hasLeaseDigest && e.leaseDigest != digest {
		e.rebuild = true
		return true
	}
	e.leaseDigest = digest
	e.hasLeaseDigest = true
	return false
}
func (s *Service) rebuildMount(ctx context.Context, e *mountEntry) bool {
	e.rebuild = true
	cleaned, err := s.hub.StopPersonalMount(ctx, e.agent, e.id)
	if err != nil || cleaned.State != "unmounted" {
		e.cancel()
		if err != nil {
			cleaned = shared.Status{ID: e.id, State: "failed", Code: "cleanup_pending", Path: e.status.Path}
		}
		s.publish(e, cleaned)
		return false
	}
	_ = s.owner.Release(ctx, userKey(e.user.ID), e.id)
	s.publish(e, cleaned)
	e.cancel()
	s.mu.Lock()
	delete(s.mounts, e.id)
	e.id = uuid.NewString()
	e.ctx, e.cancel = context.WithCancel(s.ctx)
	e.admitted = false
	e.hasLeaseDigest = false
	e.leaseDigest = [32]byte{}
	e.rebuild = false
	e.next = time.Time{}
	s.mounts[e.id] = e
	s.mu.Unlock()
	s.notifyMount(e, shared.Status{ID: e.id, State: "mounting"})
	return true
}

func (s *Service) syncMount(e *mountEntry) {
	if !e.op.TryLock() {
		return
	}
	defer e.op.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	s.mu.Lock()
	now := time.Now()
	if s.closing || s.mounts[e.id] != e {
		s.mu.Unlock()
		return
	}
	if now.Before(e.next) {
		s.mu.Unlock()
		return
	}
	for key, r := range e.refs {
		if !r.until.IsZero() && !now.Before(r.until) {
			if e.cleanupToken == "" {
				e.cleanupToken, e.cleanupAction = r.token, r.action
			}
			delete(e.refs, key)
			e.revision++
		}
	}
	refs := len(e.refs)
	stopping := e.stopping
	revision := e.revision
	e.next = now.Add(20 * time.Second)
	s.mu.Unlock()
	var authErr error
	if !stopping && refs > 0 {
		authErr = s.authorizedReferences(ctx, e)
	}
	if stopping || refs == 0 || authErr != nil {
		s.mu.Lock()
		if e.revision != revision {
			e.next = time.Time{}
			s.mu.Unlock()
			return
		}
		e.stopping = true
		if errors.Is(authErr, ErrAssetMountDisabled) {
			e.assetDisabled = true
		}
		if e.manual {
			e.next = now.Add(5 * time.Second)
			e.notifyReferences()
		}
		// A bounded normal teardown lets the kernel flush an existing SMB flow.
		e.expires = now.Add(25 * time.Second)
		s.mu.Unlock()
		if !e.admitted && e.manual {
			e.cancel()
			s.notifyMount(e, shared.Status{ID: e.id, State: "unmounted"})
			s.mu.Lock()
			delete(s.mounts, e.id)
			s.mu.Unlock()
			return
		}
		if refs > 0 {
			e.cancel()
		} // revocation is immediate, unlike normal close
		if refs == 0 && e.ctx.Err() == nil {
			// Renew both authoritative deadlines before a bounded flush window.
			_, _ = s.owner.Renew(ctx, userKey(e.user.ID), e.id, e.expires)
			_, _ = s.hub.RenewPersonalMount(ctx, e.agent, e.id, e.expires.Unix())
		}
		st, err := s.hub.StopPersonalMount(ctx, e.agent, e.id)
		_ = s.owner.Release(ctx, userKey(e.user.ID), e.id)
		e.cancel()
		if err != nil {
			st = shared.Status{ID: e.id, State: "failed", Code: "cleanup_pending", Path: e.status.Path}
		}
		s.publish(e, st)
		if st.State == "unmounted" {
			s.mu.Lock()
			delete(s.mounts, e.id)
			s.mu.Unlock()
		}
		return
	}
	renewOnly := e.manual && e.attempted
	if e.manual {
		if renewOnly {
			if e.status.State != "mounted" {
				return
			}
			current, exists := s.hub.PersonalMountStatus(e.agent, e.id)
			if !exists {
				current = shared.Status{ID: e.id, State: "failed", Code: "agent_unavailable"}
			}
			if current.State != "mounted" {
				s.publish(e, current)
				return
			}
		}
		e.attempted = true
	}
	if e.rebuild && !s.rebuildMount(ctx, e) {
		return
	}
	if e.ctx.Err() != nil {
		// A previously revoked/busy mount must be cleaned up before re-admission.
		s.publish(e, shared.Status{ID: e.id, State: "busy", Path: e.status.Path, Code: "cleanup_pending"})
		return
	}
	if previous, exists := s.hub.PersonalMountStatus(e.agent, e.id); !e.manual && exists && previous.State != "mounted" && previous.State != "mounting" {
		if !s.rebuildMount(ctx, e) {
			return
		}
	}
	if !e.admitted {
		if err := s.recordMount(ctx, e.user, e.id, "mount.requested", e.host, e.agent, "", "requested", ""); err != nil {
			s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "audit_unavailable"})
			return
		}
		intent := shared.Status{ID: e.id, State: "mounting", ExpiresAtUnix: now.Add(mountTTL).Unix()}
		if err := s.saveStatus(ctx, e, intent); err != nil {
			s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "storage_unavailable"})
			return
		}
		e.admitted = true
		s.notifyMount(e, intent)
	}
	if _, err := s.Ensure(ctx, e.user, e.user.ID); err != nil {
		s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "storage_unavailable"})
		return
	}
	expires := now.Add(mountTTL)
	s.mu.Lock()
	e.expires = expires
	s.mu.Unlock()
	lease, err := s.owner.Acquire(ctx, userKey(e.user.ID), e.id, expires)
	if err != nil {
		s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "storage_unavailable"})
		return
	}
	if e.observeLease(lease) {
		if e.manual {
			e.cancel()
			s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "storage_unavailable"})
			return
		}
		s.rebuildMount(ctx, e)
		return
	}
	mountID := e.id
	access := agentapi.PersonalMountAccess{Context: e.ctx, Authorize: func(c context.Context) error { return s.authorizedReferences(c, e) }, Dial: func(c context.Context) (net.Conn, error) { return s.owner.DialLease(c, userKey(e.user.ID), mountID) }}
	st, exists := s.hub.PersonalMountStatus(e.agent, e.id)
	renew := renewOnly || (exists && st.State == "mounted")
	if renew {
		st, err = s.hub.RenewPersonalMount(ctx, e.agent, e.id, expires.Unix())
	} else {
		var terminalID string
		if e.agentTerminal {
			terminalID = e.terminalID
		}
		st, err = s.hub.StartPersonalMount(ctx, e.agent, shared.Mount{TerminalSessionID: terminalID, ID: e.id, Share: lease.Share, Username: lease.Username, Password: lease.Password, ExpiresAtUnix: expires.Unix()}, access)
	}
	if err != nil {
		st = shared.Status{ID: e.id, State: "failed", Code: "agent_unavailable", ExpiresAtUnix: expires.Unix()}
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			st.Code = "agent_updating"
			if e.manual && !renew {
				// No START was sent. Release the lease without sending STOP.
				e.admitted = false
				_ = s.owner.Release(ctx, userKey(e.user.ID), e.id)
			}
		}
	}
	s.publish(e, st)
}

// RevokeAssetMounts stops local references as soon as the administrator's
// change commits. Renewal checks also enforce the persisted setting.
func (s *Service) RevokeAssetMounts(host idgen.ID) {
	if !s.Enabled() {
		return
	}
	s.mu.Lock()
	var mounts []*mountEntry
	for _, e := range s.mounts {
		if e.manual && e.host == host {
			if !e.stopping && e.status.State != "unmounted" {
				e.status = shared.Status{ID: e.id, State: "unmounting"}
			}
			e.assetDisabled = true
			e.stopping = true
			e.revision++
			e.next = time.Time{}
			e.cancel()
			e.notifyReferences()
			mounts = append(mounts, e)
		}
	}
	s.mu.Unlock()
	for _, e := range mounts {
		s.launchMount(e)
	}
}

// Start recovers cleanup facts only; it never resurrects login credentials or a
// browser reference after a control-plane restart.
func (s *Service) Start() error {
	if !s.Enabled() {
		return nil
	}
	s.mu.Lock()
	if s.closing || s.started {
		s.mu.Unlock()
		return errors.New("personal_space_already_started_or_closed")
	}
	s.started = true
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()
	success := false
	defer func() {
		if !success {
			s.mu.Lock()
			s.started = false
			s.mu.Unlock()
		}
	}()
	rows, err := s.db.QueryContext(s.ctx, `SELECT id,user_id,host_id,agent_id,path,expires_at FROM personal_space_mounts WHERE node_id=$1 AND state<>'unmounted'`, s.node)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		e := &mountEntry{user: &auth.User{}, refs: make(map[string]*Reference), stopping: true}
		var path string
		if err := rows.Scan(&e.id, &e.user.ID, &e.host, &e.agent, &path, &e.expires); err != nil {
			return err
		}
		e.ctx, e.cancel = context.WithCancel(s.ctx)
		e.cancel()
		e.status = shared.Status{ID: e.id, State: "unmounting", Path: path, Code: "cleanup_pending", ExpiresAtUnix: e.expires.Unix()}
		s.mu.Lock()
		s.mounts[e.id] = e
		s.mu.Unlock()
	}
	if err := rows.Err(); err != nil {
		return err
	}
	success = true
	s.launch(func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.mu.Lock()
				entries := make([]*mountEntry, 0, len(s.mounts))
				for _, e := range s.mounts {
					entries = append(entries, e)
				}
				s.mu.Unlock()
				for _, e := range entries {
					s.launchMount(e)
				}
			}
		}
	})
	return nil
}

// launch serializes Add with Close so no work outlives shutdown.
func (s *Service) launch(work func()) bool {
	s.mu.Lock()
	if s.closing || s.ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		work()
	}()
	return true
}
func (s *Service) launchMount(e *mountEntry) { s.launch(func() { s.syncMount(e) }) }

func (s *Service) Close() {
	if s != nil {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.cancel()
		s.wg.Wait()
	}
}
