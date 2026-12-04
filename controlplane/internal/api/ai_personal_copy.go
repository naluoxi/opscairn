package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func (s *Server) AuthorizePersonalFile(ctx context.Context, actor *auth.User) error {
	if actor == nil {
		return authz.ErrDenied
	}
	if !s.personalSpace.Enabled() {
		return personalspace.ErrDisabled
	}
	return s.personalSpace.Authorize(ctx, actor, actor.ID)
}

// CopyPersonalFile uses the same Owner and asset file channels, quota,
// connection leases, admission slots, and no-replace publication as the UI.
func (s *Server) CopyPersonalFile(ctx context.Context, actor *auth.User, token string, operation idgen.ID, target fileaccess.Target, order fileaccess.PersonalCopy, snapshot *fileaccess.PersonalSnapshot) (fileaccess.CopyReceipt, error) {
	fail := func(err error) (fileaccess.CopyReceipt, error) {
		message, code := endpointCopyError(err)
		unknown := errors.Is(err, fileaccess.ErrResultAudit) || errors.Is(err, fileaccess.ErrUnconfirmed)
		switch {
		case unknown:
			code, message = "outcome_unknown", "结果未知，请核实目标文件"
		case errors.Is(err, sshaccess.ErrTargetChanged):
			code, message = "connection_changed", sshaccess.ErrTargetChanged.Error()
		case errors.Is(err, fileaccess.ErrNameExists):
			code = "destination_exists"
		case errors.Is(err, errCopySkip):
			code, message = "regular_file_required", "只支持复制单个普通文件"
		case code == "":
			code = "file_copy_failed"
		}
		return fileaccess.CopyReceipt{Code: code, Message: message, Unknown: unknown}, err
	}
	pair, err := (spaceAssetCopy{Direction: order.Direction, SpacePath: order.SpacePath, AssetPath: order.AssetPath}).endpoints(target)
	if err != nil || order.Agent != target.Agent || order.Connection != target.Connection {
		return fail(fileaccess.ErrInvalid)
	}
	if err := s.AuthorizePersonalFile(ctx, actor); err != nil {
		return fail(personalCopyFailure(err))
	}
	manager, ok := s.authz.(*authz.Service)
	if !ok {
		return fail(authz.ErrDenied)
	}
	task := ctx
	ctx, cancel, cleanupSFTP := transferLeaseContext(task, pair.Destination)
	defer cancel()
	ctx, release, err := beginPersonalCopyTarget(ctx, manager, actor, target, token)
	if err != nil {
		return fail(err)
	}
	defer release()
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		return fileaccess.CopyReceipt{Code: "transfer_busy", Message: "文件传输并发已满"}, errTransferBusy
	}
	if order.Direction == fileaccess.SpaceToAsset && (snapshot == nil || snapshot.Version == "") {
		return fail(authz.ErrDenied)
	}
	transfer := s.newEndpointTransfer(actor, fmt.Sprint(operation))
	transfer.expectedPersonal = snapshot
	ctx, _, finish := transfer.copyContext(task, ctx, cancel, cleanupSFTP)
	defer finish()
	asset := pair.Source
	if asset.Kind != "asset" {
		asset = pair.Destination
	}
	check, err := transfer.open(ctx, asset, "list", "")
	if err != nil {
		return fail(err)
	}
	err = check.Finish("list", asset.Path, check.CheckCopyDirectory(path.Dir(asset.Path)))
	check.Close()
	if err != nil {
		return fail(err)
	}
	directory, size, err := transfer.inspect(ctx, pair.Source)
	if err != nil {
		return fail(err)
	}
	if directory {
		return fileaccess.CopyReceipt{Code: "regular_file_required", Message: "只支持复制单个普通文件"}, fileaccess.ErrInvalid
	}
	if size < 0 || size > fileaccess.MaxSize {
		return fail(errCopySize)
	}
	if err := transfer.copy(ctx, pair.Source, pair.Destination, size); err != nil {
		return fail(err)
	}
	if order.Direction == fileaccess.AssetToSpace && (transfer.publishedPersonal.Version == "" || transfer.publishedPersonal.OriginHost != target.Host) {
		return fail(fileaccess.ErrUnconfirmed)
	}
	return fileaccess.CopyReceipt{PublishedVersion: transfer.publishedPersonal.Version, Bytes: size}, nil
}

var errTransferBusy = errors.New("文件传输并发已满")

// ListCopyDirectory uses the same Owner account or the selected file channel.
// Only direct ordinary files and directories are exposed. The provider never
// receives a credential, file body, or recursive traversal.
func (s *Server) ListCopyDirectory(ctx context.Context, actor *auth.User, token string, target fileaccess.Target, d fileaccess.CopyDirectory) (json.RawMessage, error) {
	if err := s.AuthorizePersonalFile(ctx, actor); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type entry struct {
		Name      string    `json:"name"`
		Directory bool      `json:"directory"`
		Modified  time.Time `json:"modified"`
	}
	entries := []entry{}
	truncated := false
	if d.Scope == "asset" && target.Host > 0 && d.Agent == target.Agent && d.Connection == target.Connection {
		manager, ok := s.authz.(*authz.Service)
		if !ok {
			return nil, authz.ErrDenied
		}
		lease, release, err := beginPersonalCopyTarget(ctx, manager, actor, target, token)
		if err != nil {
			return nil, err
		}
		defer release()
		service := fileaccess.Service{Inventory: s.inventory, Hub: s.hub, SSH: s.ssh, Authz: s.authz, Audit: s.auth}
		channel, err := service.Open(lease, actor, target, "list", d.Path)
		if err != nil {
			return nil, err
		}
		defer channel.Close()
		if err := channel.CheckCopyDirectory(d.Path); err != nil {
			return nil, channel.Finish("list", d.Path, err)
		}
		items, err := channel.List(d.Path)
		if err = channel.Finish("list", d.Path, err); err != nil {
			return nil, err
		}
		truncated = items.Truncated
		for _, f := range items.Entries {
			if !f.Symlink && (f.Directory || strings.HasPrefix(f.Mode, "-")) {
				entries = append(entries, entry{f.Name, f.Directory, f.Modified})
			}
		}
	} else {
		return nil, authz.ErrDenied
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	start := min(d.Offset, len(entries))
	end := min(start+50, len(entries))
	result := map[string]any{"entries": entries[start:end], "truncated": truncated}
	if end < len(entries) && end <= fileaccess.MaxEntries {
		result["next_offset"] = end
	} else if end < len(entries) {
		result["truncated"] = true
	}
	return json.Marshal(result)
}

func (s *Server) PersonalDirectory(ctx context.Context, actor *auth.User, path string) ([]personalspace.Entry, error) {
	return s.personalSpace.List(ctx, actor, path)
}
func (s *Server) OpenPersonalVersion(ctx context.Context, actor *auth.User, path, version string) (io.ReadCloser, personalspace.Entry, error) {
	return s.personalSpace.DownloadVersion(ctx, actor, path, version)
}

func beginPersonalCopyTarget(ctx context.Context, manager *authz.Service, actor *auth.User, target fileaccess.Target, token string) (context.Context, func(), error) {
	start := func(context.Context) error { return nil }
	if target.Connection != 0 {
		return manager.BeginSSHSession(ctx, actor, target.Host, target.Connection, token, start)
	}
	return manager.BeginSession(ctx, actor, target.Host, target.Action(), token, start)
}
