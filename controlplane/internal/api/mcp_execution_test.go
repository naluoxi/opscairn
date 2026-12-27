package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
)

func (f *mcpFixture) addDatabase(t *testing.T, name string) string {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.databases.Save(t.Context(), f.admin, 0, dbworkspace.Input{
		Name: name, Engine: "postgres", Address: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
		Username: cfg.User, Password: &cfg.Password, TLSMode: "disable",
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(id)
}

func (f *mcpFixture) invoke(t *testing.T, token, name string, args map[string]any) (json.RawMessage, string) {
	t.Helper()
	reply := f.rpc(t, token, name, args)
	out := reply.Result.StructuredContent
	if reply.Error != nil || reply.Result.IsError || out.Error != nil || len(out.WorkID) != 48 || len(out.Data) == 0 {
		t.Fatalf("%s failed (protocol %v, tool %v)", name, reply.Error, out.Error)
	}
	if id := args["work_id"]; id != nil && out.WorkID != id {
		t.Fatalf("%s switched work", name)
	}
	return out.Data, out.WorkID
}

func (f *mcpFixture) reject(t *testing.T, token, name string, args map[string]any) {
	t.Helper()
	reply := f.rpc(t, token, name, args)
	if reply.Error == nil && !reply.Result.IsError {
		t.Fatalf("%s should have failed", name)
	}
}

func TestMCPDirectToolBoundaries(t *testing.T) {
	f := newMCPFixture(t)
	id := f.addDatabase(t, "mcp-fixture")
	selected := fmt.Sprintf(`["%s"]`, id)
	all := f.issueWithDatabases(t, f.admin, "monitor shell files.read files.write database.read database.write alerts", `["101"]`, selected)
	monitor := f.issue(t, f.admin, "monitor", `["101"]`)
	list := f.rpc(t, all, "", nil)
	if len(list.Result.Tools) != 24 {
		t.Fatalf("expected 24 tools, got %d", len(list.Result.Tools))
	}
	for _, item := range list.Result.Tools {
		name := item.Name
		f.reject(t, all, name, map[string]any{"reason": "not an MCP field"})
		if strings.HasPrefix(name, "execution_") || strings.HasPrefix(name, "database_") || name == "asset_execute_shell" || name == "asset_list_execution_targets" || name == "asset_read_file" || name == "asset_edit_file" {
			if f.rpc(t, monitor, name, map[string]any{}).Error == nil {
				t.Errorf("%s reachable without its scope", name)
			}
		}
	}
	shell := f.issue(t, f.admin, "shell", `["101"]`)
	data, work := f.invoke(t, shell, "asset_list", map[string]any{})
	if bytes.Contains(data, []byte("smart")) || bytes.Contains(data, []byte("docker")) {
		t.Fatal("monitoring outside scope")
	}
	f.invoke(t, shell, "asset_list_execution_targets", map[string]any{"host_id": "101", "work_id": work})
	f.reject(t, shell, "asset_list_execution_targets", map[string]any{"host_id": "102"})
	f.reject(t, shell, "asset_execute_shell", map[string]any{"host_id": "101", "transport": "agent", "cwd": "/", "command": "pwd", "private_output": false})
	f.reject(t, shell, "asset_read_file", map[string]any{"host_id": "101", "cwd": "/", "path": "/tmp/probe"})
	f.reject(t, shell, "execution_list", map[string]any{})
	f.invoke(t, shell, "execution_list", map[string]any{"work_id": work})
	f.reject(t, all, "execution_list", map[string]any{"work_id": work})
	for _, scope := range []string{"files.read", "files.write"} {
		grant := f.issue(t, f.admin, scope, `["101"]`)
		if f.rpc(t, grant, "asset_edit_file", map[string]any{}).Error == nil {
			t.Error("edit exposed without read and write")
		}
	}
}

func TestMCPShellArgumentGuidance(t *testing.T) {
	f := newMCPFixture(t)
	token := f.issue(t, f.admin, "shell", `["101"]`)
	_, work := f.invoke(t, token, "asset_list", map[string]any{})
	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"work_id": work, "host_id": "101", "transport": "agent", "cwd": "/", "workdir": "/private"}, "invalid_arguments"},
		{map[string]any{"work_id": work, "host_id": "101", "transport": "agent", "cwd": "/", "timeout": 120000}, "invalid_arguments"},
		{map[string]any{"session_id": "42"}, "invalid_arguments"},
		{map[string]any{"work_id": work, "session_id": "42", "cwd": "/private"}, "invalid_execution_arguments"},
	} {
		tc.args["command"] = "echo private-command"
		reply := f.rpc(t, token, "asset_execute_shell", tc.args)
		detail := reply.Result.StructuredContent.Error
		if !reply.Result.IsError || detail == nil || detail.Code != tc.code || len(reply.Result.Content) != 1 {
			t.Fatalf("expected Shell rejection with %s", tc.code)
		}
		message := reply.Result.Content[0].Text
		if !strings.Contains(message, "work_id, session_id") || !strings.Contains(message, "cwd") ||
			strings.Contains(message, "private") || strings.Contains(message, work) {
			t.Error("Shell guidance missing or reflected private arguments")
		}
	}
}

func TestMCPTransactionBinding(t *testing.T) {
	f := newMCPFixture(t)
	database := f.addDatabase(t, "selected")
	other := f.addDatabase(t, "excluded")
	selected := fmt.Sprintf(`["%s"]`, database)
	grant := f.issueWithDatabases(t, f.admin, "database.read database.write", "[]", selected)
	read := f.issueWithDatabases(t, f.admin, "database.read", "[]", selected)
	data, work := f.invoke(t, grant, "database_list", map[string]any{})
	if !bytes.Contains(data, []byte("selected")) || bytes.Contains(data, []byte("excluded")) || bytes.Contains(data, []byte("password")) {
		t.Fatal("wrong database selection")
	}
	f.invoke(t, grant, "database_get_schema", map[string]any{"work_id": work, "database_id": database, "kind": "schemas"})
	var linked bool
	if err := f.db.QueryRow(`SELECT EXISTS(
    SELECT 1 FROM mcp_tool_calls c JOIN audit_logs a ON a.detail->>'operation_id'='exec:'||c.id::text
    WHERE c.tool='database_get_schema' AND a.action IN ('mcp.tool.start','operation.database.metadata.read','database.metadata.schemas','mcp.tool.finish')
    GROUP BY c.id HAVING count(DISTINCT a.action)=4)`).Scan(&linked); err != nil || !linked {
		t.Fatalf("missing cross-layer schema audit: %v", err)
	}
	f.reject(t, grant, "database_get_schema", map[string]any{"database_id": other, "kind": "schemas"})
	f.reject(t, grant, "database_query_sql", map[string]any{"database_id": other, "sql": "SELECT 1"})
	f.reject(t, grant, "database_begin_transaction", map[string]any{"database_id": other})
	f.reject(t, read, "database_begin_transaction", map[string]any{"database_id": database})
	f.reject(t, read, "database_execute_sql", map[string]any{"database_id": database, "sql": "SELECT 1"})
	var schema string
	if err := f.db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	table := pgx.Identifier{schema, "mcp_probe"}.Sanitize()
	if _, err := f.db.Exec("CREATE TABLE " + table + " (value integer); INSERT INTO " + table + " VALUES (10)"); err != nil {
		t.Fatal(err)
	}
	data, _ = f.invoke(t, grant, "database_begin_transaction", map[string]any{"work_id": work, "database_id": database})
	var opened struct{ Session struct{ ID string } }
	if json.Unmarshal(data, &opened) != nil || opened.Session.ID == "" {
		t.Fatal("missing session")
	}
	session := opened.Session.ID
	bound := map[string]any{"work_id": work, "session_id": session}
	statement := "UPDATE " + table + " SET value=value+1"
	f.invoke(t, grant, "database_execute_sql", map[string]any{"work_id": work, "session_id": session, "sql": statement})
	data, _ = f.invoke(t, grant, "database_get_session_context", bound)
	if !bytes.Contains(data, []byte("in_transaction")) {
		t.Fatal("lost physical transaction")
	}
	verify := func(want string) {
		t.Helper()
		result, _ := f.invoke(t, read, "database_query_sql", map[string]any{"database_id": database, "sql": "SELECT value FROM " + table})
		if !bytes.Contains(result, []byte(`"rows":[["`+want+`"]]`)) {
			t.Fatal("wrong transaction visibility")
		}
	}
	verify("10")
	_, otherWork := f.invoke(t, grant, "database_list", map[string]any{})
	f.reject(t, grant, "database_commit_transaction", map[string]any{"work_id": otherWork, "session_id": session})
	f.reject(t, grant, "database_commit_transaction", map[string]any{"session_id": session})
	f.reject(t, grant, "database_execute_sql", map[string]any{"session_id": session, "sql": "SELECT 1"})
	f.reject(t, f.issueWithDatabases(t, f.admin, "database.write", "[]", selected), "database_commit_transaction", bound)
	f.invoke(t, grant, "database_rollback_transaction", bound)
	verify("10")
	f.invoke(t, grant, "database_begin_transaction", bound)
	f.invoke(t, grant, "database_execute_sql", map[string]any{"work_id": work, "session_id": session, "sql": statement})
	f.invoke(t, grant, "database_commit_transaction", bound)
	verify("11")
	f.invoke(t, grant, "execution_get_status", bound)
	f.invoke(t, grant, "execution_close_session", bound)
	f.reject(t, grant, "database_execute_sql", map[string]any{"work_id": work, "session_id": session, "sql": statement})
	// Repeating the same query must produce one group per invocation, including
	// its lower-level dispatch and result, even when all resources match.
	reply := f.send(t, "GET", "/api/audit-logs?page=1&source=mcp&action=database.execution.query", "", f.adminLogin, 200)
	var groups auth.AuditOperationPage[auth.AuditOperationRecord]
	if err := json.Unmarshal(reply.Body.Bytes(), &groups); err != nil || groups.Total != 3 || len(groups.Items) != 3 {
		t.Fatalf("got %d grouped query calls, want 3: %v", groups.Total, err)
	}
	for _, group := range groups.Items {
		if group.Action != "mcp.tool" || group.EventCount != 5 || group.Status != "succeeded" {
			t.Fatalf("incomplete query audit %s, %d events, %s", group.Action, group.EventCount, group.Status)
		}
	}
	var clean bool
	if err := f.db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM ai_conversations)
 AND NOT EXISTS(SELECT 1 FROM execution_operations WHERE mode IS NOT NULL OR policy_version IS NOT NULL OR requires_approval)
 AND EXISTS(SELECT 1 FROM execution_operations o JOIN mcp_tool_calls c ON c.id=o.id AND c.work_id=o.direct_work_id WHERE c.tool='database_commit_transaction' AND c.status='succeeded')
 AND NOT EXISTS(SELECT 1 FROM audit_logs WHERE action LIKE 'mcp.tool.%' AND detail::text LIKE '%mcp_probe%')`).Scan(&clean); err != nil || !clean {
		t.Fatal("invalid direct operation records", err)
	}
}

func TestMCPDatabasePermissionsNarrowAtRuntime(t *testing.T) {
	f := newMCPFixture(t)
	db := f.addDatabase(t, "live")
	if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)", f.member.ID, db); err != nil {
		t.Fatal(err)
	}
	grant := f.issueWithDatabases(t, f.member, "database.read database.write", "[]", fmt.Sprintf(`["%s"]`, db))
	data, work := f.invoke(t, grant, "database_begin_transaction", map[string]any{"database_id": db})
	var opened struct{ Session struct{ ID string } }
	if json.Unmarshal(data, &opened) != nil || opened.Session.ID == "" {
		t.Fatal("missing session")
	}
	if _, err := f.db.Exec("UPDATE database_grants SET execute_sql=false WHERE user_id=$1", f.member.ID); err != nil {
		t.Fatal(err)
	}
	f.reject(t, grant, "database_commit_transaction", map[string]any{"work_id": work, "session_id": opened.Session.ID})
	f.invoke(t, grant, "database_query_sql", map[string]any{"database_id": db, "sql": "SELECT 1"})
	if _, err := f.db.Exec("DELETE FROM database_grants WHERE user_id=$1", f.member.ID); err != nil {
		t.Fatal(err)
	}
	f.reject(t, grant, "database_query_sql", map[string]any{"database_id": db, "sql": "SELECT 1"})
}
