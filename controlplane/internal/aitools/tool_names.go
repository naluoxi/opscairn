package aitools

import (
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

var executionV4ToolNames = []struct{ action, name string }{
	{"list_assets", "asset_list"},
	{"get_asset_metrics", "asset_get_metrics"},
	{"get_asset_metric_history", "asset_get_metric_history"},
	{"list_databases", "database_list"},
	{"get_database_schema", "database_get_schema"},
	{"list_execution_targets", "asset_list_execution_targets"},
	{"open_execution_session", "execution_open_session"},
	{"get_execution_status", "execution_get_status"},
	{"begin_transaction", "database_begin_transaction"},
	{"commit_transaction", "database_commit_transaction"},
	{"rollback_transaction", "database_rollback_transaction"},
	{"close_execution_session", "execution_close_session"},
	{"execute_shell", "asset_execute_shell"},
	{"execute_sql", "database_execute_sql"},
	{"query_sql", "database_query_sql"},
	{"get_database_session_context", "database_get_session_context"},
}

func v4ToolName(action string) string {
	for _, item := range executionV4ToolNames {
		if item.action == action {
			return item.name
		}
	}
	return ""
}

// Only platform-owned definitions and boundaries pass through this replacement.
// Administrator prompts and provider-native history retain their original text.
func NamespacedText(text string) string {
	pairs := make([]string, 0, len(executionV4ToolNames)*2)
	for _, item := range executionV4ToolNames {
		pairs = append(pairs, item.action, item.name)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// BackendAction translates a declared tool name into the internal operation.
// Web tools are configured separately and are never dispatched by this mapping.
func BackendAction(version int, name string) (string, bool) {
	if version == operation.InlineSessionToolVersion && (operation.IsWorkspaceTool(name) || operation.IsAssetTransfer(name)) {
		return name, true
	}
	if version == operation.InlineSessionToolVersion && name == "asset_request_private_input" {
		return name, true
	}
	if version == operation.InlineSessionToolVersion && name == "execution_open_session" {
		return "", false
	}
	if operation.SupportsPersonalCopy(version) && IsPersonalTool(name) {
		return name, true
	}
	if version == operation.InlineSessionToolVersion && name == "execution_list" {
		return "list_background_executions", true
	}
	if version == AlertVersion {
		return name, name == "alert_get_context"
	}
	if version >= InventoryVersion && version <= LatestExecutionVersion {
		switch name {
		case "asset_docker_read", "asset_smart_read", "asset_smart_history":
			return name, true
		case "asset_list":
			return "list_assets_inventory", true
		}
	}
	if IsMemoryTool(version, name) {
		return name, true
	}
	if version >= 6 && version <= LatestExecutionVersion {
		for _, item := range hostManagementToolNames {
			if item.name == name {
				return item.action, true
			}
		}
	}
	if version >= BackgroundVersion && version <= LatestExecutionVersion {
		switch name {
		case "execution_get_output":
			return "get_execution_output", true
		case "execution_cancel":
			return "cancel_execution", true
		}
	}
	if version >= NamespacedVersion && version <= LatestExecutionVersion {
		for _, item := range executionV4ToolNames {
			if item.name == name {
				return item.action, true
			}
		}
		return "", false
	}
	var definitions []Definition
	switch version {
	case Version:
		definitions = Definitions()
	case FirstExecutionVersion:
		definitions = executionDefinitions()
	default:
		return "", false
	}
	for _, definition := range definitions {
		if definition.Name == name {
			return name, true
		}
	}
	return "", false
}

var hostManagementToolNames = []struct{ action, name string }{
	{"read_file", "asset_read_file"},
	{"edit_file", "asset_edit_file"},
}

func IsExecutionVersion(version int) bool {
	return version != AlertVersion && version >= FirstExecutionVersion && version <= LatestExecutionVersion
}

func IsExecutionTool(version int, name string) bool {
	if !IsExecutionVersion(version) {
		return false
	}
	action, declared := BackendAction(version, name)
	return declared && operation.IsExecutionTool(action)
}

func IsMemoryTool(version int, name string) bool {
	if version < MemoryVersion || !IsExecutionVersion(version) {
		return false
	}
	switch name {
	case "memory_list", "memory_read", "memory_save", "memory_delete":
		return true
	}
	return false
}

func IsPersonalTool(name string) bool {
	return name == "personal_copy_file" || name == "personal_copy_list" || name == "personal_request_access" || name == "personal_read_file"
}
