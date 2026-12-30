package operation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type workspacePublisher interface {
	PublishWorkspaceFile(context.Context, *auth.User, string, int64, io.Reader) error
}

func (s *ExecutionService) importSource(ctx context.Context, owner executionOwner, r ExecutionRequest) (io.ReadCloser, int64, error) {
	if r.LibraryID > 0 {
		f, body, err := s.library.Open(ctx, owner.actor.ID, owner.conversation, r.LibraryID)
		if err != nil {
			return nil, 0, err
		}
		if f.OriginHost != r.LibraryOriginHost || f.Name != r.LibraryName {
			body.Close()
			return nil, 0, authz.ErrDenied
		}
		return body, f.Size, nil
	}
	if r.PersonalSource == nil || s.authorizeCopySpace(ctx, owner.actor) != nil {
		return nil, 0, authz.ErrDenied
	}
	body, e, err := s.openGranted(ctx, owner.actor, owner.conversation, r.SpacePath)
	if err != nil {
		return nil, 0, err
	}
	if e.Version != r.PersonalSource.Version || e.OriginHost != r.PersonalSource.OriginHost {
		body.Close()
		return nil, 0, authz.ErrDenied
	}
	return body, int64(e.Size), nil
}

// Authenticate the last segment and check the exact size before allowing
// the Connector to atomically publish the destination.
func importChunks(body io.Reader, remaining int64) func(context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data := make([]byte, min(remaining, workspace.TransferChunk))
		if _, err := io.ReadFull(body, data); err != nil {
			return nil, err
		}
		remaining -= int64(len(data))
		if remaining == 0 {
			var extra [1]byte
			if _, err := io.ReadFull(body, extra[:]); err != io.EOF {
				return nil, ailibrary.ErrInvalid
			}
		}
		return data, nil
	}
}

func (s *ExecutionService) WorkspaceDownload(ctx context.Context, actor *auth.User, token string, conversation, id idgen.ID) (ailibrary.File, io.ReadCloser, error) {
	if err := s.identity(ctx, actor, token); err != nil {
		return ailibrary.File{}, nil, err
	}
	if s.library == nil {
		return ailibrary.File{}, nil, authz.ErrNotFound
	}
	file, body, err := s.library.Open(ctx, actor.ID, conversation, id)
	if err != nil {
		return ailibrary.File{}, nil, err
	}
	if err = s.audit.AuditEvent(ctx, actor.Username, "ai.workspace.download", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("conversation=%d", conversation))); err != nil {
		body.Close()
		return ailibrary.File{}, nil, err
	}
	return file, body, nil
}

func (s *ExecutionService) exportData(ctx context.Context, owner executionOwner, r ExecutionRequest, size int64, body io.Reader) (any, bool, error) {
	if err := s.identity(ctx, owner.actor, owner.token); err != nil {
		return nil, false, err
	}
	out := map[string]any{"path": r.Path, "bytes": size}
	if r.SpacePath != "" {
		publisher, ok := s.personalFiles.(workspacePublisher)
		if !ok || s.authorizeCopySpace(ctx, owner.actor) != nil {
			return nil, false, authz.ErrDenied
		}
		if err := publisher.PublishWorkspaceFile(ctx, owner.actor, r.SpacePath, size, body); err != nil {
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
	f, err := s.library.Deliver(ctx, owner.actor.ID, owner.conversation, path.Base(r.Path), body, size)
	switch {
	case errors.Is(err, ailibrary.ErrUnconfirmed):
		return nil, true, ErrOutcomeUnknown
	case errors.Is(err, ailibrary.ErrQuota):
		return nil, false, executionFailure("workspace_attachment_limit", "文件库已达限额，请清理文件或导出到个人空间")
	case errors.Is(err, ailibrary.ErrTooLarge):
		return nil, false, executionFailure("workspace_file_too_large", "文件超过传输上限")
	case err != nil:
		return nil, false, err
	}
	out["library_id"] = f.ID
	out["attachment"] = map[string]any{"id": f.ID, "name": f.Name}
	return out, false, nil
}
