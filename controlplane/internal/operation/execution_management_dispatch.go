package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

func (s *ExecutionService) dispatchHostManagement(ctx context.Context, actor *auth.User, token string, item *managedExecution, operation idgen.ID, sealed sealedExecution) (map[string]any, bool, error) {
	request := &execution.ManagementRequest{ID: fmt.Sprint(operation)}
	var pending []byte
	defer func() { clear(pending) }()
	switch sealed.Action {
	case "read_file":
		request.Kind, request.File = "file_read", &execution.FileRequest{Path: sealed.Request.Path}
	case "edit_file":
		request.Kind, request.File = "file_edit", &execution.FileRequest{Path: sealed.Request.Path, Expected: sealed.HostManagement.File, Content: sealed.Request.Content}
		if sealed.HostManagement.After != nil {
			request.File.Content = *sealed.HostManagement.After
		}
	default:
		return nil, false, ErrExecution
	}
	owner := executionOwner{actor: actor, token: token, conversation: item.conversation, direct: item.direct}
	if err := s.checkOwner(ctx, owner.withScope(directScope(sealed.Action)), item.binding); err != nil {
		return map[string]any{"code": "access_denied"}, false, err
	}
	if len(pending) == 0 {
		pending, _ = json.Marshal(map[string]any{"execution_id": operation, "status": "running", "outcome_known": false})
		stored, err := s.db.ExecContext(ctx, "UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1 AND status='running'", operation, s.vault.Seal("execution-result:"+fmt.Sprint(operation), pending))
		if err != nil {
			return map[string]any{"code": "execution_storage_failed"}, false, err
		}
		if count, err := stored.RowsAffected(); err != nil || count != 1 {
			return map[string]any{"code": "execution_storage_failed"}, false, ErrExecution
		}
	}
	response, err := s.hub.ExchangeExecution(ctx, item.binding.AgentID, execution.Request{Action: "manage", Instance: item.binding.Instance, Session: item.binding.RemoteID, Management: request})
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return map[string]any{"code": "agent_updating"}, false, err
	}
	if err != nil || response.Management == nil {
		if ctx.Err() != nil {
			cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = s.hub.ExchangeExecution(cancelCtx, item.binding.AgentID, execution.Request{Action: "manage_cancel", Instance: item.binding.Instance, Session: item.binding.RemoteID, Management: &execution.ManagementRequest{ID: fmt.Sprint(operation)}})
			cancel()
		}
		data := managementPendingData(operation, pending)
		return data, true, ErrOutcomeUnknown
	}
	data, resultErr := s.managementResult(sealed, operation, response.Management, pending)
	if resultErr != nil {
		return data, !response.Management.OutcomeKnown || errors.Is(resultErr, ErrOutcomeUnknown), resultErr
	}
	return data, !response.Management.OutcomeKnown, nil
}

func managementPendingData(id idgen.ID, pending []byte) map[string]any {
	data := map[string]any{}
	if len(pending) != 0 {
		_ = json.Unmarshal(pending, &data)
	}
	data["execution_id"], data["status"], data["outcome_known"], data["code"] = id, "unknown", false, "outcome_unknown"
	return data
}

func (s *ExecutionService) managementResult(sealed sealedExecution, id idgen.ID, result *execution.ManagementResponse, pending []byte) (map[string]any, error) {
	data := map[string]any{"execution_id": id, "status": result.Status, "outcome_known": result.OutcomeKnown}
	if sealed.Action == "read_file" && sealed.Request.HostID > 0 {
		data["session"] = sealed.Binding.ExecutionSessionView
	}
	if result.ID != fmt.Sprint(id) {
		data["status"], data["code"], data["outcome_known"] = "unknown", "outcome_unknown", false
		return data, ErrOutcomeUnknown
	}
	if result.ErrorCode != "" {
		data["code"] = result.ErrorCode
	}
	switch sealed.Action {
	case "read_file":
		if result.File != nil {
			data["snapshot_id"], data["path"], data["exists"], data["content"] = id, result.File.Path, result.File.Exists, result.File.Content
			data["file_snapshot"] = result.File
		}
	case "edit_file":
		if result.File != nil {
			data["path"], data["bytes"], data["changed"] = result.File.Path, result.File.Size, result.File.Hash != sealed.HostManagement.File.Hash || !sealed.HostManagement.File.Exists
		}
	}
	if !result.OutcomeKnown {
		data["status"], data["code"] = "unknown", "outcome_unknown"
		return data, ErrOutcomeUnknown
	}
	if result.ErrorCode != "" {
		return data, executionFailure(result.ErrorCode, "操作未完成，请查看具体原因")
	}
	if result.File == nil {
		data["status"], data["code"], data["outcome_known"] = "unknown", "outcome_unknown", false
		return data, ErrOutcomeUnknown
	}
	if sealed.Action == "edit_file" && sealed.HostManagement != nil && sealed.HostManagement.After != nil {
		if result.Status != "completed" || !confirmedFileEditSnapshot(sealed, result.File) {
			data["status"], data["code"], data["outcome_known"] = "unknown", "outcome_unknown", false
			return data, ErrOutcomeUnknown
		}
		data["file_snapshot"], data["snapshot_id"] = result.File, id
		data["previous_snapshot_id"], data["replacements"] = sealed.Request.SnapshotID, sealed.HostManagement.Replacements
		data["replace_all"] = sealed.Request.ReplaceAll != nil && *sealed.Request.ReplaceAll
	}
	return data, nil
}
