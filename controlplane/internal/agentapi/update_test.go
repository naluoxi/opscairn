package agentapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	grpcstatus "google.golang.org/grpc/status"
)

func TestUpdateAdmission(t *testing.T) {
	h := NewHub()
	u := Updates{hub: h}
	c := &agentConn{agentID: "one", executionCapable: true}
	h.RegisterConn(c)
	task := &UpdateTask{ID: "automatic"}
	if err := h.withActiveAgent(t.Context(), "one", func(*agentConn) error {
		if u.reserve(c, task) {
			t.Fatal("update raced an in-flight admission")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.RegisterBridge(NewTerminalBridge("session", "one"))
	if u.reserve(c, task) {
		t.Fatal("automatic interrupted terminal")
	}
	task.actor = 1
	if !u.reserve(c, task) {
		t.Fatal("manual waited for terminal")
	}
	for i := 0; i < 2; i++ {
		if _, err := h.ExecutionInstance("one"); !errors.Is(err, ErrAgentUpdating) {
			t.Fatal(err)
		}
		if err := h.OpenTerminal("one", "new", "", 80, 24, false); !errors.Is(err, ErrAgentUpdating) {
			t.Fatal(err)
		}
		if _, err := h.OpenFiles(t.Context(), "one"); !errors.Is(err, ErrAgentUpdating) {
			t.Fatal(err)
		}
		if h.Updating("two") {
			t.Fatal("unrelated host blocked")
		}
		h.UnregisterConn("one")
	}
	u.release("one", "stale")
	if !h.Updating("one") {
		t.Fatal("stale release")
	}
	u.release("one", task.ID)
	if _, err := h.ExecutionInstance("one"); !errors.Is(err, ErrExecutionAgentOffline) {
		t.Fatal(err)
	}
}

type testUpdatePackages struct {
	manifest  agentinstall.Manifest
	opened    agentinstall.Target
	preparing bool
	failure   error
}

func (p testUpdatePackages) Manifest() agentinstall.Manifest { return p.manifest }
func (p testUpdatePackages) UpdateTarget(_, _, _ string) (agentinstall.Target, agentinstall.UpdateAction) {
	return p.manifest.Targets[0], agentinstall.Upgrade
}

func (p testUpdatePackages) PruneArtifacts(map[string]bool) error { return nil }

func (p testUpdatePackages) PrepareArtifact(context.Context, agentinstall.Target, func()) (bool, error) {
	return !p.preparing && p.failure == nil, p.failure
}

func (p testUpdatePackages) OpenArtifact(name string) (*os.File, agentinstall.Target, error) {
	file, err := os.Open(name)
	return file, p.opened, err
}

type testUpdateStream struct {
	agentv1.AgentChannel_FetchAgentUpdateServer
	ctx      context.Context
	received int64
}

func (s *testUpdateStream) Context() context.Context { return s.ctx }
func (s *testUpdateStream) Send(chunk *agentv1.UpdateChunk) error {
	s.received += int64(len(chunk.Data))
	return nil
}

func updateDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	name := "update_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	if _, err = store.Migrate(t.Context(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestUpdatePlatformBinding(t *testing.T) {
	pkg := agentinstall.Target{OS: "windows", Arch: "amd64", SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64), Size: 100, BinarySize: 200}
	u := &Updates{installer: testUpdatePackages{manifest: agentinstall.Manifest{Targets: []agentinstall.Target{pkg}}}}
	h := &agentv1.AgentHello{Os: pkg.OS, Arch: pkg.Arch, InstallMethod: "windows-service", Update: &agentv1.UpdateReport{
		State: "available", Commit: strings.Repeat("c", 40), BinarySha256: strings.Repeat("d", 64),
	}}
	c := &agentConn{updateInfo: h}
	if _, ok := u.target(c); !ok {
		t.Fatal("standard service did not get an update")
	}
	for _, method := range []string{"", "windows-task", "darwin-launchd", "linux-systemd"} {
		h.InstallMethod = method
		if _, ok := u.target(c); ok {
			t.Fatalf("accepted Windows update with method %q", method)
		}
	}
	h.Os, h.InstallMethod = "darwin", "darwin-launchd"
	if _, ok := u.target(c); ok {
		t.Fatal("offered Windows package to macOS")
	}
	h.Os, h.InstallMethod, h.Arch = pkg.OS, "windows-service", "arm64"
	if _, ok := u.target(c); ok {
		t.Fatal("offered amd64 package to arm64")
	}
	task := &UpdateTask{method: "darwin-launchd", arch: pkg.Arch, sha: pkg.SHA256, binarySHA: pkg.BinarySHA256, Size: pkg.Size, binarySize: pkg.BinarySize}
	if task.matchesPackage(pkg) {
		t.Fatal("task accepted a different OS with the same digests")
	}
	h.Os, h.InstallMethod, h.Arch = "darwin", "darwin-launchdaemon", pkg.Arch
	if task.matchesPlatform(h) {
		t.Fatal("a LaunchDaemon took over a LaunchAgent task")
	}
}

func TestUpdateLifecycle(t *testing.T) {
	for _, tc := range []struct{ platform, arch, method string }{
		{"linux", "arm64", "linux-systemd"},
		{"darwin", "arm64", "darwin-launchd"},
		{"darwin", "amd64", "darwin-launchdaemon"},
		{"windows", "amd64", "windows-service"},
		{"windows", "arm64", "windows-service"},
	} {
		t.Run(tc.method+"/"+tc.arch, func(t *testing.T) {
			testUpdateLifecycle(t, tc.platform, tc.arch, tc.method)
		})
	}
}

func testUpdateLifecycle(t *testing.T, platform, arch, method string) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := updateDB(t)
	ids, err := idgen.New(975)
	check(err)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "upgrade-admin", "admin")
	check(err)
	_, err = db.Exec("INSERT INTO hosts(id,name) VALUES(1,'test'); INSERT INTO agents(id,host_id,credential_hash) VALUES ('agent',1,'test')")
	check(err)
	h := NewHub()
	pkg := agentinstall.Target{OS: platform, Arch: arch, SHA256: strings.Repeat("b", 64), BinarySHA256: strings.Repeat("c", 64), Size: 100, BinarySize: 200}
	pkg.Filename = filepath.Join(t.TempDir(), "package")
	check(os.WriteFile(pkg.Filename, make([]byte, pkg.Size), 0600))
	m := agentinstall.Manifest{Version: "v1.2.0", Commit: strings.Repeat("a", 40), Targets: []agentinstall.Target{pkg}}
	u := &Updates{db: db, hub: h, auditLog: audit, installer: testUpdatePackages{manifest: m}}
	h.updates = u
	old := &agentv1.AgentHello{AgentVersion: "v1.1.0", Os: pkg.OS, Arch: pkg.Arch, InstallMethod: method, Capabilities: []string{updateCapability}, Update: &agentv1.UpdateReport{State: "available", Commit: strings.Repeat("1", 40), BinarySha256: strings.Repeat("2", 64)}}
	c := &agentConn{agentID: "agent", executionInstance: strings.Repeat("0", 48), outCh: make(chan *agentv1.ControlMessage, 16)}
	(&Server{hub: h}).prepareUpdates(context.Background(), c, &enrollment.Agent{ID: "agent"}, old)
	if c.updateInfo != nil {
		t.Fatal("plaintext accepted")
	}
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: "agent"}}
	tlsCtx := peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}},
	}}})
	(&Server{hub: h}).prepareUpdates(tlsCtx, c, &enrollment.Agent{ID: "agent", HostID: 1}, old)
	if c.updateInfo == nil || c.updateHost != 1 {
		t.Fatal("supported agent did not negotiate updates")
	}
	service := enrollment.NewService(db, time.Hour, nil, ids)
	service.ReportHello(ctx, c.agentID, old.AgentVersion, platform, arch, method, time.Now())
	var storedMethod string
	check(db.QueryRow("SELECT agent_install_method FROM agents WHERE id='agent'").Scan(&storedMethod))
	if storedMethod != method {
		t.Fatalf("reported method %q stored as %q", method, storedMethod)
	}
	h.RegisterConn(c)
	status := func(want string) *UpdateTask {
		t.Helper()
		_, _, task, err := u.Status(ctx, 1, "agent")
		check(err)
		if task == nil || task.Status != want {
			t.Fatalf("want %s got %+v", want, task)
		}
		return task
	}
	due := func(id string) {
		t.Helper()
		_, err := db.Exec("UPDATE agent_update_tasks SET due_at=now() WHERE id=$1", id)
		check(err)
		check(u.dispatch(ctx, id))
	}
	u.discover(ctx)
	task := status("queued")
	check(u.pruneArtifacts(ctx))
	active, err := u.ActivePackages(ctx)
	check(err)
	if !active[pkg.SHA256] {
		t.Fatal("queued package not protected")
	}
	if time.Until(task.due) < 14*time.Minute {
		t.Fatal("missing automatic grace period")
	}
	u.discover(ctx)
	if status("queued").ID != task.ID {
		t.Fatal("duplicate discovery")
	}
	u.installer = testUpdatePackages{manifest: m, preparing: true}
	due(task.ID)
	if status("queued").Reason != "preparing_package" || h.Updating(c.agentID) || len(c.outCh) != 0 {
		t.Fatal("cold cache interrupted host")
	}
	u.installer = testUpdatePackages{manifest: m, failure: agentinstall.ErrUnavailable}
	due(task.ID)
	if next := status("queued"); next.Reason != "package_unavailable" || time.Until(next.due) <= 0 || h.Updating(c.agentID) {
		t.Fatal("missing download backoff")
	}
	u.installer = testUpdatePackages{manifest: m}
	due(task.ID)
	task = status("downloading")
	if offer := (<-c.outCh).GetUpdate(); offer.GetOs() != platform || offer.GetArch() != arch {
		t.Fatalf("wrong platform in offer: %v", offer)
	}
	stream := &testUpdateStream{ctx: context.WithValue(tlsCtx, agentContextKey{}, &enrollment.Agent{ID: "agent", HostID: 1})}
	req := &agentv1.UpdateFetch{TaskId: task.ID, Attempt: task.attempt, Instance: task.instance}
	wrong := pkg
	wrong.OS = "other"
	u.installer = testUpdatePackages{manifest: m, opened: wrong}
	server := &Server{hub: h}
	if err := server.FetchAgentUpdate(req, stream); grpcstatus.Code(err) != codes.DataLoss || stream.received != 0 {
		t.Fatalf("wrong package sent %d bytes: %v", stream.received, err)
	}
	u.installer = testUpdatePackages{manifest: m, opened: pkg}
	check(server.FetchAgentUpdate(req, stream))
	if stream.received != pkg.Size {
		t.Fatal("incomplete package")
	}
	send := func(conn *agentConn, phase, reason string) error {
		return u.report(ctx, conn, &agentv1.UpdateReport{TaskId: task.ID, Attempt: task.attempt, Phase: phase, Reason: reason, Commit: conn.updateInfo.Update.Commit, BinarySha256: conn.updateInfo.Update.BinarySha256})
	}
	check(send(c, "staged", ""))
	status("applying")
	check(send(c, "failed", "active_sessions"))
	status("waiting_idle")
	if h.Updating("agent") {
		t.Fatal("busy admission leaked")
	}
	if _, err = u.Start(ctx, 1, admin.ID, "agent", old.AgentVersion, m.Version, "changed"); !errors.Is(err, enrollment.ErrAgentLifecycleConflict) {
		t.Fatal("changed target")
	}
	promoted, err := u.Start(ctx, 1, admin.ID, "agent", old.AgentVersion, m.Version, pkg.SHA256)
	check(err)
	if promoted.ID != task.ID || promoted.Source != "manual" {
		t.Fatal("wrong promotion")
	}
	check(u.sweep(ctx))
	prior := task
	task = status("downloading")
	if task.attempt == prior.attempt {
		t.Fatal("attempt reused")
	}
	check(u.report(ctx, c, &agentv1.UpdateReport{TaskId: task.ID, Attempt: prior.attempt, Phase: "failed"}))
	status("downloading")
	check(send(c, "staged", ""))
	if err = send(c, "committed", ""); err == nil {
		t.Fatal("accepted false commit")
	}
	next := &agentConn{agentID: "agent", updateHost: 1, executionInstance: strings.Repeat("3", 48), outCh: c.outCh, draining: task.ID,
		updateInfo: &agentv1.AgentHello{AgentVersion: m.Version, InstallMethod: old.InstallMethod, Os: pkg.OS, Arch: pkg.Arch, Update: &agentv1.UpdateReport{State: "available", Commit: m.Commit, BinarySha256: pkg.BinarySHA256}}}
	h.RegisterConn(next)
	if err = send(c, "failed", "stale"); err == nil {
		t.Fatal("stale stream")
	}
	check(send(next, "trial", ""))
	status("committing")
	due(task.ID)
	status("reconciling")
	check(send(next, "committed", ""))
	check(send(next, "committed", ""))
	status("succeeded")
	if h.Updating("agent") {
		t.Fatal("receipt did not unblock agent")
	}
	var ver, storedOS, storedArch string
	check(db.QueryRow("SELECT agent_version,agent_os,agent_arch,agent_install_method FROM agents WHERE id='agent'").Scan(&ver, &storedOS, &storedArch, &storedMethod))
	if ver != m.Version || storedOS != platform || storedArch != arch || storedMethod != method {
		t.Fatal(ver, storedOS, storedArch, storedMethod)
	}
}

// Check the global rollout limit and the per-artifact failure stop with
// several independent connections and a shared durable queue.
func TestUpdateRollout(t *testing.T) {
	ctx := t.Context()
	db := updateDB(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ids, err := idgen.New(987)
	check(err)
	h := NewHub()
	pkg := agentinstall.Target{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("d", 64), BinarySHA256: strings.Repeat("e", 64), Size: 4096, BinarySize: 8192}
	m := agentinstall.Manifest{Version: "v1.1.0", Commit: strings.Repeat("f", 40), Targets: []agentinstall.Target{pkg}}
	u := &Updates{db: db, hub: h, auditLog: auth.NewService(db, time.Hour, 4, ids), installer: testUpdatePackages{manifest: m}}
	var tasks []*UpdateTask
	for host := int64(1); host <= 3; host++ {
		id := uuid.NewString()
		_, err = db.Exec("INSERT INTO hosts(id,name) VALUES($1,$2)", host, id)
		check(err)
		_, err = db.Exec("INSERT INTO agents(id,host_id,credential_hash) VALUES($1,$2,$1)", id, host)
		check(err)
		hello := &agentv1.AgentHello{AgentVersion: "v1.0.0", Os: "linux", Arch: pkg.Arch, InstallMethod: "linux-openrc",
			Update: &agentv1.UpdateReport{State: "available", Commit: strings.Repeat("a", 40), BinarySha256: strings.Repeat("b", 64)}}
		c := &agentConn{agentID: id, executionInstance: strings.Repeat("1", 48), outCh: make(chan *agentv1.ControlMessage, 8), updateInfo: hello, updateHost: host}
		h.RegisterConn(c)
		task, err := u.queue(ctx, c, pkg, 0)
		check(err)
		tasks = append(tasks, task)
	}
	_, err = db.Exec("UPDATE agent_update_tasks SET due_at=now()")
	check(err)
	for _, task := range tasks {
		check(u.dispatch(ctx, task.ID))
	}
	a, b, c := tasks[0], tasks[1], tasks[2]
	if !h.Updating(a.agent) || !h.Updating(b.agent) || h.Updating(c.agent) {
		t.Fatal("automatic concurrency limit")
	}
	report := func(task *UpdateTask, phase, reason string) {
		t.Helper()
		conn, _ := h.Conn(task.agent)
		_, _, current, err := u.Status(ctx, task.host, task.agent)
		check(err)
		check(u.report(ctx, conn, &agentv1.UpdateReport{TaskId: task.ID, Attempt: current.attempt, Phase: phase, Reason: reason}))
	}
	report(a, "failed", "checksum_mismatch")
	check(u.dispatch(ctx, c.ID))
	_, _, pending, err := u.Status(ctx, c.host, c.agent)
	check(err)
	if h.Updating(c.agent) || pending.Reason != "rollout_paused" {
		t.Fatal("unverified package continued to roll out")
	}
	report(b, "staged", "")
	_, err = db.Exec("UPDATE agent_update_tasks SET due_at=now() WHERE id=$1", b.ID)
	check(err)
	check(u.dispatch(ctx, b.ID))
	report(b, "failed", "download_interrupted")
	_, _, late, err := u.Status(ctx, b.host, b.agent)
	check(err)
	if late.Status != "failed" || h.Updating(b.agent) {
		t.Fatal("old version could not reconcile a lost permit")
	}
}
