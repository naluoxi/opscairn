package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/authtest"
)

type passwordFixture struct {
	db       *sql.DB
	auth     *auth.Service
	manager  *authz.Service
	admin    *auth.User
	user     *auth.User
	password string
	token    string
	name     string
	gateKey  idgen.ID

	adminPassword string
}

func newPasswordFixture(t *testing.T) *passwordFixture {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("password concurrency requires isolated PostgreSQL")
		}
		t.Skip("requires OPSCAIRN_TEST_DSN")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	adminDB := stdlib.OpenDB(*cfg)
	name := "password_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminDB.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = name
	cfg.RuntimeParams["application_name"] = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := adminDB.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error("isolated password schema cleanup failed")
		}
		adminDB.Close()
	})
	if _, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(961)
	if err != nil {
		t.Fatal(err)
	}
	service := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := service.CreateUserWithRole(context.Background(), "password-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := service.CreateUser(context.Background(), "password-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := service.Authenticate(context.Background(), user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	return &passwordFixture{db: db, auth: service, manager: authz.NewService(db, service, ids), admin: admin, adminPassword: adminPassword, user: user, password: password, token: token, name: name, gateKey: ids.NewID()}
}

// The trigger parks the actual write at a PostgreSQL advisory lock. This lets
// each test establish the database row-lock order without timing sleeps or a
// production hook in the authentication path.
func (f *passwordFixture) gate(t *testing.T, ctx context.Context, login bool) (int, func()) {
	t.Helper()
	table, operation, condition := "users", "UPDATE", fmt.Sprintf("NEW.id=%d AND (NEW.password_hash IS DISTINCT FROM OLD.password_hash OR NEW.username IS DISTINCT FROM OLD.username)", f.user.ID)
	if login {
		table, operation, condition = "sessions", "INSERT", fmt.Sprintf("NEW.user_id=%d", f.user.ID)
	}
	query := fmt.Sprintf(`CREATE FUNCTION pause_password_write() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF %s THEN PERFORM pg_advisory_xact_lock(%d); END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER pause_password_write BEFORE %s ON %s FOR EACH ROW EXECUTE FUNCTION pause_password_write()`, condition, f.gateKey, operation, table)
	if _, err := f.db.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	conn, err := f.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", f.gateKey); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	var pid int
	if err := conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := conn.ExecContext(cleanup, "SELECT pg_advisory_unlock($1)", f.gateKey); err != nil {
			t.Error("password test gate release failed")
		}
		conn.Close()
	}
	t.Cleanup(release)
	return pid, release
}

func (f *passwordFixture) blocked(t *testing.T, ctx context.Context, blocker int) int {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pid int
		err := f.db.QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity
WHERE application_name=$1 AND wait_event_type='Lock' AND $2=ANY(pg_blocking_pids(pid)) LIMIT 1`, f.name, blocker).Scan(&pid)
		if err == nil {
			return pid
		}
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("could not observe PostgreSQL password lock boundary", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("password operation did not reach expected row-lock boundary")
		}
	}
}

type loginResult struct {
	token string
	err   error
}

func TestPasswordChangeAndResetFenceStaleLogin(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "self_change"
		if reset {
			name = "administrator_reset"
		}
		t.Run(name, func(t *testing.T) {
			f := newPasswordFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			gatePID, release := f.gate(t, ctx, false)
			defer release()
			const replacement = "replacement-password-concurrency"
			var session, ticket string
			if reset {
				session, ticket = authtest.PasswordResetTicket(t, f.auth, f.admin, f.adminPassword, f.user.ID, replacement)
			}
			changed := make(chan error, 1)
			go func() {
				if reset {
					changed <- f.manager.ResetPassword(ctx, f.admin, session, f.user.ID, replacement, ticket)
				} else {
					changed <- f.manager.ChangePassword(ctx, f.user, f.token, f.password, replacement)
				}
			}()
			writePID := f.blocked(t, ctx, gatePID)
			loggedIn := make(chan loginResult, 1)
			go func() {
				_, token, err := f.auth.Authenticate(ctx, f.user.Username, f.password)
				loggedIn <- loginResult{token: token, err: err}
			}()
			f.blocked(t, ctx, writePID)
			release()
			if err := <-changed; err != nil {
				t.Fatal("password write failed", err)
			}
			if result := <-loggedIn; !errors.Is(result.err, auth.ErrInvalidCredentials) || result.token != "" {
				t.Fatal("stale password verification created a login after the credential write")
			}
			var live int
			if err := f.db.QueryRow("SELECT count(*) FROM sessions WHERE user_id=$1 AND revoked_at IS NULL", f.user.ID).Scan(&live); err != nil || live != 0 {
				t.Fatal("password change left an old login usable", err)
			}
			if _, _, err := f.auth.Authenticate(ctx, f.user.Username, replacement); err != nil {
				t.Fatal("replacement password was not usable", err)
			}
		})
	}
}

func TestUsernameRenameFencesOldLoginAndPreservesSession(t *testing.T) {
	f := newPasswordFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gatePID, release := f.gate(t, ctx, false)
	defer release()
	name := "Renamed-User"
	changed := make(chan error, 1)
	go func() {
		_, err := f.auth.UpdateProfile(ctx, f.user.ID, f.token, auth.ProfileUpdate{
			Username: &name, Reauthentication: auth.Reauthentication{Password: f.password},
		})
		changed <- err
	}()
	writePID := f.blocked(t, ctx, gatePID)
	loggedIn := make(chan loginResult, 1)
	go func() {
		_, token, err := f.auth.Authenticate(ctx, f.user.Username, f.password)
		loggedIn <- loginResult{token: token, err: err}
	}()
	f.blocked(t, ctx, writePID)
	release()
	if err := <-changed; err != nil {
		t.Fatal("username write failed", err)
	}
	if result := <-loggedIn; !errors.Is(result.err, auth.ErrInvalidCredentials) || result.token != "" {
		t.Fatal("stale login created a session after the rename")
	}
	current, err := f.auth.ResolveSession(ctx, f.token)
	if err != nil || current.ID != f.user.ID || current.Username != name || current.Role != f.user.Role {
		t.Fatal("existing session did not resolve to the same renamed identity", err)
	}
	current, _, err = f.auth.Authenticate(ctx, name, f.password)
	if err != nil || current.ID != f.user.ID {
		t.Fatal("new username did not resolve to the original account", err)
	}
	var before, after string
	if err := f.db.QueryRow(`SELECT detail->>'previous_resource_name',detail->>'resource_name'
FROM audit_logs WHERE action='auth.profile.username' AND target=$1`, fmt.Sprint(f.user.ID)).Scan(&before, &after); err != nil || before != f.user.Username || after != name {
		t.Fatal("rename audit did not record both names", err)
	}
}

func TestPasswordResetRevokesLoginThatAlreadyHoldsUserLock(t *testing.T) {
	f := newPasswordFixture(t)
	const replacement = "replacement-password-after-login"
	session, ticket := authtest.PasswordResetTicket(t, f.auth, f.admin, f.adminPassword, f.user.ID, replacement)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gatePID, release := f.gate(t, ctx, true)
	defer release()
	loggedIn := make(chan loginResult, 1)
	go func() {
		_, token, err := f.auth.Authenticate(ctx, f.user.Username, f.password)
		loggedIn <- loginResult{token: token, err: err}
	}()
	loginPID := f.blocked(t, ctx, gatePID)
	reset := make(chan error, 1)
	go func() {
		reset <- f.manager.ResetPassword(ctx, f.admin, session, f.user.ID, replacement, ticket)
	}()
	f.blocked(t, ctx, loginPID)
	release()
	result := <-loggedIn
	if result.err != nil || result.token == "" {
		t.Fatal("login that acquired the row first did not complete", result.err)
	}
	if err := <-reset; err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.ResolveSession(ctx, result.token); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal("reset missed the login that committed before it")
	}
}

func TestPasswordResetRevalidatesReceiptAfterTargetLock(t *testing.T) {
	f := newPasswordFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const replacement = "replacement-after-target-lock"
	session, ticket := authtest.PasswordResetTicket(t, f.auth, f.admin, f.adminPassword, f.user.ID, replacement)
	_, otherSession, err := f.auth.Authenticate(ctx, f.admin.Username, f.adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.manager.ResetPassword(ctx, f.admin, otherSession, f.user.ID, replacement, ticket); !errors.Is(err, auth.ErrFactor) {
		t.Fatal("reset accepted a receipt from another administrator session", err)
	}
	lock, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	var blocker int
	if err := lock.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM users WHERE id=$1 FOR UPDATE", f.user.ID).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	reset := make(chan error, 1)
	go func() {
		reset <- f.manager.ResetPassword(ctx, f.admin, session, f.user.ID, replacement, ticket)
	}()
	f.blocked(t, ctx, blocker)
	if _, err := f.db.ExecContext(ctx, "UPDATE auth_flows SET expires_at=clock_timestamp() WHERE id=$1", secrets.Hash(ticket)); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-reset; !errors.Is(err, auth.ErrFactor) {
		t.Fatal("receipt expired while waiting for the target", err)
	}
	if _, err := f.auth.ResolveSession(ctx, f.token); err != nil {
		t.Fatal("rejected reset revoked the target's session", err)
	}
}

func TestPasswordChangeBindsActorToCurrentSession(t *testing.T) {
	f := newPasswordFixture(t)
	ctx := context.Background()
	other, password, err := f.auth.CreateUser(ctx, "other-password-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.auth.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.manager.ChangePassword(ctx, f.user, token, f.password, "replacement-password-wrong-session"); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("another user's login was accepted for a password change")
	}
	for _, session := range []string{f.token, token} {
		if _, err := f.auth.ResolveSession(ctx, session); err != nil {
			t.Fatal("rejected password change invalidated an unrelated login", err)
		}
	}
	if _, _, err := f.auth.Authenticate(ctx, f.user.Username, f.password); err != nil {
		t.Fatal("rejected password change modified the password", err)
	}
}

func TestPasswordChangeRejectsSessionExpiredWhileWaitingForUserLock(t *testing.T) {
	f := newPasswordFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	locked, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback()
	if _, err := locked.ExecContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", f.user.ID); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := locked.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	changed := make(chan error, 1)
	go func() {
		changed <- f.manager.ChangePassword(ctx, f.user, f.token, f.password, "replacement-password-expired-session")
	}()
	f.blocked(t, ctx, pid)
	// This expiry follows the change transaction's start, but precedes its
	// final authorization check. Transaction-start now() would accept it.
	if _, err := f.db.ExecContext(ctx, "UPDATE sessions SET expires_at=clock_timestamp() WHERE id=$1", secrets.Hash(f.token)); err != nil {
		t.Fatal(err)
	}
	if err := locked.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-changed; !errors.Is(err, authz.ErrDenied) {
		t.Fatal("expired login was accepted after waiting for the user lock")
	}
	if _, _, err := f.auth.Authenticate(ctx, f.user.Username, f.password); err != nil {
		t.Fatal("expired caller changed the password", err)
	}
}
