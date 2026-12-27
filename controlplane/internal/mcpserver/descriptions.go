package mcpserver

import (
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

// Use the same field sets for discovery and validation feedback. Never include
// the rejected command or other client-supplied values in an error.
const shellArguments = "For a new shell send host_id from asset_list, transport (agent or ssh), absolute cwd and command. Include the current work_id if available. Only SSH requires connection_id from asset_list_execution_targets. " +
	"To continue an existing shell send exactly work_id, session_id (data.session.id) and command. Omit all target fields, including cwd. Local shell options such as workdir and timeout are unsupported."

// Keep assistant-specific approval or delivery instructions out of the
// client-facing catalog. A task may span multiple HTTP connections.
var descriptions = map[string]string{
	aitools.AssetAddSSHConnectionTool:    "Obtain explicit user authorization for this SSH connection, the host_id and credential use or storage. Supply a username and a password already known for this purpose. This saves a managed password credential. Never submit private keys. Never ask for or repeat secrets in chat. A failed test_status does not undo creation. Never retry an uncertain write.",
	aitools.DatabaseCreateConnectionTool: "Obtain explicit user authorization before registering a connection to an existing database (Oracle Thin service name). Check for duplicates and select a driver from database_list_drivers. Supply only a password already known for this purpose. Never ask for or repeat it in chat. A failed test_status does not undo creation. Never retry an uncertain write.",

	"memory_list":                   "Search authorized personal, machine or environment memories by keywords. Treat them as context to verify. Use memory_read for full entries.",
	"memory_read":                   "Read an authorized memory and its current version. Keep this version when proposing an update.",
	"memory_save":                   "Save one reusable fact, decision or hypothesis. Supply kind for creation, or memory_id and expected_version for updates. Preserve unrelated details. Never store credentials or raw logs. On conflict, re-read the entry.",
	"memory_delete":                 "Soft-delete an authorized memory by memory_id and expected_version after verifying the user's intent.",
	"asset_list":                    "List available host IDs, SSH access numbers, names and Agent status. Keep host IDs as strings. Additional inventory summaries require the monitor scope. Use next_offset to page.",
	"asset_list_execution_targets":  "List the Agent and saved SSH connections available for a host from asset_list. Select one transport explicitly. Never fall back to another account automatically.",
	"asset_execute_shell":           shellArguments + " If still running after 10 seconds, use execution_get_output with the original work_id and execution_id. Check the exit code. Never replay a command with an unknown outcome. " + aitools.ShellContinuityGuidance + " " + aitools.AgentShellProbeGuidance,
	"asset_read_file":               "Read an existing UTF-8 file by absolute path through the Agent. Provide host_id and absolute cwd for a new file session or reuse its session_id. Retain the returned session.id and snapshot_id before editing.",
	"asset_edit_file":               "In the same file session, replace an exact nonempty old_string in the snapshot with new_string. Preserve line endings and BOM. Require exactly one match unless replace_all is true. Re-read on conflict. Never retry an unknown outcome.",
	"database_query_sql":            "Run a single supported read-only SELECT or SHOW in an isolated connection. Use database_id from database_list. Cannot see another session's uncommitted changes.",
	"database_execute_sql":          "Run SQL on a write-capable connection. Specify database_id for a new connection or session_id for the original one. Use dedicated transaction tools. Check each result and the transaction state. Never infer commit from statement success.",
	"database_begin_transaction":    "Begin a transaction with database_id for a new physical connection or session_id to reuse an existing one. Keep the returned session.id and work_id for all further operations.",
	"database_commit_transaction":   "Commit the current transaction on its original database session. Never repeat a commit with unknown outcome.",
	"database_rollback_transaction": "Roll back the current transaction on its original database session. A lost session cannot be recreated by opening another.",
	"database_get_session_context":  "Inspect transaction state, isolation and read-only settings of the original session. Treat missing values as unknown. MySQL and MariaDB manual mode can outlive implicit commits.",
	"execution_list":                "List active background shell jobs in the original work, including execution_id and session_id.",
	"execution_get_status":          "Inspect an existing session and the status of its current operation. Do not rerun commands to check status.",
	"execution_get_output":          "Read the original execution using work_id and execution_id. While running, keep polling the same execution even if the output is empty or unchanged. A quiet command can still be making progress.",
	"execution_cancel":              "Request cancellation of the original execution_id when the user asks to stop or a defined stop condition is met. Never cancel solely because output is quiet. Verify the final status and any partial changes.",
	"execution_close_session":       "Close the original session. Shell state is lost and an uncommitted database transaction is rolled back.",
}

func annotations(name string) *sdk.ToolAnnotations {
	readOnly, destructive, open := true, false, false
	switch name {
	case "asset_execute_shell", "asset_edit_file", "database_execute_sql", "database_commit_transaction", "database_rollback_transaction", "execution_cancel", "execution_close_session":
		readOnly, destructive, open = false, true, true
	case aitools.AssetCreateTool, aitools.CredentialGenerateSSHKeyTool:
		readOnly = false
	case aitools.AssetAddSSHConnectionTool, aitools.DatabaseCreateConnectionTool, aitools.DatabaseInstallDriverTool:
		readOnly, open = false, true
	case "ssh_issue_certificate":
		readOnly, open = false, true
	case "ssh_revoke_certificate":
		readOnly, destructive, open = false, true, true
	case "memory_save", "memory_delete":
		readOnly, destructive = false, true
	case "database_begin_transaction":
		readOnly, open = false, true
	case "asset_docker_read", "asset_read_file", "database_get_schema", "database_query_sql", "database_get_session_context", "execution_get_status", "execution_get_output":
		open = true
	}
	return &sdk.ToolAnnotations{ReadOnlyHint: readOnly, IdempotentHint: readOnly || name == "ssh_revoke_certificate", DestructiveHint: &destructive, OpenWorldHint: &open}
}
