package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

// Only these names can be exported. Adding an internal assistant tool never
// grants it to existing external clients.
var permissions = map[string][]string{
	"asset_list":               {"monitor"},
	"asset_get_metrics":        {"monitor"},
	"asset_get_metric_history": {"monitor"},
	"asset_docker_read":        {"monitor"},
	"asset_smart_read":         {"monitor"},
	"asset_smart_history":      {"monitor"},
	"alert_get_context":        {"alerts"},
}

type tool struct {
	mcp    sdk.Tool
	action string
	schema *jsonschema.Resolved
}

func authorized(g oauth.Grant, name string) bool {
	return slices.ContainsFunc(permissions[name], g.HasScope)
}

func catalog() ([]tool, error) {
	var tools []tool
	definitions := append(aitools.LatestDefinitions(), aitools.AlertDefinitions()...)
	for _, def := range definitions {
		if _, ok := permissions[def.Name]; !ok {
			continue
		}
		version := aitools.LatestExecutionVersion
		if def.Name == "alert_get_context" {
			version = aitools.AlertVersion
		}
		action, ok := aitools.BackendAction(version, def.Name)
		if !ok {
			return nil, errors.New("missing tool action: " + def.Name)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(def.Parameters, &schema); err != nil {
			return nil, err
		}
		schema.Properties["work_id"] = &jsonschema.Schema{Type: "string", Pattern: "^[a-f0-9]{48}$", Description: "Reuse the work_id returned by the previous tool in this task. Omit to start separate work."}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return nil, err
		}
		destructive, open := false, def.Name == "asset_docker_read"
		tools = append(tools, tool{
			mcp: sdk.Tool{Name: def.Name, Description: def.Description, InputSchema: &schema,
				Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &destructive, OpenWorldHint: &open}},
			action: action, schema: resolved,
		})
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
	if g.HasScope("monitor") {
		allow["asset_list"] = true
	}
	if !g.HasScope("monitor") && !g.HasScope("alerts") {
		return allow, nil
	}
	hosts, err := s.access.HostCapabilitiesFor(ctx, g.Actor, g.AllResources, g.HostIDs)
	if err != nil {
		return nil, err
	}
	allow["alert_get_context"] = hosts.View
	allow["asset_docker_read"] = hosts.DockerView
	for _, name := range []string{"asset_get_metrics", "asset_get_metric_history", "asset_smart_read", "asset_smart_history"} {
		allow[name] = hosts.View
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
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		_, seen := args[name]
		var value any
		if err != nil || !ok || seen || dec.Decode(&value) != nil || value == nil {
			return "", nil, aitools.ErrInvalid
		}
		args[name] = value
	}
	if _, err := dec.Token(); err != nil {
		return "", nil, aitools.ErrInvalid
	}
	if _, err := dec.Token(); err != io.EOF || t.schema.Validate(args) != nil {
		return "", nil, aitools.ErrInvalid
	}
	handle, _ := args["work_id"].(string)
	delete(args, "work_id")
	body, err := json.Marshal(args)
	return handle, body, err
}
