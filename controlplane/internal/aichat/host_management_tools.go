package aichat

import (
	"encoding/json"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

var hostManagementToolNames = []struct{ action, name string }{
	{"read_file", "asset_read_file"},
	{"edit_file", "asset_edit_file"},
}

func hasFileEdit(tools []ToolView) bool {
	for _, tool := range tools {
		if tool.Name == "asset_edit_file" {
			return true
		}
	}
	return false
}

func hostManagementDefinitions() []aitools.Definition {
	items := []struct {
		name, description, properties string
		required                      []string
	}{
		{"asset_read_file", "Read one small UTF-8 configuration file through the original root Agent session. Provide its absolute path. Return path, exists, content and a backend snapshot_id, including a snapshot for an absent file. Use this before asset_edit_file; never invent a snapshot. Symlinks, hard links, special files, protected targets and secret content are unsupported. This does not execute Shell or alter the file.", `"path":{"type":"string","minLength":1,"maxLength":4096}`, []string{"path"}},
		{"asset_edit_file", "Replace or create one small UTF-8 configuration file using snapshot_id returned by asset_read_file in this same execution session. Provide the complete intended content, not a patch or Shell command. Optional path must be the same absolute path as that snapshot; the snapshot always selects the target. The backend seals the full before/after change, applies the selected approval mode and checks the original file and directory again before atomic replacement. A stale snapshot requires a fresh read and approval; never force an old edit. Preserve unrelated settings. This does not create missing directories or change ownership/permissions.", `"snapshot_id":{"type":"string"},"path":{"type":"string","minLength":1,"maxLength":4096,"description":"Optional absolute path matching the file read for snapshot_id. It cannot select a different target."},"content":{"type":"string","maxLength":16384}`, []string{"snapshot_id", "content"}},
	}
	definitions := make([]aitools.Definition, 0, len(items))
	for _, item := range items {
		properties := `{"session_id":{"type":"string"},"description":{"type":"string","minLength":1,"maxLength":256},"reason":{"type":"string","minLength":1,"maxLength":1024},` + item.properties + `}`
		required, _ := json.Marshal(append([]string{"session_id", "description", "reason"}, item.required...))
		definitions = append(definitions, aitools.Definition{Name: item.name, Description: item.description, Parameters: json.RawMessage(`{"type":"object","properties":` + properties + `,"required":` + string(required) + `,"additionalProperties":false}`)})
	}
	return definitions
}

func hostManagementDefinitionsForVersion(version int) []aitools.Definition {
	definitions := hostManagementDefinitions()
	if version < 7 {
		return definitions
	}
	definitions[0].Description = "Read one small UTF-8 file through the original root Agent session. Provide its absolute path. Return path, exists, exact content and a backend snapshot_id. Read before the first asset_edit_file; Shell output is not an edit baseline. A missing file cannot be edited. Preserve the actual BOM and line endings when matching text. Symlinks, hard links, special files, protected targets and secret content are unsupported."
	definitions[1].Description = "Replace exact old_string with new_string in one existing UTF-8 file using snapshot_id from asset_read_file or the last successful asset_edit_file in this same execution session. old_string must be nonempty. Omitted or false replace_all requires exactly one match; true replaces every non-overlapping match. Zero or ambiguous matches do not write. new_string may be empty to delete the matched text. Preserve the BOM, line endings and unrelated content. Return the confirmed replacement count, changed status and a new snapshot_id for the next edit. A stale baseline requires a fresh dedicated Read and a newly approved edit; never retry an unknown edit, fall back to full-file writing or switch transport. The backend seals the complete intended change and applies the selected approval mode. This does not create files or directories, change permissions, or accept complete content."
	definitions[1].Parameters = json.RawMessage(`{"type":"object","properties":{"session_id":{"type":"string"},"description":{"type":"string","minLength":1,"maxLength":256},"reason":{"type":"string","minLength":1,"maxLength":1024},"snapshot_id":{"type":"string"},"path":{"type":"string","minLength":1,"maxLength":4096,"description":"Optional absolute path matching snapshot_id; it cannot select another target."},"old_string":{"type":"string","minLength":1,"maxLength":16384},"new_string":{"type":"string","maxLength":16384},"replace_all":{"type":"boolean","default":false}},"required":["session_id","description","reason","snapshot_id","old_string","new_string"],"additionalProperties":false}`)
	return definitions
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

Use asset_execute_shell with private_output=true only for a step that generates, uses or delivers credentials. It runs an isolated child at the original session's actual cwd and does not preserve child variables in the parent Shell. The child uses POSIX /bin/sh. The backend supplies a fresh URL-safe random value (letters, digits, underscore and hyphen) as OPSCAIRN_GENERATED_SECRET after the selected approval mode is satisfied; never provide a literal password or print/fetch this value through an ordinary tool. Use it directly in the public script as $OPSCAIRN_GENERATED_SECRET. Send user-facing credential text to file descriptor 3, for example printf 'User: example\nPassword: %s\n' "$OPSCAIRN_GENERATED_SECRET" >&3. Ordinary stdout/stderr are discarded before model output; FD3 is delivered only through the authenticated user's download control. Supply credential_ref only to reuse the value from an earlier private execution on this same Host and conversation. This reference is not permission to change a different target.

Private output changes the delivery channel, not the approval mode: request approval asks the user; approve for me reviews the public script and requires the user for high-risk or unresolved operations; full access executes without another approval or reviewer call. Keep ordinary installation and progress-producing commands in normal output mode. Private execution uses the same execution_id, five-minute synchronous waiting threshold, background completion and cancellation rules. Inspect confirmed exit status; command failure or cancellation does not undo earlier side effects. Never rerun an unknown mutation. Continue the user's original goal and preserve previous choices.`
