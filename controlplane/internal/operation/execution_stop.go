package operation

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const (
	shellStopUser  = "user"
	shellStopModel = "model"
)

// requestShellStop records the first accepted request before signalling the worker.
// A known exit and the cancellation request remain separate facts.
func (s *ExecutionService) requestShellStop(ctx context.Context, job *shellExecutionJob, source string) error {
	job.mu.Lock()
	defer job.mu.Unlock()
	if !job.active {
		return authz.ErrNotFound
	}
	if job.ctx.Err() != nil {
		if job.stopRequestedBy == source {
			return nil
		}
		return authz.ErrNotFound
	}
	var recorded bool
	err := s.db.QueryRowContext(ctx, `WITH requested AS (
    UPDATE execution_operations SET stop_requested_by=$2
    WHERE id=$1 AND action IN ('execute_shell','workspace_execute_shell') AND status='running' AND stop_requested_by='' RETURNING id
), suppressed AS (
    UPDATE ai_execution_notifications SET status='cancelled'
    WHERE $2='user' AND execution_id IN (SELECT id FROM requested) AND status IN ('waiting','pending')
)
SELECT EXISTS(SELECT 1 FROM requested)`, job.id, source).Scan(&recorded)
	if err != nil {
		return err
	}
	if !recorded {
		return authz.ErrNotFound
	}
	job.stopRequestedBy = source
	if source == shellStopUser {
		job.suppressCompletion = true
	}
	job.cancel()
	return nil
}

func shellStopResult(data json.RawMessage, source string) json.RawMessage {
	if source == "" {
		return data
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(data, &result) != nil || result == nil || result["stop_requested_by"] != nil {
		return data
	}
	result["stop_requested_by"], _ = json.Marshal(source)
	withSource, _ := json.Marshal(result)
	return withSource
}

type UserShellStopNotice struct {
	ExecutionID idgen.ID `json:"execution_id"`
	Status      string   `json:"status"`
	RequestedBy string   `json:"stop_requested_by"`
	previous    string
}

func (s *ExecutionService) UserShellStopNotices(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]UserShellStopNotice, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,status,stop_reported_status,encrypted_request
FROM execution_operations WHERE conversation_id=$1 AND user_id=$2 AND session_hash=$3 AND action IN ('execute_shell','workspace_execute_shell')
AND stop_requested_by='user' AND status<>stop_reported_status ORDER BY id`, conversation, actor.ID, secrets.Hash(token))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notices []UserShellStopNotice
	for len(notices) < 32 && rows.Next() {
		var notice UserShellStopNotice
		var sealed []byte
		if err := rows.Scan(&notice.ExecutionID, &notice.Status, &notice.previous, &sealed); err != nil {
			return nil, err
		}
		if _, err := s.authorizedShellRequest(ctx, actor, token, notice.ExecutionID, sealed); err != nil {
			if errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrNotFound) {
				continue
			}
			return nil, err
		}
		notice.RequestedBy = shellStopUser
		notices = append(notices, notice)
	}
	return notices, rows.Err()
}

// A delivered running snapshot must leave a later terminal outcome eligible.
func (s *ExecutionService) AcknowledgeUserShellStopNotices(ctx context.Context, notices []UserShellStopNotice) error {
	for _, notice := range notices {
		if _, err := s.db.ExecContext(ctx, `UPDATE execution_operations SET stop_reported_status=$2
WHERE id=$1 AND stop_requested_by='user' AND stop_reported_status=$3`, notice.ExecutionID, notice.Status, notice.previous); err != nil {
			return err
		}
	}
	return nil
}
