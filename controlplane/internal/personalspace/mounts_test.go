package personalspace

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	shared "github.com/naluoxi/opscairn/proto/personalspace"
)

type mountAuthStub struct {
	resolve func(context.Context, string) (*auth.User, error)
}

func (a mountAuthStub) ResolveSession(ctx context.Context, token string) (*auth.User, error) {
	return a.resolve(ctx, token)
}
func (mountAuthStub) AuditEvent(context.Context, string, string, string, auth.AuditDetail) error {
	return nil
}

type mountInventoryStub struct {
	lookup func(string) (idgen.ID, error)
}

func (mountInventoryStub) HostName(context.Context, idgen.ID) (string, error) { return "asset", nil }
func (i mountInventoryStub) HostIDByAgent(_ context.Context, agent string) (idgen.ID, error) {
	return i.lookup(agent)
}

type mountAccessStub struct{ allowed func(authz.Action) bool }

func (a mountAccessStub) CanAccessHost(context.Context, *auth.User, idgen.ID) (bool, error) {
	return true, nil
}
func (a mountAccessStub) CanPerformHost(_ context.Context, _ *auth.User, _ idgen.ID, action authz.Action) (bool, error) {
	return a.allowed(action), nil
}
func mountTestService(t *testing.T) (*Service, *mountEntry) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{ctx: ctx, cancel: cancel, hub: agentapi.NewHub(), config: config.PersonalSpace{Enabled: true, DisconnectGraceSeconds: 3}, mounts: map[string]*mountEntry{}}
	actor := &auth.User{ID: 1, Username: "alice", Enabled: true}
	s.auth = mountAuthStub{resolve: func(context.Context, string) (*auth.User, error) { return actor, nil }}
	s.inventory = mountInventoryStub{lookup: func(string) (idgen.ID, error) { return 2, nil }}
	s.access = mountAccessStub{allowed: func(authz.Action) bool { return true }}
	lifetime, stop := context.WithCancel(ctx)
	e := &mountEntry{id: "0123456789abcdef0123456789abcdef", agent: "current-agent", user: actor, host: 2, refs: map[string]*Reference{}, ctx: lifetime, cancel: stop}
	s.mounts[e.id] = e
	t.Cleanup(s.Close)
	return s, e
}
func addMountRef(s *Service, e *mountEntry, key string, action authz.Action) *Reference {
	r := &Reference{service: s, entry: e, key: key, token: key, action: action, updates: make(chan shared.Status, 1)}
	s.mu.Lock()
	e.refs[key] = r
	e.revision++
	s.mu.Unlock()
	return r
}
func TestReferencesKeepOriginalActionAndRecheckSession(t *testing.T) {
	s, e := mountTestService(t)
	addMountRef(s, e, "agent", authz.AgentTerminal)
	addMountRef(s, e, "vnc", authz.VNCDesktop)
	var allowVNC atomic.Bool
	allowVNC.Store(true)
	s.access = mountAccessStub{allowed: func(action authz.Action) bool { return action == authz.VNCDesktop && allowVNC.Load() }}
	if err := s.authorizedReferences(context.Background(), e); err != nil {
		t.Fatalf("VNC ref incorrectly required Agent permission: %v", err)
	}
	allowVNC.Store(false)
	if err := s.authorizedReferences(context.Background(), e); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("revoked action retained access")
	}
	s.access = mountAccessStub{allowed: func(authz.Action) bool { return true }}
	s.auth = mountAuthStub{resolve: func(context.Context, string) (*auth.User, error) { return nil, auth.ErrInvalidCredentials }}
	if err := s.authorizedReferences(context.Background(), e); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("expired login retained mount access")
	}
}
func TestOldSocketCannotReleaseReplacementReference(t *testing.T) {
	s, e := mountTestService(t)
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	old := addMountRef(s, e, "same-login-ref", authz.AgentTerminal)
	replacement := addMountRef(s, e, "same-login-ref", authz.AgentTerminal)
	revision := e.revision
	old.Release(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.refs[old.key] != replacement || e.revision != revision || !replacement.until.IsZero() {
		t.Fatal("old socket released or delayed new reference")
	}
}
func TestNormalTeardownUsesLastReferenceSessionAndAction(t *testing.T) {
	s, e := mountTestService(t)
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	r := addMountRef(s, e, "last-vnc-login", authz.VNCDesktop)
	r.Release(true)
	s.mu.Lock()
	e.stopping = true
	e.expires = time.Now().Add(25 * time.Second)
	s.mu.Unlock()
	s.access = mountAccessStub{allowed: func(action authz.Action) bool { return action == authz.VNCDesktop }}
	if err := s.authorizedReferences(context.Background(), e); err != nil {
		t.Fatalf("bounded VNC cleanup denied: %v", err)
	}
	s.auth = mountAuthStub{resolve: func(context.Context, string) (*auth.User, error) { return nil, auth.ErrInvalidCredentials }}
	if err := s.authorizedReferences(context.Background(), e); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("cleanup ignored session revocation")
	}
	s.auth = mountAuthStub{resolve: func(context.Context, string) (*auth.User, error) { return e.user, nil }}
	s.mu.Lock()
	e.expires = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if err := s.authorizedReferences(context.Background(), e); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("cleanup window extended beyond deadline")
	}
}

func TestAssetRevocationKeepsTerminalInformedThroughCleanup(t *testing.T) {
	s, e := mountTestService(t)
	s.mu.Lock()
	s.closing = true // Drive the remote results in order without a live Agent.
	e.manual = true
	s.mu.Unlock()
	r := addMountRef(s, e, "terminal", authz.AgentTerminal)
	mounted := shared.Status{ID: e.id, State: "mounted", Path: "/mnt/opscairn"}
	s.notifyMount(e, mounted)

	expect := func(state, code string) {
		t.Helper()
		select {
		case st := <-r.Updates():
			if st.State != state || st.Code != code {
				t.Fatalf("terminal update = %q/%q, want %q/%q", st.State, st.Code, state, code)
			}
			if got := r.Status(); got != st {
				t.Fatalf("status snapshot = %+v, want %+v", got, st)
			}
		default:
			t.Fatalf("missing terminal update %q", state)
		}
	}
	expect("mounted", "")
	s.RevokeAssetMounts(e.host)
	expect("unmounting", "cleanup_pending")
	s.notifyMount(e, mounted) // A mount or renewal result can arrive after revocation.
	expect("unmounting", "cleanup_pending")
	s.notifyMount(e, shared.Status{ID: e.id, State: "busy", Code: "mount_busy"})
	expect("busy", "cleanup_pending")
	r.Release(true) // A stale unload click must not drop the cleanup observer.
	s.notifyMount(e, shared.Status{ID: e.id, State: "unmounted"})
	expect("unmounted", ErrAssetMountDisabled.Error())
	if err := s.authorizedReferences(context.Background(), e); !errors.Is(err, ErrAssetMountDisabled) {
		t.Fatalf("revoked mount authorization = %v", err)
	}
}

func TestReferenceChangeDuringAuthorizationDoesNotStopNewReference(t *testing.T) {
	s, e := mountTestService(t)
	addMountRef(s, e, "old", authz.AgentTerminal)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.auth = mountAuthStub{resolve: func(context.Context, string) (*auth.User, error) {
		once.Do(func() { close(entered) })
		<-release
		return nil, auth.ErrInvalidCredentials
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.syncMount(e)
	}()
	<-entered
	addMountRef(s, e, "new", authz.VNCDesktop)
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sync did not finish")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.stopping || e.ctx.Err() != nil || !e.next.IsZero() {
		t.Fatal("stale authorization snapshot stopped replacement reference")
	}
}
func TestCloseWaitsForWorkersAndRejectsNewWork(t *testing.T) {
	s, _ := mountTestService(t)
	started, release := make(chan struct{}), make(chan struct{})
	if !s.launch(func() {
		close(started)
		<-release
	}) {
		t.Fatal("worker rejected")
	}
	<-started
	done := make(chan struct{})
	go func() {
		s.Close()
		close(done)
	}()
	select {
	case <-s.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel service")
	}
	if s.launch(func() { t.Error("work launched after Close") }) {
		t.Fatal("accepted worker during Close")
	}
	select {
	case <-done:
		t.Fatal("Close returned before worker completed")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close did not wait for workers")
	}
}

func TestSSHMountIsRejected(t *testing.T) {
	s, entry := mountTestService(t)
	ref, err := s.Attach(context.Background(), entry.user, entry.host, entry.agent,
		"login", "11111111-1111-4111-8111-111111111111", authz.SSHTerminal)
	if ref != nil || !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("SSH mount admission: ref=%v err=%v", ref, err)
	}
}

func TestDuplicateActiveReferenceIsIndependent(t *testing.T) {
	s, e := mountTestService(t)
	s.mu.Lock()
	s.closing = true
	first := s.referenceLocked(e, "copied-tab", "login", authz.AgentTerminal)
	second := s.referenceLocked(e, "copied-tab", "login", authz.AgentTerminal)
	s.mu.Unlock()
	if first.key == second.key {
		t.Fatal("active duplicate replaced original reference")
	}
	second.Release(true)
	s.mu.Lock()
	remaining := e.refs[first.key] == first && len(e.refs) == 1
	s.mu.Unlock()
	if !remaining {
		t.Fatal("closing duplicated tab released active original")
	}
	first.Release(false)
	s.mu.Lock()
	replacement := s.referenceLocked(e, "copied-tab", "login", authz.AgentTerminal)
	s.mu.Unlock()
	first.Release(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.refs[replacement.key] != replacement || len(e.refs) != 1 || !replacement.until.IsZero() {
		t.Fatal("detached reference did not replace safely")
	}
}
func TestCleanupPendingIsReadOnlyAndPreservesBusyPath(t *testing.T) {
	s, e := mountTestService(t)
	s.mu.Lock()
	e.stopping = true
	e.status = shared.Status{ID: e.id, State: "busy", Path: "/mnt/opscairn/" + e.id, Code: "mount_busy"}
	before := e.revision
	s.mu.Unlock()
	ref, err := s.Attach(context.Background(), e.user, e.host, e.agent, "login", "11111111-1111-4111-8111-111111111111", authz.AgentTerminal)
	var pending *CleanupPending
	if ref != nil || !errors.As(err, &pending) || pending.Status.State != "busy" || pending.Status.Path != "/mnt/opscairn/"+e.id || pending.Status.Code != "cleanup_pending" {
		t.Fatalf("cleanup state not exposed: %v %+v", err, pending)
	}
	st, ok := s.MountStatus(e.user.ID, e.agent)
	if !ok || st != pending.Status {
		t.Fatal("read status lost cleanup state")
	}
	if _, ok := s.MountStatus(99, e.agent); ok {
		t.Fatal("mount status leaked across users")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(e.refs) != 0 || e.revision != before {
		t.Fatal("pending cleanup created a write reference")
	}
}

func TestChangedOwnerCredentialsRequireRebuild(t *testing.T) {
	_, e := mountTestService(t)
	lease := spaceowner.Lease{Share: "personal", Username: "lease-user", Password: "first-password", ExpiresAt: time.Now().Add(time.Minute)}
	if e.observeLease(lease) || e.rebuild {
		t.Fatal("first credentials unexpectedly rebuilt mount")
	}
	lease.ExpiresAt = lease.ExpiresAt.Add(time.Minute)
	if e.observeLease(lease) || e.rebuild {
		t.Fatal("ordinary renewal rebuilt mount")
	}
	lease.Password = "owner-restart-password"
	if !e.observeLease(lease) || !e.rebuild {
		t.Fatal("changed Owner credentials were silently treated as renewal")
	}
	if len(e.refs) != 0 || e.id == "" {
		t.Fatal("credential observation modified references or identity before cleanup")
	}
}

func TestMountUpdateRefusalRetainsOnlyNecessaryCleanup(t *testing.T) {
	db := capacityTestDB(t)
	if _, err := db.Exec(`
INSERT INTO users (id,username,password_hash,role) VALUES (1,'alice','unused','user');
INSERT INTO hosts (id,name) VALUES (2,'asset');
INSERT INTO agents (id,host_id,credential_hash) VALUES ('current-agent',2,'unused')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(7)
	if err != nil {
		t.Fatal(err)
	}
	s, e := mountTestService(t)
	s.db = db
	s.auth = auth.NewService(db, time.Hour, 4, ids)
	e.manual = true
	for _, tc := range []struct {
		admitted bool
		state    string
	}{
		{false, "unmounted"}, // Initial START rejected before dispatch.
		{true, "failed"},     // An existing mount may still need cleanup after a rejected renewal.
	} {
		e.admitted = tc.admitted
		e.status.State = "mounting"
		s.publish(e, shared.Status{ID: e.id, State: "failed", Code: "agent_updating"})
		if e.status.State != "failed" || e.status.Code != "agent_updating" {
			t.Fatal("lost client error", e.status)
		}
		var state, code string
		if err = db.QueryRow("SELECT state,code FROM personal_space_mounts WHERE id=$1", e.id).Scan(&state, &code); err != nil || state != tc.state || code != "agent_updating" {
			t.Fatal("cleanup record", state, code, err)
		}
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='personal_space.mount.result' AND detail::jsonb->>'reason_code'='agent_updating'").Scan(&count); err != nil || count != 2 {
		t.Fatal("audit reasons", count, err)
	}
}
