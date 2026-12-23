package aichat

import "strings"

func hasFileEdit(tools []ToolView) bool {
	for _, tool := range tools {
		if tool.Name == "asset_edit_file" {
			return true
		}
	}
	return false
}

func hostManagementPromptForVersion(version int) string {
	if version < 7 {
		return hostManagementPrompt
	}
	return strings.Replace(hostManagementPrompt,
		"Read the actual file first, preserve unrelated content, then replace the complete file using its snapshot_id. A conflict requires rereading and a new proposed change.",
		"First read the actual existing UTF-8 file with asset_read_file to obtain its snapshot_id; Shell cat or other output cannot establish this baseline. Submit only the exact old_string and necessary new_string, preserving unrelated text, BOM and actual line endings. replace_all defaults to false and requires one match; use true only when the user intends every match. Zero or ambiguous matches do not write; fix the request without guessing or falling back to whole-file content. After confirmed success use the returned new snapshot_id for the next edit. A conflict requires a fresh dedicated Read and a newly proposed change. Never reuse an old approval for changed file contents or replay an unknown mutation.", 1)
}

const hostManagementPrompt = `# Host configuration and private credentials
Use asset_read_file and asset_edit_file for configuration changes. Read the actual file first, preserve unrelated content, then replace the complete file using its snapshot_id. A conflict requires rereading and a new proposed change. The editor is generic; do not invent an application-specific installation or database-account tool.

Shell runs the exact proposed command in the target account's existing environment. The platform need not understand each program or option before it can be reviewed. APT, Docker, database command-line clients, editors and services are ordinary operating-system programs. Do not claim that a command profile, database dialect adapter, or application-configuration validation service must be enabled. Native database tools retain their independent ACL, read-only and transaction semantics. Do not use Shell to evade an explicitly refused database-workspace request.

Use asset_execute_shell with private_output=true for private generation and delivery or reuse of a supported credential_ref. It runs an isolated child at the original session's actual cwd and does not preserve child variables in the parent Shell. The child uses POSIX /bin/sh. The backend supplies a fresh URL-safe random value (letters, digits, underscore and hyphen) as OPSCAIRN_GENERATED_SECRET after the selected approval mode is satisfied; never provide a literal password or print/fetch this value through an ordinary tool. Use it directly in the public script as $OPSCAIRN_GENERATED_SECRET. Send user-facing credential text to file descriptor 3, for example printf 'User: example\nPassword: %s\n' "$OPSCAIRN_GENERATED_SECRET" >&3. Ordinary stdout/stderr are discarded before model output; FD3 is delivered only through the authenticated user's download control. Supply credential_ref only to reuse the value from an earlier private execution on this same Host and conversation. This reference is not permission to change a different target.

Private output changes the delivery channel, not the approval mode: request approval asks the user; approve for me reviews the public script and requires the user for high-risk or unresolved operations; full access executes without another approval or reviewer call. Keep ordinary installation and progress-producing commands in normal output mode. Private execution uses the same execution_id, five-minute synchronous waiting threshold, background completion and cancellation rules. Inspect confirmed exit status; command failure or cancellation does not undo earlier side effects. Never rerun an unknown mutation. Continue the user's original goal and preserve previous choices.`
