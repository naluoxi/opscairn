package dbworkspace

import (
	"context"
	"errors"
	"strconv"
	"testing"
)

func requireExecutionContext(t *testing.T, session *executionDatabaseSession, state, transaction, isolation string, readOnly *bool) {
	t.Helper()
	revision := session.revision
	result, err := session.sessionContext(context.Background())
	if err != nil || result.State != state || result.TransactionState != transaction || result.IsolationLevel != isolation {
		t.Fatalf("unexpected session context: result=%+v err=%v", result, err)
	}
	if (readOnly == nil) != (result.ReadOnly == nil) || readOnly != nil && *readOnly != *result.ReadOnly {
		t.Fatalf("unexpected session read-only context: result=%+v", result)
	}
	if session.revision != revision {
		t.Fatal("context read changed the execution revision")
	}
}

func TestExecutionDatabaseSessionContextPreservesTransaction(t *testing.T) {
	db := executionTestDatabase(t)
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	writable, readOnly := false, true
	requireExecutionContext(t, session, "active", "idle", "read committed", &writable)
	if _, err := session.begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireExecutionContext(t, session, "active", "in_transaction", "read committed", &writable)
	// A SELECT current_setting observation would take the first snapshot and
	// make this change fail. SHOW must leave the original transaction untouched.
	if _, err := session.tx.ExecContext(context.Background(), "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
		t.Fatal("context read took a snapshot or changed the transaction", err)
	}
	requireExecutionContext(t, session, "active", "in_transaction", "repeatable read", &readOnly)
	if _, _, err := session.execute(context.Background(), "SELECT 1/0"); err == nil {
		t.Fatal("fixture did not abort its transaction")
	}
	requireExecutionContext(t, session, "active", "failed", "", nil)
	if state, err := transactionWireState(session.conn); err != nil || state != 'E' || session.tx == nil || !session.failed {
		t.Fatal("context inspection reset or replaced the failed transaction", state, err)
	}
	if state, err := session.end(context.Background(), session.revision, false); err != nil || state != "rolled_back" {
		t.Fatal(state, err)
	}
	requireExecutionContext(t, session, "active", "idle", "read committed", &writable)
}

func TestExecutionDatabaseSessionContextCannotReconnect(t *testing.T) {
	db := executionTestDatabase(t)
	session, err := openExecutionDatabaseSession(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	revision := session.revision
	if _, err := session.sessionContext(ctx); !errors.Is(err, context.Canceled) || session.revision != revision {
		t.Fatal("cancelled context inspection changed its execution session", err)
	}
	session.op.Lock()
	_, err = session.sessionContext(context.Background())
	session.op.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Fatal("context inspection bypassed the execution lock", err)
	}
	pid, err := strconv.Atoi(executionScalar(t, session, "SELECT pg_backend_pid()"))
	if err != nil {
		t.Fatal(err)
	}
	original := session.conn
	var terminated bool
	if err := db.QueryRow("SELECT pg_terminate_backend($1)", pid).Scan(&terminated); err != nil || !terminated {
		t.Fatal("fixture could not terminate its own execution connection", err)
	}
	result, err := session.sessionContext(context.Background())
	if err != nil || result.State != "lost" || result.TransactionState != "unknown" || result.IsolationLevel != "" || result.ReadOnly != nil {
		t.Fatalf("lost connection returned invented context: result=%+v err=%v", result, err)
	}
	if session.conn != original || !session.lost || db.Stats().InUse != 0 {
		t.Fatal("context inspection replaced or retained the lost connection")
	}
}
