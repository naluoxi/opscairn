package agentapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const TunnelCapability = "tcp-forward-v1"

// A pending stream belongs to a specific authenticated Connect generation.
// It remains registered until the owner closes the resulting connection.
type pendingTunnel struct {
	agent     *agentConn
	token     string
	ready     chan *tcpstream.Conn
	ctx       context.Context
	cancel    context.CancelFunc
	claimed   bool
	listener  *reverseListener
	files     bool
	execution bool
	sshExec   bool
	personal  bool
	docker    bool
	smart     bool
}

func (h *Hub) SupportsTunnel(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c := h.conns[agentID]
	return c != nil && c.tunnelCapable
}

func (h *Hub) SupportsTunnelHalfClose(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c := h.conns[agentID]
	return c != nil && c.tunnelCapable && c.halfCloseCapable
}

// DialTCP is internal plumbing. Callers must authorize a saved target before
// invoking it; no browser-facing arbitrary-address endpoint exposes this API.
func (h *Hub) DialTCP(ctx context.Context, agentID, address string, port int) (net.Conn, error) {
	return h.dialTCP(ctx, agentID, address, port, false)
}

// DialTCPHalfClose requires a transport that drains the reply after request
// EOF. Check support on the admitted generation, even after a capability probe.
func (h *Hub) DialTCPHalfClose(ctx context.Context, agentID, address string, port int) (net.Conn, error) {
	return h.dialTCP(ctx, agentID, address, port, true)
}

func (h *Hub) dialTCP(ctx context.Context, agentID, address string, port int, halfClose bool) (net.Conn, error) {
	if net.ParseIP(address) == nil || port < 1 || port > 65535 {
		return nil, errors.New("网关目标必须是明确的 IP 和端口")
	}
	return h.openDataStreamOptions(ctx, agentID, address, port, dataStreamOptions{halfClose: halfClose})
}

const FilesCapability = "files-v1"

func (h *Hub) OpenFiles(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStream(ctx, agentID, "", 0, true)
}

var ErrSFTPUnsupported = errors.New("Agent 不支持 SSH SFTP，请升级 Agent")

func (h *Hub) SupportsSFTP(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c := h.conns[agentID]
	return c != nil && c.filesCapable && c.sftpEOFCapable
}

// OpenSFTP requires an explicit end-of-stream. Legacy files-v1 agents cancel
// the RPC on EOF, so scp cannot tell a complete transfer from a dropped one.
func (h *Hub) OpenSFTP(ctx context.Context, agentID string) (*tcpstream.Conn, error) {
	return h.openTunnel(ctx, agentID, "", 0, dataStreamOptions{files: true, sftp: true})
}

func (h *Hub) OpenNativeFiles(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, "", 0, dataStreamOptions{files: true, native: true})
}

func (h *Hub) OpenNativeText(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, "", 0, dataStreamOptions{files: true, native: true, text: true})
}

func (h *Hub) NativeTextSupport(agentID string) (online, supported bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	agent := h.conns[agentID]
	return agent != nil, agent != nil && agent.filesCapable && (agent.nativeFilesCapable || agent.nativeTextCapable)
}

func (h *Hub) OpenNativeUpload(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, "", 0, dataStreamOptions{files: true, native: true, upload: true})
}

const NativeFilesCapability = filemanagement.Capability

type dataStreamOptions struct {
	halfClose                         bool
	files, native, upload, text, sftp bool
	execution, sshExec                bool
	docker, smart                     bool
}

// Capabilities belong to the specific Connect generation admitted by the Hub.
// SSH exec does not require the separate AI execution capability.
func (o dataStreamOptions) supportedBy(agent *agentConn) bool {
	switch {
	case o.sshExec:
		return agent.sshExecCapable
	case o.execution:
		return agent.executionCapable
	case o.smart:
		return agent.smartCapable && agent.smartPolicyCapable && agent.smartEnabled
	case o.docker:
		return agent.dockerCapable
	case o.upload:
		return agent.filesCapable && agent.nativeUploadCapable
	case o.native:
		return agent.filesCapable && (agent.nativeFilesCapable || o.text && agent.nativeTextCapable)
	case o.sftp:
		return agent.filesCapable && agent.sftpEOFCapable
	case o.files:
		return agent.filesCapable
	default:
		return agent.tunnelCapable
	}
}

func (h *Hub) openDataStream(ctx context.Context, agentID, address string, port int, files bool) (net.Conn, error) {
	return h.openDataStreamKind(ctx, agentID, address, port, files, false)
}

func (h *Hub) openDataStreamKind(ctx context.Context, agentID, address string, port int, files, execution bool) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, address, port, dataStreamOptions{files: files, execution: execution})
}

func (h *Hub) openDataStreamOptions(ctx context.Context, agentID, address string, port int, options dataStreamOptions) (net.Conn, error) {
	conn, err := h.openTunnel(ctx, agentID, address, port, options)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func (h *Hub) openTunnel(ctx context.Context, agentID, address string, port int, options dataStreamOptions) (*tcpstream.Conn, error) {
	files, execution := options.files, options.execution || options.sshExec
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(nonce[:16])
	token := hex.EncodeToString(nonce[16:])
	lifetime, cancel := context.WithCancel(ctx)
	message := &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_TunnelOpen{TunnelOpen: &agentv1.TunnelOpen{
		SessionId: id, Token: token, Address: address, Port: uint32(port),
	}}}
	if files {
		message = &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_FileOpen{FileOpen: &agentv1.FileOpen{SessionId: id, Token: token, NativeOperations: options.native}}}
	}
	if options.smart {
		message = &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_SmartOpen{SmartOpen: &agentv1.FileOpen{SessionId: id, Token: token}}}
	}
	if options.docker {
		message = &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_DockerOpen{DockerOpen: &agentv1.FileOpen{SessionId: id, Token: token}}}
	}
	if execution {
		message = &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_ExecutionOpen{ExecutionOpen: &agentv1.FileOpen{SessionId: id, Token: token, SshExec: options.sshExec}}}
	}
	var pending *pendingTunnel
	admitCtx, stopAdmission := context.WithTimeout(lifetime, 3*time.Second)
	err := h.withActiveAgent(admitCtx, agentID, func(agent *agentConn) error {
		if options.halfClose && !agent.halfCloseCapable {
			return errors.New("Agent 不支持 TCP 半关闭，请先升级 Agent")
		}
		h.mu.Lock()
		if h.conns[agentID] != agent {
			h.mu.Unlock()
			return ErrExecutionAgentOffline
		}
		if !options.supportedBy(agent) {
			h.mu.Unlock()
			if options.sshExec {
				return ErrSSHExecUnsupported
			}
			if options.sftp {
				return ErrSFTPUnsupported
			}
			return errors.New("Agent 离线、不支持 TCP 转发或通道已满")
		}
		pending = &pendingTunnel{
			agent: agent, token: token, ready: make(chan *tcpstream.Conn, 1), ctx: lifetime, cancel: cancel,
			files: files, execution: execution, sshExec: options.sshExec, docker: options.docker, smart: options.smart,
		}
		ok := h.reserveTunnelLocked(id, pending)
		h.mu.Unlock()
		if !ok {
			return errors.New("Agent TCP 通道已满")
		}
		return agent.sendCtrlContext(admitCtx, message)
	})
	stopAdmission()
	if err != nil {
		cancel()
		return nil, err
	}
	openCtx, openCancel := context.WithTimeout(lifetime, 10*time.Second)
	defer openCancel()
	select {
	case conn, ok := <-pending.ready:
		if !ok {
			cancel()
			return nil, ErrAgentUpdating
		}
		return conn, nil
	case <-pending.agent.stop:
		cancel()
		return nil, errors.New("Agent 已断开")
	case <-openCtx.Done():
		cancel()
		return nil, openCtx.Err()
	}
}

// Forwarded sockets and their listeners share the existing quotas and the
// lifetime of the authenticated Connect generation. Caller holds h.mu.
func (h *Hub) reserveTunnelLocked(id string, pending *pendingTunnel) bool {
	if len(h.tunnels) >= 64 || h.tunnels[id] != nil || pending.ctx.Err() != nil {
		return false
	}
	count, listeners := 0, 0
	for _, p := range h.tunnels {
		if p.agent == pending.agent {
			count++
			if p.listener != nil {
				listeners++
			}
		}
	}
	if count >= 16 || pending.listener != nil && listeners >= 4 {
		return false
	}
	h.tunnels[id] = pending
	context.AfterFunc(pending.ctx, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.tunnels[id] == pending {
			delete(h.tunnels, id)
		}
	})
	return true
}

func (s *Server) Tunnel(stream agentv1.AgentChannel_TunnelServer) error {
	return s.acceptDataStream(stream, false)
}

func (s *Server) Files(stream agentv1.AgentChannel_FilesServer) error {
	return s.acceptDataStream(stream, true)
}

type dataServer interface {
	tcpstream.Stream
	Context() context.Context
}

func (s *Server) acceptDataStream(stream dataServer, files bool) error {
	return s.acceptDataStreamKind(stream, files, false)
}

func (s *Server) Execution(stream agentv1.AgentChannel_ExecutionServer) error {
	return s.acceptDataStreamKind(stream, false, true)
}

func (s *Server) acceptDataStreamKind(stream dataServer, files, execution bool) error {
	return s.acceptDataStreamOptions(stream, files, execution, false, false)
}

func (s *Server) acceptDataStreamOptions(stream dataServer, files, execution, docker, smart bool) error {
	agent := agentFromContext(stream.Context())
	if agent == nil {
		return status.Error(codes.Unauthenticated, "缺少 Agent 身份")
	}
	if !s.hub.reserveStream(agent.ID) {
		return status.Error(codes.ResourceExhausted, "TCP 通道已满")
	}
	defer s.hub.releaseStream(agent.ID)
	type admission struct {
		frame *agentv1.TunnelFrame
		err   error
	}
	first := make(chan admission, 1)
	go func() {
		frame, err := stream.Recv()
		first <- admission{frame, err}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	var frame *agentv1.TunnelFrame
	select {
	case result := <-first:
		if result.err != nil {
			return result.err
		}
		frame = result.frame
	case <-timer.C:
		return status.Error(codes.DeadlineExceeded, "TCP 通道认证超时")
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	if frame.GetMountId() != "" || !frame.GetOpened() || frame.GetEof() || len(frame.GetData()) != 0 {
		return status.Error(codes.InvalidArgument, "无效的 TCP 通道首帧")
	}
	var pending *pendingTunnel
	admitCtx, stopAdmission := context.WithTimeout(stream.Context(), 3*time.Second)
	err := s.hub.withActiveAgent(admitCtx, agent.ID, func(current *agentConn) error {
		s.hub.mu.Lock()
		defer s.hub.mu.Unlock()
		pending = s.hub.tunnels[frame.GetSessionId()]
		if pending == nil || pending.listener != nil || pending.personal || pending.smart != smart ||
			pending.docker != docker || pending.files != files || pending.execution != execution ||
			pending.sshExec != frame.GetSshExec() || pending.claimed || pending.ctx.Err() != nil ||
			pending.agent != current || s.hub.conns[agent.ID] != pending.agent ||
			subtle.ConstantTimeCompare([]byte(frame.GetToken()), []byte(pending.token)) != 1 {
			return status.Error(codes.PermissionDenied, "TCP 通道身份不匹配或令牌已消费")
		}
		pending.claimed = true
		return nil
	})
	stopAdmission()
	if err != nil {
		return status.Error(codes.PermissionDenied, "TCP 通道身份已失效或令牌已消费")
	}
	conn := tcpstream.New(pending.ctx, pending.cancel, stream)
	defer conn.Close()
	pending.ready <- conn
	select {
	case <-conn.Done():
	case <-stream.Context().Done():
	case <-pending.agent.stop:
	}
	return nil
}

func (h *Hub) NativeMoveSupport(agentID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	agent := h.conns[agentID]
	return agent != nil && agent.filesCapable && agent.nativeFilesCapable && agent.nativeMoveCapable
}

func (h *Hub) SupportsDocker(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	agent := h.conns[agentID]
	return agent != nil && agent.dockerCapable
}
func (h *Hub) SupportsDockerRead(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	agent := h.conns[agentID]
	return agent != nil && agent.dockerCapable && agent.dockerQueryCapable
}
func (h *Hub) OpenDocker(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, "", 0, dataStreamOptions{docker: true})
}
func (s *Server) Docker(stream agentv1.AgentChannel_DockerServer) error {
	return s.acceptDataStreamOptions(stream, false, false, true, false)
}

func (h *Hub) OpenSmart(ctx context.Context, agentID string) (net.Conn, error) {
	return h.openDataStreamOptions(ctx, agentID, "", 0, dataStreamOptions{smart: true})
}
func (s *Server) Smart(stream agentv1.AgentChannel_SmartServer) error {
	return s.acceptDataStreamOptions(stream, false, false, false, true)
}

// Bound authenticated streams, including those that never send their first frame.
func (h *Hub) reserveStream(agentID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.admissions[agentID] >= 16 {
		return false
	}
	h.admissions[agentID]++
	return true
}
func (h *Hub) releaseStream(agentID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.admissions[agentID]--
	if h.admissions[agentID] == 0 {
		delete(h.admissions, agentID)
	}
}
