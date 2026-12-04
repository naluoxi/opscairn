package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// ReviewConfiguration identifies the exact administrator-selected model and
// setting. Review never grants resource access or overrides a mandatory rule.
type ReviewConfiguration struct {
	ModelID         idgen.ID   `json:"model_id"`
	ModelVersion    idgen.Long `json:"model_version"`
	SettingsVersion idgen.Long `json:"settings_version"`
}

type ReviewInput struct {
	Purpose              string                    `json:"purpose,omitempty"`
	UserRequest          string                    `json:"user_request"`
	UserRequestTurnID    idgen.ID                  `json:"user_request_turn_id,omitempty"`
	UserRequestMessageID idgen.ID                  `json:"user_request_message_id,omitempty"`
	TriggerExecutionID   idgen.ID                  `json:"trigger_execution_id,omitempty"`
	TriggerOperation     *ReviewTriggerOperation   `json:"trigger_operation,omitempty"`
	HistoryGaps          []string                  `json:"history_gaps,omitempty"`
	ConversationContext  []ReviewContextMessage    `json:"conversation_context,omitempty"`
	Action               string                    `json:"action"`
	Target               string                    `json:"target"`
	Resource             ResourceRef               `json:"resource"`
	Transport            string                    `json:"transport"`
	Shell                string                    `json:"shell,omitempty"`
	CWD                  string                    `json:"cwd,omitempty"`
	Request              ExecutionRequest          `json:"request"`
	TransactionState     string                    `json:"transaction_state,omitempty"`
	TransactionCalls     []ReviewCall              `json:"transaction_calls,omitempty"`
	Transaction          *ReviewTransactionSummary `json:"transaction,omitempty"`
	BackendFacts         map[string]any            `json:"backend_facts,omitempty"`
}

type ReviewContextMessage struct {
	TurnID    idgen.ID `json:"turn_id"`
	MessageID idgen.ID `json:"message_id,omitempty"`
	Role      string   `json:"role"`
	Source    string   `json:"source"`
	Content   string   `json:"content"`
}

type ReviewCall struct {
	Action  string           `json:"action"`
	Request ExecutionRequest `json:"request"`
}

type ReviewResult struct {
	Decision             string          `json:"decision"`
	Risk                 string          `json:"risk"`
	Explanation          string          `json:"explanation,omitempty"`
	Recommendation       string          `json:"recommendation,omitempty"`
	Uncertainties        string          `json:"uncertainties,omitempty"`
	Usage                json.RawMessage `json:"usage,omitempty"`
	ConfigurationChanged bool            `json:"configuration_changed,omitempty"`
	ErrorCode            string          `json:"error_code,omitempty"`
}

type ApprovalReviewer interface {
	Configuration(context.Context) (ReviewConfiguration, error)
	Review(context.Context, ReviewConfiguration, ReviewInput) (ReviewResult, error)
	// Check holds configuration/model locks in the dispatch transaction, so an
	// old model verdict cannot race a committed configuration change.
	Check(context.Context, *sql.Tx, ReviewConfiguration) error
}

func reviewEligible(mode Mode, risk Risk) bool {
	return mode != FullAccess && validMode(mode) && risk.Approval && !risk.Denied && (risk.Review || mode == ApproveForMe && !risk.Mandatory)
}

func reviewPurpose(risk Risk) string {
	if risk.Mandatory {
		return "advice"
	}
	return "automatic"
}

func executionReviewView(purpose, status string, config ReviewConfiguration, result ReviewResult, at *time.Time) *ExecutionReviewView {
	if purpose == "" {
		purpose = "automatic"
	}
	return &ExecutionReviewView{
		Purpose: purpose, Status: status, Risk: result.Risk, Decision: result.Decision,
		Explanation: result.Explanation, Recommendation: result.Recommendation, Uncertainties: result.Uncertainties,
		ModelID: config.ModelID, ModelVersion: config.ModelVersion, ReviewedAt: at,
		ConfigurationChanged: result.ConfigurationChanged,
		ErrorCode:            result.ErrorCode,
	}
}

func reviewApproved(result ReviewResult) bool {
	return result.Decision == "approve" && (result.Risk == "low" || result.Risk == "medium")
}

func (s *ExecutionService) reviewConfiguration(ctx context.Context, mode Mode, risk Risk) *ReviewConfiguration {
	if !reviewEligible(mode, risk) {
		return nil
	}
	config := ReviewConfiguration{}
	if s.reviewer != nil {
		if current, err := s.reviewer.Configuration(ctx); err == nil {
			config = current
		}
	}
	return &config
}

func (s *ExecutionService) review(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, view *ApprovalView, sealed sealedExecution) error {
	if sealed.Review == nil || view.ReviewStatus != "reviewing" {
		return nil
	}
	if sealed.ReviewPurpose == "" {
		sealed.ReviewPurpose = reviewPurpose(Risk{Mandatory: view.Mandatory})
	}
	if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
		return err
	}
	input := ReviewInput{
		Purpose: sealed.ReviewPurpose,
		Action:  sealed.Action, Target: sealed.Binding.Name, Resource: sealed.Binding.Resource,
		Transport: sealed.Binding.Transport, Shell: sealed.Binding.Shell, CWD: sealed.Binding.CWD, Request: view.Request,
		TransactionState: sealed.Binding.TransactionState,
		Transaction:      sealed.Transaction,
	}
	input.BackendFacts = reviewBackendFacts(sealed)
	// A user instruction comes only from the authenticated, persisted turn. The
	// proposing model's explanation is not evidence of user authorization.
	errorCode := "review_context_unavailable"
	anchor, err := s.reviewAnchor(ctx, actor.ID, conversation, tool, &input)
	if err == nil && input.TriggerExecutionID != 0 {
		input.TriggerOperation, err = s.reviewTriggerOperation(ctx, actor, token, conversation, input.TriggerExecutionID)
	}
	if err == nil && (input.TransactionState == "transaction" || input.TransactionState == "failed") && (input.Transaction == nil || input.Transaction.Complete) {
		errorCode = "review_history_unavailable"
		input.TransactionCalls, err = s.transactionReviewCalls(ctx, actor, conversation, view.SessionID, view.ID)
	}
	if err == nil {
		errorCode = "review_context_unavailable"
		err = s.reviewConversationContext(ctx, actor, conversation, anchor, &input)
	}
	if err == nil {
		if !safeReviewInputForEngine(input, sealed.Binding.DatabaseEngine) {
			err = ErrExecution
			errorCode = "review_input_unavailable"
		}
	}
	var result ReviewResult
	if err == nil {
		if err := s.resource(ctx, actor, token, sealed.Binding); err != nil {
			return err
		}
		reviewCtx, cancel := context.WithTimeout(ctx, time.Minute)
		result, err = s.reviewer.Review(reviewCtx, *sealed.Review, input)
		errorCode = "review_request_failed"
		switch result.ErrorCode {
		case "review_response_incomplete", "review_output_limit", "review_response_invalid", "review_proxy_failed":
			errorCode = result.ErrorCode
		}
		if reviewCtx.Err() == context.DeadlineExceeded {
			errorCode = "review_timeout"
		}
		if reviewCtx.Err() != nil {
			err = reviewCtx.Err()
		}
		cancel()
		if err == nil && !safeReviewResult(result) {
			err = ErrExecution
			errorCode = "review_response_unsafe"
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	status := "ask"
	if err != nil {
		status = "failed"
		result = failedReviewResult(result, errorCode)
	} else if reviewApproved(result) && sealed.ReviewPurpose != "advice" && !view.Mandatory && len(input.HistoryGaps) == 0 {
		status = "approved"
	} else if (result.Decision != "ask" && result.Decision != "approve") || result.Decision == "approve" && !reviewApproved(result) || (result.Risk != "low" && result.Risk != "medium" && result.Risk != "high" && result.Risk != "unknown") {
		status = "failed"
		result = failedReviewResult(result, "review_response_invalid")
	} else if len(input.HistoryGaps) != 0 {
		result.ErrorCode = "review_history_incomplete"
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Check the same authenticated turn snapshot as the eventual dispatch.
	_, version, err := executionToolPolicy(ctx, tx, actor.ID, conversation, tool, true)
	if err != nil || version != sealed.PolicyVersion {
		return ErrExecution
	}
	configurationInvalidated := false
	if err := s.reviewer.Check(ctx, tx, *sealed.Review); err != nil {
		result.ConfigurationChanged = true
		result.ErrorCode = "review_configuration_changed"
		if sealed.ReviewPurpose != "advice" {
			status, result.Decision = "failed", "ask"
			configurationInvalidated = true
		}
		encoded, _ = json.Marshal(result)
	}
	// A human can decide while advisory analysis runs. Such a verdict may be
	// retained as advice, but cannot revise or consume that human decision.
	var decision, operationStatus string
	var unexpired bool
	if err := tx.QueryRowContext(ctx, "SELECT decision,status,expires_at>now() FROM execution_operations WHERE id=$1 FOR UPDATE", view.ID).Scan(&decision, &operationStatus, &unexpired); err != nil {
		return err
	}
	if operationStatus != "prepared" || !unexpired || decision == "cancelled" {
		return ErrExecution
	}
	if decision != "pending" {
		if sealed.ReviewPurpose != "advice" {
			return ErrExecution
		}
		view.Decision = decision
	}
	changed, err := tx.ExecContext(ctx, `UPDATE execution_reviews SET status=$2,risk=$3,encrypted_result=$4,finished_at=now()
WHERE operation_id=$1 AND status='reviewing'`, view.ID, status, result.Risk,
		s.vault.Seal("execution-review:"+fmt.Sprint(view.ID), encoded))
	if err != nil {
		return err
	}
	count, err := changed.RowsAffected()
	if err != nil || count != 1 {
		return ErrExecution
	}
	if status == "approved" {
		changed, err = tx.ExecContext(ctx, `UPDATE execution_operations SET decision='allowed'
WHERE id=$1 AND decision='pending' AND status='prepared' AND expires_at>now() AND policy_version=$2`, view.ID, sealed.PolicyVersion)
		if err != nil {
			return err
		}
		count, err = changed.RowsAffected()
		if err != nil || count != 1 {
			return ErrExecution
		}
		view.Decision = "allowed"
	}
	if configurationInvalidated {
		if _, err := tx.ExecContext(ctx, "UPDATE execution_operations SET decision='cancelled',status='cancelled',finished_at=now() WHERE id=$1 AND decision='pending' AND status='prepared'", view.ID); err != nil {
			return err
		}
		view.Decision, view.Status = "cancelled", "cancelled"
	}
	if err := s.audit.AuditInTx(ctx, tx, actor.Username, "execution.review."+status, fmt.Sprint(view.ID), ""); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	view.ReviewStatus = status
	at := time.Now()
	view.Review = executionReviewView(sealed.ReviewPurpose, status, *sealed.Review, result, &at)
	return nil
}

func reviewBackendFacts(sealed sealedExecution) map[string]any {
	facts := map[string]any{}
	if sealed.PolicyRisk != nil {
		facts["risk"] = sealed.PolicyRisk.Level
		facts["human_final_required"] = sealed.PolicyRisk.Mandatory
	}
	if sealed.SQLFacts != nil {
		facts["sql"] = sealed.SQLFacts
	}
	if sealed.ShellFacts != nil {
		if len(sealed.ShellFacts.Review.Targets) != 0 {
			facts["file_targets"] = sealed.ShellFacts.Review.Targets
		}

	}
	if sealed.HostManagement != nil {
		if sealed.HostManagement.File != nil {
			change := map[string]any{"path": sealed.HostManagement.File.Path, "previous_content": sealed.HostManagement.File.Content, "source": "bound_file_snapshot", "content_is_data": true}
			if diff := executionFileDiff(sealed); diff != nil {
				change["new_content"] = diff.After
				if diff.ReplaceAll != nil {
					change["replace_all"], change["replacements"] = *diff.ReplaceAll, diff.Replacements
				}
			}
			facts["file_change"] = change
		}
	}
	return facts
}

var reviewURLCredentials = regexp.MustCompile(`://[^/\s:@]+:[^@\s]+@`)
var reviewOptionLine = regexp.MustCompile(`^(?:([0-9]{1,2}|[A-Z])[.)、]|[-*] \*\*([A-Z]|[0-9]{1,2})(?:\*\*|[.)、]))`)

// Compact original framing belongs to the same untrusted assistant choice
// set. Preserve its scope and conditions; never cut a multi-part answer down
// to a list that could change what the user was offered.
var reviewNonProse = regexp.MustCompile(`(?i)^(?:[>#|\x60~]|[-*+]\s|\$\s|(?:stdout|stderr|(?:previous\s+)?(?:command|tool)\s+output|命令输出|工具输出|终端输出|日志)\s*[:：])`)

func reviewFramingLine(raw, line string) bool {
	return len(line) <= 256 && !strings.HasPrefix(raw, " ") && !strings.HasPrefix(raw, "\t") &&
		!reviewNonProse.MatchString(line)
}

func reviewOptions(reply string) (string, bool) {
	var lines []string
	labels := map[string]bool{}
	size := 0
	var intro string
	inCode, invalidIntro, afterList := false, false, false
	for _, raw := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			if len(labels) > 0 {
				return "", true
			}
			invalidIntro = true
			inCode = !inCode
			continue
		}
		if inCode {
			continue
		}
		match := reviewOptionLine.FindStringSubmatch(line)
		if match == nil {
			if len(labels) == 0 {
				if intro != "" || !reviewFramingLine(raw, line) {
					invalidIntro = true
				}
				intro = line
				continue
			}
			if afterList || !reviewFramingLine(raw, line) {
				return "", true
			}
			afterList = true
			lines = append(lines, line)
			size += len(line)
			continue
		}
		if invalidIntro {
			return "", true
		}
		if len(labels) == 0 && intro != "" {
			lines = append(lines, intro)
			size += len(intro)
		}
		label := match[1] + match[2]
		if afterList || labels[label] || len(line) > 512 || size+len(line) > 2048 || len(labels) >= 8 {
			return "", true
		}
		labels[label] = true
		lines = append(lines, line)
		size += len(line)
	}
	if len(labels) < 2 || size > 2048 {
		return "", len(labels) != 0
	}
	return strings.Join(lines, "\n"), true
}

func safeReviewResult(result ReviewResult) bool {
	if len(result.Explanation) > 768 || len(result.Recommendation) > 512 || len(result.Uncertainties) > 512 {
		return false
	}
	encoded, err := json.Marshal(struct {
		Explanation    string `json:"explanation"`
		Recommendation string `json:"recommendation"`
		Uncertainties  string `json:"uncertainties"`
	}{result.Explanation, result.Recommendation, result.Uncertainties})
	if err != nil || reviewURLCredentials.Match(encoded) {
		return false
	}
	_, changed := redactExecutionData(encoded)
	return !changed
}

// Failed reviews retain reported token accounting without retaining partial
// verdicts or provider text that was never accepted as a safe assessment.
func failedReviewResult(result ReviewResult, code string) ReviewResult {
	usage := result.Usage
	if len(usage) > 4096 || !json.Valid(usage) {
		usage = nil
	}
	return ReviewResult{Decision: "ask", Risk: "unknown", ErrorCode: code, Usage: usage}
}

func safeReviewInputForEngine(input ReviewInput, engine string) bool {
	encoded, err := json.Marshal(input)
	if err != nil || len(encoded) > maxReviewInputBytes {
		return false
	}
	checkedCommand := input.Request.Command
	if input.Request.PrivateOutput {
		if input.Action != "execute_shell" || !privateShellTemplateSafe(input.Request.Command) {
			return false
		}
		// Only the public runtime expression is sent to the reviewer. Its value
		// is created/resolved after the approval is consumed.
		checkedCommand = ""
	} else if input.Action == "execute_shell" {
		checkedCommand = shellCredentialMaterial(input.Request.Command, false)
	}
	if checkedCommand != input.Request.Command {
		input.Request.Command = checkedCommand
		encoded, err = json.Marshal(input)
		if err != nil {
			return false
		}
	}
	if reviewURLCredentials.Match(encoded) {
		return false
	}
	var checked []ReviewContextMessage
	for i, message := range input.ConversationContext {
		if message.Source != redactedHistorySource {
			continue
		}
		if message.Role != "user" {
			return false
		}
		_, remaining, ok := projectHistoryAssignments(message.Content, true)
		if !ok {
			return false
		}
		if checked == nil {
			checked = append([]ReviewContextMessage(nil), input.ConversationContext...)
		}
		checked[i].Content = remaining
	}
	if checked != nil {
		input.ConversationContext = checked
		encoded, err = json.Marshal(input)
		if err != nil {
			return false
		}
	}

	var material any
	if json.Unmarshal(encoded, &material) != nil {
		return false
	}
	// The review still receives the original request, including its SQL.
	// A verbatim repeat in prose has the same credential classification.
	var checkedSQL string
	if engine == "" || engine == "postgres" || engine == "mysql" || engine == "mariadb" {
		if secret, parsed := reviewSQLSecretForEngine(engine, input.Request.SQL); parsed && !secret {
			checkedSQL = input.Request.SQL
		}
	}
	return !reviewMaterialSecret(material, 0, engine, checkedSQL)
}

func (s *ExecutionService) transactionReviewCalls(ctx context.Context, actor *auth.User, conversation, session, operation idgen.ID) ([]ReviewCall, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,encrypted_request FROM execution_operations
WHERE user_id=$1 AND conversation_id=$2 AND execution_session_id=$3 AND id<$4 AND status='completed'
AND id>=COALESCE((SELECT max(id) FROM execution_operations WHERE execution_session_id=$3 AND action='begin_transaction' AND status='completed'),0)
ORDER BY id LIMIT 17`, actor.ID, conversation, session, operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []ReviewCall
	for rows.Next() {
		var id idgen.ID
		var ciphertext []byte
		if err := rows.Scan(&id, &ciphertext); err != nil {
			return nil, err
		}
		if len(calls) >= 16 {
			return nil, ErrExecution
		}
		plain, err := s.vault.Open(operationAAD(id), ciphertext)
		if err != nil {
			return nil, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil {
			return nil, err
		}
		calls = append(calls, ReviewCall{Action: sealed.Action, Request: sealed.Request})
	}
	return calls, rows.Err()
}

func (s *ExecutionService) checkReview(ctx context.Context, tx *sql.Tx, operation idgen.ID) error {
	var status string
	var config ReviewConfiguration
	err := tx.QueryRowContext(ctx, `SELECT status,COALESCE(model_id,0),model_version,settings_version
FROM execution_reviews WHERE operation_id=$1`, operation).Scan(&status, &config.ModelID, &config.ModelVersion, &config.SettingsVersion)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "approved" {
		return nil
	}
	if s.reviewer == nil {
		return ErrExecution
	}
	return s.reviewer.Check(ctx, tx, config)
}
