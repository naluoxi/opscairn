package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func TestWebEnrollmentReplacementBindingAndAudit(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(980)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "enrollment-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, _, err := audit.CreateUserWithRole(ctx, "enrollment-member", "user")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	service := enrollment.NewService(db, time.Hour, ca, ids)
	host, original, _, err := service.AddHost(ctx, "接入目标名称")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.IssueWebToken(ctx, member, host.ID, true); !errors.Is(err, pki.ErrLifecycleDenied) {
		t.Fatal("member issued enrollment token", err)
	}
	if _, _, err := service.IssueWebToken(ctx, admin, host.ID, false); !errors.Is(err, enrollment.ErrEnrollmentPending) {
		t.Fatal("silently replaced pending command", err)
	}
	replacement, _, err := service.IssueWebToken(ctx, admin, host.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Enroll(ctx, original, enrollment.EnrollReported{}); !errors.Is(err, enrollment.ErrTokenInvalid) {
		t.Fatal("invalidated command still enrolled", err)
	}
	identity, err := service.Enroll(ctx, replacement, enrollment.EnrollReported{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.IssueWebToken(ctx, admin, host.ID, true); !errors.Is(err, enrollment.ErrAgentBound) {
		t.Fatal("overwrote offline bound Agent", err)
	}
	if _, _, err := service.IssueToken(ctx, int64(host.ID)); !errors.Is(err, enrollment.ErrAgentBound) {
		t.Fatal("CLI bypassed active binding", err)
	}
	var details string
	if err := db.QueryRow("SELECT string_agg(detail::text,'') FROM audit_logs").Scan(&details); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{original, replacement, identity.ClientKey, identity.Credential} {
		if strings.Contains(details, secret) {
			t.Fatal("enrollment audit contains secret")
		}
	}
	var failures int
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='agent.enrollment_token.failed'").Scan(&failures); err != nil || failures != 3 {
		t.Fatal("failure audits lost after rollback", failures, err)
	}
	if _, err := db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.IssueWebToken(ctx, admin, host.ID, true); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("audit failure claimed persistence", err)
	}
}
