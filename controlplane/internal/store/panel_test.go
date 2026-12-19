package store

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPanelStartupClassification(t *testing.T) {
	for _, err := range []error{syscall.ECONNREFUSED, context.DeadlineExceeded, &pgconn.PgError{Code: "57P03"}} {
		if !temporaryStartup(err) {
			t.Errorf("did not retry %v", err)
		}
	}
	for _, err := range []error{context.Canceled, errActivePanel, &pgconn.PgError{Code: "28P01"}, &pgconn.PgError{Code: "3D000"}} {
		if temporaryStartup(err) {
			t.Errorf("unexpected retry for %v", err)
		}
	}
}

func TestSingleActivePanelRecovery(t *testing.T) {
	db, cfg := ciMigrationDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, err := openPanel(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	block := func() {
		t.Helper()
		second, err := openPanel(ctx, cfg)
		if second != nil {
			second.Close()
		}
		if !errors.Is(err, errActivePanel) {
			t.Fatalf("competing Panel: %v", err)
		}
	}
	block()
	held, err := first.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	session := first.Session()
	if _, err = db.ExecContext(ctx, "SELECT pg_terminate_backend($1)", first.owner.Load().pid); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if first.Active() || first.PingContext(ctx) == nil {
		t.Fatal("pool admitted work without an owner")
	}
	block() // the already checked-out connection fences takeover
	held.Close()
	select {
	case <-first.Restored():
	case <-ctx.Done():
		t.Fatal("did not reacquire ownership")
	}
	if first.Session() == session || first.PingContext(ctx) != nil {
		t.Fatal("old Agent session survived recovery or pool unavailable")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if first.Active() {
		t.Fatal("closed Panel retained ownership")
	}
	replacement, err := openPanel(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	replacement.Close()
}

func TestPanelRecoveryDistinguishesLingeringConnections(t *testing.T) {
	db, cfg := ciMigrationDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, err := acquirePanel(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.conn.Close(ctx)
	defer first.revoke()
	check := func(want error) {
		t.Helper()
		next, err := acquirePanel(ctx, cfg, first)
		if next != nil {
			next.revoke()
			next.conn.Close(ctx)
		}
		if !errors.Is(err, want) {
			t.Fatalf("recovery got %v, want %v", err, want)
		}
	}
	check(errDrainingPanel) // old coordinator has not noticed the disconnect yet
	held, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	if _, err := held.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared($1)", panelLockID); err != nil {
		t.Fatal(err)
	}
	first.revoke()
	if err := first.conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	check(errDrainingPanel) // only a pool connection remains
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	second, err := acquirePanel(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.conn.Close(ctx)
	defer second.revoke()
	check(errActivePanel)
}
