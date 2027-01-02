package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

// Only these names can be exported. Adding an internal assistant tool never
// grants it to existing external clients.
var permissions = map[string][]string{
	aitools.AssetCreateTool:              {oauth.AssetsCreateScope},
	aitools.AssetAddSSHConnectionTool:    {oauth.AssetsCreateScope},
	aitools.DatabaseListDriversTool:      {oauth.DatabaseCreateScope},
	aitools.DatabaseInstallDriverTool:    {oauth.DatabaseCreateScope},
	aitools.DatabaseCreateConnectionTool: {oauth.DatabaseCreateScope},
	aitools.CredentialGenerateSSHKeyTool: {oauth.CredentialsManageScope},
	aitools.CredentialListTool:           {oauth.CredentialsManageScope},
	aitools.CredentialGetPublicKeyTool:   {oauth.CredentialsManageScope},

	"asset_list":                    {"monitor", "shell", "files.read", oauth.SSHCertificateScope},
	"asset_list_execution_targets":  {"shell", oauth.SSHCertificateScope},
	"ssh_issue_certificate":         {oauth.SSHCertificateScope},
	"ssh_list_certificates":         {oauth.SSHCertificateScope},
	"ssh_revoke_certificate":        {oauth.SSHCertificateScope},
	"asset_execute_shell":           {"shell"},
	"asset_read_file":               {"files.read"},
	"asset_edit_file":               {"files.write"},
	"database_list":                 {"database.read", "database.write"},
	"database_get_schema":           {"database.read", "database.write"},
	"database_query_sql":            {"database.read"},
	"database_execute_sql":          {"database.write"},
	"database_begin_transaction":    {"database.write"},
	"database_commit_transaction":   {"database.write"},
	"database_rollback_transaction": {"database.write"},
	"database_get_session_context":  {"database.write"},
	"execution_list":                {"shell"},
	"execution_get_status":          {"shell", "files.read", "database.write"},
	"execution_get_output":          {"shell", "files.read"},
	"execution_cancel":              {"shell", "files.read"},
	"execution_close_session":       {"shell", "files.read", "database.write"},
	"asset_get_metrics":             {"monitor"},
	"asset_get_metric_history":      {"monitor"},
	"asset_docker_read":             {"monitor"},
	"asset_smart_read":              {"monitor"},
	"asset_smart_history":           {"monitor"},
	"alert_get_context":             {"alerts"},
	"memory_list":                   {"memory"},
	"memory_read":                   {"memory"},
	"memory_save":                   {"memory"},
	"memory_delete":                 {"memory"},
}

type tool struct {
	mcp             sdk.Tool
	action          string
	schema          *jsonschema.Resolved
	certificateView *tool
	passwordOnly    *tool
}

// Registration may reference existing hosts and gateways only within the
// selected resources. Neither creation scope authorizes running a shell.
func registrationTargets(g oauth.Grant) bool {
	return (g.AllResources || len(g.HostIDs) != 0) && (g.HasScope(oauth.AssetsCreateScope) || g.HasScope(oauth.DatabaseCreateScope))
}

func authorized(g oauth.Grant, name string) bool {
	if (name == "asset_list" || name == "asset_list_execution_targets") && registrationTargets(g) {
		return true
	}
	if name == "asset_edit_file" && !g.HasScope("files.read") {
		return false
	}
	return slices.ContainsFunc(permissions[name], g.HasScope)
}

func catalog() ([]tool, error) {
	var tools []tool
	definitions := append(aitools.LatestDefinitions(), aitools.AlertDefinitions()...)
	definitions = append(definitions, certificateDefinitions()...)
	definitions = append(definitions, aitools.RegistrationDefinitions()...)
	for _, def := range definitions {
		if _, ok := permissions[def.Name]; !ok {
			continue
		}
		version := aitools.LatestExecutionVersion
		if def.Name == "alert_get_context" {
			version = aitools.AlertVersion
		}
		action, ok := aitools.BackendAction(version, def.Name)
		if certificateTool(def.Name) || aitools.IsRegistrationTool(def.Name) {
			action, ok = def.Name, true
		}
		if !ok {
			return nil, errors.New("missing tool action: " + def.Name)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(def.Parameters, &schema); err != nil {
			return nil, err
		}
		// Approval prompts belong to the client. Private channels are specific
		// to the built-in assistant and have no MCP representation.
		for _, key := range []string{"background", "wait", "description", "reason", "private_output", "private_input_ref", "input_purpose", "credential_ref"} {
			if key == "description" && def.Name == aitools.AssetCreateTool {
				continue // This describes the host, not an approval prompt.
			}
			delete(schema.Properties, key)
			schema.Required = slices.DeleteFunc(schema.Required, func(prop string) bool { return prop == key })
		}
		// MCP has no private-entry dialog. Require credentials in this call.
		switch def.Name {
		case aitools.AssetAddSSHConnectionTool:
			schema.OneOf = []*jsonschema.Schema{
				{Required: []string{"username", "password"}, Not: &jsonschema.Schema{Required: []string{"credential_id"}}},
				{Required: []string{"credential_id"}, Not: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
					{Required: []string{"username"}}, {Required: []string{"password"}},
				}}},
			}
		case aitools.DatabaseCreateConnectionTool:
			schema.Required = append(schema.Required, "password")
		}
		schema.Properties["work_id"] = &jsonschema.Schema{Type: "string", Pattern: "^[a-f0-9]{48}$", Description: "Reuse the work_id returned by the previous tool in this task. Omit to start separate work."}
		if strings.HasPrefix(def.Name, "execution_") || slices.Contains(schema.Required, "session_id") {
			schema.Required = append(schema.Required, "work_id")
			schema.Properties["work_id"].Description = "Use the work_id that created the session or execution."
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return nil, err
		}
		if description := descriptions[def.Name]; description != "" {
			def.Description = description
		}
		t := tool{
			mcp: sdk.Tool{Name: def.Name, Description: def.Description, InputSchema: &schema,
				Annotations: annotations(def.Name)},
			action: action, schema: resolved,
		}
		// Keep the declared schema and actual validator in sync. Using a
		// shared private key requires a second, explicit delegation.
		if def.Name == aitools.AssetAddSSHConnectionTool {
			view, password := t, schema
			password.Properties = maps.Clone(schema.Properties)
			delete(password.Properties, "credential_id")
			password.OneOf = nil
			password.Required = append(slices.Clone(schema.Required), "username", "password")
			view.schema, err = password.Resolve(nil)
			if err != nil {
				return nil, err
			}
			view.mcp.InputSchema = &password
			t.passwordOnly = &view
			t.mcp.Description += " Alternatively specify credential_id of an authorized shared SSH private key from credential_list. Omit username and password when using a key."
		}
		// Shell-only clients retain the original input schema and validator.
		if def.Name == "asset_list_execution_targets" {
			view, paged := t, schema
			paged.Properties = maps.Clone(schema.Properties)
			paged.Properties["offset"] = &jsonschema.Schema{
				Type: "integer", Minimum: new(0.0), Maximum: new(2147483647.0),
				Description: "Pass ssh_gateway.next_offset to fetch the next page of SSH routes.",
			}
			view.schema, err = paged.Resolve(nil)
			if err != nil {
				return nil, err
			}
			view.mcp.InputSchema = &paged
			view.mcp.Description += " Check ssh_gateway for the endpoint, host key, limits, exact logins and route capabilities. Follow next_offset for more routes."
			t.certificateView = &view
		}
		tools = append(tools, t)
	}
	if len(tools) != len(permissions) {
		return nil, errors.New("incomplete MCP catalog")
	}
	return tools, nil
}

// Discovery uses the current ACL. The scoped registry independently checks
// each requested resource at dispatch and again at delivery.
func (s *Server) available(ctx context.Context, g oauth.Grant) (map[string]bool, error) {
	allow := make(map[string]bool)
	if authorized(g, "asset_list") || g.HasScope("alerts") {
		hosts, err := s.access.HostCapabilitiesFor(ctx, g.Actor, g.AllResources, g.HostIDs)
		if err != nil {
			return nil, err
		}
		allow["asset_list"] = true
		allow["alert_get_context"] = hosts.View
		allow["asset_docker_read"] = hosts.DockerView
		for _, name := range []string{"asset_get_metrics", "asset_get_metric_history", "asset_smart_read", "asset_smart_history"} {
			allow[name] = hosts.View
		}
		shell := g.HasScope("shell") && (hosts.AgentTerminal || hosts.SSHTerminal)
		files := g.HasScope("files.read") && hosts.AgentTerminal
		for _, name := range []string{"asset_list_execution_targets", "asset_execute_shell", "execution_list"} {
			allow[name] = shell
		}
		if g.HasScope(oauth.SSHCertificateScope) && s.gateway != nil {
			allow["ssh_list_certificates"], allow["ssh_revoke_certificate"] = true, true
			if hosts.AgentTerminal || hosts.SSHTerminal {
				ready, err := s.gateway.CertificateAccess(ctx, g.Actor)
				if err != nil {
					return nil, err
				}
				allow["asset_list_execution_targets"] = shell || ready.Enabled
				allow["ssh_issue_certificate"] = ready.IssuanceEnabled
			}
		}
		allow["asset_read_file"], allow["asset_edit_file"] = files, files
		allow["execution_get_output"], allow["execution_cancel"] = shell || files, shell || files
		allow["execution_get_status"], allow["execution_close_session"] = shell || files, shell || files
	}
	if authorized(g, "database_list") {
		level, err := s.access.DatabaseCapabilitiesFor(ctx, g.Actor, g.AllResources, g.DatabaseIDs)
		if err != nil {
			return nil, err
		}
		allow["database_list"] = true
		allow["database_get_schema"], allow["database_query_sql"] = level != authz.DatabaseNone, level != authz.DatabaseNone
		if level == authz.DatabaseReadWrite && g.HasScope("database.write") {
			for _, name := range []string{"database_execute_sql", "database_begin_transaction", "database_commit_transaction", "database_rollback_transaction", "database_get_session_context", "execution_get_status", "execution_close_session"} {
				allow[name] = true
			}
		}
	}
	if s.registration != nil {
		for _, t := range s.tools {
			if name := t.mcp.Name; aitools.IsRegistrationTool(name) && authorized(g, name) {
				allow[name] = name != aitools.AssetAddSSHConnectionTool || registrationTargets(g)
			}
		}
		if registrationTargets(g) {
			allow["asset_list_execution_targets"] = true
		}
	}
	if g.HasScope("memory") && s.extensions.MemoryAvailable() {
		for _, name := range []string{"memory_list", "memory_read", "memory_save", "memory_delete"} {
			allow[name] = true
		}
	}
	return allow, nil
}

// Reject duplicate fields before map conversion. Never send validation
// diagnostics containing user-supplied command text back as protocol errors.
func (t tool) arguments(raw json.RawMessage) (string, json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if len(raw) > 64<<10 || !utf8.Valid(raw) {
		return "", nil, aitools.ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", nil, aitools.ErrInvalid
	}
	args := map[string]any{}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		_, seen := args[name]
		var value any
		var field json.RawMessage
		if err != nil || !ok || seen || dec.Decode(&field) != nil || json.Unmarshal(field, &value) != nil || value == nil {
			return "", nil, aitools.ErrInvalid
		}
		args[name], fields[name] = value, field
	}
	if _, err := dec.Token(); err != nil {
		return "", nil, aitools.ErrInvalid
	}
	if _, err := dec.Token(); err != io.EOF || t.schema.Validate(args) != nil {
		return "", nil, aitools.ErrInvalid
	}
	handle, _ := args["work_id"].(string)
	if handle == "" && (args["session_id"] != nil || args["execution_id"] != nil || args["snapshot_id"] != nil) {
		return "", nil, aitools.ErrInvalid
	}
	delete(fields, "work_id")
	// Keep the original string escapes so the execution decoder can reject
	// unpaired UTF-16 surrogates instead of silently changing a command or edit.
	body, err := json.Marshal(fields)
	return handle, body, err
}
