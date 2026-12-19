package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func TestDockerIndependentPermissionsAndGrantAudit(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(979)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "docker-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := audit.CreateUserWithRole(ctx, "docker-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(db, time.Hour, ca, ids)
	host, _, _, err := enroll.AddHost(ctx, "Docker target")
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, err := enroll.AddHost(ctx, "Unrelated target")
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	grant := authz.Grant{HostID: host.ID, AgentTerminal: true}
	check := func(action authz.Action, want bool) {
		t.Helper()
		got, err := access.CanPerformHost(ctx, user, host.ID, action)
		if err != nil || got != want {
			t.Fatalf("%s = %v,%v; want %v", action, got, err, want)
		}
	}
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	check(authz.AgentTerminal, true)
	check(authz.DockerView, false)
	grant.DockerView = true
	grant.DockerLogs = true
	grant.DockerControl = true
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []authz.Action{authz.DockerView, authz.DockerLogs, authz.DockerControl} {
		check(action, true)
		ok, err := access.CanPerformHost(ctx, user, other.ID, action)
		if err != nil || ok {
			t.Fatalf("unrelated host admitted for %s: %v", action, err)
		}
	}
	saved, err := access.Grants(ctx, admin, user.ID)
	if err != nil || len(saved) != 1 || !saved[0].DockerControl || !saved[0].DockerLogs {
		t.Fatal("grant roundtrip", saved, err)
	}
	grant.DockerView = false
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	check(authz.DockerLogs, false)
	check(authz.DockerControl, false)
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	check(authz.AgentTerminal, false)
	var details string
	if err := db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, "docker_control") {
		t.Fatal("Docker permission audit missing")
	}
}

func TestDockerAuditResult(t *testing.T) {
	for _, tc := range []struct{ code, phase, outcome string }{
		{"", "completed", "succeeded"},
		{"unavailable", "failed", "failed"},
		{"agent_updating", "failed", "failed"},
		{"stream_interrupted", "failed", "failed"},
		{"outcome_unknown", "outcome_unknown", "unknown"},
	} {
		phase, outcome := dockerAuditResult(tc.code)
		if phase != tc.phase || outcome != tc.outcome {
			t.Errorf("code %q recorded as %s / %s", tc.code, phase, outcome)
		}
	}
}
