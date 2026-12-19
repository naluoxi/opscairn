package operation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

const privateInputTool = "asset_request_private_input"

type PrivateInputSpec struct {
	HostID  idgen.ID `json:"host_id"`
	Kind    string   `json:"kind"`
	Purpose string   `json:"purpose"`
}

// Only this projection crosses the user/model boundary. The ciphertext never
// enters tool arguments, approval records, job snapshots or download artifacts.
type PrivateInputView struct {
	PrivateInputSpec
	ID        idgen.ID  `json:"id"`
	Host      string    `json:"host"`
	Ready     bool      `json:"ready"`
	ExpiresAt time.Time `json:"expires_at"`
}

var errPrivateInputUnavailable = executionFailure("private_input_unavailable", "私密输入不可用，请重新提交")
var errPrivateInputInvalid = executionFailure("private_input_invalid", "私密输入格式无效")

func (s *ExecutionService) inputTarget(ctx context.Context, actor *auth.User, token string, conversation, host idgen.ID) (string, string, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return "", "", err
	}
	allowed, err := s.access.CanPerformHost(ctx, actor, host, authz.AgentTerminal)
	if err != nil || !allowed {
		return "", "", authz.ErrDenied
	}
	var agent, name string
	if err := s.db.QueryRowContext(ctx, `SELECT a.id,h.name FROM agents a JOIN hosts h ON h.id=a.host_id
 JOIN ai_conversations c ON c.id=$2 AND c.user_id=$3 AND NOT c.archived AND c.tool_version=$4
 WHERE a.host_id=$1 AND a.revoked_at IS NULL ORDER BY a.created_at DESC LIMIT 1`, host, conversation, actor.ID, InlineSessionToolVersion).Scan(&agent, &name); err != nil {
		return "", "", authz.ErrNotFound
	}
	if _, err := s.hub.PrivateInputInstance(agent); err != nil {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			return "", "", err
		}
		return "", "", executionFailure("private_input_unsupported", "请连接支持私密输入的新版 POSIX Agent")
	}
	return agent, name, nil
}

func (s *ExecutionService) PrivateInputs(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]PrivateInputView, error) {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.host_id,p.kind,p.purpose,p.encrypted_input IS NOT NULL,p.expires_at,h.name
 FROM ai_private_inputs p JOIN hosts h ON h.id=p.host_id
 WHERE p.user_id=$1 AND p.session_hash=$2 AND p.conversation_id=$3 AND p.expires_at>now() ORDER BY p.id`, actor.ID, secrets.Hash(token), conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := []PrivateInputView{}
	for rows.Next() {
		var v PrivateInputView
		if err := rows.Scan(&v.ID, &v.HostID, &v.Kind, &v.Purpose, &v.Ready, &v.ExpiresAt, &v.Host); err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := views[:0]
	// Ready entries remain revocable while the Agent is offline.
	for _, v := range views {
		allowed, err := s.access.CanPerformHost(ctx, actor, v.HostID, authz.AgentTerminal)
		if err != nil {
			return nil, err
		}
		if allowed {
			out = append(out, v)
		}
	}
	return out, nil
}

func inputAAD(v PrivateInputView, owner, conversation idgen.ID, login, agent string) string {
	return fmt.Sprintf("private-input:v1:%d:%d:%s:%d:%d:%s:%s:%s", v.ID, owner, login, conversation, v.HostID, agent, v.Kind, v.Purpose)
}

func (s *ExecutionService) SubmitPrivateInput(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID, spec PrivateInputSpec, fields execution.PrivateInput) (PrivateInputView, error) {
	if !fields.Valid(spec.Kind) {
		return PrivateInputView{}, errPrivateInputInvalid
	}
	return s.storeInput(ctx, actor, token, conversation, id, 0, spec, &fields)
}

// A pending form is filled exactly once. Replacement always creates a new ID.
func (s *ExecutionService) storeInput(ctx context.Context, actor *auth.User, token string, conversation, id, tool idgen.ID, spec PrivateInputSpec, fields *execution.PrivateInput) (PrivateInputView, error) {
	v := PrivateInputView{PrivateInputSpec: spec, ID: id, Ready: fields != nil}
	if spec.HostID <= 0 || spec.Kind != "account" && spec.Kind != "token" || strings.TrimSpace(spec.Purpose) == "" || utf8.RuneCountInString(spec.Purpose) > 160 || strings.ContainsAny(spec.Purpose, "\x00\r\n") {
		return v, errPrivateInputInvalid
	}
	agent, name, err := s.inputTarget(ctx, actor, token, conversation, spec.HostID)
	if err != nil {
		return v, err
	}
	v.Host = name
	return s.persistInput(ctx, actor, secrets.Hash(token), conversation, tool, agent, v, fields)
}

func (s *ExecutionService) persistInput(ctx context.Context, actor *auth.User, login string, conversation, tool idgen.ID, agent string, v PrivateInputView, fields *execution.PrivateInput) (PrivateInputView, error) {
	id, spec := v.ID, v.PrivateInputSpec
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	if id == 0 {
		v.ID = s.ids.NewID()
	} else {
		if err = tx.QueryRowContext(ctx, `SELECT tool_id FROM ai_private_inputs WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4
 AND agent_id=$5 AND host_id=$6 AND kind=$7 AND purpose=$8 AND expires_at>now() AND encrypted_input IS NULL FOR UPDATE`, id, actor.ID, login, conversation, agent, spec.HostID, spec.Kind, spec.Purpose).Scan(&tool); err != nil {
			return v, errPrivateInputUnavailable
		}
	}
	if tool != 0 {
		var turn idgen.ID
		if err = tx.QueryRowContext(ctx, "SELECT t.id"+livePersonalCall+" FOR UPDATE OF t,c", tool, conversation, actor.ID, InlineSessionToolVersion, privateInputTool, InlineSessionToolVersion).Scan(&turn); err != nil {
			return v, errPrivateInputUnavailable
		}
	}
	var ciphertext []byte
	action := "request"
	if fields != nil {
		plain, err := json.Marshal(fields)
		if err != nil {
			return v, errPrivateInputInvalid
		}
		ciphertext = s.vault.Seal(inputAAD(v, actor.ID, conversation, login, agent), plain)
		clear(plain)
		action = "submit"
	}
	if id == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO ai_private_inputs(id,user_id,session_hash,conversation_id,agent_id,host_id,kind,purpose,tool_id,encrypted_input,expires_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9::bigint,0),$10,now()+interval '30 minutes') RETURNING expires_at`, v.ID, actor.ID, login, conversation, agent, spec.HostID, spec.Kind, spec.Purpose, tool, ciphertext).Scan(&v.ExpiresAt)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE ai_private_inputs SET encrypted_input=$2,expires_at=now()+interval '30 minutes' WHERE id=$1 RETURNING expires_at`, id, ciphertext).Scan(&v.ExpiresAt)
	}
	if err != nil {
		return v, err
	}
	if err = s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.private_input."+action, fmt.Sprint(v.ID), auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return v, err
	}
	return v, tx.Commit()
}

func (s *ExecutionService) RevokePrivateInput(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) error {
	if err := s.identity(ctx, actor, token); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM ai_private_inputs WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4`, id, actor.ID, secrets.Hash(token), conversation)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return authz.ErrNotFound
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "execution.private_input.revoke", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ExecutionService) inputStatus(ctx context.Context, v *PrivateInputView, agent *string) error {
	return s.db.QueryRowContext(ctx, "SELECT encrypted_input IS NOT NULL,expires_at,agent_id FROM ai_private_inputs WHERE id=$1 AND expires_at>now()", v.ID).Scan(&v.Ready, &v.ExpiresAt, agent)
}

func (s *ExecutionService) requestInput(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, raw json.RawMessage) (ExecutionOutcome, error) {
	var spec PrivateInputSpec
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if tool <= 0 || !json.Valid(raw) || decoder.Decode(&spec) != nil {
		return ExecutionOutcome{}, errPrivateInputInvalid
	}
	v, err := s.storeInput(ctx, actor, token, conversation, 0, tool, spec, nil)
	if err != nil {
		return ExecutionOutcome{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = s.db.ExecContext(cleanup, "DELETE FROM ai_private_inputs WHERE id=$1 AND encrypted_input IS NULL", v.ID)
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ExecutionOutcome{}, ctx.Err()
		case <-ticker.C:
			var valid bool
			if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+livePersonalCall+")", tool, conversation, actor.ID, InlineSessionToolVersion, privateInputTool, InlineSessionToolVersion).Scan(&valid); err != nil || !valid {
				return ExecutionOutcome{}, errPrivateInputUnavailable
			}
			var agent string
			err := s.inputStatus(ctx, &v, &agent)
			if errors.Is(err, sql.ErrNoRows) {
				return ExecutionOutcome{}, executionFailure("private_input_cancelled", "私密输入已取消或过期")
			}
			if err != nil {
				return ExecutionOutcome{}, err
			}
			current, _, err := s.inputTarget(ctx, actor, token, conversation, v.HostID)
			if errors.Is(err, agentapi.ErrAgentUpdating) {
				return ExecutionOutcome{}, err
			}
			if err != nil || current != agent {
				return ExecutionOutcome{}, errPrivateInputUnavailable
			}
			if v.Ready {
				data, _ := json.Marshal(v)
				return ExecutionOutcome{Data: data, Refs: []ResourceRef{{Kind: "host", ID: v.HostID}}}, nil
			}
		}
	}
}

func (s *ExecutionService) resolveInput(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, request ExecutionRequest, b executionBinding, dispatch bool) ([]byte, error) {
	agent, _, err := s.inputTarget(ctx, actor, token, conversation, b.Resource.ID)
	if err != nil {
		return nil, err
	}
	instance, err := s.hub.PrivateInputInstance(agent)
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return nil, err
	}
	if err != nil || b.Transport != "agent" || b.Resource.Kind != "host" || b.AgentID != agent || instance != b.Instance {
		return nil, errPrivateInputUnavailable
	}
	return s.boundInput(ctx, actor.ID, secrets.Hash(token), conversation, request, b, dispatch)
}

func (s *ExecutionService) boundInput(ctx context.Context, owner idgen.ID, login string, conversation idgen.ID, request ExecutionRequest, b executionBinding, dispatch bool) ([]byte, error) {
	agent := b.AgentID
	var cipher []byte
	v := PrivateInputView{ID: request.InputRef, PrivateInputSpec: PrivateInputSpec{HostID: b.Resource.ID, Purpose: request.InputPurpose}}
	err := s.db.QueryRowContext(ctx, `SELECT kind,encrypted_input FROM ai_private_inputs WHERE id=$1 AND user_id=$2 AND session_hash=$3 AND conversation_id=$4
 AND host_id=$5 AND agent_id=$6 AND purpose=$7 AND encrypted_input IS NOT NULL AND expires_at>now()`, v.ID, owner, login, conversation, v.HostID, agent, v.Purpose).Scan(&v.Kind, &cipher)
	if err != nil {
		return nil, errPrivateInputUnavailable
	}
	if !dispatch {
		return nil, nil
	}
	plain, err := s.vault.Open(inputAAD(v, owner, conversation, login, agent), cipher)
	if err != nil {
		return nil, errPrivateInputUnavailable
	}
	return plain, nil
}
