package agentapi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// Hub 把 WebSocket 终端桥接到在役 Agent 连接（D041），
// 并为独立 TCP 数据流绑定当前 Connect 代际（D066）。
//
// 线程安全：Connect 处理器、WS 处理器并发访问。
// 会话模型：一个 Agent 连接（agentConn，含独立发送队列）可承载多个
// 终端会话（terminalBridge，以 session_id 索引，与 proto 注释一致）。
type Hub struct {
	updates        *Updates
	mu             sync.RWMutex
	conns          map[string]*agentConn
	bridges        map[string]*terminalBridge
	tunnels        map[string]*pendingTunnel
	upgrading      map[string]string // agent to active task, including the exec reconnect gap
	admissions     map[string]int
	personalMounts map[string]*personalMount
	mountWaiters   map[string]*personalMountWaiter
	admitAgent     func(context.Context, string, func() error) error
	rechecking     bool
	recheckSlots   chan struct{}
}

// NewHub 创建空 Hub。进程内单例，由 main 装配给 agentapi 与 api 两方。
func NewHub() *Hub {
	return &Hub{
		conns:          map[string]*agentConn{},
		bridges:        map[string]*terminalBridge{},
		tunnels:        map[string]*pendingTunnel{},
		upgrading:      map[string]string{},
		admissions:     map[string]int{},
		personalMounts: map[string]*personalMount{},
		mountWaiters:   map[string]*personalMountWaiter{},
		recheckSlots:   make(chan struct{}, 2),
	}
}

// agentConn 是一个 Agent 长连接在 Hub 上的注册项。
// outCh  Connect 处理器的私有发送队列；stop 会话终结信号。
type agentConn struct {
	fetching   atomic.Bool
	updateInfo *agentv1.AgentHello
	updateHost int64
	draining   string // task ID, protected by Hub.mu
	opening    int
	dispatch   sync.RWMutex // serializes the final admission with a manual update

	agentID                string
	identity               *connectionIdentity // armed after registration commits, protected by Hub.mu
	tunnelCapable          bool
	halfCloseCapable       bool
	reverseCapable         bool // protected by Hub.mu, set only after ServerHello is queued
	personalMountCapable   bool
	personalMountNamespace bool
	personalMountDarwin    bool
	filesCapable           bool
	sftpEOFCapable         bool
	nativeFilesCapable     bool
	nativeMoveCapable      bool
	dockerCapable          bool
	dockerQueryCapable     bool
	smartCapable           bool
	smartPolicyCapable     bool
	smartGeneration        int64
	smartRevision          int64
	smartEnabled           bool
	nativeTextCapable      bool
	nativeUploadCapable    bool
	executionCapable       bool
	sshExecCapable         bool // set under Hub.mu after ServerHello is queued
	backgroundCapable      bool
	powerShellCapable      bool
	managementCapable      bool
	privateInputCapable    bool
	executionInstance      string
	outCh                  chan *agentv1.ControlMessage
	stop                   chan struct{}
	cancel                 context.CancelFunc
}

// terminalBridge 接收一个 Web 或 SSH 终端会话的 Agent 上行消息。
type terminalBridge struct {
	// exitCode is published by closing closed. A negative value denotes an
	// interrupted PTY or loss of a transport, never a successful remote exit.
	exitCode     int
	strictOutput bool
	sessionID    string
	agentID      string
	probes       chan uint32
	output       chan []byte
	closed       chan struct{}
	closeOnce    sync.Once
}

func NewTerminalBridge(sessionID, agentID string) *terminalBridge {
	return &terminalBridge{
		sessionID: sessionID,
		agentID:   agentID,
		output:    make(chan []byte, 64),
		probes:    make(chan uint32, 1),
		closed:    make(chan struct{}),
	}
}

// Close 终结桥（幂等）。Agent 断开或 PTY 退出时调用。
func (b *terminalBridge) Close() {
	b.finish(-1)
}

func (b *terminalBridge) finish(code int) {
	b.closeOnce.Do(func() {
		b.exitCode = code
		close(b.closed)
	})
}

// Output 返回 PTY 输出通道（只读）。WS 桥从此读取上行字节。
func (b *terminalBridge) Output() <-chan []byte { return b.output }

// Closed 返回桥关闭信号（只读）。PTY 退出或 Agent 掉线时关闭。
func (b *terminalBridge) Closed() <-chan struct{} { return b.closed }

func (h *Hub) RegisterConn(c *agentConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if previous := h.conns[c.agentID]; previous != nil {
		if c.smartGeneration > 0 && previous.smartGeneration > c.smartGeneration {
			if c.cancel != nil {
				c.cancel()
			}
			return
		}
		if previous.cancel != nil {
			previous.cancel()
		}
		for id, bridge := range h.bridges {
			if bridge.agentID == c.agentID {
				bridge.Close()
				delete(h.bridges, id)
			}
		}
		for _, pending := range h.tunnels {
			if pending.agent == previous {
				pending.cancel()
			}
		}
	}
	for _, m := range h.personalMounts {
		if m.agent.agentID == c.agentID && m.agent != c {
			m.cancel()
			m.status.State = "failed"
			m.status.Code = "agent_disconnected"
		}
	}
	if c.draining != "" {
		h.upgrading[c.agentID] = c.draining
	}
	h.conns[c.agentID] = c
}

// UnregisterConn 注销 Agent 连接，并终结它名下的全部终端桥，
// 让等待中的 WS 立即退出而不是挂到超时。
func (h *Hub) UnregisterConn(agentID string) {
	h.unregisterGeneration(agentID, nil)
}

// DisconnectAgent terminates the current Connect handler as well as every
// associated bridge and data flow. Identity retirement is committed first.
func (h *Hub) DisconnectAgent(agentID string) {
	h.unregisterGeneration(agentID, nil)
}

func (h *Hub) Updating(agent string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.upgrading[agent] != ""
}

func (h *Hub) withActiveAgent(ctx context.Context, agentID string, admit func(*agentConn) error) error {
	h.mu.Lock()
	guard := h.admitAgent
	conn := h.conns[agentID]
	if h.upgrading[agentID] != "" {
		h.mu.Unlock()
		return ErrAgentUpdating
	}
	if conn != nil {
		conn.opening++
		defer func() {
			h.mu.Lock()
			conn.opening--
			h.mu.Unlock()
		}()
	}
	h.mu.Unlock()
	// The identity guard can block on the database. Recheck both the update
	// and the original connection afterwards. Never hold Hub.mu waiting for
	// an Agent queue, or one slow Agent can stall unrelated hosts.
	dispatch := func() error {
		if conn != nil {
			conn.dispatch.RLock()
			defer conn.dispatch.RUnlock()
		}
		h.mu.RLock()
		updating := h.upgrading[agentID] != ""
		current := h.conns[agentID]
		h.mu.RUnlock()
		if updating {
			return ErrAgentUpdating
		}
		if conn == nil || current != conn {
			return ErrExecutionAgentOffline
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return admit(conn)
	}
	if guard == nil {
		return dispatch()
	}
	return guard(ctx, agentID, dispatch)
}

func (h *Hub) unregisterGeneration(agentID string, generation *agentConn) {
	h.mu.Lock()
	if generation != nil && h.conns[agentID] != generation {
		h.mu.Unlock()
		return
	}
	current := h.conns[agentID]
	for _, pending := range h.tunnels {
		if pending.agent.agentID == agentID {
			pending.cancel()
		}
	}
	for _, m := range h.personalMounts {
		if m.agent.agentID == agentID {
			m.cancel()
			m.status.State = "failed"
			m.status.Code = "agent_disconnected"
		}
	}
	var orphaned []*terminalBridge
	for id, b := range h.bridges {
		if b.agentID == agentID {
			orphaned = append(orphaned, b)
			delete(h.bridges, id)
		}
	}
	delete(h.conns, agentID)
	h.mu.Unlock()
	if current != nil && current.cancel != nil {
		current.cancel()
	}
	for _, b := range orphaned {
		b.Close()
	}
}

func (h *Hub) Conn(agentID string) (*agentConn, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c, ok := h.conns[agentID]
	return c, ok
}

func (c *agentConn) sendCtrl(msg *agentv1.ControlMessage) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.sendCtrlContext(ctx, msg)
}

func (c *agentConn) sendCtrlContext(ctx context.Context, msg *agentv1.ControlMessage) error {
	select {
	case c.outCh <- msg:
		return nil
	case <-c.stop:
		return errors.New("agent 连接已关闭")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// OpenTerminal 请求 Agent 打开 PTY 会话。
func (h *Hub) OpenTerminal(agentID, sessionID, shell string, cols, rows int, privateMountNamespace bool) error {
	width, height, err := terminalSize(cols, rows)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return h.withActiveAgent(ctx, agentID, func(c *agentConn) error {
		return c.openPTY(ctx, sessionID, shell, width, height, privateMountNamespace)
	})
}

func (c *agentConn) openPTY(ctx context.Context, sessionID, shell string, width, height int32, privateMountNamespace bool) error {
	return c.sendCtrlContext(ctx, &agentv1.ControlMessage{
		Payload: &agentv1.ControlMessage_TerminalOpen{TerminalOpen: &agentv1.TerminalOpen{
			SessionId:             sessionID,
			Cols:                  width,
			Rows:                  height,
			Shell:                 shell,
			PrivateMountNamespace: c.personalMountNamespace && privateMountNamespace,
		}},
	})
}

func (h *Hub) SendTerminalInput(agentID, sessionID string, data []byte) error {
	c, ok := h.Conn(agentID)
	if !ok {
		return errors.New("agent 不在线")
	}
	return c.sendCtrl(&agentv1.ControlMessage{
		Payload: &agentv1.ControlMessage_TerminalInput{TerminalInput: &agentv1.TerminalInput{
			SessionId: sessionID,
			Data:      data,
		}},
	})
}

func (h *Hub) SendTerminalResize(agentID, sessionID string, cols, rows int) error {
	width, height, err := terminalSize(cols, rows)
	if err != nil {
		return err
	}
	c, ok := h.Conn(agentID)
	if !ok {
		return errors.New("agent 不在线")
	}
	return c.sendCtrl(&agentv1.ControlMessage{
		Payload: &agentv1.ControlMessage_TerminalResize{TerminalResize: &agentv1.TerminalResize{
			SessionId: sessionID,
			Cols:      width,
			Rows:      height,
		}},
	})
}

// CloseTerminal 请求 Agent 结束会话。
func (h *Hub) CloseTerminal(agentID, sessionID string) error {
	c, ok := h.Conn(agentID)
	if !ok {
		return nil // 连接已不在，桥会由 UnregisterConn 收尾
	}
	return c.sendCtrl(&agentv1.ControlMessage{
		Payload: &agentv1.ControlMessage_TerminalClose{TerminalClose: &agentv1.TerminalClose{
			SessionId: sessionID,
			Reason:    "browser closed",
		}},
	})
}

func (h *Hub) RegisterBridge(b *terminalBridge) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bridges[b.sessionID] = b
}

func (h *Hub) UnregisterBridge(sessionID string) {
	h.mu.Lock()
	b, ok := h.bridges[sessionID]
	if ok {
		delete(h.bridges, sessionID)
	}
	h.mu.Unlock()
	if ok {
		b.Close()
	}
}

// A terminal belongs to the Agent and Connect generation that opened it.
// A session ID alone is never sufficient to send data or a remote exit.
func (h *Hub) deliverOutput(conn *agentConn, sessionID string, data []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	b := h.bridges[sessionID]
	if b == nil || b.agentID != conn.agentID || h.conns[conn.agentID] != conn {
		return
	}
	select {
	case <-b.closed:
		return
	default:
	}
	select {
	case b.output <- data:
	default:
		// Web terminals retain best-effort rendering. The SSH client must
		// never receive a successful end-of-stream after dropped bytes.
		if b.strictOutput {
			b.Close()
		}
	}
}

func (h *Hub) deliverClosed(conn *agentConn, sessionID string, code int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.bridges[sessionID]
	if b != nil && b.agentID == conn.agentID && h.conns[conn.agentID] == conn {
		delete(h.bridges, sessionID)
		b.finish(code)
	}
}

// ProbeTerminal echoes through the current Agent generation and existing PTY.
func (h *Hub) ProbeTerminal(ctx context.Context, agentID, sessionID string, nonce uint32) error {
	h.mu.RLock()
	conn := h.conns[agentID]
	bridge := h.bridges[sessionID]
	h.mu.RUnlock()
	if conn == nil || bridge == nil || bridge.agentID != agentID {
		return errors.New("terminal unavailable")
	}
	message := &agentv1.ControlMessage{
		Payload: &agentv1.ControlMessage_TerminalProbe{TerminalProbe: &agentv1.TerminalProbe{SessionId: sessionID, Nonce: nonce}},
	}
	select {
	case conn.outCh <- message:
	case <-ctx.Done():
		return ctx.Err()
	case <-bridge.closed:
		return errors.New("terminal closed")
	}
	for {
		select {
		case got := <-bridge.probes:
			if got == nonce {
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-bridge.closed:
			return errors.New("terminal closed")
		}
	}
}

func (h *Hub) deliverProbe(conn *agentConn, probe *agentv1.TerminalProbe) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	bridge := h.bridges[probe.GetSessionId()]
	if h.conns[conn.agentID] != conn || bridge == nil || bridge.agentID != conn.agentID {
		return
	}
	select {
	case bridge.probes <- probe.GetNonce():
	default:
	}
}
