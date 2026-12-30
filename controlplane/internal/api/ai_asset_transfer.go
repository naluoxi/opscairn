package api

import (
	"context"
	"fmt"
	"path"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// WithAssetFile lends a single authorized file channel to the execution service.
// Neither personal space nor a Sandbox node is required. The lease covers the
// stream and publication, including SFTP cleanup if the user cancels the task.
func (s *Server) WithAssetFile(task context.Context, actor *auth.User, token string, operation idgen.ID, target fileaccess.Target, filename string, upload bool, use func(context.Context, *fileaccess.Session) error) error {
	manager, ok := s.authz.(*authz.Service)
	if !ok {
		return authz.ErrDenied
	}
	asset := fileEndpoint{Kind: "asset", Path: filename, Target: target}
	if !validEndpoint(asset) {
		return fileaccess.ErrInvalid
	}
	var destination fileEndpoint
	method := "download"
	if upload {
		destination = asset
		method = "upload"
	}
	ctx, cancel, cleanupSFTP := transferLeaseContext(task, destination)
	defer cancel()
	ctx, release, err := beginPersonalCopyTarget(ctx, manager, actor, target, token)
	if err != nil {
		return err
	}
	defer release()
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		return errTransferBusy
	}
	transfer := s.newEndpointTransfer(actor, fmt.Sprint(operation))
	ctx, _, finish := transfer.copyContext(task, ctx, cancel, cleanupSFTP)
	defer finish()

	// Native Agent uploads cannot stat the parent on their write-only channel.
	if upload && target.Agent != "" {
		check, err := transfer.open(ctx, asset, "list", "")
		if err != nil {
			return err
		}
		err = check.Finish("list", filename, check.CheckCopyDirectory(path.Dir(filename)))
		check.Close()
		if err != nil {
			return err
		}
	}
	channelCtx := ctx
	if cleanupSFTP {
		channelCtx = transfer.cleanupCtx
	}
	session, err := transfer.open(channelCtx, asset, method, "")
	if err != nil {
		return err
	}
	defer session.Close()
	if session.Client != nil {
		err = session.CheckCopyDirectory(path.Dir(filename))
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = use(ctx, session)
	}
	return session.Finish(method, filename, err)
}
