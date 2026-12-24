package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/authtest"
)

func TestUserAuditNamesAreWriteTimeSnapshots(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(974)
	service := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := service.CreateUserWithRole(ctx, "snapshot-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, service, ids)
	const originalName = "snapshot-user"
	const password = "snapshot-password-not-for-audit"
	user, err := manager.CreateUser(ctx, admin, originalName, "user", password)
	if err != nil {
		t.Fatal(err)
	}
	hostID := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'实际授权资产')", hostID); err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateUser(ctx, admin, user.ID, "user", true, nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetHostGrant(ctx, admin, user.ID, authz.Grant{HostID: hostID, SSHTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	adminSession, ticket := authtest.PasswordResetTicket(t, service, admin, adminPassword, user.ID, password)
	if err := manager.ResetPassword(ctx, admin, adminSession, user.ID, password, ticket); err != nil {
		t.Fatal(err)
	}
	actor, token, err := service.Authenticate(ctx, originalName, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RevokeSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE users SET username='renamed-after-audit' WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT action,detail->>'resource_type',detail->>'resource_name',detail->>'user_name'
FROM audit_logs WHERE target=$1 AND action IN ('user.create','user.update','user.grants.replace','user.host_grant.update','user.password.reset','auth.login','auth.logout')`, fmt.Sprint(user.ID))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		var action, kind, name, username string
		if err := rows.Scan(&action, &kind, &name, &username); err != nil {
			t.Fatal(err)
		}
		if kind != "user" || name != originalName || username != originalName {
			t.Fatalf("%s lost its original user snapshot: %q %q %q", action, kind, name, username)
		}
		count++
	}
	rows.Close()
	if count != 7 {
		t.Fatalf("missing named user events: %d", count)
	}
	var hostName string
	if err := db.QueryRow(`SELECT detail->>'host_name' FROM audit_logs WHERE action='user.host_grant.update'`).Scan(&hostName); err != nil || hostName != "实际授权资产" {
		t.Fatalf("grant lost actual asset name: %q %v", hostName, err)
	}
	if err := manager.ResetPassword(ctx, actor, token, admin.ID, password, ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("unauthorized reset was allowed")
	}
	var namedDenials int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='user.password.reset.failed' AND detail->>'outcome'='denied' AND (detail ? 'resource_name' OR detail ? 'user_name')`).Scan(&namedDenials); err != nil || namedDenials != 0 {
		t.Fatal("denied reset looked up or invented target account name")
	}
	if _, _, err := service.Authenticate(ctx, "attempted-user-not-existing", password); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal("unknown login was not rejected")
	}
	var kind, name, contextName string
	if err := db.QueryRow(`SELECT detail->>'actor_type',detail->>'resource_name',detail->>'resource_context' FROM audit_logs WHERE action='auth.login.failed' ORDER BY id DESC LIMIT 1`).Scan(&kind, &name, &contextName); err != nil || kind != "unknown" || name != "attempted-user-not-existing" || contextName != "尝试登录名" {
		t.Fatalf("failed login invented verified identity: %q %q %q %v", kind, name, contextName, err)
	}
	var all string
	_ = db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&all)
	if strings.Contains(all, password) || strings.Contains(all, token) {
		t.Fatal("named identity audit leaked secret")
	}
}

func TestEnrollmentAuditKeepsActualAssetName(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(975)
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	service := enrollment.NewService(db, time.Hour, ca, ids)
	const originalName = "实际注册资产"
	host, token, _, err := service.AddHost(ctx, originalName)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Enroll(ctx, token, enrollment.EnrollReported{Hostname: "client-claimed-name-not-trusted", OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE hosts SET name='已更名资产' WHERE id=$1", host.ID); err != nil {
		t.Fatal(err)
	}
	var tokens int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action IN ('agent.enrollment_token.issued','agent.enrollment_token.consumed') AND detail->>'resource_type'='asset' AND detail->>'resource_name'=$1 AND detail->>'host_name'=$1 AND detail->>'host_id'=$2`, originalName, fmt.Sprint(host.ID)).Scan(&tokens); err != nil || tokens != 2 {
		t.Fatalf("token events lost original asset name: %d %v", tokens, err)
	}
	var name, hostName, resourceContext string
	if err := db.QueryRow(`SELECT detail->>'agent_name',detail->>'host_name',detail->>'resource_context' FROM audit_logs WHERE action='pki.client_certificate.issued' AND target=$1`, result.Agent.ID).Scan(&name, &hostName, &resourceContext); err != nil || name != originalName || hostName != originalName || resourceContext != "所属资产" {
		t.Fatalf("certificate event fabricated Agent name: %q %q %q %v", name, hostName, resourceContext, err)
	}
	var all string
	_ = db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&all)
	for _, value := range []string{"client-claimed-name-not-trusted", token, result.Credential, result.ClientKey} {
		if strings.Contains(all, value) {
			t.Fatal("enrollment name snapshot used client claims or secret material")
		}
	}
}
