package auth

import (
	"slices"
	"strings"
)

// Group by the operation, never by target or by a time bucket. These codes
// describe presentation and filtering only; all event codes remain queryable.
func operationAction(action string) string {
	switch action {
	case "ai.chat.start", "ai.chat.finish":
		return "ai.chat"
	case "ai.tool.start", "ai.tool.finish":
		return "ai.tool"
	case "ai.title.start", "ai.title.finish":
		return "ai.title"
	case "mcp.tool.start", "mcp.tool.finish":
		return "mcp.tool"
	case "execution.private_input.request", "execution.private_input.submit":
		return "execution.private_input"
	case "execution.completed", "execution.failed", "execution.cancelled", "execution.unknown", "execution.reconciled", "execution.dispatched":
		return "execution"
	case "ssh_gateway.login", "ssh_gateway.bind", "ssh_gateway.close":
		return "ssh_gateway.session"
	case "gateway.open", "gateway.close":
		return "gateway"
	case "database.result.close_requested", "database.result.fetch_requested":
		return strings.TrimSuffix(action, "_requested")
	case "personal_space.ai.directory_list", "ssh_gateway.listen.policy", "files.upload_properties.requested":
		return action
	}
	for _, prefix := range []string{"execution.policy.", "execution.review.", "execution.approval."} {
		if strings.HasPrefix(action, prefix) {
			return "execution"
		}
	}
	for _, base := range []string{"terminal", "ssh.terminal", "ssh.session", "ssh.forward", "ssh.status", "ssh_gateway.exec", "ssh_gateway.sftp", "ssh_gateway.forward", "ssh_gateway.listen", "ssh_gateway.reverse", "database.sql", "database.transaction", "database.driver.install", "execution.file_undo", "execution.session", "alert.webhook.test", "ai.docker.read", "mcp.docker.read"} {
		if strings.HasPrefix(action, base+".") {
			return base
		}
	}
	for _, base := range []string{"rdp", "vnc"} {
		if strings.HasPrefix(action, base+".open") || action == base+".close" {
			return base
		}
	}
	if strings.HasPrefix(action, "docker.") || strings.HasPrefix(action, "files.") || strings.HasPrefix(action, "personal_space.") {
		if i := strings.LastIndexByte(action, '.'); i > 0 {
			return action[:i]
		}
	}
	return action
}

func auditEventActions(operation string) []string {
	codes := []string{operation}
	for _, action := range auditActionCodes {
		if operationAction(action) == operation && action != operation {
			codes = append(codes, action)
		}
	}
	return codes
}

func AuditOperationOptions() AuditOptions {
	options := AuditQueryOptions()
	codes := []string{"ssh_gateway.login"}
	for _, choice := range options.Actions {
		codes = append(codes, operationAction(choice.Value))
	}
	slices.Sort(codes)
	options.Actions = nil
	for _, code := range slices.Compact(codes) {
		options.Actions = append(options.Actions, AuditChoice{Value: code})
	}
	return options
}
