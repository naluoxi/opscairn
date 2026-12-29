package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type sealedExecution struct {
	RegistrationID  idgen.ID                       `json:"registration_tool_id,omitempty"`
	ResultVersion   resultVersion                  `json:"result_version,omitempty"`
	Action          string                         `json:"action"`
	Request         ExecutionRequest               `json:"request"`
	Binding         executionBinding               `json:"binding"`
	PolicyVersion   idgen.Long                     `json:"policy_version"`
	Review          *ReviewConfiguration           `json:"review,omitempty"`
	ReviewPurpose   string                         `json:"review_purpose,omitempty"`
	PolicyDenied    bool                           `json:"policy_denied,omitempty"`
	PolicyRisk      *Risk                          `json:"policy_risk,omitempty"`
	Transaction     *ReviewTransactionSummary      `json:"transaction,omitempty"`
	SQLFacts        *dbworkspace.ExecutionSQLFacts `json:"sql_facts,omitempty"`
	DispatchCommand string                         `json:"dispatch_command,omitempty"`
	IsolatedShell   bool                           `json:"isolated_shell,omitempty"`
	GuardedCompound bool                           `json:"guarded_compound,omitempty"`
	HostManagement  *hostManagementPlan            `json:"host_management,omitempty"`
	FileUndo        *fileUndoIntent                `json:"file_undo,omitempty"`
}

func (s *ExecutionService) identity(ctx context.Context, actor *auth.User, token string) error {
	if s == nil || s.vault == nil || actor == nil || token == "" {
		return authz.ErrDenied
	}
	user, err := s.audit.ResolveSession(ctx, token)
	if err != nil || user.ID != actor.ID {
		return authz.ErrDenied
	}
	return nil
}

// A tool is bound to the policy frozen when its user turn started. Legacy
// turns without a snapshot keep their original conversation-version checks.
func executionToolPolicy(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, actor, conversation, tool idgen.ID, lock bool) (Mode, idgen.Long, error) {
	query := `SELECT COALESCE(t.execution_mode,c.execution_mode),
COALESCE(t.execution_mode_version,c.execution_policy_version)
FROM ai_conversations c LEFT JOIN ai_tool_calls tc ON tc.id=$3
LEFT JOIN ai_turns t ON t.id=tc.turn_id AND t.conversation_id=c.id AND t.user_id=c.user_id
WHERE c.id=$1 AND c.user_id=$2 AND NOT c.archived AND ($3=0 OR t.id IS NOT NULL)`
	if lock {
		query += " FOR UPDATE OF c"
	}
	var mode Mode
	var version idgen.Long
	if err := db.QueryRowContext(ctx, query, conversation, actor, tool).Scan(&mode, &version); err != nil {
		return "", 0, err
	}
	return mode, version, nil
}

func (s *ExecutionService) mode(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (Mode, idgen.Long, error) {
	return s.toolMode(ctx, actor, token, conversation, 0)
}

func (s *ExecutionService) toolMode(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID) (Mode, idgen.Long, error) {
	if err := s.identity(ctx, actor, token); err != nil {
		return "", 0, err
	}
	mode, version, err := executionToolPolicy(ctx, s.db, actor.ID, conversation, tool, false)
	if err == sql.ErrNoRows {
		err = authz.ErrNotFound
	}
	return mode, version, err
}

func (s *ExecutionService) ModeState(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (Mode, idgen.Long, error) {
	return s.mode(ctx, actor, token, conversation)
}

func (s *ExecutionService) Mode(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) (Mode, error) {
	mode, _, err := s.mode(ctx, actor, token, conversation)
	return mode, err
}

var ErrModeChanged = executionFailure("execution_mode_changed", "审批方式已变化，请刷新对话")

func (s *ExecutionService) SetMode(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, mode Mode, confirmed bool, expected ...idgen.Long) error {
	if !validMode(mode) {
		return executionFailure("invalid_execution_mode", "执行权限模式无效")
	}
	if mode == FullAccess && !confirmed {
		return executionFailure("confirmation_required", "请确认开启完全访问权限")
	}
	if err := s.identity(ctx, actor, token); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, version, err := executionToolPolicy(ctx, tx, actor.ID, conversation, 0, true)
	if err == sql.ErrNoRows {
		return authz.ErrNotFound
	}
	if err != nil {
		return err
	}
	if len(expected) > 0 && expected[0] != version {
		return ErrModeChanged
	}
	if current == mode {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET execution_mode=$3,execution_policy_version=execution_policy_version+1 WHERE id=$1 AND user_id=$2", conversation, actor.ID, mode); err != nil {
		return err
	}
	// Legacy requests have no frozen policy. Leave all admitted, snapshotted
	// turns alone, including when a reviewer or human decision is in flight.
	if _, err := tx.ExecContext(ctx, `UPDATE execution_operations o SET decision='cancelled',status='cancelled',finished_at=now()
WHERE o.conversation_id=$1 AND o.status='prepared' AND o.undo_of_operation_id IS NULL
AND NOT EXISTS(SELECT 1 FROM ai_tool_calls tc JOIN ai_turns t ON t.id=tc.turn_id
 WHERE tc.id=o.tool_id AND t.execution_mode_version IS NOT NULL)`, conversation); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.mode.changed", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "succeeded", string(mode))); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ExecutionService) resource(ctx context.Context, actor *auth.User, token string, binding executionBinding) error {
	if err := s.identity(ctx, actor, token); err != nil {
		return err
	}
	allowed, err := s.canAccessBinding(ctx, actor, binding)
	if err != nil {
		return err
	}
	if !allowed {
		return authz.ErrDenied
	}
	return nil
}

func (s *ExecutionService) canAccessBinding(ctx context.Context, actor *auth.User, binding executionBinding) (bool, error) {
	if binding.Transport == "agent" {
		return s.access.CanPerformHost(ctx, actor, binding.Resource.ID, authz.AgentTerminal)
	}
	if binding.SSH.ID != 0 {
		return s.access.CanUseSSH(ctx, actor, binding.Resource.ID, binding.SSH.ID)
	}
	if binding.DatabaseWrite {
		return s.access.CanAccessDatabase(ctx, actor, binding.Resource.ID, true)
	}
	return s.canAccessResource(ctx, actor, binding.Resource)
}

func (s *ExecutionService) canAccessResource(ctx context.Context, actor *auth.User, resource ResourceRef) (bool, error) {
	switch resource.Kind {
	case "workspace":
		if actor == nil || resource.ID <= 0 {
			return false, authz.ErrDenied
		}
		var ok bool
		err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM ai_conversations c JOIN users u ON u.id=c.user_id WHERE c.id=$1 AND c.user_id=$2 AND u.enabled)", resource.ID, actor.ID).Scan(&ok)
		return ok, err
	case "registration":
		if actor == nil || actor.ID != resource.ID {
			return false, nil
		}
		return s.access.IsAdmin(ctx, actor)
	case "host":
		return s.access.CanAccessHost(ctx, actor, resource.ID)
	case "database":
		return s.access.CanAccessDatabase(ctx, actor, resource.ID, false)
	default:
		return false, authz.ErrDenied
	}
}

func (s *ExecutionService) Approvals(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]ApprovalView, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	var currentReview ReviewConfiguration
	var currentReviewErr error
	if s.reviewer != nil {
		currentReview, currentReviewErr = s.reviewer.Configuration(ctx)
	}
	items, err := s.pendingPickers(ctx, actor, token, conversation)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []ApprovalView{}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,COALESCE(o.tool_id,0),COALESCE(o.execution_session_id,0),o.action,o.request_sha256,o.mode,o.mandatory,o.decision,o.status,o.expires_at,o.encrypted_request,o.reason,COALESCE(r.status,''),COALESCE(r.model_id,0),COALESCE(r.model_version,0),r.encrypted_result,r.finished_at
FROM execution_operations o LEFT JOIN execution_reviews r ON r.operation_id=o.id
WHERE o.conversation_id=$1 AND o.user_id=$2 AND o.undo_of_operation_id IS NULL
AND (o.session_hash=$3 OR (o.status IN ('completed','failed','unknown','cancelled') AND o.finished_at IS NOT NULL))
ORDER BY o.id DESC LIMIT 100`, conversation, actor.ID, secrets.Hash(token))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ApprovalView
		var ciphertext []byte
		var reviewCiphertext []byte
		var reviewConfig ReviewConfiguration
		var reviewedAt *time.Time
		var reason string
		if err := rows.Scan(&item.ID, &item.ToolID, &item.SessionID, &item.Action, &item.Digest, &item.Mode, &item.Mandatory, &item.Decision, &item.Status, &item.ExpiresAt, &ciphertext, &reason, &item.ReviewStatus, &reviewConfig.ModelID, &reviewConfig.ModelVersion, &reviewCiphertext, &reviewedAt); err != nil {
			return nil, err
		}
		plain, err := s.vault.Open("execution-operation:"+fmt.Sprint(item.ID), ciphertext)
		if err != nil {
			return nil, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil {
			return nil, err
		}
		if item.Decision == "denied" {
			if sealed.PolicyDenied || sealed.ReviewPurpose == "" && item.Mode == FullAccess && policyCode(reason) {
				item.Code = reason
			} else {
				item.Code = "user_denied"
			}
		}
		var allowed bool
		if sealed.Binding.DatabaseWrite {
			allowed, err = s.access.CanAccessDatabase(ctx, actor, sealed.Binding.Resource.ID, true)
		} else {
			allowed, err = s.canAccessResource(ctx, actor, sealed.Binding.Resource)
		}
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}
		item.Request, item.Target = sealed.Request, sealed.Binding.Name
		item.FileDiff = executionFileDiff(sealed)
		if sealed.PolicyRisk != nil {
			item.Risk = sealed.PolicyRisk.Level
		}
		item.Request.CWD = sealed.Binding.CWD
		item.Request.Transport = sealed.Binding.Transport
		item.ConnectionName = sealed.Binding.SSH.Name
		item.TargetAccount = sealed.Binding.SSH.Username
		if item.ReviewStatus != "" {
			var result ReviewResult
			if len(reviewCiphertext) > 0 {
				plain, err := s.vault.Open("execution-review:"+fmt.Sprint(item.ID), reviewCiphertext)
				if err != nil {
					return nil, err
				}
				err = json.Unmarshal(plain, &result)
				clear(plain)
				if err != nil {
					return nil, err
				}
			}
			item.Review = executionReviewView(sealed.ReviewPurpose, item.ReviewStatus, reviewConfig, result, reviewedAt)
			if sealed.Review != nil && sealed.Review.ModelID != 0 && (s.reviewer == nil || currentReviewErr != nil || currentReview != *sealed.Review) {
				item.Review.ConfigurationChanged = true
			}
		}
		if item.Decision == "pending" && time.Now().After(item.ExpiresAt) {
			item.Decision = "expired"
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.identity(ctx, actor, token); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *ExecutionService) Decide(ctx context.Context, actor *auth.User, token string, conversation, operation idgen.ID, digest string, approve bool) error {
	return s.DecideWithPassword(ctx, actor, token, conversation, operation, digest, approve, "")
}

func (s *ExecutionService) DecideWithPassword(ctx context.Context, actor *auth.User, token string, conversation, operation idgen.ID, digest string, approve bool, password string) error {
	if err := s.identity(ctx, actor, token); err != nil {
		return err
	}
	var ciphertext []byte
	var tool idgen.ID
	var storedVersion idgen.Long
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_request,policy_version,COALESCE(tool_id,0) FROM execution_operations
WHERE id=$1 AND conversation_id=$2 AND user_id=$3 AND session_hash=$4 AND request_sha256=$5 AND decision='pending' AND status='prepared' AND expires_at>now()`, operation, conversation, actor.ID, secrets.Hash(token), digest).Scan(&ciphertext, &storedVersion, &tool)
	if err != nil {
		return ErrExecution
	}
	plain, err := s.vault.Open("execution-operation:"+fmt.Sprint(operation), ciphertext)
	if err != nil {
		return err
	}
	var sealed sealedExecution
	err = json.Unmarshal(plain, &sealed)
	clear(plain)
	if err != nil {
		return err
	}
	if sealed.PolicyDenied || sealed.PolicyVersion != storedVersion {
		return ErrExecution
	}
	var input chan string
	if approve && sealed.Request.Registration != nil && sealed.Request.Registration.NeedsCredentials {
		ch, ok := s.registrationInputs.Load(operation)
		if !ok || len(password) == 0 || len(password) > 8192 || strings.ContainsRune(password, 0) {
			return ErrExecution
		}
		input = ch.(chan string)
	} else if password != "" {
		return ErrExecution
	}
	if sealed.ReviewPurpose != "advice" {
		var reviewing bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM execution_reviews WHERE operation_id=$1 AND status='reviewing')", operation).Scan(&reviewing); err != nil || reviewing {
			return ErrExecution
		}
	}
	if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, version, err := executionToolPolicy(ctx, tx, actor.ID, conversation, tool, true)
	if err != nil || version != storedVersion {
		return ErrExecution
	}
	decision := "denied"
	if approve {
		decision = "allowed"
	}
	result, err := tx.ExecContext(ctx, `UPDATE execution_operations SET decision=$2 WHERE id=$1 AND decision='pending' AND status='prepared' AND expires_at>now()
AND policy_version=$3`, operation, decision, version)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return ErrExecution
	}
	detail := BindExecutionAudit(auth.UserAudit(actor.ID, decisionOutcome(decision), ""), operation, tool)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.approval."+decision, fmt.Sprint(operation), detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Only the single winner of the pending -> allowed transition can send.
	if input != nil {
		input <- password
	}
	return nil
}

func (s *ExecutionService) Recover(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE execution_sessions SET state='lost',revision=revision+1,updated_at=now() WHERE state IN ('active','opening')"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE execution_operations SET status='unknown',finished_at=now() WHERE status='running'"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE execution_operations SET status='cancelled',decision='cancelled',finished_at=now() WHERE status='prepared'"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE execution_reviews SET status='failed',finished_at=now() WHERE status='reviewing'"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ExecutionService) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.workers.Wait()
	s.mu.Lock()
	items := make([]*managedExecution, 0, len(s.sessions))
	for _, item := range s.sessions {
		items = append(items, item)
	}
	s.mu.Unlock()
	for _, item := range items {
		item.op.Lock()
		if item.database != nil {
			item.database.Close()
		}
		item.op.Unlock()
	}
}

// Durable operation snapshots contain only ciphertext; ordinary audit omits SQL
// and commands. The execution service does not reconstruct lost connections.
func operationAAD(id idgen.ID) string { return "execution-operation:" + fmt.Sprint(id) }
