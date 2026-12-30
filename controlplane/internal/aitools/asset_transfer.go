package aitools

import (
	"encoding/json"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// Asset transfers belong to interactive Panel turns. Never publish these
// definitions in the shared MCP or automatic diagnosis catalogs.
func AssetTransferDefinitions(mode operation.Mode) []Definition {
	makeTool := func(name, summary string) Definition {
		props := map[string]any{
			"path":          map[string]any{"type": "string", "description": "Absolute file path including the filename. Use forward slashes and a leading slash, including before a Windows Agent drive letter (e.g. /C:/Users/Example/report.log)."},
			"agent_id":      map[string]any{"type": "string"},
			"connection_id": map[string]any{"type": "string"},
			"description":   map[string]any{"type": "string", "description": ApprovalActionDescription},
			"reason":        map[string]any{"type": "string", "description": ApprovalReasonDescription},
		}
		required := []string{"path", "description"}
		if mode != operation.FullAccess {
			required = append(required, "reason")
		}
		if name == "asset_import_file" {
			props["library_id"] = map[string]any{"type": "string", "description": "Exact file ID attached or explicitly referenced in this conversation."}
			required = append(required, "library_id")
		}
		schema, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
		return Definition{Name: name, Description: summary + " Specify exactly one agent_id or SSH connection_id from asset_list_execution_targets. Use only the host intended by the user. No Workspace is needed. Never retry an unknown result or switch transports on failure.", Parameters: schema}
	}
	return []Definition{
		makeTool("asset_import_file", "Copy a conversation file to a new path on a managed host. Existing files are never overwritten. A file delivered from another host requires separate user confirmation."),
		makeTool("asset_export_file", "Deliver one regular file from a managed host to the user as a downloadable chat attachment. Only metadata is returned. Do not invent a download URL."),
	}
}
