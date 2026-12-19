package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
)

// Version 10 belongs exclusively to automatic alert diagnosis.
const PersonalCopyToolVersion = 11

type PersonalFileCopier interface {
	AuthorizePersonalFile(context.Context, *auth.User) error
	PersonalDirectory(context.Context, *auth.User, string) ([]personalspace.Entry, error)
	OpenPersonalVersion(context.Context, *auth.User, string, string) (io.ReadCloser, personalspace.Entry, error)
	ListCopyDirectory(context.Context, *auth.User, string, fileaccess.Target, fileaccess.CopyDirectory) (json.RawMessage, error)
	CopyPersonalFile(context.Context, *auth.User, string, idgen.ID, fileaccess.Target, fileaccess.PersonalCopy, *fileaccess.PersonalSnapshot) (fileaccess.CopyReceipt, error)
}

func (s *ExecutionService) WithPersonalFileCopy(files PersonalFileCopier) *ExecutionService {
	s.personalFiles = files
	return s
}

type copyTurnReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Bind the provider proposal to a live interactive turn before checking the
// selected personal version, source asset and any required human decision.
func (s *ExecutionService) personalCopyOrder(ctx context.Context, db copyTurnReader, actor, conversation, tool idgen.ID) (fileaccess.PersonalCopy, idgen.ID, error) {
	var ciphertext []byte
	var turn idgen.ID
	err := db.QueryRowContext(ctx, `SELECT tc.encrypted_arguments,t.id FROM ai_tool_calls tc
JOIN ai_turns t ON t.id=tc.turn_id JOIN ai_conversations c ON c.id=t.conversation_id
WHERE tc.id=$1 AND tc.name='personal_copy_file' AND tc.status='running'
AND t.source='user' AND t.status='running' AND t.user_id=$2 AND t.conversation_id=$3
AND c.user_id=$2 AND c.tool_version IN ($4,$5) AND NOT c.archived
AND NOT EXISTS (SELECT 1 FROM ai_user_messages m WHERE m.target_turn_id=t.id
AND m.mode='steer' AND m.status IN ('pending','included')) FOR UPDATE OF t`,
		tool, actor, conversation, PersonalCopyToolVersion, InlineSessionToolVersion).Scan(&ciphertext, &turn)
	if errors.Is(err, sql.ErrNoRows) {
		return fileaccess.PersonalCopy{}, 0, executionFailure("copy_turn_changed", "当前对话已变化，请重新提出复制")
	}
	if err != nil {
		return fileaccess.PersonalCopy{}, 0, err
	}
	plain, err := s.vault.Open(fmt.Sprintf("ai-tool-args:%d", tool), ciphertext)
	if err != nil {
		return fileaccess.PersonalCopy{}, 0, err
	}
	defer clear(plain)
	order, ok := fileaccess.ParsePersonalCopy(plain)
	if !ok {
		return order, 0, executionFailure("invalid_copy_proposal", "请指定本人空间的文件和一个资产连接上的文件")
	}
	return order, turn, nil
}

func (s *ExecutionService) personalCopySession(ctx context.Context, actor *auth.User, conversation, tool idgen.ID, request *ExecutionRequest) (*managedExecution, error) {
	order, _, err := s.personalCopyOrder(ctx, s.db, actor.ID, conversation, tool)
	if err != nil {
		return nil, err
	}
	if request.PersonalCopy == nil || *request.PersonalCopy != order {
		return nil, ErrExecution
	}
	if err := s.authorizeCopySpace(ctx, actor); err != nil {
		return nil, err
	}
	b, err := s.copyAssetBinding(ctx, actor, order.Agent, order.Connection)
	if err != nil {
		return nil, err
	}
	b.ID, b.State, b.Revision = s.ids.NewID(), "opening", 1
	request.HostID = b.Resource.ID
	if order.Direction == fileaccess.SpaceToAsset {
		body, e, err := s.openGranted(ctx, actor, conversation, order.SpacePath)
		if err != nil {
			return nil, err
		}
		body.Close()
		request.PersonalSource = &fileaccess.PersonalSnapshot{Version: e.Version, OriginHost: e.OriginHost}
		if e.OriginHost != 0 && e.OriginHost != b.Resource.ID {
			allowed, err := s.access.CanAccessHost(ctx, actor, e.OriginHost)
			if err != nil {
				return nil, err
			}
			if allowed {
				if err := s.db.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1", e.OriginHost).Scan(&request.PersonalSource.OriginName); err != nil {
					return nil, err
				}
			}
		}
		request.Description = "个人空间 → 资产"
	} else {
		request.Description = "资产 → 个人空间"
	}
	return &managedExecution{owner: actor.ID, conversation: conversation, binding: b, touched: time.Now()}, nil
}

func (s *ExecutionService) authorizeCopySpace(ctx context.Context, actor *auth.User) error {
	if s.personalFiles == nil {
		return executionFailure("personal_space_disabled", "个人空间未启用")
	}
	err := s.personalFiles.AuthorizePersonalFile(ctx, actor)
	if errors.Is(err, personalspace.ErrDisabled) {
		return executionFailure("personal_space_disabled", "个人空间未启用")
	}
	return err
}

func (s *ExecutionService) copyAssetBinding(ctx context.Context, actor *auth.User, agent string, connection idgen.ID) (executionBinding, error) {
	var err error
	target := fileaccess.Target{Agent: agent, Connection: connection}
	b := executionBinding{ExecutionSessionView: ExecutionSessionView{Resource: ResourceRef{Kind: "host"}}}
	if target.Agent != "" {
		b.Transport, b.AgentID = "agent", target.Agent
		err = s.db.QueryRowContext(ctx, `SELECT h.id,h.name FROM hosts h JOIN agents a ON a.host_id=h.id WHERE a.id=$1 AND a.revoked_at IS NULL`, target.Agent).Scan(&target.Host, &b.Name)
	} else {
		b.Transport = "ssh"
		err = s.db.QueryRowContext(ctx, `SELECT h.id,h.name FROM hosts h JOIN ssh_connections sc ON sc.host_id=h.id WHERE sc.id=$1`, target.Connection).Scan(&target.Host, &b.Name)
	}
	if err == sql.ErrNoRows {
		return b, authz.ErrDenied
	}
	if err != nil {
		return b, err
	}
	ok, err := s.access.CanPerformHost(ctx, actor, target.Host, target.Action())
	if err != nil || !ok {
		return b, authz.ErrDenied
	}
	b.Resource.ID = target.Host
	if target.Connection > 0 {
		if s.ssh == nil {
			return b, ErrExecution
		}
		b.SSH, err = s.ssh.ExecutionTarget(ctx, actor, target.Host, target.Connection)
		if err != nil {
			return b, err
		}
	}
	return b, nil
}

func (s *ExecutionService) listCopyDirectory(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, raw json.RawMessage) (ExecutionOutcome, error) {
	var out ExecutionOutcome
	d, ok := fileaccess.ParseCopyDirectory(raw)
	if !ok {
		return out, executionFailure("invalid_copy_directory", "目录或文件连接无效")
	}
	if err := s.checkPersonalCall(ctx, actor, conversation, tool, "personal_copy_list"); err != nil {
		return out, err
	}
	if d.Scope == "personal" {
		if err := s.audit.AuditEvent(ctx, actor.Username, "personal_space.ai.directory_list", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "requested", d.Path)); err != nil {
			return out, err
		}
		return s.listGranted(ctx, actor, conversation, d)
	}
	target := fileaccess.Target{Agent: d.Agent, Connection: d.Connection}
	if d.Scope == "asset" {
		b, err := s.copyAssetBinding(ctx, actor, d.Agent, d.Connection)
		if err != nil {
			return out, err
		}
		target.Host = b.Resource.ID
		target = target.BindSSH(b.SSH.Fingerprint)
		out.Refs = []ResourceRef{b.Resource}
	}
	var err error
	out.Data, err = s.personalFiles.ListCopyDirectory(ctx, actor, token, target, d)
	return out, err
}

func (s *ExecutionService) grantPublished(ctx context.Context, actor *auth.User, conversation idgen.ID, name, version string) error {
	if version == "" {
		return ErrOutcomeUnknown
	}
	// Record the exact published file and just the directories needed to reach it.
	items := []PersonalSelection{{Path: name, Version: version}}
	for dir := path.Dir(name); dir != "/"; dir = path.Dir(dir) {
		entries, err := s.personalFiles.PersonalDirectory(ctx, actor, path.Dir(dir))
		if err != nil {
			return err
		}
		found := false
		for _, e := range entries {
			if e.Name == path.Base(dir) && e.Directory && e.Version != "" {
				items = append(items, PersonalSelection{Path: dir, Version: e.Version, Directory: true})
				found = true
				break
			}
		}
		if !found {
			return ErrOutcomeUnknown
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, g := range items {
		if _, err := tx.ExecContext(ctx, savePersonalGrant, conversation, g.Path, g.Version, g.Directory); err != nil {
			return err
		}
	}
	return tx.Commit()
}
