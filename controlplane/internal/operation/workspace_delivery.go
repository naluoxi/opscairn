package operation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type workspacePublisher interface {
	PublishWorkspaceFile(context.Context, *auth.User, string, []byte) error
}

var unsafeAttachmentName = regexp.MustCompile(`[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\\/]`)
var attachmentExtension = regexp.MustCompile(`\.[a-zA-Z0-9]{1,16}$`)

// A valid workspace path can include formatting characters, e.g. the joiner
// in a composite emoji. Keep the file downloadable without displaying them.
func workspaceAttachmentName(name string, id idgen.ID) string {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || unsafeAttachmentName.MatchString(name) {
		return fmt.Sprintf("workspace-%d%s", id, attachmentExtension.FindString(name))
	}
	return name
}

func (s *ExecutionService) importData(ctx context.Context, owner executionOwner, r ExecutionRequest) ([]byte, error) {
	if r.AttachmentID > 0 {
		_, data, err := s.attachment(ctx, owner.actor.ID, owner.conversation, r.AttachmentID, true)
		return data, err
	}
	if r.PersonalSource == nil || s.authorizeCopySpace(ctx, owner.actor) != nil {
		return nil, authz.ErrDenied
	}
	body, e, err := s.openGranted(ctx, owner.actor, owner.conversation, r.SpacePath)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if e.Version != r.PersonalSource.Version || e.OriginHost != r.PersonalSource.OriginHost {
		return nil, authz.ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(body, workspace.MaxFileBytes+1))
	if err != nil || len(data) > workspace.MaxFileBytes || len(data) != int(e.Size) {
		clear(data)
		return nil, executionFailure("workspace_file_too_large", "请选择不超过 2 MiB 的普通文件")
	}
	return data, nil
}

func (s *ExecutionService) attachment(ctx context.Context, user, conversation, id idgen.ID, allowImage bool) (string, []byte, error) {
	var name string
	var encrypted []byte
	aad := fmt.Sprintf("ai-workspace-file:%d", id)
	err := s.db.QueryRowContext(ctx, `SELECT f.name,f.encrypted_data FROM ai_workspace_files f
 JOIN ai_conversations c ON c.id=f.conversation_id
 WHERE c.user_id=$1 AND c.id=$2 AND f.id=$3`, user, conversation, id).Scan(&name, &encrypted)
	if errors.Is(err, sql.ErrNoRows) && allowImage {
		aad = fmt.Sprintf("ai-image:%d", id)
		err = s.db.QueryRowContext(ctx, `SELECT i.encrypted_data FROM ai_images i
 JOIN ai_turns t ON t.id=i.turn_id JOIN ai_conversations c ON c.id=t.conversation_id
 WHERE c.user_id=$1 AND t.user_id=$1 AND c.id=$2 AND i.id=$3 AND t.source='user'`, user, conversation, id).Scan(&encrypted)
	}
	if err != nil {
		return "", nil, authz.ErrNotFound
	}
	data, err := s.vault.Open(aad, encrypted)
	if err != nil {
		return "", nil, err
	}
	if len(data) > workspace.MaxFileBytes {
		clear(data)
		return "", nil, executionFailure("workspace_file_too_large", "附件超过 2 MiB")
	}
	return name, data, nil
}

func (s *ExecutionService) WorkspaceDownload(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (string, []byte, error) {
	if err := s.identity(ctx, actor, token); err != nil {
		return "", nil, err
	}
	name, data, err := s.attachment(ctx, actor.ID, conversation, id, false)
	if err != nil {
		return "", nil, err
	}
	if err = s.audit.AuditEvent(ctx, actor.Username, "ai.workspace.download", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("conversation=%d", conversation))); err != nil {
		clear(data)
		return "", nil, err
	}
	// Older chat attachments may still have the original name stored.
	return workspaceAttachmentName(name, id), data, nil
}

func (s *ExecutionService) exportData(ctx context.Context, owner executionOwner, r ExecutionRequest, data []byte) (any, bool, error) {
	if len(data) > workspace.MaxFileBytes {
		return nil, false, executionFailure("workspace_file_too_large", "文件超过 2 MiB")
	}
	out := map[string]any{"path": r.Path, "bytes": len(data)}
	if r.SpacePath != "" {
		publisher, ok := s.personalFiles.(workspacePublisher)
		if !ok || s.authorizeCopySpace(ctx, owner.actor) != nil {
			return nil, false, authz.ErrDenied
		}
		if err := publisher.PublishWorkspaceFile(ctx, owner.actor, r.SpacePath, data); err != nil {
			switch spaceowner.Code(err) {
			case "exists", "conflict":
				return nil, false, executionFailure("destination_exists", "同名文件已存在")
			case "no_space":
				return nil, false, executionFailure("no_space", "个人空间或存储卷容量不足")
			}
			return nil, errors.Is(err, ErrOutcomeUnknown), err
		}
		out["space_path"] = r.SpacePath
		return out, false, nil
	}

	// Match chat image storage and delivery, with an additional aggregate
	// quota. Lock the owner to serialize concurrent exports across chats.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	var enabled bool
	if err = tx.QueryRowContext(ctx, `SELECT u.enabled FROM users u JOIN ai_conversations c ON u.id=c.user_id
 WHERE u.id=$1 AND c.id=$2 AND NOT c.archived FOR UPDATE OF u`, owner.actor.ID, owner.conversation).Scan(&enabled); err != nil || !enabled {
		return nil, false, authz.ErrDenied
	}
	var count, used int64
	if err = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(f.size_bytes),0) FROM ai_workspace_files f
 JOIN ai_conversations c ON c.id=f.conversation_id WHERE c.user_id=$1`, owner.actor.ID).Scan(&count, &used); err != nil {
		return nil, false, err
	}
	if count >= 256 || used+int64(len(data)) > 32<<20 {
		return nil, false, executionFailure("workspace_attachment_limit", "聊天附件已达限额，请导出到个人空间")
	}
	id := s.ids.NewID()
	name := workspaceAttachmentName(path.Base(r.Path), id)
	cipher := s.vault.Seal(fmt.Sprintf("ai-workspace-file:%d", id), data)
	if _, err = tx.ExecContext(ctx, `INSERT INTO ai_workspace_files(id,conversation_id,name,size_bytes,encrypted_data) VALUES($1,$2,$3,$4,$5)`, id, owner.conversation, name, len(data), cipher); err != nil {
		return nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, true, ErrOutcomeUnknown
	}
	out["attachment"] = map[string]any{"id": id, "name": name}
	return out, false, nil
}
