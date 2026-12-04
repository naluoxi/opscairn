package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type ExecutionProgressView struct {
	ExecutionID    idgen.ID                 `json:"execution_id"`
	ToolID         idgen.ID                 `json:"tool_id,omitempty"`
	SessionID      idgen.ID                 `json:"session_id"`
	Status         string                   `json:"status"`
	Description    string                   `json:"description"`
	Reason         string                   `json:"reason"`
	Result         json.RawMessage          `json:"result,omitempty"`
	BackgroundTask *ExecutionBackgroundTask `json:"background_task,omitempty"`
}

// ExecutionBackgroundTask is a UI projection of an active background Shell.
type ExecutionBackgroundTask struct {
	Asset           string    `json:"asset"`
	Summary         string    `json:"summary,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	DeadlineReached bool      `json:"deadline_reached,omitempty"`
}

func backgroundTaskText(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	characters := []rune(value)
	if len(characters) > 160 {
		return string(characters[:160]) + "…"
	}
	return value
}

// ExecutionProgress observes both foreground and background work. Reading it
// never consumes a completion notification or changes a command's lifetime.
func (s *ExecutionService) ExecutionProgress(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]ExecutionProgressView, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	s.mu.Lock()
	jobs := make([]*shellExecutionJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		if job.actor.ID == actor.ID && job.token == token && job.conversation == conversation {
			jobs = append(jobs, job)
		}
	}
	s.mu.Unlock()
	views := make(map[idgen.ID]ExecutionProgressView, len(jobs))
	targets := make(map[idgen.ID]ResourceRef, len(jobs))
	backgroundBindings := make(map[idgen.ID]executionBinding)
	for _, job := range jobs {
		if allowed, err := s.canAccessResource(ctx, actor, job.binding.Resource); err != nil {
			return nil, err
		} else if !allowed {
			continue
		}
		job.mu.Lock()
		view := job.snapshotLocked()
		background := job.active && job.background
		job.mu.Unlock()
		targets[view.ExecutionID] = job.binding.Resource
		progress := ExecutionProgressView{
			ExecutionID: view.ExecutionID, ToolID: job.toolID, SessionID: view.SessionID,
			Status: view.Status, Description: view.Description, Reason: view.Reason, Result: view.Result,
		}
		if background {
			raw, _ := json.Marshal(ExecutionBackgroundTask{
				Asset: job.binding.Name, Summary: view.Description, StartedAt: job.startedAt,
				DeadlineReached: errors.Is(job.ctx.Err(), context.DeadlineExceeded),
			})
			redacted, _ := redactExecutionData(raw)
			var task ExecutionBackgroundTask
			if err := json.Unmarshal(redacted, &task); err != nil {
				return nil, err
			}
			task.Asset, task.Summary = backgroundTaskText(task.Asset), backgroundTaskText(task.Summary)
			progress.BackgroundTask = &task
			backgroundBindings[view.ExecutionID] = job.binding
		}
		views[view.ExecutionID] = progress
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,COALESCE(tool_id,0),COALESCE(execution_session_id,0),encrypted_request,encrypted_result,status
FROM execution_operations WHERE conversation_id=$1 AND user_id=$2 AND session_hash=$3 AND action='execute_shell'
AND started_at IS NOT NULL AND status IN ('completed','failed','unknown','cancelled') ORDER BY id DESC LIMIT 20`, conversation, actor.ID, secrets.Hash(token))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var view ExecutionProgressView
		var encrypted, result []byte
		if err := rows.Scan(&view.ExecutionID, &view.ToolID, &view.SessionID, &encrypted, &result, &view.Status); err != nil {
			return nil, err
		}
		plain, err := s.vault.Open(operationAAD(view.ExecutionID), encrypted)
		if err != nil {
			return nil, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil {
			return nil, err
		}
		if allowed, err := s.canAccessResource(ctx, actor, sealed.Binding.Resource); err != nil {
			return nil, err
		} else if !allowed {
			continue
		}
		targets[view.ExecutionID] = sealed.Binding.Resource
		view.Description, view.Reason = sealed.Request.Description, sealed.Request.Reason
		if len(result) > 0 {
			plain, err = s.vault.Open("execution-result:"+fmt.Sprint(view.ExecutionID), result)
			if err != nil {
				return nil, err
			}
			view.Result = boundedShellOutput(plain)
			clear(plain)
		}
		encoded, _ := json.Marshal(view)
		encoded, _ = redactExecutionData(encoded)
		if err := json.Unmarshal(encoded, &view); err != nil {
			return nil, err
		}
		views[view.ExecutionID] = view
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	allowedTargets := make(map[ResourceRef]bool)
	result := make([]ExecutionProgressView, 0, len(views))
	for id, view := range views {
		target := targets[id]
		allowed, checked := allowedTargets[target]
		if !checked {
			allowed, err = s.canAccessResource(ctx, actor, target)
			if err != nil {
				return nil, err
			}
			allowedTargets[target] = allowed
		}
		if allowed {
			if view.BackgroundTask != nil {
				canObserve, err := s.canAccessBinding(ctx, actor, backgroundBindings[id])
				if err != nil {
					return nil, err
				}
				if !canObserve {
					view.BackgroundTask = nil
				}
			}
			result = append(result, view)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ExecutionID > result[j].ExecutionID })
	return result, nil
}
