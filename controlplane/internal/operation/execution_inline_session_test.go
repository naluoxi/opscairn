package operation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestInlineDatabaseSessionBindsFirstOperation(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=12 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	call := func(action string, request operation.ExecutionRequest, approve bool) (operation.ExecutionOutcome, error) {
		request.Description, request.Reason = "Verify V12", "Test the bound connection"
		return f.execute(ctx, action, request, func(view operation.ApprovalView) error {
			if view.Decision == "pending" {
				return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, approve)
			}
			return nil
		})
	}
	result := func(action string, request operation.ExecutionRequest) operation.ExecutionSessionView {
		t.Helper()
		o, err := call(action, request, true)
		var data struct {
			Session operation.ExecutionSessionView
		}
		if err != nil || o.Failed || json.Unmarshal(o.Data, &data) != nil || data.Session.ID == 0 {
			t.Fatalf("%s: %s %v", action, o.Data, err)
		}
		return data.Session
	}

	// Refusing the first mutation must release the newly opened physical
	// connection and cannot dispatch its SQL.
	_, err := call("execute_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "UPDATE review_probe SET value=17 WHERE id=1"}, false)
	if operation.ExecutionErrorCode(err) != "user_denied" {
		t.Fatalf("first change was not refused: %v", err)
	}
	var value, leaked int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatal("unapproved SQL ran", value, err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM execution_sessions WHERE conversation_id=$1 AND id<>$2 AND state<>'closed'", f.conversation, f.session).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatal("rejected session leaked", leaked, err)
	}

	session := result("begin_transaction", operation.ExecutionRequest{DatabaseID: f.database})
	// Continue the same physical transaction from a separate browser login.
	original := f.token
	f.token = f.login()
	result("get_database_session_context", operation.ExecutionRequest{SessionID: session.ID})
	write := result("execute_sql", operation.ExecutionRequest{SessionID: session.ID, SQL: "UPDATE review_probe SET value=17 WHERE id=1"})
	if write.ID != session.ID {
		t.Fatal("SQL changed session")
	}
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatal("SQL escaped original transaction", value, err)
	}
	f.token = original
	result("rollback_transaction", operation.ExecutionRequest{SessionID: session.ID})
	result("close_execution_session", operation.ExecutionRequest{SessionID: session.ID})
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatal("rollback did not discard SQL", value, err)
	}
	for _, request := range []operation.ExecutionRequest{
		{SessionID: session.ID, SQL: "SELECT 1"},
		{SessionID: 999, DatabaseID: f.database, SQL: "SELECT 1"},
	} {
		if _, err := call("execute_sql", request, true); err == nil {
			t.Fatal("invalid ID fell back to a fresh connection")
		}
	}
	for _, invalid := range []struct {
		action string
		args   string
	}{
		{"execute_sql", fmt.Sprintf(`"database_id":"%d","session_id":null,"sql":"SELECT 1"`, f.database)},
		{"execute_sql", fmt.Sprintf(`"database_id":"%d","SESSION_ID":"999","sql":"SELECT 1"`, f.database)},
		{"execute_shell", `"transport":"agent","host_id":"1","connection_id":"0","cwd":"/","command":"pwd"`},
		{"commit_transaction", fmt.Sprintf(`"session_id":"%d","database_id":"0"`, session.ID)},
		{"edit_file", `"session_id":"1","host_id":"0"`},
	} {
		raw := json.RawMessage(`{"description":"Verify binding","reason":"Check ambiguous target rejection",` + invalid.args + `}`)
		if _, err := f.execution.Execute(ctx, f.actor, f.token, f.conversation, 0, invalid.action, raw, nil); operation.ExecutionErrorCode(err) != "invalid_execution_arguments" {
			t.Fatal("ambiguous target was accepted", invalid.action, err)
		}
	}
	if _, err := call("commit_transaction", operation.ExecutionRequest{DatabaseID: f.database}, true); err == nil {
		t.Fatal("commit opened a fresh connection")
	}
	if _, err := call("open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}, true); operation.ExecutionErrorCode(err) != "unsupported_execution_action" {
		t.Fatal("retired opening tool accepted", err)
	}
	// Mark a previous write uncertain, as during failed result persistence.
	// Addressing the same asset directly cannot create a replacement session.
	if _, err := f.db.Exec("UPDATE execution_operations SET status='unknown' WHERE execution_session_id=$1 AND action='execute_sql' AND status='completed'", session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := call("execute_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT 1"}, true); operation.ExecutionErrorCode(err) != "execution_previous_unresolved" {
		t.Fatal("a fresh target bypassed the unresolved operation on its resource", err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM execution_sessions WHERE conversation_id=$1 AND id<>$2 AND state<>'closed'", f.conversation, f.session).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatal("unresolved resource check leaked an opening reservation", leaked, err)
	}
	if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1 AND connection_id=$2", f.actor.ID, f.database); err != nil {
		t.Fatal(err)
	}
	if _, err := call("execute_sql", operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT 1"}, true); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("opening a fresh connection bypassed revocation", err)
	}
}
