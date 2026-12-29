package operation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type WorkspaceArguments struct {
	Background   bool     `json:"background,omitempty"`
	StartLine    int      `json:"start_line,omitempty"`
	EndLine      int      `json:"end_line,omitempty"`
	Query        string   `json:"query,omitempty"`
	SpacePath    string   `json:"space_path,omitempty"`
	AttachmentID idgen.ID `json:"attachment_id,omitempty"`
}

type workspaceNode interface {
	Available() bool
	Execute(context.Context, idgen.ID, idgen.ID, workspace.Request, func(workspace.Output)) (workspace.Result, error)
}

func (s *ExecutionService) WithWorkspace(node workspaceNode) *ExecutionService {
	s.workspace = node
	return s
}

func (s *ExecutionService) WorkspaceAvailable() bool {
	return s != nil && s.workspace != nil && s.workspace.Available()
}

var workspaceFields = map[string][]string{
	"workspace_execute_shell": {"command", "background"},
	"workspace_read_file":     {"path", "start_line", "end_line"},
	"workspace_write_file":    {"path", "content"},
	"workspace_edit_file":     {"path", "old_string", "new_string", "replace_all"},
	"workspace_list":          {"path"},
	"workspace_search":        {"path", "query"},
	"workspace_import":        {"path", "space_path", "attachment_id"},
	"workspace_export":        {"path", "space_path"},
}

func IsWorkspaceTool(name string) bool {
	_, ok := workspaceFields[name]
	return ok
}

func workspaceRead(name string) bool {
	return name == "workspace_read_file" || name == "workspace_list" || name == "workspace_search"
}

func workspaceRequest(action string, raw []byte, mode Mode) (ExecutionRequest, error) {
	invalid := executionFailure("workspace_invalid_request", "AI Workspace 参数无效")
	allowed, ok := workspaceFields[action]
	if !ok {
		return ExecutionRequest{}, invalid
	}
	if !workspaceRead(action) {
		allowed = append(slices.Clone(allowed), "description", "reason")
	}
	fields, ok := executionFields(raw, allowed)
	if !ok {
		return ExecutionRequest{}, invalid
	}
	r := ExecutionRequest{WorkspaceArguments: &WorkspaceArguments{}}
	if json.Unmarshal(raw, &r) != nil || utf8.RuneCountInString(r.Description) > 256 || utf8.RuneCountInString(r.Reason) > 1024 {
		return ExecutionRequest{}, invalid
	}
	if !workspaceRead(action) && (strings.TrimSpace(r.Description) == "" || mode != FullAccess && strings.TrimSpace(r.Reason) == "") {
		return ExecutionRequest{}, executionFailure("execution_intent_required", "请提供操作目的与执行原因")
	}
	if action == "workspace_execute_shell" {
		if strings.TrimSpace(r.Command) == "" || strings.IndexByte(r.Command, 0) >= 0 {
			return ExecutionRequest{}, invalid
		}
		return r, nil
	}
	if r.Path == "" && (action == "workspace_search" || action == "workspace_list") {
		r.Path = "."
	}
	if r.Path == "" || len(r.Path) > 1024 || strings.ContainsAny(r.Path, "\x00\\\r\n") || slices.Contains(strings.Split(r.Path, "/"), "..") ||
		path.IsAbs(r.Path) && r.Path != "/workspace" && !strings.HasPrefix(r.Path, "/workspace/") {
		return ExecutionRequest{}, invalid
	}
	if action != "workspace_list" && action != "workspace_search" && (path.Base(r.Path) == "." || strings.HasSuffix(r.Path, "/") || path.Clean(r.Path) == "/workspace") {
		return ExecutionRequest{}, invalid
	}
	if fields["start_line"] && r.StartLine <= 0 || fields["end_line"] && r.EndLine <= 0 || r.EndLine > 0 && r.StartLine > r.EndLine {
		return ExecutionRequest{}, invalid
	}
	if action == "workspace_write_file" && !fields["content"] || action == "workspace_edit_file" && (r.OldString == nil || *r.OldString == "" || r.NewString == nil || r.ReplaceAll != nil && *r.ReplaceAll) ||
		action == "workspace_search" && (r.Query == "" || len(r.Query) > 4096) {
		return ExecutionRequest{}, invalid
	}
	if action == "workspace_import" && fields["space_path"] == fields["attachment_id"] ||
		fields["attachment_id"] && r.AttachmentID <= 0 || fields["space_path"] && !fileaccess.ValidPersonalPath(r.SpacePath) {
		return ExecutionRequest{}, invalid
	}
	return r, nil
}

// Workspace operations use private, one-shot ledger bindings. They cannot be
// looked up as asset Shell sessions, even when an execution ID is known.
func (s *ExecutionService) workspaceSession(ctx context.Context, owner executionOwner, tool idgen.ID, action string, raw []byte, r *ExecutionRequest) (*managedExecution, error) {
	if !s.WorkspaceAvailable() {
		return nil, executionFailure("workspace_unavailable", sandboxapi.ErrOffline.Error())
	}
	var encrypted []byte
	err := s.db.QueryRowContext(ctx, `SELECT tc.encrypted_arguments FROM ai_tool_calls tc JOIN ai_turns t ON tc.turn_id=t.id
 JOIN ai_conversations c ON c.id=t.conversation_id
 WHERE tc.id=$1 AND tc.name=$2 AND tc.status='running' AND t.source='user' AND t.status='running'
 AND c.id=$3 AND c.user_id=$4 AND t.user_id=c.user_id AND NOT c.archived AND c.tool_version=$5`, tool, action, owner.conversation, owner.actor.ID, InlineSessionToolVersion).Scan(&encrypted)
	if err != nil {
		return nil, authz.ErrDenied
	}
	stored, err := s.vault.Open(fmt.Sprintf("ai-tool-args:%d", tool), encrypted)
	defer clear(stored)
	if err != nil || !bytes.Equal(stored, raw) {
		return nil, ErrExecution
	}
	if r.SpacePath != "" {
		if err = s.authorizeCopySpace(ctx, owner.actor); err != nil {
			return nil, err
		}
		if action == "workspace_import" {
			body, e, err := s.openGranted(ctx, owner.actor, owner.conversation, r.SpacePath)
			if err != nil {
				return nil, err
			}
			body.Close()
			r.PersonalSource = &fileaccess.PersonalSnapshot{Version: e.Version, OriginHost: e.OriginHost}
		}
	}
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{ID: s.ids.NewID(), Transport: "workspace", Name: "AI Workspace", Shell: "bash", CWD: "/workspace", State: "active", Revision: 1, Resource: ResourceRef{Kind: "workspace", ID: owner.conversation}}}
	return &managedExecution{binding: binding, owner: owner.actor.ID, login: owner.login(), conversation: owner.conversation, touched: time.Now()}, nil
}

func workspaceRisk(action string, mode Mode, r ExecutionRequest, b executionBinding) Risk {
	switch {
	case workspaceRead(action):
		return Risk{}
	case action == "workspace_execute_shell":
		return shellExecutionRisk(mode, r, b)
	case r.PersonalSource != nil && r.PersonalSource.OriginHost > 0:
		return Risk{Approval: true, Mandatory: true, Level: "medium", Code: "cross_asset_copy"}
	default:
		return ordinaryExecutionRisk(mode)
	}
}

func (s *ExecutionService) runWorkspaceShell(job *shellExecutionJob) (execution.Result, bool, error) {
	result := execution.Result{Sequence: job.binding.Sequence, CWD: "/workspace", ExitCode: -1}
	if err := s.resource(job.ctx, &job.actor, job.token, job.binding); err != nil {
		result.OutcomeKnown = true
		return result, false, err
	}
	reply, err := s.workspace.Execute(job.ctx, job.actor.ID, job.conversation, workspace.Request{Tool: "workspace_execute_shell", Command: job.request.Command}, func(chunk workspace.Output) {
		dest := &result.Stdout
		if chunk.Stream == "stderr" {
			dest = &result.Stderr
		}
		remaining := (128 << 10) - len(*dest)
		if len(chunk.Text) > remaining {
			chunk.Text = chunk.Text[:remaining]
			result.Truncated = true
		}
		*dest += chunk.Text
		job.mu.Lock()
		job.result = result
		job.mu.Unlock()
	})
	if errors.Is(err, sandboxapi.ErrUnknown) || reply.Code == "workspace_outcome_unknown" {
		return result, false, ErrOutcomeUnknown
	}
	result.OutcomeKnown = true
	if err != nil {
		return result, false, executionFailure("workspace_unavailable", sandboxapi.ErrOffline.Error())
	}
	if reply.Code == "workspace_cancelled" {
		return result, true, nil
	}
	if reply.Code != "" {
		result.Notice = reply.Message
		return result, false, executionFailure(reply.Code, reply.Message)
	}
	result.ExitCode = reply.ExitCode
	return result, false, nil
}

func (s *ExecutionService) workspaceFile(ctx context.Context, owner executionOwner, action string, r ExecutionRequest) (any, bool, error) {
	req := workspace.Request{Tool: action, Path: r.Path, StartLine: r.StartLine, EndLine: r.EndLine, Query: r.Query, Content: r.Content}
	if action == "workspace_edit_file" {
		req.OldText, req.NewText = *r.OldString, *r.NewString
	}
	if action == "workspace_import" {
		data, err := s.importData(ctx, owner, r)
		if err != nil {
			return nil, false, err
		}
		defer clear(data)
		req.Data = data
	}
	res, err := s.workspace.Execute(ctx, owner.actor.ID, owner.conversation, req, nil)
	defer clear(res.Data)
	if errors.Is(err, sandboxapi.ErrUnknown) || res.Code == "workspace_outcome_unknown" {
		return nil, true, ErrOutcomeUnknown
	}
	if err != nil {
		return nil, false, executionFailure("workspace_unavailable", sandboxapi.ErrOffline.Error())
	}
	if res.Code != "" {
		return map[string]string{"message": res.Message}, false, executionFailure(res.Code, res.Message)
	}
	if action == "workspace_export" {
		if err = s.identity(ctx, owner.actor, owner.token); err != nil {
			return nil, false, err
		}
		return s.exportData(ctx, owner, r, res.Data)
	}
	return res.Value, false, nil
}

// Preserve line counts and structured entries when a read exceeds the model
// budget. Truncating the encoded JSON itself would also split UTF-8 text.
func workspacePreview(action string, data []byte, limit int) []byte {
	var result map[string]json.RawMessage
	if json.Unmarshal(data, &result) != nil || result == nil {
		return nil
	}
	result["truncated"] = json.RawMessage("true")
	var key string
	var count int
	var prefix func(int) any
	switch action {
	case "workspace_read_file":
		key = "content"
		var content string
		if json.Unmarshal(result[key], &content) != nil {
			return nil
		}
		runes := []rune(content)
		count = len(runes)
		prefix = func(n int) any { return string(runes[:n]) }
	case "workspace_search", "workspace_list":
		key = "matches"
		if action == "workspace_list" {
			key = "entries"
		}
		var entries []json.RawMessage
		if json.Unmarshal(result[key], &entries) != nil {
			return nil
		}
		count = len(entries)
		prefix = func(n int) any { return entries[:n] }
	default:
		return nil
	}
	// JSON escaping can expand individual characters. Find the longest
	// prefix that fits the same byte budget as other execution results.
	var best []byte
	for low, high := 0, count; low <= high; {
		n := low + (high-low)/2
		result[key], _ = json.Marshal(prefix(n))
		encoded, err := json.Marshal(result)
		if err == nil && len(encoded) <= limit {
			best = encoded
			low = n + 1
		} else {
			high = n - 1
		}
	}
	return best
}
