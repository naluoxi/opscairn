package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
)

// A personal endpoint always denotes the authenticated user's space.
type fileEndpoint struct {
	Kind   string            `json:"kind"`
	Path   string            `json:"path"`
	Target fileaccess.Target `json:"target,omitempty"`
}
type endpointCopy struct {
	Source      fileEndpoint `json:"source"`
	Destination fileEndpoint `json:"destination"`
}
type copyItem struct {
	relative  string
	directory bool
	size      int64
}

var errCopySkip = errors.New("跳过链接或特殊文件")

type copyValidationError string

func (e copyValidationError) Error() string { return string(e) }

type personalCopyError struct{ error }

func (e personalCopyError) Unwrap() error { return e.error }

func personalCopyFailure(err error) error {
	if err == nil {
		return nil
	}
	return personalCopyError{err}
}

type copyFailure struct {
	completed int
	total     int
	filename  string
	cause     error
}

func (e *copyFailure) Error() string { return e.cause.Error() }
func (e *copyFailure) Unwrap() error { return e.cause }

func endpointCopyError(err error) (string, string) {
	var personal personalCopyError
	var validation copyValidationError
	var failure *copyFailure
	_, message, code := fileErrorDetail(err)
	if errors.As(err, &personal) {
		_, message, code = personalErrorDetail(personal.error)
	}
	if errors.As(err, &validation) || errors.Is(err, errCopySize) {
		message = err.Error()
	}
	if errors.As(err, &failure) {
		message = fmt.Sprintf("已完成 %d/%d 项，%s：%s", failure.completed, failure.total, failure.filename, message)
	}
	return message, code
}

type endpointTransfer struct {
	expectedPersonal  *fileaccess.PersonalSnapshot
	publishedPersonal personalspace.Entry
	server            *Server
	actor             *auth.User
	service           *fileaccess.Service
	id                string
	progress          *copyProgress
	planned           int
	cleanupCtx        context.Context
	warningsMu        sync.Mutex
	warnings          []string
}

func (s *Server) newEndpointTransfer(actor *auth.User, id string) *endpointTransfer {
	service := &fileaccess.Service{Inventory: s.inventory, Hub: s.hub, SSH: s.ssh, Authz: s.authz, Audit: s.auth}
	return &endpointTransfer{server: s, actor: actor, service: service, id: id, progress: &copyProgress{}}
}

func validEndpoint(e fileEndpoint) bool {
	if !validCopyPath(e.Path) {
		return false
	}
	if e.Kind == "personal" {
		return e.Target.Host == 0 && e.Target.Agent == "" && e.Target.Connection == 0 && !strings.ContainsRune(e.Path, ':')
	}
	return e.Kind == "asset" && e.Target.Host > 0 && e.Target.Connection >= 0 && (e.Target.Agent != "") != (e.Target.Connection > 0)
}

func (t *endpointTransfer) open(ctx context.Context, e fileEndpoint, operation, other string) (*fileaccess.Session, error) {
	if t.cleanupCtx != nil && (operation == fileaccess.SpaceToAsset || operation == fileaccess.AssetCopyWrite) {
		ctx = t.cleanupCtx
	}
	if operation == fileaccess.SpaceToAsset || operation == fileaccess.AssetCopyWrite {
		return t.service.Open(ctx, t.actor, e.Target.WithTransfer(e.Path, t.id), operation, other)
	}
	return t.service.Open(ctx, t.actor, e.Target.WithTransfer(other, t.id), operation, e.Path)
}

func (t *endpointTransfer) inspect(ctx context.Context, e fileEndpoint) (bool, int64, error) {
	if e.Kind == "personal" {
		entries, err := t.server.personalSpace.List(ctx, t.actor, path.Dir(e.Path))
		if err != nil {
			return false, 0, personalCopyFailure(err)
		}
		for _, entry := range entries {
			if entry.Name == path.Base(e.Path) {
				return entry.Directory, int64(entry.Size), nil
			}
		}
		return false, 0, personalCopyFailure(spaceowner.ErrNotFound)
	}
	session, err := t.open(ctx, e, "list", "")
	if err != nil {
		return false, 0, err
	}
	defer session.Close()
	info, err := session.Client.Lstat(e.Path)
	if err == nil && !info.IsDir() && !fileaccess.IsRegular(info) {
		err = errCopySkip
	}
	err = session.Finish("list", e.Path, err)
	if err != nil {
		return false, 0, err
	}
	return info.IsDir(), info.Size(), nil
}

func (t *endpointTransfer) list(ctx context.Context, e fileEndpoint) ([]copyItem, error) {
	if e.Kind == "personal" {
		entries, err := t.server.personalSpace.List(ctx, t.actor, e.Path)
		if err != nil {
			return nil, personalCopyFailure(err)
		}
		items := make([]copyItem, 0, len(entries))
		for _, entry := range entries {
			items = append(items, copyItem{relative: entry.Name, directory: entry.Directory, size: int64(entry.Size)})
		}
		return items, nil
	}
	session, err := t.open(ctx, e, "list", "")
	if err != nil {
		return nil, err
	}
	defer session.Close()
	listing, err := session.List(e.Path)
	if err == nil && listing.Truncated {
		err = copyValidationError("目录项过多，无法完整复制")
	}
	var items []copyItem
	if err == nil {
		for _, entry := range listing.Entries {
			if entry.Symlink || (!entry.Directory && !strings.HasPrefix(entry.Mode, "-")) {
				t.warningsMu.Lock()
				if len(t.warnings) >= fileaccess.MaxEntries {
					t.warningsMu.Unlock()
					err = copyValidationError("跳过条目超过 10000 项")
					break
				}
				t.warnings = append(t.warnings, path.Join(e.Path, entry.Name))
				t.warningsMu.Unlock()
				continue
			}
			items = append(items, copyItem{relative: entry.Name, directory: entry.Directory, size: int64(entry.Size)})
		}
	}
	return items, session.Finish("list", e.Path, err)
}

func endpointAt(e fileEndpoint, relative string) fileEndpoint {
	e.Path = path.Join(e.Path, relative)
	return e
}

// Enumerate before writing. Report omitted links and special files, and reject
// truncation or unsafe names rather than silently losing ordinary entries.
func (t *endpointTransfer) plan(ctx context.Context, source fileEndpoint) ([]copyItem, error) {
	directory, size, err := t.inspect(ctx, source)
	if errors.Is(err, errCopySkip) {
		t.warningsMu.Lock()
		t.warnings = append(t.warnings, source.Path)
		t.warningsMu.Unlock()
		t.progress.total.Store(0)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	items := []copyItem{{directory: directory, size: size}}
	var total int64
	for i := 0; i < len(items); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := items[i]
		if strings.Count(item.relative, "/") >= 63 {
			return nil, copyValidationError("目录层级超过 64 层")
		}
		if !item.directory {
			if item.size < 0 || item.size > fileaccess.MaxSize {
				return nil, errCopySize
			}
			total += item.size
			if total > 10*fileaccess.MaxSize {
				return nil, copyValidationError("单次目录复制最大支持 10 GiB")
			}
			continue
		}
		children, err := t.list(ctx, endpointAt(source, item.relative))
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if !fileaccess.ValidName(child.relative) {
				return nil, fileaccess.ErrInvalid
			}
			child.relative = path.Join(item.relative, child.relative)
			items = append(items, child)
			if len(items) > fileaccess.MaxEntries {
				return nil, copyValidationError("单次复制最多支持 10000 个文件和目录")
			}
		}
	}
	t.progress.total.Store(total)
	return items, nil
}

func (t *endpointTransfer) mkdir(ctx context.Context, e fileEndpoint) error {
	if e.Kind == "personal" {
		return personalCopyFailure(t.server.personalSpace.Mkdir(ctx, t.actor, e.Path))
	}
	session, err := t.open(ctx, e, "mkdir", "")
	if err != nil {
		return err
	}
	defer session.Close()
	return session.Finish("mkdir", e.Path, session.Mkdir(e.Path))
}

func (t *endpointTransfer) copy(ctx context.Context, source, destination fileEndpoint, expected int64) (err error) {
	var body io.ReadCloser
	origin := source.Target.Host
	var sourceSession *fileaccess.Session
	var size int64
	if source.Kind == "personal" {
		var entrySize int64
		version := ""
		if t.expectedPersonal != nil {
			version = t.expectedPersonal.Version
		}
		stream, entry, downloadErr := t.server.personalSpace.DownloadVersion(ctx, t.actor, source.Path, version)
		body, err, entrySize = stream, personalCopyFailure(downloadErr), int64(entry.Size)
		size = entrySize
		origin = entry.OriginHost
		if err == nil && t.expectedPersonal != nil && (entry.Version != t.expectedPersonal.Version || entry.OriginHost != t.expectedPersonal.OriginHost) {
			body.Close()
			return fileaccess.ErrChanged
		}
	} else {
		operation := fileaccess.AssetToSpace
		if destination.Kind == "asset" {
			operation = fileaccess.AssetCopyRead
		}
		sourceSession, err = t.open(ctx, source, operation, destination.Path)
		if err != nil {
			return err
		}
		defer sourceSession.Close()
		defer func() { err = sourceSession.Finish(operation, source.Path, err) }()
		var info os.FileInfo
		body, info, err = sourceSession.CopySource(source.Path)
		if err == nil {
			size = info.Size()
		}
	}
	if err != nil {
		return err
	}
	defer body.Close()
	if size != expected {
		return fileaccess.ErrChanged
	}
	reader := &copyReader{ctx: ctx, source: body, progress: t.progress, remaining: size}
	if size == 0 {
		if err := reader.end(); err != nil {
			return err
		}
	}
	if destination.Kind == "personal" {
		entry, uploadErr := t.server.personalSpace.UploadFromAsset(ctx, t.actor, destination.Path, false, size, reader, origin)
		t.publishedPersonal = entry
		err = uploadErr
		if err == nil && int64(entry.Size) != size {
			return fileaccess.ErrUnconfirmed
		}
		if err != nil && spaceowner.Code(err) == "unavailable" {
			return fileaccess.ErrUnconfirmed
		}
		return personalCopyFailure(err)
	}
	operation := fileaccess.SpaceToAsset
	if source.Kind == "asset" {
		operation = fileaccess.AssetCopyWrite
	}
	session, err := t.open(ctx, destination, operation, source.Path)
	if err != nil {
		return err
	}
	defer session.Close()
	_, err = session.CopyInto(ctx, destination.Path, reader, size)
	if errors.Is(err, fileaccess.ErrExists) {
		err = fileaccess.ErrNameExists
	}
	return session.Finish(operation, source.Path, err)
}

// A transfer can contain many reads and writes, including personal-space
// entries which do not open file channels. Its outcome belongs to the entire
// transfer, not to whichever channel happens to finish last.
func (t *endpointTransfer) run(ctx context.Context, req endpointCopy) error {
	detail := auth.AuditDetail{
		ActorType: "user", ActorID: t.actor.ID, Outcome: "requested",
		OperationID: "transfer:" + t.id, SessionID: t.id,
		Path: req.Source.Path, DestinationPath: req.Destination.Path,
	}
	if req.Source.Kind == "asset" {
		name, err := t.server.inventory.HostName(ctx, req.Source.Target.Host)
		if err != nil {
			return err
		}
		detail.ResourceType, detail.HostID, detail.ResourceName = "asset", req.Source.Target.Host, name
	} else {
		detail.ResourceType, detail.ResourceName, detail.ResourceContext = "user", t.actor.Username, "个人空间"
	}
	if err := t.server.auth.AuditEvent(ctx, t.actor.Username, "files.transfer.requested", t.id, detail); err != nil {
		return err
	}

	err := t.copyAll(ctx, req)
	detail.Outcome = "succeeded"
	completed := t.planned
	if err != nil {
		detail.Outcome = "failed"
		completed = 0
		var failure *copyFailure
		if errors.As(err, &failure) {
			completed = failure.completed
		}
		if errors.Is(err, fileaccess.ErrUnconfirmed) || errors.Is(err, fileaccess.ErrResultAudit) {
			detail.Outcome = "unknown"
		} else if completed > 0 {
			detail.ChangeKind = "partial"
		}
	} else if len(t.warnings) > 0 {
		detail.ChangeKind = "skipped"
	}
	detail.Context = fmt.Sprintf("completed=%d total=%d skipped=%d", completed, t.planned, len(t.warnings))
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if auditErr := t.server.auth.AuditEvent(auditCtx, t.actor.Username, "files.transfer.result", t.id, detail); auditErr != nil {
		return fileaccess.ErrResultAudit
	}
	return err
}

func (t *endpointTransfer) copyAll(ctx context.Context, req endpointCopy) error {
	if req.Source.Kind == "personal" && req.Destination.Kind == "personal" && (req.Destination.Path == req.Source.Path || strings.HasPrefix(req.Destination.Path, req.Source.Path+"/")) {
		return copyValidationError("不能复制到源目录自身或其子目录")
	}
	items, err := t.plan(ctx, req.Source)
	if err != nil {
		return err
	}
	t.planned = len(items)
	if len(items) == 0 {
		return nil
	}
	// Resolve the destination parent on the same asset before any mutation. This
	// also detects aliases through symlinks when copying into the source tree.
	if req.Source.Kind == "asset" && req.Destination.Kind == "asset" && req.Source.Target.Host == req.Destination.Target.Host {
		sourceSession, err := t.open(ctx, req.Source, "list", "")
		if err != nil {
			return err
		}
		sourcePath, readErr := sourceSession.Client.RealPath(req.Source.Path)
		readErr = sourceSession.Finish("list", req.Source.Path, readErr)
		sourceSession.Close()
		if readErr != nil {
			return readErr
		}
		destinationSession, err := t.open(ctx, req.Destination, "list", "")
		if err != nil {
			return err
		}
		parent, readErr := destinationSession.Client.RealPath(path.Dir(req.Destination.Path))
		readErr = destinationSession.Finish("list", req.Destination.Path, readErr)
		destinationSession.Close()
		if readErr != nil {
			return readErr
		}
		destinationPath := path.Join(parent, path.Base(req.Destination.Path))
		if destinationPath == sourcePath || strings.HasPrefix(destinationPath, sourcePath+"/") {
			return copyValidationError("不能复制到源目录自身或其子目录")
		}
	}
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return &copyFailure{completed: i, total: len(items), filename: item.relative, cause: err}
		}
		source, destination := endpointAt(req.Source, item.relative), endpointAt(req.Destination, item.relative)
		if item.directory {
			err = t.mkdir(ctx, destination)
		} else {
			err = t.copy(ctx, source, destination, item.size)
		}
		if err != nil {
			return &copyFailure{completed: i, total: len(items), filename: destination.Path, cause: err}
		}
	}
	return nil
}

func (s *Server) handleEndpointTransfer(c *gin.Context) {
	var req endpointCopy
	if c.ShouldBindJSON(&req) != nil || !validEndpoint(req.Source) || !validEndpoint(req.Destination) {
		fileError(c, fileaccess.ErrInvalid)
		return
	}
	s.serveEndpointTransfer(c, req)
}

// A cancelled SFTP writer may briefly retain its authorized channel to remove
// the unpublished staging file. The copy itself stops immediately. Revoking
// the lease closes the channel even during cleanup.
func transferLeaseContext(task context.Context, destination fileEndpoint) (context.Context, context.CancelFunc, bool) {
	cleanupSFTP := destination.Kind == "asset" && destination.Target.Connection > 0
	if cleanupSFTP {
		task = context.WithoutCancel(task)
	}
	lease, cancel := context.WithTimeout(task, 30*time.Minute)
	return lease, cancel, cleanupSFTP
}

func (t *endpointTransfer) copyContext(task, lease context.Context, cancelLease context.CancelFunc, cleanupSFTP bool) (context.Context, func(), func()) {
	ctx, cancel := context.WithCancel(lease)
	interrupt := func() {
		cancel()
		if cleanupSFTP {
			time.AfterFunc(5*time.Second, cancelLease)
		} else {
			cancelLease()
		}
	}
	if cleanupSFTP {
		t.cleanupCtx = lease
	}
	stop := context.AfterFunc(task, interrupt)
	if task.Err() != nil {
		cancel()
	}
	return ctx, interrupt, func() { stop(); cancel() }
}

func (s *Server) serveEndpointTransfer(c *gin.Context, req endpointCopy) {
	actor := actorFrom(c)
	requestCtx := c.Request.Context()
	ctx, cancel, cleanupSFTP := transferLeaseContext(requestCtx, req.Destination)
	defer cancel()
	for _, endpoint := range []fileEndpoint{req.Source, req.Destination} {
		if endpoint.Kind == "personal" {
			if !s.personalReady(c) {
				return
			}
			if err := s.personalSpace.Authorize(ctx, actor, actor.ID); err != nil {
				personalError(c, err)
				return
			}
		} else {
			lease, release, err := s.beginTargetSession(ctx, c, endpoint.Target.Host, endpoint.Target.Action(), endpoint.Target.Connection, func(context.Context) error { return nil })
			if err != nil {
				fileError(c, err)
				return
			}
			defer release()
			ctx = lease
		}
	}
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "文件传输并发已满"})
		return
	}
	transfer := s.newEndpointTransfer(actor, uuid.NewString())
	copyCtx, interrupt, finish := transfer.copyContext(requestCtx, ctx, cancel, cleanupSFTP)
	defer finish()
	transfer.progress.total.Store(-1)
	c.Header("Content-Type", "application/x-ndjson")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	writer := http.NewResponseController(c.Writer)
	encoder := json.NewEncoder(c.Writer)
	send := func(event copyEvent) error {
		_ = writer.SetWriteDeadline(time.Now().Add(5 * time.Second))
		defer writer.SetWriteDeadline(time.Time{})
		if err := encoder.Encode(event); err != nil {
			return err
		}
		return writer.Flush()
	}
	done := make(chan error, 1)
	go func() { done <- transfer.run(copyCtx, req) }()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	ticks := ticker.C
	for {
		select {
		case err := <-done:
			event := copyEvent{State: "completed", Loaded: transfer.progress.loaded.Load(), Total: transfer.progress.total.Load()}
			if err != nil {
				event.State = "failed"
				event.Error, event.Code = endpointCopyError(err)
				if errors.Is(err, fileaccess.ErrUnconfirmed) || errors.Is(err, fileaccess.ErrResultAudit) {
					event.State, event.Code = "unknown", "outcome_unknown"
				}
			}
			transfer.warningsMu.Lock()
			event.Skipped = append([]string(nil), transfer.warnings...)
			transfer.warningsMu.Unlock()
			if ticks != nil {
				_ = send(event)
			}
			return
		case <-ticks:
			if err := send(copyEvent{State: "copying", Loaded: transfer.progress.loaded.Load(), Total: transfer.progress.total.Load()}); err != nil {
				interrupt()
				ticks = nil
			}
		}
	}
}
