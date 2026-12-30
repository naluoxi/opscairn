package aitools

import (
	"encoding/json"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// Opt-in only for interactive chat. Other transports consume LatestDefinitions.
func WorkspaceDefinitions(mode operation.Mode) []Definition {
	var definitions []Definition
	add := func(name, summary string, mutation bool, required []string, optional ...string) {
		properties := make(map[string]any)
		if mutation {
			required = append(required, "description")
			if mode != operation.FullAccess {
				required = append(required, "reason")
			}
		}
		for _, key := range append(append([]string{}, required...), optional...) {
			field := map[string]any{"type": "string"}
			switch key {
			case "start_line", "end_line":
				field["type"] = "integer"
				field["minimum"] = 1
			case "replace_all":
				field["type"] = "boolean"
				field["enum"] = []bool{false}
			case "background":
				field["type"] = "boolean"
			case "path":
				field["description"] = "A path inside /workspace, relative or absolute."
			case "description":
				field["description"] = "Short action label in the user's language."
			case "reason":
				field["description"] = "Ask permission for the action and explain its purpose."
			}
			properties[key] = field
		}
		schema, _ := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false})
		definitions = append(definitions, Definition{Name: name, Description: summary, Parameters: schema})
	}
	add("workspace_execute_shell", "Run Bash as an unprivileged user in this conversation's isolated Workspace. Each command starts in /workspace. Pass Bash syntax, for example python3 script.py, never raw Python code. Only files there persist. Network access is restricted. Never supply secrets. Set background=true to return an execution_id immediately. Use execution_get_output or execution_cancel with that ID. Do not repeat an unknown outcome.", true, []string{"command"}, "background")
	add("workspace_read_file", "Read a UTF-8 Workspace file up to 2 MiB. Optional line range is one-based and inclusive.", false, []string{"path"}, "start_line", "end_line")
	add("workspace_write_file", "Create or replace a UTF-8 file in this conversation's Workspace.", true, []string{"path", "content"})
	add("workspace_edit_file", "Replace one exact, unique occurrence of old_string with new_string in a UTF-8 Workspace file. Supply path and the two strings directly. Never pass session_id or snapshot_id.", true, []string{"path", "old_string", "new_string"}, "replace_all")
	add("workspace_list", "List up to 256 direct entries of a Workspace directory. Defaults to /workspace.", false, []string{}, "path")
	add("workspace_search", "Search a file or recursively search a directory in this Workspace for literal text. Returns up to 100 matching lines. Defaults to /workspace.", false, []string{"query"}, "path")
	add("workspace_import", "Copy one file up to the configured transfer limit (at most 1 GiB) to a Workspace path. Supply exactly one source, an absolute space_path granted by personal_request_access, or a library_id from this conversation. May overwrite the destination.", true, []string{"path"}, "space_path", "library_id")
	add("workspace_export", "Deliver a Workspace file up to the configured transfer limit (at most 1 GiB) as a downloadable chat attachment. To save it in the user's personal space instead, provide an absolute space_path including a new filename. Never invent download URLs.", true, []string{"path"}, "space_path")
	return definitions
}
