package operation

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

type assetFileChannel interface {
	WithAssetFile(context.Context, *auth.User, string, idgen.ID, fileaccess.Target, string, bool, func(context.Context, *fileaccess.Session) error) error
}

func IsAssetTransfer(action string) bool {
	return action == "asset_import_file" || action == "asset_export_file"
}

func assetTransferRequest(action string, raw []byte, mode Mode) (ExecutionRequest, error) {
	var r ExecutionRequest
	fields, ok := executionFields(raw, []string{"agent_id", "connection_id", "path", "library_id", "description", "reason"})
	if !ok || json.Unmarshal(raw, &r) != nil || fields["connection_id"] == fields["agent_id"] ||
		!fileaccess.ValidAssetFile(r.Path, r.AgentID, r.ConnectionID) ||
		(action == "asset_import_file") != fields["library_id"] || fields["library_id"] && r.LibraryID <= 0 ||
		utf8.RuneCountInString(r.Description) > 256 || utf8.RuneCountInString(r.Reason) > 1024 {
		return ExecutionRequest{}, executionFailure("invalid_execution_arguments", "请指定一个资产连接和以 / 开头的绝对文件路径（Windows 示例 /C:/data/file.txt），导入时需提供当前会话的文件 ID")
	}
	if strings.TrimSpace(r.Description) == "" || mode != FullAccess && strings.TrimSpace(r.Reason) == "" {
		return ExecutionRequest{}, executionFailure("execution_intent_required", "请提供操作目的与执行原因")
	}
	return r, nil
}

func (s *ExecutionService) assetTransferSession(ctx context.Context, owner executionOwner, tool idgen.ID, action string, raw []byte, r *ExecutionRequest) (*managedExecution, error) {
	if s.library == nil {
		return nil, ErrExecution
	}
	if err := s.verifyInteractiveCall(ctx, owner, tool, action, raw); err != nil {
		return nil, err
	}
	b, err := s.copyAssetBinding(ctx, owner.actor, r.AgentID, r.ConnectionID)
	if err != nil {
		return nil, err
	}
	b.ID, b.State, b.Revision = s.ids.NewID(), "opening", 1
	r.HostID = b.Resource.ID
	if action == "asset_import_file" {
		file, err := s.library.Stat(ctx, owner.actor.ID, owner.conversation, r.LibraryID)
		if err != nil {
			return nil, err
		}
		r.LibraryName, r.LibraryOriginHost = file.Name, file.OriginHost
	}
	return &managedExecution{binding: b, owner: owner.actor.ID, login: owner.login(), conversation: owner.conversation, touched: time.Now()}, nil
}

func (s *ExecutionService) transferAsset(ctx context.Context, owner executionOwner, operation idgen.ID, b executionBinding, r ExecutionRequest) (any, bool, error) {
	files, ok := s.personalFiles.(assetFileChannel)
	if !ok || s.library == nil {
		return nil, false, ErrExecution
	}
	target := fileaccess.Target{Host: b.Resource.ID, Agent: b.AgentID, Connection: b.SSH.ID}.BindSSH(b.SSH.Fingerprint)
	output := map[string]any{"path": r.Path}
	err := files.WithAssetFile(ctx, owner.actor, owner.token, operation, target, r.Path, r.LibraryID != 0, func(ctx context.Context, session *fileaccess.Session) error {
		if err := s.identity(ctx, owner.actor, owner.token); err != nil {
			return err
		}
		limits, err := s.library.Limits(ctx)
		if err != nil {
			return err
		}
		if r.LibraryID != 0 {
			body, size, err := s.importSource(ctx, owner, r)
			if err != nil {
				return err
			}
			defer body.Close()
			if size > min(limits.MaxBytes, fileaccess.MaxSize) {
				return ailibrary.ErrTooLarge
			}
			count, err := session.CopyInto(ctx, r.Path, body, size)
			if err == nil {
				output["bytes"] = count
			}
			return err
		}
		body, info, err := session.CopySource(r.Path)
		if err != nil {
			return err
		}
		defer body.Close()
		if info.Size() > limits.MaxBytes {
			return ailibrary.ErrTooLarge
		}
		// Give SFTP enough room to pipeline its 32 KiB packets. The library
		// peeks at the header first, which would otherwise serialize small reads
		// over the entire file. Keep the extra byte for size-change detection.
		size := info.Size()
		source := bufio.NewReaderSize(io.LimitReader(body, size+1), int(min(size+1, 2<<20)))
		file, err := s.library.DeliverAsset(ctx, owner.actor.ID, owner.conversation, target.Host, path.Base(r.Path), source, size)
		if errors.Is(err, ailibrary.ErrUnconfirmed) {
			return fileaccess.ErrUnconfirmed
		}
		if err != nil {
			return err
		}
		output["bytes"] = file.Size
		output["attachment"] = map[string]any{"id": file.ID, "name": file.Name}
		output["library_id"] = file.ID
		return nil
	})
	switch {
	case err == nil:
		return output, false, nil
	case errors.Is(err, fileaccess.ErrResultAudit), errors.Is(err, fileaccess.ErrUnconfirmed):
		return nil, true, ErrOutcomeUnknown
	case errors.Is(err, fileaccess.ErrNameExists), errors.Is(err, fileaccess.ErrExists):
		err = executionFailure("destination_exists", "同名文件已存在")
	case errors.Is(err, sshaccess.ErrTargetChanged):
		err = executionFailure("connection_changed", sshaccess.ErrTargetChanged.Error())
	case errors.Is(err, ailibrary.ErrTooLarge):
		err = executionFailure("library_too_large", "文件超过单文件大小限制")
	case errors.Is(err, ailibrary.ErrQuota):
		err = executionFailure("library_quota", "文件库可用空间不足")
	}
	return nil, false, err
}
