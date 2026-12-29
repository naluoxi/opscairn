// Package agentapi 实现控制端侧的 AgentChannel 服务与认证准入。
//
// 认证分层：
//   - Enroll 免传输层认证：一次性注册令牌就是它的认证因子；
//   - Connect 必须携带运行凭据（authorization: Bearer <credential>），
//     由流拦截器解析为 Agent 身份后放入 context；
//   - 消息体里的 agent_id 只做一致性核对，不作为信任来源。
package agentapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const enrollFullMethod = "/opscairn.agent.v1.AgentChannel/Enroll"

// serverVersion is set by the Panel build; unversioned builds keep the dev value.
var serverVersion = "0.0.1-dev"

// ServerVersion is the same Panel build identifier sent to connected Agents.
func ServerVersion() string { return serverVersion }

type agentContextKey struct{}

// Server 实现 agentv1.AgentChannelServer。
type Server struct {
	agentv1.UnimplementedAgentChannelServer
	enroll  *enrollment.Service
	metrics *inventory.Store
	hub     *Hub
}

func NewServer(enroll *enrollment.Service, metrics *inventory.Store, hub *Hub) *Server {
	if enroll != nil {
		hub.mu.Lock()
		hub.admitAgent = enroll.WithActiveAgent
		hub.mu.Unlock()
	}
	return &Server{enroll: enroll, metrics: metrics, hub: hub}
}

// StreamAuth 返回 gRPC ServerOption：流式 RPC 先认证，通过后把 Agent
// 身份注入 stream context。
//
// 双 listener 双路径：
//   - TLS listener：凭据即客户端证书（CN = agent_id），TLS 层已完成链
//     校验；新流再次校验当前信任、有效期、存在性与吊销状态；
//   - 明文 listener（仅开发）：Bearer 运行凭据，哈希比对。
func StreamAuth(enroll *enrollment.Service) grpc.ServerOption {
	return grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if info.FullMethod == enrollFullMethod {
			return handler(srv, ss)
		}

		ctx := ss.Context()
		var agent *enrollment.Agent

		p, ok := peer.FromContext(ctx)
		if !ok {
			return status.Error(codes.Internal, "无法获取对等信息")
		}
		// AuthInfo 的类型决定走哪条路径：TLSInfo → mTLS 证书身份
		// （证书链已由 TLS 层校验）；否则明文 listener 的 Bearer。
		if tlsInfo, isTLS := p.AuthInfo.(credentials.TLSInfo); isTLS {
			certs := tlsInfo.State.PeerCertificates
			if len(certs) == 0 || len(tlsInfo.State.VerifiedChains) == 0 {
				return status.Error(codes.Unauthenticated, "缺少客户端证书")
			}
			if err := enroll.Authorities().ValidateClient(ctx, certs[0], time.Now()); err != nil {
				return status.Error(codes.Unauthenticated, "客户端证书已失效")
			}
			sandbox := strings.HasPrefix(certs[0].Subject.CommonName, workspace.IdentityPrefix)
			if info.FullMethod == workspacev1.SandboxChannel_Connect_FullMethodName && sandbox {
				// SandboxChannel checks its own pinned identity again at admission.
				return handler(srv, ss)
			}
			if sandbox || info.FullMethod == workspacev1.SandboxChannel_Connect_FullMethodName {
				return status.Error(codes.Unauthenticated, "证书用途不匹配")
			}
			var err error
			agent, err = enroll.AuthenticateByID(ctx, certs[0].Subject.CommonName)
			if err != nil {
				return status.Error(codes.Unauthenticated, "证书身份无效")
			}
		} else {
			var err error
			agent, err = enroll.Authenticate(ctx, credentialFromMetadata(ctx))
			if err != nil {
				if errors.Is(err, enrollment.ErrCredentialInvalid) {
					return status.Error(codes.Unauthenticated, "运行凭据无效")
				}
				return status.Error(codes.Internal, "认证查询失败")
			}
		}

		ctx = context.WithValue(ctx, agentContextKey{}, agent)
		return handler(srv, &contextedStream{ServerStream: ss, ctx: ctx})
	})
}

// contextedStream 让 handler 通过 ss.Context() 取到认证后的 Agent 身份。
type contextedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *contextedStream) Context() context.Context { return s.ctx }

func credentialFromMetadata(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	values := md.Get("authorization")
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(values[0], "Bearer "))
}

func agentFromContext(ctx context.Context) *enrollment.Agent {
	agent, _ := ctx.Value(agentContextKey{}).(*enrollment.Agent)
	return agent
}

// Enroll 校验注册令牌并完成注册（不能信任自报身份，
// 绑定的是后端预创建的资产）。
func (s *Server) Enroll(ctx context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	result, err := s.enroll.Enroll(ctx, req.GetEnrollmentToken(), enrollment.EnrollReported{
		Hostname: req.GetReportedHostname(),
		OS:       req.GetReportedOs(),
		Arch:     req.GetReportedArch(),
	})
	if errors.Is(err, enrollment.ErrTokenInvalid) {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "注册失败")
	}
	agent := result.Agent

	log.Printf("[agent] enrolled agent_id=%s host_id=%d reported=%s/%s/%s",
		agent.ID, agent.HostID, req.GetReportedHostname(), req.GetReportedOs(), req.GetReportedArch())

	return &agentv1.EnrollResponse{
		AgentId:           agent.ID,
		RuntimeCredential: result.Credential,
		ServerHello:       serverHello(),
		ClientCertPem:     result.ClientCert,
		ClientKeyPem:      result.ClientKey,
		CaCertPem:         result.CACert,
	}, nil
}

// Connect 是运行期长连接：首条消息必须是 Hello，之后接收心跳、
// 指标与终端数据流。终端会话经 Hub 与 WebSocket 桥接（D041）。
//
// 发送侧同样单 goroutine 独占 stream.Send：所有下行消息（ServerHello、
// Ack、终端指令）经 outCh 汇入——WS 桥会从其他 goroutine 并发驱动
// 终端指令，不经队列会踩并发 Send。
func (s *Server) Connect(stream agentv1.AgentChannel_ConnectServer) error {
	agent := agentFromContext(stream.Context())
	if agent == nil {
		return status.Error(codes.Unauthenticated, "缺少 Agent 身份")
	}

	lifetime, cancel := context.WithCancel(stream.Context())
	defer cancel()
	if s.metrics != nil {
		session := s.metrics.MetricSession()
		if session == nil {
			return status.Error(codes.Unavailable, "控制端暂不可用")
		}
		stop := context.AfterFunc(session, cancel)
		defer stop()
	}
	type received struct {
		message *agentv1.AgentMessage
		err     error
		at      time.Time
	}
	receive := make(chan received, 1)
	go func() {
		for {
			message, err := stream.Recv()
			select {
			case receive <- received{message: message, err: err, at: time.Now()}:
			case <-lifetime.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var first *agentv1.AgentMessage
	var helloAt time.Time
	firstTimer := time.NewTimer(5 * time.Second)
	defer firstTimer.Stop()
	select {
	case result := <-receive:
		if result.err != nil {
			return fmt.Errorf("读取首条消息失败: %w", result.err)
		}
		first, helloAt = result.message, result.at
	case <-firstTimer.C:
		return status.Error(codes.DeadlineExceeded, "Connect 首帧超时")
	case <-lifetime.Done():
		return lifetime.Err()
	}
	hello := first.GetHello()
	if hello == nil {
		return status.Error(codes.InvalidArgument, "Connect 首条消息必须是 Hello")
	}
	if hello.GetAgentId() != agent.ID {
		return status.Error(codes.PermissionDenied, "Hello 的 agent_id 与认证身份不一致")
	}

	// 自报版本与能力只登记，允许范围与任务派发在后续切片实现；
	// 不因自报能力给任何执行权限。
	log.Printf("[agent] connected agent_id=%s version=%q capabilities=%v",
		agent.ID, hello.GetAgentVersion(), hello.GetCapabilities())

	// 发送队列与连接注册：WS 终端桥经 Hub 复用本连接下行。
	outCh := make(chan *agentv1.ControlMessage, 64)
	stop := make(chan struct{})
	defer close(stop)
	conn := &agentConn{agentID: agent.ID, outCh: outCh, stop: stop, cancel: cancel}
	conn.executionInstance = hello.GetExecutionInstance()
	conn.setPersonalMountCapabilities(hello.GetOs(), hello.GetCapabilities())
	smartLeaseCapable := false
	smartSequenced := false
	for _, capability := range hello.GetCapabilities() {
		if capability == diskhealth.ObservationSequenceCapability {
			smartSequenced = true
		}
		if capability == diskhealth.LeaseCapability {
			smartLeaseCapable = true
		}
		if capability == diskhealth.PolicyCapability || capability == diskhealth.LeaseCapability {
			conn.smartPolicyCapable = true
		}
		if capability == diskhealth.Capability {
			conn.smartCapable = true
		}
		if capability == dockermanagement.Capability {
			conn.dockerCapable = true
		}
		if capability == dockermanagement.QueryCapability {
			conn.dockerQueryCapable = true
		}
		if capability == execution.Capability && len(conn.executionInstance) == 48 {
			conn.executionCapable = true
		}
		if capability == execution.BackgroundCapability && len(conn.executionInstance) == 48 {
			conn.backgroundCapable = true
		}
		if capability == execution.PowerShellCapability && len(conn.executionInstance) == 48 {
			conn.powerShellCapable = true
		}
		if capability == execution.ManagementCapability && len(conn.executionInstance) == 48 {
			conn.managementCapable = true
		}
		if capability == execution.PrivateInputCapability {
			conn.privateInputCapable = true
		}
		if capability == FilesCapability {
			conn.filesCapable = true
		}
		if capability == filemanagement.SFTPEOFCapability {
			conn.sftpEOFCapable = true
		}
		if capability == filemanagement.UploadCapability {
			conn.nativeUploadCapable = true
		}
		if capability == NativeFilesCapability {
			conn.nativeFilesCapable = true
		}
		if capability == filemanagement.MoveCapability {
			conn.nativeMoveCapable = true
		}
		if capability == filemanagement.TextCapability {
			conn.nativeTextCapable = true
		}
		if capability == TunnelCapability {
			conn.tunnelCapable = true
		}
		if capability == tcpstream.HalfCloseCapability {
			conn.halfCloseCapable = true
		}
	}
	admitCtx, admitCancel := context.WithTimeout(lifetime, 3*time.Second)
	hostID := idgen.ID(agent.HostID)
	if s.metrics != nil {
		if err := s.metrics.PrepareMetrics(admitCtx, agent.ID, hostID); err != nil {
			admitCancel()
			return status.Error(codes.Unavailable, "无法加载监控基线")
		}
		defer s.metrics.ReleaseMetrics(agent.ID)
	}
	if conn.smartCapable {
		generation, err := s.metrics.BeginSmartStream(admitCtx, agent.ID)
		if err != nil {
			admitCancel()
			return status.Error(codes.Unavailable, "无法登记 SMART 连接代次")
		}
		conn.smartGeneration = generation
	}
	s.prepareUpdates(lifetime, conn, agent, hello)
	// A replacement connection (including a trial) must be able to register
	// while business admission on the old connection is closed.
	register := func() error { s.hub.RegisterConn(conn); return nil }
	var err error
	s.hub.mu.RLock()
	guard := s.hub.admitAgent
	s.hub.mu.RUnlock()
	if guard != nil {
		err = guard(admitCtx, agent.ID, register)
	} else {
		err = register()
	}
	admitCancel()
	if err != nil {
		s.hub.unregisterGeneration(agent.ID, conn)
		return status.Error(codes.Unauthenticated, "Agent 身份已失效")
	}
	defer s.hub.unregisterGeneration(agent.ID, conn)
	if s.enroll != nil {
		s.hub.watchIdentity(conn, agent.HostID, s.enroll.ActiveBindings)
	}
	var smartLeaseRequests chan *agentv1.SmartLeaseRequest
	if conn.smartCapable && smartLeaseCapable {
		smartLeaseRequests = make(chan *agentv1.SmartLeaseRequest, 1)
		go s.respondSmartLeases(lifetime, conn, smartLeaseRequests)
	} else if conn.smartPolicyCapable && !smartLeaseCapable {
		go s.renewSmartPolicy(lifetime, conn)
	}
	go func() {
		for {
			if lifetime.Err() != nil {
				return
			}
			select {
			case msg := <-outCh:
				if lifetime.Err() != nil {
					return
				}
				if err := stream.Send(msg); err != nil {
					cancel()
					return
				}
			case <-lifetime.Done():
				return
			}
		}
	}()

	welcome := serverHello()
	sshExec := slices.Contains(hello.Capabilities, sshexec.Capability)
	if sshExec {
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, sshexec.Capability)
	}
	reverse := conn.tunnelCapable && conn.halfCloseCapable && slices.Contains(hello.Capabilities, tcpstream.ReverseCapability)
	if reverse {
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, tcpstream.ReverseCapability)
	}
	syncSnapshots := conn.smartCapable && smartLeaseCapable && smartSequenced && slices.Contains(hello.Capabilities, diskhealth.SnapshotSyncCapability)
	if syncSnapshots {
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, diskhealth.SnapshotSyncCapability)
	}
	var systemInfo systemInfoCache
	if slices.Contains(hello.Capabilities, agentv1.SystemInfoCapability) {
		systemInfo.enabled = true
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, agentv1.SystemInfoCapability)
	}
	monitoringZstd := slices.Contains(hello.Capabilities, monitoringwire.Capability)
	if monitoringZstd {
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, monitoringwire.Capability)
	}
	if conn.updateInfo != nil {
		welcome.AllowedCapabilities = append(welcome.AllowedCapabilities, updateCapability)
	}
	select {
	case outCh <- &agentv1.ControlMessage{
		Sequence: first.GetSequence(),
		Payload:  &agentv1.ControlMessage_ServerHello{ServerHello: welcome},
	}:
	case <-lifetime.Done():
		return status.Error(codes.Unauthenticated, "Agent 连接已失效")
	}
	if reverse || sshExec {
		// Never dispatch a ticket ahead of its negotiated capability.
		s.hub.mu.Lock()
		conn.reverseCapable = reverse
		conn.sshExecCapable = sshExec
		s.hub.mu.Unlock()
	}
	persistCtx, cancelPersistence := context.WithCancel(lifetime)
	defer cancelPersistence()
	persistence := newConnectionPersistence(persistCtx)
	if conn.updateInfo != nil && hello.Update.Phase != "" {
		if err := s.hub.updates.report(lifetime, conn, hello.Update); err != nil {
			return err
		}
	}
	if hello.GetUpdate().GetPhase() != "trial" {
		persistence.enqueue(func(ctx context.Context) {
			s.enroll.ReportHello(ctx, agent.ID, hello.GetAgentVersion(), hello.GetOs(), hello.GetArch(), hello.GetInstallMethod(), helloAt)
		})
	}

	sendAck := func(ack *agentv1.Ack) {
		message := &agentv1.ControlMessage{
			Sequence: ack.Sequence,
			Payload:  &agentv1.ControlMessage_Ack{Ack: ack},
		}
		select {
		case outCh <- message:
		case <-persistCtx.Done():
		}
	}
	reject := func(seq int64, reason string) {
		sendAck(&agentv1.Ack{Sequence: seq, Reason: reason})
	}

	// Released Agents sequence heartbeats and samples on the same stream.
	// Never let a replay renew last_seen or advance a counter a second time.
	// A legacy unsequenced stream remains valid until it sends a sequence.
	var lastMonitoringSequence int64
	for {
		var msg *agentv1.AgentMessage
		var err error
		var receivedAt time.Time
		select {
		case <-lifetime.Done():
			return status.Error(codes.Unauthenticated, "Agent 连接已失效")
		case result := <-receive:
			msg, err, receivedAt = result.message, result.err, result.at
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("接收消息失败: %w", err)
		}

		switch msg.GetPayload().(type) {
		case *agentv1.AgentMessage_Heartbeat, *agentv1.AgentMessage_Metrics, *agentv1.AgentMessage_MetricsZstd:
			seq := msg.GetSequence()
			if seq < 0 || (lastMonitoringSequence > 0 && seq <= lastMonitoringSequence) {
				reject(seq, "重复或乱序的监控消息")
				continue
			}
			lastMonitoringSequence = seq
		}
		switch payload := msg.GetPayload().(type) {
		case *agentv1.AgentMessage_Update:
			if conn.updateInfo == nil || payload.Update == nil {
				return status.Error(codes.PermissionDenied, "update unavailable")
			}
			if err := s.hub.updates.report(lifetime, conn, payload.Update); err != nil {
				return err
			}
		case *agentv1.AgentMessage_Heartbeat:
			// Heartbeat ACK confirms the authenticated channel, not DB persistence.
			if s.metrics != nil {
				_ = s.metrics.AcceptHeartbeat(lifetime, agent.ID, hostID, time.Time{})
			}
			sendAck(&agentv1.Ack{Sequence: msg.Sequence, Accepted: true})
		case *agentv1.AgentMessage_Metrics, *agentv1.AgentMessage_MetricsZstd:
			m := decodeMetrics(msg, monitoringZstd)
			if m == nil || s.metrics == nil || !systemInfo.validReference(m, msg.Sequence) {
				reject(msg.GetSequence(), "无效指标")
				continue
			}
			needSystem := systemInfo.restore(m)
			err := s.metrics.AcceptMetricContext(lifetime, agent.ID, hostID, inventory.Metric{
				CPUUsage: m.GetCpuUsage(), MemoryUsage: m.GetMemoryUsage(), DiskUsage: m.GetDiskUsage(),
				UptimeSecs: m.GetUptimeSeconds(), Details: m.GetDetails(), ReportUnix: m.GetUnixTime(),
			}, time.Time{})
			if err != nil {
				log.Printf("[agent] metric rejected agent_id=%s: %v", agent.ID, err)
				reject(msg.GetSequence(), "指标未接收")
			} else {
				if systemInfo.enabled && m.SystemInfoRef == 0 {
					needSystem = systemInfo.remember(msg.Sequence, m.GetDetails().GetSystem())
				}
				sendAck(&agentv1.Ack{Sequence: msg.Sequence, Accepted: true, NeedSystemInfo: needSystem})
			}
		case *agentv1.AgentMessage_SmartLeaseRequest:
			request := payload.SmartLeaseRequest
			if id := request.GetRequestId(); id != "" && len(id) <= 64 {
				// Keep policy reads bounded without blocking other Connect traffic.
				select {
				case smartLeaseRequests <- request:
				default:
				}
			}
		case *agentv1.AgentMessage_SmartPolicyState:
			state := payload.SmartPolicyState
			s.hub.mu.Lock()
			if s.hub.conns[agent.ID] == conn && state.Revision >= conn.smartRevision {
				conn.smartRevision, conn.smartEnabled = state.Revision, state.Enabled
			}
			s.hub.mu.Unlock()
		case *agentv1.AgentMessage_SmartSnapshotJson, *agentv1.AgentMessage_SmartSnapshotZstd:
			sequence := msg.GetSequence()
			if !conn.smartCapable || sequence <= 0 {
				reject(sequence, "无效 SMART 快照")
				continue
			}
			data := decodeSmartSnapshot(msg, monitoringZstd)
			if len(data) == 0 || len(data) > diskhealth.MaxBytes {
				reject(sequence, "无效 SMART 快照")
				continue
			}
			if !persistence.enqueue(func(ctx context.Context) {
				current, ok := s.hub.Conn(agent.ID)
				if !ok || current != conn {
					return
				}
				// SaveSmartUpload rechecks identity and policy under Host→Agent locks
				// in its own atomic latest/history transaction. Do not nest an
				// enrollment Agent lock around its Host lock.
				stored, err := s.metrics.SaveSmartUpload(ctx, agent.ID, data, inventory.SmartUpload{
					Generation: conn.smartGeneration, Sequence: sequence, Sequenced: smartSequenced, ReceivedAt: receivedAt,
				})
				if err != nil {
					reject(sequence, "SMART 持久化失败")
				} else {
					sendAck(&agentv1.Ack{Sequence: sequence, Accepted: true, SmartStored: syncSnapshots && stored})
				}
			}) {
				reject(sequence, "SMART 队列已满")
			}
		case *agentv1.AgentMessage_PersonalMountStatus:
			s.hub.deliverPersonalMountStatus(conn, payload.PersonalMountStatus)
		case *agentv1.AgentMessage_TerminalProbe:
			s.hub.deliverProbe(conn, payload.TerminalProbe)
		case *agentv1.AgentMessage_TerminalOutput:
			s.hub.deliverOutput(conn, payload.TerminalOutput.GetSessionId(), payload.TerminalOutput.GetData())
		case *agentv1.AgentMessage_TerminalClosed:
			s.hub.deliverClosed(conn, payload.TerminalClosed.GetSessionId(), int(payload.TerminalClosed.GetExitCode()))
		default:
			// 未知消息类型明确拒绝，不静默吞掉。
			reject(msg.GetSequence(), "该消息类型尚未启用")
		}
	}
}

func serverHello() *agentv1.ServerHello {
	return &agentv1.ServerHello{
		ServerVersion: serverVersion,
		// min_agent_version 待协商格式固化后填写（Q014）。
		MinAgentVersion:     "",
		AllowedCapabilities: []string{diskhealth.LeaseCapability},
	}
}
