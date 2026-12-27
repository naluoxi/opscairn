package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

func privateShellResult(binding executionBinding, response *execution.ManagementResponse) execution.Result {
	return execution.Result{Sequence: binding.Sequence, CWD: binding.CWD, ExitCode: response.ExitCode,
		OutcomeKnown: response.OutcomeKnown, StatePreserved: true}
}

// The receipt is independent of the persistent Shell sequence. Only its first
// frame contains the public command and transient secret; all retries query ID.
func (s *ExecutionService) runPrivateShellExecution(job *shellExecutionJob) (execution.Result, []byte, bool, error) {
	result := execution.Result{Sequence: job.binding.Sequence, CWD: job.binding.CWD, ExitCode: -1, StatePreserved: true}
	kind := "private_shell"
	var secret []byte
	var err error
	if job.request.InputRef != 0 {
		kind = "private_input"
		secret, err = s.resolveInput(job.ctx, &job.actor, job.token, job.conversation, job.request, job.binding, true)
	} else {
		secret, err = s.privateShellSecret(job)
	}
	if err != nil {
		result.OutcomeKnown = true
		return result, nil, false, err
	}
	request := execution.Request{Action: "manage", Instance: job.binding.Instance, Session: job.binding.RemoteID, WaitMS: 1,
		Management: &execution.ManagementRequest{ID: fmt.Sprint(job.id), Kind: kind, CWD: job.binding.CWD, Command: job.request.Command, Secret: secret}}
	defer clear(secret)
	for {
		response, exchangeErr := s.hub.ExchangeExecution(job.ctx, job.binding.AgentID, request)
		clear(secret)
		if request.Action == "manage" && errors.Is(exchangeErr, agentapi.ErrAgentUpdating) {
			result.OutcomeKnown = true
			return result, nil, false, exchangeErr
		}
		request.Action, request.WaitMS, request.Management = "manage_result", 1000, &execution.ManagementRequest{ID: fmt.Sprint(job.id)}
		managed := response.Management
		valid := exchangeErr == nil && managed != nil && managed.ID == fmt.Sprint(job.id)
		confirmed := valid && (!response.Running || managed.Status != "running") && (managed.OutcomeKnown || managed.Cancelled)
		if job.ctx.Err() != nil && !confirmed {
			cancelCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			response, exchangeErr = s.hub.ExchangeExecution(cancelCtx, job.binding.AgentID, execution.Request{
				Action: "manage_cancel", Instance: job.binding.Instance, Session: job.binding.RemoteID, WaitMS: 1000,
				Management: &execution.ManagementRequest{ID: fmt.Sprint(job.id)},
			})
			stop()
			if exchangeErr != nil || response.Management == nil || response.Management.ID != fmt.Sprint(job.id) {
				return result, nil, false, ErrOutcomeUnknown
			}
			managed := response.Management
			result = privateShellResult(job.binding, managed)
			artifact := managed.PrivateArtifact
			managed.PrivateArtifact = nil
			if managed.Cancelled {
				return result, artifact, true, job.ctx.Err()
			}
			if !managed.OutcomeKnown {
				return result, artifact, false, ErrOutcomeUnknown
			}
			if managed.ErrorCode != "" {
				err = executionFailure(managed.ErrorCode, "私密执行未完成")
			}
			return result, artifact, false, err
		}
		if valid {
			result = privateShellResult(job.binding, managed)
			job.mu.Lock()
			job.result, job.status = result, "running"
			job.mu.Unlock()
			if !response.Running || managed.Status != "running" {
				artifact := managed.PrivateArtifact
				managed.PrivateArtifact = nil
				if !managed.OutcomeKnown && !managed.Cancelled {
					return result, artifact, false, ErrOutcomeUnknown
				}
				if managed.ErrorCode != "" {
					err = executionFailure(managed.ErrorCode, "私密执行未完成")
				}
				return result, artifact, managed.Cancelled, err
			}
			clear(managed.PrivateArtifact)
		} else {
			job.mu.Lock()
			job.status = "unknown"
			job.mu.Unlock()
			if errors.Is(exchangeErr, agentapi.ErrExecutionInstance) || errors.Is(exchangeErr, agentapi.ErrExecutionUnsupported) {
				return result, nil, false, ErrOutcomeUnknown
			}
			select {
			case <-job.ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

// A restart or lost terminal reply may leave a durable pending secret. Retrieve
// only the original management receipt; never regenerate or resend the command.
func (s *ExecutionService) retainedPrivateShellOutput(ctx context.Context, actor *auth.User, id idgen.ID, sealed sealedExecution, encrypted []byte, cancel bool) (ExecutionOutcome, error) {
	plain, err := s.vault.Open("execution-result:"+fmt.Sprint(id), encrypted)
	if err != nil {
		return ExecutionOutcome{}, err
	}
	defer clear(plain)
	var stored struct {
		Private privateExecutionCredential `json:"private_credential"`
	}
	if json.Unmarshal(plain, &stored) != nil || sealed.Request.InputRef == 0 && len(stored.Private.Secret) == 0 {
		return ExecutionOutcome{}, ErrOutcomeUnknown
	}
	defer stored.Private.clear()
	job := &shellExecutionJob{id: id, request: sealed.Request, binding: sealed.Binding}
	if sealed.Request.InputRef == 0 {
		private, err := json.Marshal(stored.Private)
		if err != nil {
			return ExecutionOutcome{}, err
		}
		defer clear(private)
		job.privateCipher = s.vault.Seal("execution-private:"+fmt.Sprint(id), private)
	}
	wire := execution.Request{Action: "manage_result", Instance: sealed.Binding.Instance, Session: sealed.Binding.RemoteID,
		Management: &execution.ManagementRequest{ID: fmt.Sprint(id)}, WaitMS: 1000}
	if cancel {
		wire.Action = "manage_cancel"
	}
	response, exchangeErr := s.hub.ExchangeExecution(ctx, sealed.Binding.AgentID, wire)
	if exchangeErr != nil || response.Management == nil || response.Management.ID != fmt.Sprint(id) {
		return ExecutionOutcome{Data: sealed.ResultVersion.project(plain, true), Refs: []ResourceRef{sealed.Binding.Resource}, Failed: true, Stop: true}, nil
	}
	managed := response.Management
	defer clear(managed.PrivateArtifact)
	result := privateShellResult(sealed.Binding, managed)
	status := "unknown"
	if !response.Running && (managed.OutcomeKnown || managed.Cancelled) {
		status = "completed"
		if managed.ErrorCode != "" || managed.ExitCode != 0 {
			status = "failed"
		}
		if managed.Cancelled {
			status = "cancelled"
		}
	}
	payload := map[string]any{"execution_id": id, "status": status, "running": response.Running,
		"result": result}
	if sealed.Request.InputRef == 0 {
		payload["credential_artifact"] = credentialArtifact(id, sealed.Request.Description)
	}
	if managed.ErrorCode != "" {
		payload["code"] = managed.ErrorCode
	}
	if managed.Cancelled {
		payload["cancelled"] = true
	} else if cancel && response.Running {
		payload["cancel_requested"] = true
	}
	public, _ := json.Marshal(payload)
	protected, err := s.privateJobStoredPayload(job, public, managed.PrivateArtifact)
	if err != nil {
		return ExecutionOutcome{}, err
	}
	defer clear(protected)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ExecutionOutcome{}, err
	}
	defer tx.Rollback()
	var tool idgen.ID
	err = tx.QueryRowContext(ctx, `UPDATE execution_operations SET status=$2,encrypted_result=$3,finished_at=now()
WHERE id=$1 AND user_id=$4 AND status='unknown' RETURNING COALESCE(tool_id,0)`, id, status, s.vault.Seal("execution-result:"+fmt.Sprint(id), protected), actor.ID).Scan(&tool)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ExecutionOutcome{}, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		// Another authorized reader may have persisted the same terminal receipt.
		// Return that newer fact instead of overwriting it with this older poll.
		var current []byte
		if err := tx.QueryRowContext(ctx, "SELECT status,encrypted_result FROM execution_operations WHERE id=$1 AND user_id=$2", id, actor.ID).Scan(&status, &current); err != nil {
			return ExecutionOutcome{}, err
		}
		latest, err := s.vault.Open("execution-result:"+fmt.Sprint(id), current)
		if err != nil {
			return ExecutionOutcome{}, err
		}
		defer clear(latest)
		return ExecutionOutcome{Data: sealed.ResultVersion.project(latest, true), Refs: []ResourceRef{sealed.Binding.Resource},
			Failed: status == "failed" || status == "cancelled" || status == "unknown", Stop: status == "unknown"}, nil
	}
	detail := BindExecutionAudit(auth.CompletionAudit(actor.ID, status, "retained_private_result"), id, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.reconciled", fmt.Sprint(id), detail); err != nil {
		return ExecutionOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return ExecutionOutcome{}, err
	}
	return ExecutionOutcome{Data: sealed.ResultVersion.project(public, true), Refs: []ResourceRef{sealed.Binding.Resource}, Failed: status != "completed", Stop: status == "unknown"}, nil
}
