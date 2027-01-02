package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

const shellForegroundWait = 5 * time.Minute

type BackgroundExecutionView struct {
	ExecutionID idgen.ID        `json:"execution_id"`
	SessionID   idgen.ID        `json:"session_id"`
	Status      string          `json:"status"`
	Description string          `json:"description"`
	Reason      string          `json:"reason"`
	Result      json.RawMessage `json:"result,omitempty"`
}

type shellExecutionJob struct {
	mu                 sync.Mutex
	id                 idgen.ID
	toolID             idgen.ID
	actor              auth.User
	token              string
	conversation       idgen.ID
	item               *managedExecution
	binding            executionBinding
	request            ExecutionRequest
	ctx                context.Context
	cancel             context.CancelFunc
	done               chan struct{}
	status             string
	result             execution.Result
	cancelled          bool
	background         bool
	startedAt          time.Time
	active             bool
	suppressCompletion bool
	stopRequestedBy    string
	payload            json.RawMessage
	privateCipher      []byte
}

func (j *shellExecutionJob) isActive() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.active
}

func (j *shellExecutionJob) snapshot() BackgroundExecutionView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snapshotLocked()
}

func (j *shellExecutionJob) snapshotLocked() BackgroundExecutionView {
	payload := j.payload
	if len(payload) == 0 {
		value := map[string]any{
			"execution_id": j.id, "running": j.active && j.status == "running", "status": j.status,
			"session": j.binding.ExecutionSessionView, "result": j.result,
		}
		if j.request.PrivateOutput && j.request.InputRef == 0 {
			value["credential_artifact"] = credentialArtifact(j.id, j.request.Description)
		}
		payload, _ = json.Marshal(value)
	}
	view := BackgroundExecutionView{ExecutionID: j.id, SessionID: j.binding.ID, Status: j.status,
		Description: j.request.Description, Reason: j.request.Reason, Result: payload}
	view.Result = currentResultVersion.project(shellStopResult(view.Result, j.stopRequestedBy), true)
	return view
}

// WithCompletionHandler registers the delivery hook before tools can start.
// Completion and registration share mu; a completion that wins the race is
// queued, rather than silently dropped. Callbacks run outside execution locks.
func (s *ExecutionService) WithCompletionHandler(handler func(*auth.User, string, idgen.ID, BackgroundExecutionView)) *ExecutionService {
	s.mu.Lock()
	s.completionHandler = handler
	pending := s.pendingCompletions
	if handler != nil {
		s.pendingCompletions = nil
	}
	s.mu.Unlock()
	if handler != nil {
		for _, job := range pending {
			s.deliverCompletion(handler, job)
		}
	}
	return s
}

func (s *ExecutionService) deliverCompletion(handler func(*auth.User, string, idgen.ID, BackgroundExecutionView), job *shellExecutionJob) {
	view := job.snapshot()
	go func() {
		job.mu.Lock()
		suppressed := job.suppressCompletion
		job.mu.Unlock()
		if !suppressed {
			token := job.token
			if !job.request.PrivateOutput {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				token = s.jobLogin(ctx, panelOwner(&job.actor, token, job.conversation))
				cancel()
			}
			handler(&job.actor, token, job.conversation, view)
		}
	}()
}

func (s *ExecutionService) completeBackground(job *shellExecutionJob) {
	s.mu.Lock()
	delete(s.jobs, job.id)
	job.mu.Lock()
	suppressed := job.suppressCompletion
	job.mu.Unlock()
	if suppressed {
		s.mu.Unlock()
		return
	}
	handler := s.completionHandler
	if handler == nil {
		s.pendingCompletions = append(s.pendingCompletions, job)
	}
	s.mu.Unlock()
	if handler != nil {
		s.deliverCompletion(handler, job)
	}
}

func (s *ExecutionService) startShellExecution(item *managedExecution, actor *auth.User, token string, conversation, operationID, toolID idgen.ID, sealed sealedExecution) (*shellExecutionJob, error) {
	// The job can outlive its caller. Recreate only its audit identity.
	ctx, cancel := context.WithTimeout(auth.WithAuditOperation(s.ctx, executionAuditID(operationID, toolID)), s.shellMaxDuration)
	job := &shellExecutionJob{id: operationID, toolID: toolID, actor: *actor, token: token, conversation: conversation,
		item: item, binding: item.binding, request: sealed.Request,
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		status: "running", active: true, suppressCompletion: item.direct != nil, result: execution.Result{ExitCode: -1}}

	if job.request.PrivateOutput {
		var err error
		job.privateCipher, err = s.preparePrivateShell(ctx, actor, token, conversation, operationID, sealed.Request, item.binding)
		if err != nil {
			cancel()
			job.active = false
			_ = s.finish(actor, operationID, "failed", []byte(`{"status":"failed","code":"private_execution_not_started"}`))
			return nil, err
		}
	} else {
		item.binding.Sequence++
	}
	item.binding.ExecutionID = operationID
	item.binding.Revision++
	job.binding = item.binding
	job.result.Sequence = job.binding.Sequence
	item.job = job
	saveCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	err := s.saveSession(saveCtx, item)
	stop()
	if err != nil {
		cancel()
		item.binding.State = "lost"
		job.active = false
		_ = s.finish(actor, operationID, "failed", []byte(`{"status":"failed","code":"execution_not_started"}`))
		return nil, err
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		cancel()
		job.active = false
		_ = s.finish(actor, operationID, "failed", []byte(`{"status":"failed","code":"execution_not_started"}`))
		return nil, s.ctx.Err()
	}
	job.startedAt = time.Now().UTC()
	s.jobs[job.id] = job
	s.workers.Add(1)
	s.mu.Unlock()
	go s.runShellExecution(job)
	return job, nil
}

func (s *ExecutionService) runShellExecution(job *shellExecutionJob) {
	defer s.workers.Done()
	defer job.cancel()
	owner := executionOwner{actor: &job.actor, token: job.token, conversation: job.conversation, direct: job.item.direct}
	if owner.direct != nil {
		if err := s.checkOwner(job.ctx, owner, job.binding); err != nil {
			s.finishShellExecution(job, execution.Result{Sequence: job.binding.Sequence, OutcomeKnown: true, ExitCode: -1}, false, err)
			return
		}
	}
	if job.request.PrivateOutput {
		owner.conversation = 0
	}
	go s.watchOwner(job.ctx, job.cancel, owner, job.binding)
	var result execution.Result
	var err error
	var privateArtifact []byte
	defer func() { clear(privateArtifact) }()
	cancelled := false
	if job.binding.Transport == "workspace" {
		result, cancelled, err = s.runWorkspaceShell(job)
	} else if job.request.PrivateOutput {
		result, privateArtifact, cancelled, err = s.runPrivateShellExecution(job)
	} else if job.binding.Transport == "ssh" {
		result, err = s.ssh.RunExecutionObserved(job.ctx, &job.actor, job.binding.SSH, job.binding.CWD, job.request.Command, func(partial execution.Result) {
			partial.Sequence = job.binding.Sequence
			job.mu.Lock()
			job.result = partial
			job.mu.Unlock()
		})
		result.Sequence = job.binding.Sequence
	} else {
		request := execution.Request{Action: "run", Instance: job.binding.Instance, Session: job.binding.RemoteID,
			Sequence: job.binding.Sequence, Command: job.request.Command, ExecutionID: fmt.Sprint(job.id), WaitMS: 1}
		for {
			response, exchangeErr := s.hub.ExchangeExecution(job.ctx, job.binding.AgentID, request)
			if request.Action == "run" && errors.Is(exchangeErr, agentapi.ErrAgentUpdating) {
				result = execution.Result{Sequence: job.binding.Sequence, OutcomeKnown: true, ExitCode: -1}
				err = exchangeErr
				break
			}
			valid := exchangeErr == nil && response.Result.Sequence == job.binding.Sequence
			confirmed := valid && (response.Cancelled || !response.Running && response.Result.OutcomeKnown)
			if job.ctx.Err() != nil && !confirmed {
				cancelCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
				response, err = s.hub.ExchangeExecution(cancelCtx, job.binding.AgentID, execution.Request{
					Action: "cancel", Instance: job.binding.Instance, Session: job.binding.RemoteID,
					Sequence: job.binding.Sequence, ExecutionID: fmt.Sprint(job.id),
				})
				stop()
				result = response.Result
				valid := err == nil && result.Sequence == job.binding.Sequence
				cancelled = valid && response.Cancelled
				if !valid {
					result = execution.Result{Sequence: job.binding.Sequence, ExitCode: -1}
				}
				if !cancelled && !result.OutcomeKnown {
					err = ErrOutcomeUnknown
				}
				break
			}
			if valid {
				job.mu.Lock()
				job.result, job.status = response.Result, "running"
				job.mu.Unlock()
				if response.Cancelled || !response.Running {
					result, cancelled = response.Result, response.Cancelled
					if response.Error != "" && !result.OutcomeKnown && !cancelled {
						err = ErrOutcomeUnknown
					}
					break
				}
			} else {
				job.mu.Lock()
				job.status = "unknown"
				job.mu.Unlock()
				if errors.Is(exchangeErr, agentapi.ErrExecutionInstance) || errors.Is(exchangeErr, agentapi.ErrExecutionUnsupported) {
					err = ErrOutcomeUnknown
					break
				}
				if exchangeErr == nil && response.Error != "" && !response.Running {
					result, err = response.Result, ErrOutcomeUnknown
					break
				}
				select {
				case <-job.ctx.Done():
				case <-time.After(time.Second):
				}
			}
			// The run request is never replayed, including after a lost reply.
			request.Action, request.Command, request.WaitMS = "result", "", 1000
		}
	}
	s.finishShellExecution(job, result, cancelled, err, privateArtifact)
}

func (s *ExecutionService) finishShellExecution(job *shellExecutionJob, result execution.Result, cancelled bool, runErr error, privateArtifact ...[]byte) {
	item := job.item
	item.op.Lock()
	defer item.op.Unlock()
	status := "completed"
	deadline := errors.Is(job.ctx.Err(), context.DeadlineExceeded)
	if cancelled && deadline {
		status = "failed"
	} else if cancelled {
		status = "cancelled"
	} else if !result.OutcomeKnown {
		status = "unknown"
	} else if result.ExitCode != 0 || runErr != nil {
		status = "failed"
	}
	if job.binding.Transport == "workspace" {
		item.binding.State = "closed"
	} else if job.binding.Transport == "agent" {
		if result.CWD != "" {
			item.binding.CWD = result.CWD
		}
		if !result.StatePreserved {
			item.binding.State = "lost"
		}
	} else if !result.OutcomeKnown {
		item.binding.State = "lost"
	}
	item.touched = time.Now()
	item.binding.Revision++
	saveCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	if s.saveSession(saveCtx, item) != nil {
		status, item.binding.State = "unknown", "lost"
	}
	stop()
	payload := map[string]any{"result": result}
	payload["session"], payload["execution_id"], payload["running"], payload["status"] = item.binding.ExecutionSessionView, job.id, false, status
	if job.binding.Transport == "workspace" && runErr != nil {
		payload["code"] = ExecutionErrorCode(runErr)
	}
	if status == "failed" && errors.Is(runErr, agentapi.ErrAgentUpdating) {
		payload["code"] = "agent_updating"
	}
	if cancelled && status != "unknown" {
		payload["cancelled"] = true
	}
	if job.request.PrivateOutput {
		if job.request.InputRef == 0 {
			payload["credential_artifact"] = credentialArtifact(job.id, job.request.Description)
		}
		if runErr != nil {
			payload["code"] = ExecutionErrorCode(runErr)
		}
	}
	// A deadline triggers the existing cancel path. Only its confirmed reply
	// establishes a timeout outcome; a lost reply remains unknown.
	if deadline {
		if cancelled && status != "unknown" {
			payload["code"] = "execution_timed_out"
		} else if status == "unknown" {
			payload["code"] = "execution_timeout_unconfirmed"
		}
	}
	encoded, _ := json.Marshal(payload)
	stored := encoded
	var storageErr error
	if job.request.PrivateOutput {
		var artifact []byte
		if len(privateArtifact) != 0 {
			artifact = privateArtifact[0]
		}
		stored, storageErr = s.privateJobStoredPayload(job, encoded, artifact)
		defer clear(stored)
	}
	if storageErr != nil || s.finish(&job.actor, job.id, status, stored) != nil {
		status = "unknown"
		payload["status"] = status
		delete(payload, "cancelled")
		if deadline {
			payload["code"] = "execution_timeout_unconfirmed"
		}
		encoded, _ = json.Marshal(payload)
	}
	job.mu.Lock()
	job.result, job.status, job.cancelled = result, status, cancelled
	job.payload, job.active = encoded, false
	background := job.background
	close(job.done)
	job.mu.Unlock()
	if background {
		s.completeBackground(job)
	} else {
		s.mu.Lock()
		delete(s.jobs, job.id)
		s.mu.Unlock()
	}
}

func (s *ExecutionService) waitShellExecution(ctx context.Context, job *shellExecutionJob) (ExecutionOutcome, error) {
	return s.waitShellExecutionFor(ctx, job, shellForegroundWait)
}

func (s *ExecutionService) waitShellExecutionFor(ctx context.Context, job *shellExecutionJob, wait time.Duration) (ExecutionOutcome, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var view BackgroundExecutionView
	select {
	case <-job.done:
	case <-timer.C:
		job.mu.Lock()
		if job.active {
			job.background = true
		}
		// Seal the returned running snapshot under the completion lock. A finish
		// after this point is delivered only through the completion callback.
		view = job.snapshotLocked()
		job.mu.Unlock()
	case <-ctx.Done():
		// A browser/turn context is only a waiter. Explicit Stop uses
		// CancelConversationExecutions; identity revoke and service shutdown are
		// monitored by the owned job itself.
		job.mu.Lock()
		notify := !job.active && !job.background
		job.background = true
		view = job.snapshotLocked()
		job.mu.Unlock()
		s.persistJobSnapshot(job, view.Result)
		if notify {
			s.completeBackground(job)
		}
		return ExecutionOutcome{}, ctx.Err()
	}
	if view.ExecutionID == 0 {
		view = job.snapshot()
	}
	s.persistJobSnapshot(job, view.Result)
	return ExecutionOutcome{Data: view.Result, Refs: []ResourceRef{job.binding.Resource},
		Failed: view.Status == "failed" || view.Status == "cancelled" || view.Status == "unknown", Stop: view.Status == "unknown"}, nil
}

func (s *ExecutionService) persistJobSnapshot(job *shellExecutionJob, data []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if job.request.PrivateOutput {
		stored, err := s.privateJobStoredPayload(job, data, nil)
		if err != nil {
			return
		}
		defer clear(stored)
		data = stored
	}
	_, _ = s.db.ExecContext(ctx, "UPDATE execution_operations SET encrypted_result=$2 WHERE id=$1 AND status='running'", job.id,
		s.vault.Seal("execution-result:"+fmt.Sprint(job.id), data))
}

// Output reads wait for completion, rather than turning each log line into a
// new model request. This context belongs only to the reader, never to the job.
func (s *ExecutionService) waitExecutionOutput(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, binding executionBinding, job *shellExecutionJob, wait time.Duration) (BackgroundExecutionView, error) {
	return s.waitExecutionOutputFor(ctx, panelOwner(actor, token, conversation), binding, job, wait)
}

func (s *ExecutionService) waitExecutionOutputFor(ctx context.Context, owner executionOwner, binding executionBinding, job *shellExecutionJob, wait time.Duration) (BackgroundExecutionView, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	check := func() error {
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if owner.direct == nil {
			if _, _, err := s.mode(checkCtx, owner.actor, owner.token, owner.conversation); err != nil {
				return err
			}
		}
		return s.checkOwner(checkCtx, owner, binding)
	}
	for {
		select {
		case <-ctx.Done():
			return BackgroundExecutionView{}, ctx.Err()
		case <-job.done:
			if err := check(); err != nil {
				return BackgroundExecutionView{}, err
			}
			return job.snapshot(), nil
		case <-timer.C:
			if err := check(); err != nil {
				return BackgroundExecutionView{}, err
			}
			return job.snapshot(), nil
		case <-ticker.C:
			if err := check(); err != nil {
				return BackgroundExecutionView{}, err
			}
		}
	}
}

type BackgroundExecutionSummary struct {
	ExecutionID idgen.ID `json:"execution_id"`
	SessionID   idgen.ID `json:"session_id"`
	Status      string   `json:"status"`
	Description string   `json:"description,omitempty"`
	resource    ResourceRef
}

// BackgroundExecutions lists active jobs without reopening or materializing their output.
func (s *ExecutionService) BackgroundExecutions(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]BackgroundExecutionSummary, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	return s.backgroundExecutions(ctx, panelOwner(actor, token, conversation))
}

func (s *ExecutionService) backgroundExecutions(ctx context.Context, owner executionOwner) ([]BackgroundExecutionSummary, error) {
	actor, token, conversation := owner.actor, owner.token, owner.conversation
	s.mu.Lock()
	jobs := make([]*shellExecutionJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		if job.actor.ID == actor.ID && job.conversation == conversation && (owner.direct == nil || owner.owns(job.item)) {
			jobs = append(jobs, job)
		}
	}
	s.mu.Unlock()
	views := []BackgroundExecutionSummary{}
	for _, job := range jobs {
		if owner.direct != nil {
			if err := s.checkOwner(ctx, owner, job.binding); err != nil {
				return nil, err
			}
		} else if allowed, err := s.canAccessBinding(ctx, actor, job.binding); err != nil {
			return nil, err
		} else if !allowed {
			continue
		}
		job.mu.Lock()
		if !job.background || !job.active {
			job.mu.Unlock()
			continue
		}
		view := BackgroundExecutionSummary{ExecutionID: job.id, SessionID: job.binding.ID,
			Status: job.status, Description: job.request.Description, resource: job.binding.Resource}
		job.mu.Unlock()
		view.Description = backgroundTaskText(view.Description)
		views = append(views, view)
	}
	if owner.direct == nil && len(views) > 0 {
		if err := s.identity(ctx, actor, token); err != nil {
			return nil, err
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ExecutionID < views[j].ExecutionID })
	return views, nil
}

// CancelBackgroundShell signals the existing worker for the exact active job.
// The execution observer, rather than acceptance of this signal, reports its outcome.
func (s *ExecutionService) CancelBackgroundShell(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) error {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return err
	}
	s.mu.Lock()
	job := s.jobs[id]
	s.mu.Unlock()
	if job == nil || job.actor.ID != actor.ID || job.conversation != conversation {
		return authz.ErrNotFound
	}
	job.mu.Lock()
	active := job.active && job.background
	job.mu.Unlock()
	if !active {
		return authz.ErrNotFound
	}
	if err := s.resource(ctx, actor, token, job.binding); err != nil {
		return err
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "execution.cancel.requested", fmt.Sprint(id), auth.UserAudit(actor.ID, "requested", "")); err != nil {
		return err
	}
	return s.requestShellStop(ctx, job, shellStopUser)
}

func (s *ExecutionService) CancelConversationExecutions(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) error {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return err
	}
	s.mu.Lock()
	var jobs []*shellExecutionJob
	for _, job := range s.jobs {
		if job.actor.ID == actor.ID && job.conversation == conversation {
			jobs = append(jobs, job)
		}
	}
	pending := s.pendingCompletions[:0]
	for _, job := range s.pendingCompletions {
		if job.actor.ID == actor.ID && job.conversation == conversation {
			job.mu.Lock()
			job.suppressCompletion = true
			job.mu.Unlock()
		} else {
			pending = append(pending, job)
		}
	}
	s.pendingCompletions = pending
	s.mu.Unlock()
	var stopErr error
	for _, job := range jobs {
		job.mu.Lock()
		job.suppressCompletion = true
		job.mu.Unlock()
		if err := s.requestShellStop(ctx, job, shellStopUser); err != nil && !errors.Is(err, authz.ErrNotFound) {
			stopErr = errors.Join(stopErr, err)
		}
	}
	return errors.Join(stopErr, s.cancelConversationManagement(ctx, actor, token, conversation))
}

// CheckBackgroundExecution authorizes the current login and the exact Shell
// operation that supplied a completion notification, independent of chat history.
func (s *ExecutionService) CheckBackgroundExecution(ctx context.Context, actor *auth.User, token string, conversation, executionID idgen.ID) error {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return err
	}
	var encrypted []byte
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_request FROM execution_operations
WHERE id=$1 AND conversation_id=$2 AND user_id=$3 AND action IN ('execute_shell','workspace_execute_shell') AND decision='allowed'`,
		executionID, conversation, actor.ID).Scan(&encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.ErrNotFound
	}
	if err != nil {
		return err
	}
	_, err = s.authorizedShellRequest(ctx, actor, token, executionID, encrypted)
	return err
}

func (s *ExecutionService) authorizedShellRequest(ctx context.Context, actor *auth.User, token string, executionID idgen.ID, encrypted []byte) (sealedExecution, error) {
	return s.authorizedShellRequestFor(ctx, panelOwner(actor, token, 0), executionID, encrypted)
}

func (s *ExecutionService) authorizedShellRequestFor(ctx context.Context, owner executionOwner, executionID idgen.ID, encrypted []byte) (sealedExecution, error) {
	var sealed sealedExecution
	plain, err := s.vault.Open(operationAAD(executionID), encrypted)
	if err != nil {
		return sealed, err
	}
	err = json.Unmarshal(plain, &sealed)
	clear(plain)
	if err != nil {
		return sealed, err
	}
	return sealed, s.checkOwner(ctx, owner, sealed.Binding)
}

func (s *ExecutionService) executionOutput(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, request ExecutionRequest, cancel bool) (outcome ExecutionOutcome, outputErr error) {
	return s.executionOutputFor(ctx, panelOwner(actor, token, conversation), request, cancel)
}

func (s *ExecutionService) executionOutputFor(ctx context.Context, owner executionOwner, request ExecutionRequest, cancel bool) (outcome ExecutionOutcome, outputErr error) {
	actor := owner.actor
	if request.ExecutionID <= 0 || request.SessionID != 0 || request.Command != "" || request.SQL != "" || request.Transport != "" || request.HostID != 0 || request.DatabaseID != 0 || request.ConnectionID != 0 || request.CWD != "" {
		return ExecutionOutcome{}, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	var encrypted, result []byte
	var status, stopSource string
	defer func() {
		if outputErr == nil {
			outcome.Data = shellStopResult(outcome.Data, stopSource)
			if owner.direct != nil && outcome.Stop {
				outcome.Failed = true
			}
		}
	}()
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_request,encrypted_result,status,stop_requested_by FROM execution_operations
WHERE id=$1 AND conversation_id IS NOT DISTINCT FROM $2 AND user_id=$3 AND (conversation_id IS NOT NULL OR session_hash=$4) AND action IN ('execute_shell','workspace_execute_shell')`, request.ExecutionID, owner.conversationID(), actor.ID, owner.login()).Scan(&encrypted, &result, &status, &stopSource)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutionOutcome{}, authz.ErrNotFound
	}
	if err != nil {
		return ExecutionOutcome{}, err
	}
	sealed, err := s.authorizedShellRequestFor(ctx, owner, request.ExecutionID, encrypted)
	if err != nil {
		return ExecutionOutcome{}, err
	}
	if owner.direct != nil {
		defer func() {
			if outputErr == nil {
				if err := s.checkOwner(ctx, owner, sealed.Binding); err != nil {
					outcome, outputErr = ExecutionOutcome{}, err
				}
			}
		}()
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, map[bool]string{true: "execution.cancel.requested", false: "execution.output.read"}[cancel], fmt.Sprint(request.ExecutionID), callAudit(ctx, actor.ID, "requested", "")); err != nil {
		return ExecutionOutcome{}, err
	}
	s.mu.Lock()
	job := s.jobs[request.ExecutionID]
	s.mu.Unlock()
	if job != nil {
		var view BackgroundExecutionView
		requested := false
		if cancel {
			err := s.requestShellStop(ctx, job, shellStopModel)
			if err != nil && !errors.Is(err, authz.ErrNotFound) {
				return ExecutionOutcome{}, err
			}
			requested = err == nil
			view = job.snapshot()
		} else if request.Wait != nil && !*request.Wait {
			view = job.snapshot()
		} else {
			wait := shellForegroundWait
			if owner.direct != nil {
				wait = directForegroundWait
			}
			view, err = s.waitExecutionOutputFor(ctx, owner, sealed.Binding, job, wait)
			if err != nil {
				return ExecutionOutcome{}, err
			}
		}
		if requested && job.isActive() {
			var payload map[string]any
			_ = json.Unmarshal(view.Result, &payload)
			payload["cancel_requested"] = true
			view.Result, _ = json.Marshal(payload)
		}
		s.persistJobSnapshot(job, view.Result)
		return ExecutionOutcome{Data: view.Result, Refs: []ResourceRef{sealed.Binding.Resource}, Failed: view.Status == "failed" || view.Status == "cancelled" || view.Status == "unknown", Stop: view.Status == "unknown"}, nil
	}
	if status == "running" {
		// Completion may have committed and removed the job after the first
		// ledger read. Return that final fact instead of a stale running result.
		if err := s.db.QueryRowContext(ctx, `SELECT encrypted_result,status,stop_requested_by FROM execution_operations
WHERE id=$1 AND conversation_id IS NOT DISTINCT FROM $2 AND user_id=$3 AND (conversation_id IS NOT NULL OR session_hash=$4) AND action IN ('execute_shell','workspace_execute_shell')`, request.ExecutionID, owner.conversationID(), actor.ID, owner.login()).Scan(&result, &status, &stopSource); err != nil {
			return ExecutionOutcome{}, err
		}
	}
	if status == "unknown" && sealed.Binding.Transport == "agent" {
		if cancel && stopSource == "" {
			err := s.db.QueryRowContext(ctx, `UPDATE execution_operations SET stop_requested_by='model'
WHERE id=$1 AND stop_requested_by='' AND status='unknown' RETURNING stop_requested_by`, request.ExecutionID).Scan(&stopSource)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return ExecutionOutcome{}, err
			}
		}
		if sealed.Request.PrivateOutput {
			return s.retainedPrivateShellOutput(ctx, actor, request.ExecutionID, sealed, result, cancel)
		}
		// A controller restart or a lost reply may leave only the sealed ledger.
		// Query/cancel that exact retained job; this path never sends a run.
		binding := sealed.Binding
		binding.Sequence++
		binding.ExecutionID = request.ExecutionID
		wire := execution.Request{Action: "result", Instance: binding.Instance, Session: binding.RemoteID,
			Sequence: binding.Sequence, ExecutionID: fmt.Sprint(request.ExecutionID)}
		if cancel {
			wire.Action, wire.WaitMS = "cancel", 1000
		}
		response, exchangeErr := s.hub.ExchangeExecution(ctx, binding.AgentID, wire)
		if exchangeErr == nil && response.Result.Sequence == binding.Sequence {
			payload := shellGuardResult(response.Result, sealed.Request.Command, sealed.DispatchCommand, sealed.GuardedCompound)
			payload["execution_id"], payload["running"], payload["status"] = request.ExecutionID, response.Running, "unknown"
			if response.Result.OutcomeKnown || response.Cancelled {
				if err := s.reconcileAgentOutcome(ctx, actor, binding, response.Result, response.Cancelled); err != nil {
					return ExecutionOutcome{}, err
				}
				status = "completed"
				if response.Result.ExitCode != 0 || shellGuardFailed(payload) {
					status = "failed"
				}
				if response.Cancelled {
					status, payload["cancelled"] = "cancelled", true
				}
				payload["status"] = status
			} else if cancel {
				payload["cancel_requested"] = true
			}
			encoded, _ := json.Marshal(payload)
			return ExecutionOutcome{Data: sealed.ResultVersion.project(encoded, true), Refs: []ResourceRef{binding.Resource}, Failed: status == "failed" || status == "cancelled", Stop: status == "unknown"}, nil
		}
	}
	var plain []byte
	if len(result) > 0 {
		plain, err = s.vault.Open("execution-result:"+fmt.Sprint(request.ExecutionID), result)
		if err != nil {
			return ExecutionOutcome{}, err
		}
		defer clear(plain)
	} else {
		plain, _ = json.Marshal(map[string]any{"execution_id": request.ExecutionID, "running": false, "status": status})
	}
	return ExecutionOutcome{Data: sealed.ResultVersion.project(plain, true), Refs: []ResourceRef{sealed.Binding.Resource}, Failed: status == "failed" || status == "cancelled", Stop: status == "unknown"}, nil
}
