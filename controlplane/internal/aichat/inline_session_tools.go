package aichat

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

const approvalReasonDescription = `Ask one short first-person permission question in the user's language. Begin with the local equivalent of "May I". Describe the action, the actual target asset and the purpose in plain language, for example "May I reload Nginx on the app server to apply the new site configuration?" The exact command or SQL is shown separately. Do not quote it or use its syntax as the reason.`
const approvalActionDescription = "Brief action label in the user's language, naming the operation and target."

const inlineShellTargetGuidance = "For a first Shell command, specify host_id from asset_list, transport (agent or ssh), and an absolute cwd. SSH also requires connection_id from asset_list_execution_targets. To reuse the session, pass the returned session.id as session_id and omit host_id, transport, connection_id, and cwd."

func inlineSessionDefinitions(definitions []aitools.Definition, fullAccess bool) []aitools.Definition {
	definitions = slices.DeleteFunc(definitions, func(tool aitools.Definition) bool {
		return tool.Name == "execution_open_session"
	})
	for i := range definitions {
		tool := &definitions[i]
		var fields []string
		switch tool.Name {
		case "asset_execute_shell":
			fields = []string{"transport", "host_id", "connection_id", "cwd"}
			tool.Description = inlineShellTargetGuidance + " " + tool.Description
		case "database_execute_sql", "database_begin_transaction":
			fields = []string{"database_id"}
			tool.Description = strings.Replace(tool.Description, "an open database execution session", "a retained database execution session", 1)
			tool.Description = strings.Replace(tool.Description, "the original database execution session", "a retained database execution session", 1)
			tool.Description = "Specify database_id from database_list for a new physical connection, or session_id for an existing one. Use the returned session.id for its transaction. " + tool.Description
		case "asset_read_file":
			fields = []string{"host_id", "cwd"}
			tool.Description = "Specify host_id from asset_list and absolute cwd for a new Agent session, or session_id for an existing one. Keep the returned session.id and snapshot_id for editing. " + tool.Description
		}
		var schema struct {
			Type                 string                    `json:"type"`
			Properties           map[string]map[string]any `json:"properties"`
			Required             []string                  `json:"required"`
			AdditionalProperties bool                      `json:"additionalProperties"`
		}
		// These schemas are built by the versioned tool catalogue above.
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
			panic(err)
		}
		reason := schema.Properties["reason"]
		if reason == nil && len(fields) == 0 {
			continue
		}
		if reason != nil {
			reason["description"] = approvalReasonDescription
			if fullAccess && tool.Name == "asset_execute_shell" {
				schema.Required = slices.DeleteFunc(schema.Required, func(field string) bool { return field == "reason" })
				reason["description"] = "Omit for direct Full Access Shell execution. If the platform requires approval, provide the reason. " + approvalReasonDescription
			}
			if label := schema.Properties["description"]; label != nil {
				label["description"] = approvalActionDescription
			}
		}
		if len(fields) > 0 {
			schema.Required = slices.DeleteFunc(schema.Required, func(field string) bool { return field == "session_id" })
		}
		for _, field := range fields {
			schema.Properties[field] = map[string]any{"type": "string"}
		}
		if transport := schema.Properties["transport"]; transport != nil {
			transport["enum"] = []string{"agent", "ssh"}
		}
		tool.Parameters, _ = json.Marshal(schema)
	}
	return definitions
}
