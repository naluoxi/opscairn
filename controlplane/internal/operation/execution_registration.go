package operation

import (
	"context"
	"database/sql"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// RegistrationPreview is the complete public part of a registration. The
// credential itself stays with the one live call, outside persisted requests,
// review input, approval events and execution receipts.
type RegistrationPreview struct {
	Offset       uint32 `json:"offset,omitempty"`
	Name         string `json:"name,omitempty"`
	Address      string `json:"address,omitempty"`
	Port         int    `json:"port,omitempty"`
	Description  string `json:"description,omitempty"`
	GroupID      string `json:"group_id,omitempty"`
	HostID       string `json:"host_id,omitempty"`
	Username     string `json:"username,omitempty"`
	Engine       string `json:"engine,omitempty"`
	Database     string `json:"database,omitempty"`
	TLSMode      string `json:"tls_mode,omitempty"`
	JDBCDriverID string `json:"jdbc_driver_id,omitempty"`
	DriverID     string `json:"driver_id,omitempty"`
	Gateway      *struct {
		AgentHostID     string `json:"agent_host_id,omitempty"`
		SSHConnectionID string `json:"ssh_connection_id,omitempty"`
	} `json:"gateway,omitempty"`
	CredentialID     string `json:"credential_id,omitempty"`
	CredentialName   string `json:"credential_name,omitempty"`
	Algorithm        string `json:"algorithm,omitempty"`
	AuthType         string `json:"auth_type,omitempty"`
	NeedsCredentials bool   `json:"needs_credentials,omitempty"`
}

// ExecuteRegistration binds the approval to the initiating interactive tool
// call. There is no terminal/database session to open or reuse for this action.
func (s *ExecutionService) ExecuteRegistration(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, action string, preview RegistrationPreview, emit func(ApprovalView) error, dispatch func(context.Context, string) (ExecutionOutcome, error)) (ExecutionOutcome, error) {
	var out ExecutionOutcome
	mode, version, err := s.toolMode(ctx, actor, token, conversation, tool)
	if err != nil {
		return out, err
	}
	target := preview.Name
	switch action {
	case "asset_create", "asset_add_ssh_connection", "database_create_connection", "credential_generate_ssh_key":
	case "database_install_driver":
		target = preview.DriverID
	default:
		return out, ErrExecution
	}
	if target == "" || tool <= 0 || !validMode(mode) {
		return out, ErrExecution
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	binding := executionBinding{ExecutionSessionView: ExecutionSessionView{Resource: ResourceRef{Kind: "registration", ID: actor.ID}, Name: target}}
	if err := s.resource(ctx, actor, token, binding); err != nil {
		return out, err
	}
	// These persistent changes always require a human decision. An independent
	// reviewer may offer advice but cannot approve on the user's behalf.
	risk := Risk{Level: "medium", Approval: true, Mandatory: true, Review: mode == ApproveForMe}
	// Bind even identical previews to distinct one-shot calls. Never put a
	// password hash in a public approval digest.
	sealed := sealedExecution{RegistrationID: tool, Action: action, Request: ExecutionRequest{Registration: &preview}, Binding: binding, PolicyVersion: version, Review: s.reviewConfiguration(ctx, mode, risk)}
	view, err := s.prepare(ctx, actor, token, conversation, tool, sealed, mode, risk, false)
	if err != nil {
		return out, err
	}
	prepared := true
	defer func() {
		if prepared {
			s.cancelPrepared(view.ID)
		}
	}()
	var input chan string
	if preview.NeedsCredentials {
		input = make(chan string, 1)
		s.registrationInputs.Store(view.ID, input)
		defer s.registrationInputs.Delete(view.ID)
	}
	if err := emit(view); err != nil {
		return out, err
	}
	go s.watch(ctx, cancel, actor, token, binding)
	if view.ReviewStatus == "reviewing" {
		if err := s.review(ctx, actor, token, conversation, tool, &view, sealed); err != nil {
			return out, err
		}
		if err := emit(view); err != nil {
			return out, err
		}
	}
	if err := s.await(ctx, actor, token, conversation, view.ID, binding); err != nil {
		return out, err
	}
	var password string
	if input != nil {
		// An allowed decision can be observed just before Decide returns.
		select {
		case password = <-input:
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(5 * time.Second):
			return out, ErrExecution
		}
	}
	if err := s.consume(ctx, actor, token, conversation, view.ID, binding, version, nil); err != nil {
		return out, err
	}
	prepared = false
	out, err = dispatch(ctx, password)
	status := "completed"
	if err != nil || out.Failed {
		status = "failed"
	}
	if out.Stop {
		status = "unknown"
	}
	if s.finish(actor, view.ID, status, out.Data) != nil {
		return ExecutionOutcome{Stop: true}, ErrOutcomeUnknown
	}
	return out, err
}

func checkRegistrationCall(ctx context.Context, tx *sql.Tx, user, conversation, tool idgen.ID, action string) error {
	var live bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ai_tool_calls tc
JOIN ai_turns t ON t.id=tc.turn_id JOIN ai_conversations c ON c.id=t.conversation_id JOIN users u ON u.id=t.user_id
WHERE tc.id=$1 AND tc.name=$2 AND tc.status='running' AND t.status='running' AND t.source='user'
AND t.user_id=$3 AND u.enabled AND u.role='admin' AND c.id=$4 AND c.tool_version=$5
AND NOT EXISTS (SELECT 1 FROM ai_user_messages m WHERE m.target_turn_id=t.id AND m.mode='steer' AND m.status='pending'))`,
		tool, action, user, conversation, InlineSessionToolVersion).Scan(&live)
	if err != nil {
		return err
	}
	if !live {
		return ErrExecution
	}
	return nil
}
