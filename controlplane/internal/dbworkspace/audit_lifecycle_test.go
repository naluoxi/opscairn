package dbworkspace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestConnectionCredentialAuditLifecycle(t *testing.T) {
	server := executionTestDatabase(t)
	config, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "credential_audit_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := server.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Exec("DROP SCHEMA " + schema + " CASCADE") })
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(969)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "credential-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := audit.CreateUser(ctx, "credential-user")
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, ids, vault, authz.NewService(db, audit, ids), audit)
	in := Input{Name: "audit target", Engine: "postgres", Address: config.Host, Port: int(config.Port), Database: config.Database, Username: config.User, TLSMode: "require", Password: &config.Password}
	id, err := s.Save(ctx, admin, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	read := func(action string) auth.AuditDetail {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT detail FROM audit_logs WHERE action=$1 ORDER BY id DESC LIMIT 1", action).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var detail auth.AuditDetail
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		return detail
	}
	created := read("database.connection.save")
	if created.CredentialID == 0 || created.ConnectionID != id || created.ConnectionVersion != 1 || created.ActorID != admin.ID || created.Outcome != "succeeded" || created.ChangeKind != "created" || created.ResourceType != "database_connection" || created.ResourceName != "audit target" || created.ResourceContext != config.User+"@"+config.Database || created.ConnectionName != "audit target" || created.AuthenticationUsername != config.User {
		t.Fatal("created connection is missing its actual credential or actor association")
	}
	in.Name, in.Password = "renamed target", nil
	if _, err := s.Save(ctx, admin, id, in); err != nil {
		t.Fatal(err)
	}
	renamed := read("database.connection.save")
	if renamed.CredentialID != created.CredentialID || renamed.ChangeKind != "connection_updated" || renamed.PreviousCredentialID != 0 || renamed.ConnectionVersion != 2 || renamed.ResourceName != "renamed target" || renamed.PreviousResourceName != "audit target" {
		t.Fatal("ordinary metadata save was confused with a credential replacement")
	}
	in.Password = &config.Password
	if _, err := s.Save(ctx, admin, id, in); err != nil {
		t.Fatal(err)
	}
	replaced := read("database.connection.credential.replace")
	if replaced.CredentialID == created.CredentialID || replaced.PreviousCredentialID != created.CredentialID || replaced.ConnectionVersion != 3 || replaced.ChangeKind != "credential_replaced" {
		t.Fatal("credential replacement did not retain both credential identities")
	}
	// An invalid gateway is rejected after the tentative credential/connection
	// writes. The failure event must survive their rollback independently.
	in.Gateway = gateway.Path{SSH: 1}
	if _, err := s.Save(ctx, admin, id, in); !errors.Is(err, ErrInvalid) {
		t.Fatal("expected the attempted replacement to roll back")
	}
	failed := read("database.connection.credential.replace.failed")
	if failed.Outcome != "failed" || failed.ReasonCode != "invalid_input" || failed.ActorID != admin.ID || failed.ConnectionID != id || failed.ConnectionVersion != 3 || failed.CredentialID != replaced.CredentialID || failed.ResourceName != "renamed target" {
		t.Fatal("rolled-back change lost its independent failure event")
	}
	current, err := s.connection(ctx, admin, id, false)
	if err != nil || current.credentialID != replaced.CredentialID || current.Version != 3 {
		t.Fatal("failed replacement changed the persisted credential or version")
	}
	var credentialCount int
	if err := db.QueryRow("SELECT count(*) FROM database_credentials").Scan(&credentialCount); err != nil || credentialCount != 1 {
		t.Fatal("failed replacement retained an uncommitted credential")
	}
	in.Gateway = gateway.Path{}
	if _, err := s.Save(ctx, user, id, in); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user changed the connection")
	}
	denied := read("database.connection.credential.replace.denied")
	if denied.ActorID != user.ID || denied.ReasonCode != "access_denied" || denied.CredentialID != 0 || denied.ResourceName != "" || denied.ResourceContext != "" {
		t.Fatal("denied operation lost attribution or exposed the existing credential")
	}
	if _, err := s.Metadata(ctx, admin, id, "schemas", "", ""); err != nil {
		t.Fatal(err)
	}
	metadata := read("database.metadata.schemas")
	if metadata.CredentialID != replaced.CredentialID || metadata.ConnectionVersion != 3 || metadata.Outcome != "requested" {
		t.Fatal("metadata admission did not capture the credential actually used")
	}
	_, login, err := audit.Authenticate(ctx, admin.Username, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := s.Prepare(ctx, admin, login, id, "SELECT 1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Run(ctx, admin, login, prepared.ID, prepared.Digest); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(QueryTimeout + 5*time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		status, err := s.Status(ctx, admin, login, prepared.ID)
		if err != nil {
			t.Fatal(err)
		}
		if status.Status == "succeeded" {
			break
		}
		if status.Status != "running" {
			t.Fatalf("SQL finished unexpectedly with status %s", status.Status)
		}
		select {
		case <-deadline.C:
			t.Fatal("SQL did not complete within its test deadline")
		case <-tick.C:
		}
	}
	for _, action := range []string{"database.sql.prepared", "database.sql.dispatched", "database.sql.succeeded"} {
		detail := read(action)
		if detail.CredentialID != replaced.CredentialID || detail.ConnectionID != id || detail.ConnectionVersion != 3 || detail.ExecutionID != prepared.ID {
			t.Fatalf("%s lost its sealed connection/credential association", action)
		}
	}
	transaction, err := s.BeginTransaction(ctx, admin, login, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.CloseTransactions)
	if _, err := s.EndTransaction(ctx, admin, login, transaction.ID, false, transaction.Revision); err != nil {
		t.Fatal(err)
	}
	ended := read("database.transaction.rolled_back")
	if ended.CredentialID != replaced.CredentialID || ended.TransactionID != transaction.ID || ended.TransactionOutcome != "rolled_back" || ended.Outcome != "succeeded" {
		t.Fatal("transaction result lost its pinned credential or confirmed rollback")
	}
	in.Name, in.Password = "latest display name", nil
	if _, err := s.Save(ctx, admin, id, in); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"database.metadata.schemas", "database.sql.succeeded", "database.transaction.rolled_back"} {
		if previous := read(action); previous.ResourceName != "renamed target" {
			t.Fatalf("%s name snapshot changed after a later connection rename", action)
		}
	}
	latest := read("database.connection.save")
	if latest.ResourceName != "latest display name" || latest.PreviousResourceName != "renamed target" {
		t.Fatal("connection rename did not capture the old and new names")
	}
	var original []byte
	if err := db.QueryRow("SELECT detail FROM audit_logs WHERE action='database.connection.save' ORDER BY id LIMIT 1").Scan(&original); err != nil {
		t.Fatal(err)
	}
	var originalDetail auth.AuditDetail
	if err := json.Unmarshal(original, &originalDetail); err != nil || originalDetail.ResourceName != "audit target" {
		t.Fatal("original creation name was rewritten by a later rename")
	}
	var details string
	if err := db.QueryRow("SELECT jsonb_agg(detail)::text FROM audit_logs").Scan(&details); err != nil || strings.Contains(details, config.Password) {
		t.Fatal("credential secret leaked into audit details")
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_failure_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='database.connection.credential.replace.failed' THEN RAISE EXCEPTION 'audit unavailable'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_failure_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_failure_audit()`); err != nil {
		t.Fatal(err)
	}
	in.Password, in.Gateway = &config.Password, gateway.Path{SSH: 1}
	if _, err := s.Save(ctx, admin, id, in); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("failed failure-audit storage was reported as persisted")
	}
}
