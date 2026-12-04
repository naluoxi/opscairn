package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func TestAccessLeaseLifecycle(t *testing.T) {
	db := terminalTestDB(t)
	ids, _ := idgen.New(994)
	authSvc := auth.NewService(db, time.Hour, 4, ids)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, _, err := authSvc.CreateUserWithRole(ctx, "lifecycle-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := authSvc.CreateUser(ctx, "lifecycle-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := authSvc.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, authSvc, ids)
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'lease-host')", host); err != nil {
		t.Fatal(err)
	}
	connection := insertGrantTestSSH(t, db, ids, host, "lease")
	grants := []authz.Grant{{HostID: host, AgentTerminal: true, SSHConnectionIDs: []idgen.ID{connection}}}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, grants); err != nil {
		t.Fatal(err)
	}
	called := false
	_, _, err = manager.BeginSession(ctx, user, host, authz.AgentTerminal, "invalid", func(context.Context) error { called = true; return nil })
	if !errors.Is(err, authz.ErrDenied) || called {
		t.Fatal("invalid session dispatched")
	}
	denied := *user
	denied.Role = "admin" // Submitted/stale role hints do not grant real permissions.
	if ok, err := manager.CanPerformHost(ctx, &denied, host, authz.ManageSSH); err != nil || ok {
		t.Fatal("trusted stale role")
	}
	if ok, err := manager.CanPerformHost(ctx, user, host, authz.Action("operation.execute")); err != nil || ok {
		t.Fatal("unknown action allowed")
	}
	stoppedCtx, stop := context.WithCancel(ctx)
	stop()
	if _, _, err := manager.BeginSession(stoppedCtx, user, host, authz.AgentTerminal, token, func(context.Context) error { return nil }); err == nil {
		t.Fatal("cancelled session admitted")
	}
	startupErr := errors.New("startup failed")
	if _, _, err := manager.BeginSession(ctx, user, host, authz.AgentTerminal, token, func(context.Context) error { return startupErr }); !errors.Is(err, startupErr) {
		t.Fatal("startup failure lost")
	}

	t.Run("revocation_serialized_with_admission", func(t *testing.T) {
		entered := make(chan struct{})
		finish := make(chan struct{})
		admitted := make(chan context.Context, 1)
		admissionErr := make(chan error, 1)
		go func() {
			lease, release, err := manager.BeginSession(ctx, user, host, authz.AgentTerminal, token, func(context.Context) error {
				close(entered)
				<-finish
				return nil
			})
			admissionErr <- err
			if err != nil {
				return
			}
			admitted <- lease
			<-lease.Done()
			release()
		}()
		<-entered
		revoked := make(chan error, 1)
		go func() { revoked <- manager.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{}) }()
		select {
		case err := <-revoked:
			close(finish)
			t.Fatal("revocation overtook active admission", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(finish)
		if err := <-admissionErr; err != nil {
			t.Fatal(err)
		}
		lease := <-admitted
		if err := <-revoked; err != nil {
			t.Fatal(err)
		}
		select {
		case <-lease.Done():
		case <-time.After(time.Second):
			t.Fatal("new lease survived committed revocation")
		}
	})
	if err := manager.ReplaceGrants(ctx, admin, user.ID, grants); err != nil {
		t.Fatal(err)
	}
	t.Run("session_expiration", func(t *testing.T) {
		lease, release, err := manager.BeginSSHSession(ctx, user, host, connection, token, func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := db.Exec("UPDATE sessions SET expires_at=now()-interval '1 second' WHERE id=$1", secrets.Hash(token)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-lease.Done():
		case <-time.After(6 * time.Second):
			t.Fatal("expired session kept streaming")
		}
	})
	_, token, err = authSvc.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("authorization_database_timeout", func(t *testing.T) {
		lease, release, err := manager.BeginSession(ctx, user, host, authz.AgentTerminal, token, func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "LOCK TABLE host_grants IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-lease.Done():
		case <-time.After(7 * time.Second):
			t.Fatal("unverifiable session did not fail closed")
		}
	})
}
