// Package fileaccess provides human workspace file operations. It is not an AI tool.
package fileaccess

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"github.com/pkg/sftp"
)

const MaxSize int64 = 1 << 30
const MaxEntries = 10000

const SpaceToAsset = "space_to_asset"
const AssetToSpace = "asset_to_space"
const AssetCopyRead = "asset_copy_read"
const AssetCopyWrite = "asset_copy_write"

var ErrUnavailable = errors.New("Agent 文件服务不可用")
var ErrTextUnsupported = errors.New("此 Agent 暂不支持文本编辑")

var ErrExists = errors.New("文件已存在，请确认覆盖")

var ErrResultAudit = errors.New("审计记录写入失败，请先刷新查看文件变化")

var ErrNameExists = errors.New("同名文件或目录已存在")
var ErrInvalid = errors.New("路径无效或目标不是普通文件")

type Target struct {
	Host                 idgen.ID `json:"host_id"`
	Connection           idgen.ID `json:"connection_id,omitempty"`
	Agent                string   `json:"agent_id,omitempty"`
	sshFingerprint       string
	requestedMode        string
	requestedDestination string
	transferID           string
	auditDetail          auth.AuditDetail
}

// BindSSH pins the connection configuration used for an approved transfer.
func (t Target) BindSSH(fingerprint string) Target {
	t.sshFingerprint = fingerprint
	return t
}

// WithChange receives validated, non-secret mutation facts from the HTTP layer.
func (t Target) WithChange(destination, mode string) Target {
	t.requestedDestination, t.requestedMode = destination, mode
	return t
}

func (t Target) WithTransfer(destination, transferID string) Target {
	t.requestedDestination, t.transferID = destination, transferID
	return t
}

func (t Target) Action() authz.Action {
	if t.Connection != 0 {
		return authz.SSHTerminal
	}
	return authz.AgentTerminal
}

func (t Target) Allowed(ctx context.Context, authorizer authz.Authorizer, actor *auth.User) (bool, error) {
	if t.Connection != 0 {
		return authz.CanUseSSH(ctx, authorizer, actor, t.Host, t.Connection)
	}
	return authorizer.CanPerformHost(ctx, actor, t.Host, t.Action())
}

type Service struct {
	Inventory *inventory.Store
	Hub       *agentapi.Hub
	SSH       *sshaccess.Service
	Authz     authz.Authorizer
	Audit     *auth.Service
}

type Session struct {
	Client  *sftp.Client
	native  net.Conn
	close   io.Closer
	ctx     context.Context
	service *Service
	actor   *auth.User
	target  Target
}

func (s *Service) Open(ctx context.Context, actor *auth.User, target Target, operation, filename string) (_ *Session, err error) {
	if target.Host <= 0 || target.Connection < 0 || (target.Connection > 0) == (target.Agent != "") || actor == nil {
		return nil, ErrInvalid
	}
	allowed, err := target.Allowed(ctx, s.Authz, actor)
	if err != nil || !allowed {
		return nil, authz.ErrDenied
	}
	if target.Agent != "" {
		actual, err := s.Inventory.HostIDByAgent(ctx, target.Agent)
		if err != nil || actual != target.Host {
			return nil, authz.ErrDenied
		}
	}
	if operation == "move" || operation == "move_attributes" {
		if target.Connection > 0 || !s.Hub.NativeMoveSupport(target.Agent) {
			if target.Agent != "" && s.Hub.Updating(target.Agent) {
				return nil, agentapi.ErrAgentUpdating
			}
			return nil, ErrUnsupported
		}
	}
	// A directory transfer can open many file channels. Keep their audit
	// events together, including channels opened by an AI tool.
	operationID := auth.AuditOperation(ctx)
	if operationID == "" {
		if target.transferID != "" {
			operationID = "transfer:" + target.transferID
		} else {
			operationID = auth.NewAuditOperation("files")
		}
	}
	requested := false
	defer func() {
		if requested && err != nil {
			if errors.Is(err, agentapi.ErrAgentUpdating) {
				target.auditDetail.ReasonCode = "agent_updating"
			}
			failureCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if auditErr := s.record(failureCtx, actor, target, operation+".failed_or_interrupted", filename); auditErr != nil {
				err = auth.ErrAuditUnavailable
			}
		}
	}()
	if target.Agent != "" {
		hostName, err := s.Inventory.HostName(ctx, target.Host)
		if err != nil {
			return nil, err
		}
		target.auditDetail = auth.AuditDetail{OperationID: operationID, ResourceType: "asset", ResourceName: hostName, HostName: hostName, AgentName: hostName, AuthenticationType: "agent_identity"}
		if err := s.record(ctx, actor, target, operation+".requested", filename); err != nil {
			return nil, auth.ErrAuditUnavailable
		}
		requested = true
		if s.Hub.Updating(target.Agent) {
			return nil, agentapi.ErrAgentUpdating
		}
	}
	var client *sftp.Client
	var closer io.Closer
	if target.Connection > 0 {
		if s.SSH == nil {
			return nil, errors.New("SSH 不可用")
		}
		client, closer, err = s.SSH.OpenFilesWithAudit(ctx, actor, target.Host, target.Connection, operation == "list", target.sshFingerprint, func(snapshot auth.AuditDetail) error {
			snapshot.OperationID = operationID
			target.auditDetail = snapshot
			if err := s.record(ctx, actor, target, operation+".requested", filename); err != nil {
				return err
			}
			requested = true
			return nil
		})
	} else {
		if nativeOperation(operation) || operation == "upload" || operation == SpaceToAsset || operation == AssetCopyWrite {
			var conn net.Conn
			var openErr error
			if operation == "upload" || operation == SpaceToAsset || operation == AssetCopyWrite {
				conn, openErr = s.Hub.OpenNativeUpload(ctx, target.Agent)
			} else if operation == "read_text" || operation == "save_text" {
				if online, supported := s.Hub.NativeTextSupport(target.Agent); online && !supported {
					return nil, ErrTextUnsupported
				}
				conn, openErr = s.Hub.OpenNativeText(ctx, target.Agent)
			} else {
				conn, openErr = s.Hub.OpenNativeFiles(ctx, target.Agent)
			}
			if errors.Is(openErr, agentapi.ErrAgentUpdating) {
				return nil, openErr
			}
			if openErr != nil {
				return nil, ErrUnavailable
			}
			return &Session{native: conn, close: conn, ctx: ctx, service: s, actor: actor, target: target}, nil
		}
		conn, openErr := s.Hub.OpenFiles(ctx, target.Agent)
		if errors.Is(openErr, agentapi.ErrAgentUpdating) {
			return nil, openErr
		}
		if openErr != nil {
			return nil, ErrUnavailable
		}
		closer = conn
		timer := time.AfterFunc(10*time.Second, func() { conn.Close() })
		var input io.Reader = conn
		if operation == "list" || operation == "remove" {
			input = io.LimitReader(conn, 16<<20)
		}
		client, err = sftp.NewClientPipe(input, conn)
		timer.Stop()
	}
	if err != nil {
		if closer != nil {
			closer.Close()
		}
		return nil, err
	}
	return &Session{Client: client, close: closer, ctx: ctx, service: s, actor: actor, target: target}, nil
}

func (s *Service) record(ctx context.Context, actor *auth.User, target Target, operation, filename string) error {
	outcome := "unknown"
	switch {
	case strings.HasSuffix(operation, ".requested"):
		outcome = "requested"
	case strings.HasSuffix(operation, ".completed"):
		outcome = "succeeded"
	case strings.HasSuffix(operation, ".failed_or_interrupted"):
		outcome = "failed"
	}
	detail := target.auditDetail
	detail.Outcome, detail.ActorType, detail.ActorID = outcome, "user", actor.ID
	detail.HostID, detail.ConnectionID, detail.AgentID = target.Host, target.Connection, target.Agent
	detail.Path = filename
	if target.transferID != "" {
		detail.SessionID = target.transferID
	}
	if detail.Mode == "" {
		detail.Mode = target.requestedMode
	}
	if detail.DestinationPath == "" {
		detail.DestinationPath = target.requestedDestination
	}
	if outcome == "failed" && detail.ReasonCode == "" {
		detail.ReasonCode = "operation_failed"
	}
	return s.Audit.AuditEvent(ctx, actor.Username, "files."+operation, strconv.FormatInt(int64(target.Host), 10), detail)
}

// Finish records outcome, not content. An audit failure never reports a completed
// remote write as safely unexecuted, and cannot trigger a retry.
func (s *Session) Finish(operation, filename string, operationErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	outcome := ".completed"
	target := s.target
	if target.transferID != "" && errors.Is(operationErr, ErrUnconfirmed) {
		outcome = ".outcome_unknown"
	} else if operationErr != nil {
		outcome = ".failed_or_interrupted"
		if operation == "save_text" && errors.Is(operationErr, ErrUnconfirmed) {
			// Saving failed from the editor's perspective. The remote write may
			// have completed, so retain that distinction in technical details.
			target.auditDetail.ReasonCode = "save_unconfirmed"
		}
	}
	if err := s.service.record(ctx, s.actor, target, operation+outcome, filename); err != nil {
		return ErrResultAudit
	}
	return operationErr
}

func (s *Session) Close() {
	s.close.Close()
	if s.Client != nil {
		s.Client.Close()
	}
}

type Entry struct {
	Name      string     `json:"name"`
	Size      idgen.Long `json:"size"`
	Directory bool       `json:"directory"`
	Symlink   bool       `json:"symlink"`
	Mode      string     `json:"mode"`
	Modified  time.Time  `json:"modified"`
}

type Listing struct {
	MoveSupported bool    `json:"move_supported"`
	Path          string  `json:"path"`
	Entries       []Entry `json:"entries"`
	Truncated     bool    `json:"truncated"`
}

func validPath(filename string) bool {
	return len(filename) <= 4096 && !strings.ContainsRune(filename, 0)
}

// SFTP has no type for Windows junctions (Go ModeIrregular). Its server sends
// no file-type bits for these entries; FileMode alone would look regular.
func fileMode(info os.FileInfo) os.FileMode {
	mode := info.Mode()
	if stat, ok := info.Sys().(*sftp.FileStat); ok && stat.Mode&sftp.S_IFMT == 0 {
		mode |= os.ModeIrregular
	}
	return mode
}

func IsRegular(info os.FileInfo) bool { return fileMode(info).IsRegular() }

func (s *Session) List(filename string) (*Listing, error) {
	if !validPath(filename) {
		return nil, ErrInvalid
	}
	if filename == "" {
		filename = "."
	}
	canonical := filename
	// SFTP servers can expose a virtual root that is listable without
	// representing a filesystem path (for example, Windows drive letters).
	if filename != "/" {
		var err error
		canonical, err = s.Client.RealPath(filename)
		if err != nil {
			return nil, err
		}
	}
	entries := make([]Entry, 0)
	infos, err := s.Client.ReadDirContext(s.ctx, canonical)
	if err != nil {
		return nil, err
	}
	truncated := len(infos) > MaxEntries
	if truncated {
		infos = infos[:MaxEntries]
	}
	for _, info := range infos {
		mode := fileMode(info)
		entries = append(entries, Entry{Name: info.Name(), Size: idgen.Long(info.Size()), Directory: mode.IsDir(), Symlink: mode&os.ModeSymlink != 0, Mode: mode.String(), Modified: info.ModTime()})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Directory != entries[j].Directory {
			return entries[i].Directory
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return &Listing{Path: canonical, Entries: entries, Truncated: truncated}, nil
}

func (s *Session) Download(filename string) (*sftp.File, os.FileInfo, error) {
	if filename == "" || !validPath(filename) {
		return nil, nil, ErrInvalid
	}
	file, err := s.Client.Open(filename)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
		file.Close()
		return nil, nil, ErrInvalid
	}
	return file, info, nil
}

// Upload uses the native stream for Agent targets. SFTP callers which need a
// property-difference decision use StageUpload; this convenience method never
// treats an unconfirmed staged replacement as completed.
func (s *Session) Upload(filename string, source io.Reader, size int64, overwrite bool, version ...string) (int64, error) {
	if s.native != nil {
		baseline := ""
		if len(version) > 0 {
			baseline = version[0]
		}
		return s.nativeUpload(filename, source, size, overwrite, baseline)
	}
	if overwrite {
		n, pending, err := s.StageUpload(filename, source, size, true)
		if pending != nil {
			_ = pending.Cancel()
			return n, ErrConfirmationRequired
		}
		return n, err
	}
	if filename == "" || !validPath(filename) || size < 0 || size > MaxSize || !ValidName(path.Base(filename)) {
		return 0, ErrInvalid
	}
	if _, err := s.Client.Lstat(filename); err == nil {
		return 0, ErrExists
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	file, err := s.Client.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		if os.IsExist(err) {
			return 0, ErrExists
		}
		return 0, err
	}
	complete := false
	defer func() {
		file.Close()
		if !complete {
			_ = s.Client.Remove(filename)
		}
	}()
	n, err := io.Copy(file, io.LimitReader(source, size+1))
	if err != nil {
		return n, err
	}
	if n != size {
		return n, ErrInvalid
	}
	if err := file.Close(); err != nil {
		return n, err
	}
	if err := s.ctx.Err(); err != nil {
		return n, err
	}
	complete = true
	return n, nil
}

// ValidName accepts one literal child name, never a path or traversal.
func ValidName(name string) bool { return filemanagement.ValidName(name) }

func (s *Session) Mkdir(filename string) error {
	if !validPath(filename) || !ValidName(path.Base(filename)) {
		return ErrInvalid
	}
	directory, err := s.Client.RealPath(path.Dir(filename))
	if err != nil {
		return err
	}
	destination := path.Join(directory, path.Base(filename))
	if err := s.ctx.Err(); err != nil {
		return err
	}
	// MKDIR is one remote create operation. It never replaces an existing entry,
	// and does not recursively create parents or change existing permissions.
	if err := s.Client.Mkdir(destination); err != nil {
		if os.IsPermission(err) {
			return err
		}
		if _, statErr := s.Client.Lstat(destination); statErr == nil {
			return ErrNameExists
		}
		return err
	}
	return nil
}
