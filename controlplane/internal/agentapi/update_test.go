package agentapi

import (
	"context"
	"database/sql"
	"errors"
	"os"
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
	*agentinstall.Service
	manifest agentinstall.Manifest
}

func (p testUpdatePackages) Manifest() agentinstall.Manifest { return p.manifest }
func (p testUpdatePackages) UpdateTarget(_, _, _ string) (agentinstall.Target, agentinstall.UpdateAction) {
	return p.manifest.Targets[0], agentinstall.Upgrade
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

func TestUpdateLifecycle(t *testing.T) {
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
	pkg := agentinstall.Target{OS: "linux", Arch: "arm64", SHA256: strings.Repeat("b", 64), BinarySHA256: strings.Repeat("c", 64), Size: 100, BinarySize: 200}
	m := agentinstall.Manifest{Version: "v1.2.0", Commit: strings.Repeat("a", 40), Targets: []agentinstall.Target{pkg}}
	u := &Updates{db: db, hub: h, auditLog: audit, installer: testUpdatePackages{manifest: m}}
	h.updates = u
	old := &agentv1.AgentHello{AgentVersion: "v1.1.0", Os: "linux", Arch: pkg.Arch, InstallMethod: "linux-systemd", Capabilities: []string{updateCapability}, Update: &agentv1.UpdateReport{State: "available", Commit: strings.Repeat("1", 40), BinarySha256: strings.Repeat("2", 64)}}
	c := &agentConn{agentID: "agent", executionInstance: strings.Repeat("0", 48), outCh: make(chan *agentv1.ControlMessage, 16)}
	(&Server{hub: h}).prepareUpdates(context.Background(), c, &enrollment.Agent{ID: "agent"}, old)
	if c.updateInfo != nil {
		t.Fatal("plaintext accepted")
	}
	c.updateInfo, c.updateHost = old, 1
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
	if time.Until(task.due) < 14*time.Minute {
		t.Fatal("missing automatic grace period")
	}
	u.discover(ctx)
	if status("queued").ID != task.ID {
		t.Fatal("duplicate discovery")
	}
	due(task.ID)
	task = status("downloading")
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
		updateInfo: &agentv1.AgentHello{AgentVersion: m.Version, InstallMethod: old.InstallMethod, Arch: pkg.Arch, Update: &agentv1.UpdateReport{State: "available", Commit: m.Commit, BinarySha256: pkg.BinarySHA256}}}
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
	var ver string
	check(db.QueryRow("SELECT agent_version FROM agents WHERE id='agent'").Scan(&ver))
	if ver != m.Version {
		t.Fatal(ver)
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
