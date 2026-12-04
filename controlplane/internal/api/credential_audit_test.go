package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestCredentialAuditReplacementAndRollback(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "credential-audit-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := audit.CreateUser(ctx, "credential-audit-user")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	svc := sshaccess.NewService(db, ids, vault, authz.NewService(db, audit, ids), audit)
	const secret = "credential-audit-private-value"
	first, err := svc.CreateCredential(ctx, admin, sshaccess.CredentialInput{Name: "first", Username: "root", Kind: "ssh_password", Password: secret})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateCredential(ctx, admin, sshaccess.CredentialInput{Name: "second", Username: "root", Kind: "ssh_password", Password: secret})
	if err != nil {
		t.Fatal(err)
	}
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'credential-audit-host')", host); err != nil {
		t.Fatal(err)
	}
	port, _ := sshIdentityServer(t)
	request := sshaccess.CreateRequest{Name: "before", Address: "127.0.0.1", Port: port, CredentialID: first.ID}
	connection, err := svc.Create(ctx, admin, host, request)
	if err != nil {
		t.Fatal(err)
	}
	read := func(action, target string) auth.AuditDetail {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT detail FROM audit_logs WHERE action=$1 AND target=$2 ORDER BY created_at DESC,id DESC LIMIT 1", action, target).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatal("secret entered audit")
		}
		var detail auth.AuditDetail
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		return detail
	}
	request.CredentialID = second.ID
	if _, err := svc.Update(ctx, admin, host, connection.ID, request); err != nil {
		t.Fatal(err)
	}
	target := fmt.Sprint(connection.ID)
	detail := read("ssh.connection.credential.replace", target)
	if detail.CredentialID != second.ID || detail.PreviousCredentialID != first.ID || detail.ConnectionID != connection.ID || detail.ActorID != admin.ID || detail.Outcome != "succeeded" || detail.ResourceType != "ssh_connection" || detail.ResourceName != "before" || detail.CredentialName != "second" || detail.PreviousCredentialName != "first" || detail.HostName != "credential-audit-host" {
		t.Fatalf("replacement association lost: %+v", detail)
	}
	if err := svc.UpdateHostKey(ctx, admin, host, connection.ID, secret, sshaccess.HostKey{SHA256: secret, Algorithm: "invalid"}, ""); !errors.Is(err, sshaccess.ErrInvalid) {
		t.Fatal("unvalidated public fingerprint was accepted")
	}
	if detail := read("ssh.host_key.update.failed", target); detail.PublicFingerprint != "" || detail.PreviousPublicFingerprint != "" || detail.ReasonCode != "invalid_input" {
		t.Fatal("invalid fingerprint request leaked into a trusted audit field")
	}
	request.Name = "renamed"
	if _, err := svc.Update(ctx, admin, host, connection.ID, request); err != nil {
		t.Fatal(err)
	}
	if detail := read("ssh.connection.update", target); detail.PreviousCredentialID != 0 || detail.ChangeKind != "connection_updated" {
		t.Fatal("rename falsely reported credential replacement")
	}
	if err := svc.DeleteCredential(ctx, admin, second.ID); err == nil {
		t.Fatal("in-use credential deleted")
	}
	if detail := read("credential.delete.failed", fmt.Sprint(second.ID)); detail.ReasonCode != "credential_in_use" {
		t.Fatal("in-use failure missing")
	}
	if err := svc.RenameCredential(ctx, admin, second.ID, "second-renamed"); err != nil {
		t.Fatal(err)
	}
	if renamed := read("credential.rename", fmt.Sprint(second.ID)); renamed.ResourceName != "second-renamed" || renamed.PreviousResourceName != "second" || renamed.CredentialName != "second-renamed" || renamed.PreviousCredentialName != "second" {
		t.Fatal("credential rename did not seal old and new names")
	}
	if prior := read("ssh.connection.credential.replace", target); prior.ResourceName != "before" || prior.CredentialName != "second" || prior.PreviousCredentialName != "first" {
		t.Fatal("later rename changed an earlier replacement snapshot")
	}
	if _, err := svc.CreateCredential(ctx, user, sshaccess.CredentialInput{}); !errors.Is(err, sshaccess.ErrDenied) {
		t.Fatal("ordinary user created credential")
	}
	if detail := read("credential.create.failed", "0"); detail.Outcome != "denied" || detail.ActorID != user.ID {
		t.Fatal("denied request attributed incorrectly")
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_credential_rename() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.name='reject-rename' THEN RAISE EXCEPTION 'rejected'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_credential_rename BEFORE UPDATE ON credentials FOR EACH ROW EXECUTE FUNCTION reject_credential_rename()`); err != nil {
		t.Fatal(err)
	}
	if err := svc.RenameCredential(ctx, admin, first.ID, "reject-rename"); err == nil {
		t.Fatal("trigger failure ignored")
	}
	if detail := read("credential.rename.failed", fmt.Sprint(first.ID)); detail.Outcome != "failed" || detail.ActorID != admin.ID {
		t.Fatal("rollback lost failure audit")
	}
	var name string
	if err := db.QueryRow("SELECT name FROM credentials WHERE id=$1", first.ID).Scan(&name); err != nil || name != "first" {
		t.Fatal("failed business change committed")
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_credential_failure_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='credential.rename.failed' THEN RAISE EXCEPTION 'rejected'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_credential_failure_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_credential_failure_audit()`); err != nil {
		t.Fatal(err)
	}
	if err := svc.RenameCredential(ctx, admin, first.ID, "reject-rename"); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("unpersisted failure audit was hidden")
	}
	if err := svc.DeleteCredential(ctx, admin, first.ID); err != nil {
		t.Fatal(err)
	}
	if deleted := read("credential.delete", fmt.Sprint(first.ID)); deleted.ResourceName != "first" || deleted.CredentialName != "first" {
		t.Fatal("deleted credential lost its sealed name")
	}
	if err := svc.Delete(ctx, admin, host, connection.ID); err != nil {
		t.Fatal(err)
	}
	if deleted := read("ssh.connection.delete", target); deleted.ResourceName != "renamed" || deleted.ConnectionName != "renamed" || deleted.CredentialName != "second-renamed" {
		t.Fatal("deleted connection lost its sealed relation names")
	}
	if created := read("ssh.connection.create", target); created.ResourceName != "before" || created.CredentialName != "first" {
		t.Fatal("rename/delete changed an earlier creation snapshot")
	}
	var allDetails string
	if err := db.QueryRow("SELECT jsonb_agg(detail)::text FROM audit_logs").Scan(&allDetails); err != nil || strings.Contains(allDetails, secret) {
		t.Fatal("credential value entered audit details")
	}
}
