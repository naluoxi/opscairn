package agentapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/personalspace"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PersonalMountAccess is provided by the authorized personal-space service.
// Dial closes over the owner's fixed SMB endpoint; no Agent-supplied destination
// or browser-provided address is accepted. Context owns the mount's lifetime.
type PersonalMountAccess struct {
	Context   context.Context
	Authorize func(context.Context) error
	Dial      func(context.Context) (net.Conn, error)
}
type personalMount struct {
	agent          *agentConn
	id, token      string
	terminalScoped bool
	expires        time.Time
	access         PersonalMountAccess
	ctx            context.Context
	stopping       bool
	cancel         context.CancelFunc
	status         personalspace.Status
}
type personalMountWaiter struct {
	agent   *agentConn
	mountID string
	result  chan personalspace.Status
}

func personalMountKey(agentID, id string) string { return agentID + "\x00" + id }
func mountNonce() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func leaseSeconds(expires int64) (uint32, error) {
	remaining := time.Until(time.Unix(expires, 0))
	if remaining < time.Second || remaining > personalspace.MaxLease {
		return 0, errors.New("invalid_expiry")
	}
	return uint32(remaining / time.Second), nil
}

// Windows Agent mounts are retired. An older Agent can still connect for its
// other capabilities, but cannot create a mount or open a space tunnel.
func (a *agentConn) setPersonalMountCapabilities(platform string, capabilities []string) {
	if strings.EqualFold(platform, "windows") {
		return
	}
	for _, capability := range capabilities {
		switch capability {
		case personalspace.Capability:
			a.personalMountCapable = true
		case personalspace.NamespaceCapability:
			a.personalMountNamespace = true
		case personalspace.DarwinCapability:
			a.personalMountCapable = true
			a.personalMountDarwin = true
		}
	}
}

func (h *Hub) SupportsPersonalMount(agentID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	a := h.conns[agentID]
	return a != nil && a.personalMountCapable
}

func (h *Hub) StartPersonalMount(ctx context.Context, agentID string, m personalspace.Mount, access PersonalMountAccess) (personalspace.Status, error) {
	if err := m.Validate(time.Now()); err != nil {
		return personalspace.Status{}, err
	}
	seconds, err := leaseSeconds(m.ExpiresAtUnix)
	if err != nil {
		return personalspace.Status{}, err
	}
	if access.Context == nil || access.Authorize == nil || access.Dial == nil {
		return personalspace.Status{}, errors.New("invalid_mount_access")
	}
	if access.Context.Err() != nil {
		return personalspace.Status{}, errors.New("mount_access_ended")
	}
	authCtx, authCancel := context.WithTimeout(ctx, 3*time.Second)
	err = access.Authorize(authCtx)
	authCancel()
	if err != nil {
		return personalspace.Status{}, err
	}
	token, err := mountNonce()
	if err != nil {
		return personalspace.Status{}, err
	}
	h.mu.Lock()
	if h.upgrading[agentID] != "" {
		h.mu.Unlock()
		return personalspace.Status{}, ErrAgentUpdating
	}
	a := h.conns[agentID]
	if a == nil || !a.personalMountCapable {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("agent_mount_unavailable")
	}
	key := personalMountKey(agentID, m.ID)
	if existing := h.personalMounts[key]; existing != nil && existing.agent == a {
		st := existing.status
		h.mu.Unlock()
		return st, nil
	}
	if len(h.personalMounts) >= 128 {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("mount_limit")
	}
	lifetime, cancel := context.WithCancel(access.Context)
	mount := &personalMount{agent: a, id: m.ID, token: token, terminalScoped: a.personalMountNamespace && m.TerminalSessionID != "", expires: time.Unix(m.ExpiresAtUnix, 0), access: access, ctx: lifetime, cancel: cancel, status: personalspace.Status{ID: m.ID, State: "mounting", ExpiresAtUnix: m.ExpiresAtUnix}}
	h.personalMounts[key] = mount
	h.mu.Unlock()
	var terminalID string
	if mount.terminalScoped {
		terminalID = m.TerminalSessionID
	}
	st, err := h.personalMountCommand(ctx, mount, &agentv1.PersonalMountCommand{TerminalSessionId: terminalID, Action: agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_START, Share: m.Share, Username: m.Username, Password: m.Password, LeaseSeconds: seconds})
	if err != nil {
		h.revokePersonalMount(mount, "mount_command_failed")
		return personalspace.Status{}, err
	}
	return st, nil
}
func (h *Hub) RenewPersonalMount(ctx context.Context, agentID, id string, expires int64) (personalspace.Status, error) {
	seconds, err := leaseSeconds(expires)
	if err != nil {
		return personalspace.Status{}, err
	}
	h.mu.RLock()
	m := h.personalMounts[personalMountKey(agentID, id)]
	valid := m != nil && h.conns[agentID] == m.agent && m.ctx.Err() == nil && !m.stopping
	h.mu.RUnlock()
	if !valid {
		return personalspace.Status{}, errors.New("mount_not_found")
	}
	authCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err = m.access.Authorize(authCtx)
	cancel()
	if err != nil {
		return personalspace.Status{}, err
	}
	h.mu.Lock()
	if h.upgrading[agentID] != "" {
		h.mu.Unlock()
		return personalspace.Status{}, ErrAgentUpdating
	}
	if m.ctx.Err() != nil || m.stopping || h.conns[agentID] != m.agent {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("mount_expired")
	}
	m.expires = time.Unix(expires, 0)
	m.status.ExpiresAtUnix = expires
	h.mu.Unlock()
	st, err := h.personalMountCommand(ctx, m, &agentv1.PersonalMountCommand{Action: agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_RENEW, LeaseSeconds: seconds})
	if err != nil {
		h.revokePersonalMount(m, "renew_failed")
	}
	return st, err
}
func (h *Hub) StopPersonalMount(ctx context.Context, agentID, id string) (personalspace.Status, error) {
	h.mu.RLock()
	m := h.personalMounts[personalMountKey(agentID, id)]
	current := h.conns[agentID]
	h.mu.RUnlock()
	if m == nil || m.agent != current {
		return h.CleanupPersonalMount(ctx, agentID, id)
	}
	h.mu.Lock()
	m.stopping = true
	m.status.State = "unmounting"
	h.mu.Unlock()
	// Keep existing authorized flows while native umount flushes dirty data.
	// The Agent closes its listener first; stopping also denies new admissions.
	st, err := h.personalMountCommand(ctx, m, &agentv1.PersonalMountCommand{Action: agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP})
	if err == nil && st.State == "unmounted" {
		m.cancel()
		h.mu.Lock()
		if h.personalMounts[personalMountKey(agentID, id)] == m {
			delete(h.personalMounts, personalMountKey(agentID, id))
		}
		h.mu.Unlock()
	}
	return st, err
}

// CleanupPersonalMount asks the live authenticated Agent to inspect and clean
// an owned mount after Panel state loss. It never grants a data flow capability.
func (h *Hub) CleanupPersonalMount(ctx context.Context, agentID, id string) (personalspace.Status, error) {
	if !personalspace.ValidID(id) {
		return personalspace.Status{}, errors.New("invalid_mount")
	}
	token, err := mountNonce()
	if err != nil {
		return personalspace.Status{}, err
	}
	h.mu.Lock()
	a := h.conns[agentID]
	if a == nil || !a.personalMountCapable {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("agent_mount_unavailable")
	}
	if existing := h.personalMounts[personalMountKey(agentID, id)]; existing != nil {
		if existing.agent == a {
			h.mu.Unlock()
			return h.StopPersonalMount(ctx, agentID, id)
		}
		existing.cancel()
		delete(h.personalMounts, personalMountKey(agentID, id))
	}
	if len(h.personalMounts) >= 128 {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("mount_limit")
	}
	lifetime, cancel := context.WithCancel(ctx)
	m := &personalMount{agent: a, id: id, token: token, expires: time.Now().Add(25 * time.Second), ctx: lifetime, cancel: cancel, stopping: true, status: personalspace.Status{ID: id, State: "unmounting"}}
	h.personalMounts[personalMountKey(agentID, id)] = m
	h.mu.Unlock()
	defer cancel()
	st, err := h.personalMountCommand(ctx, m, &agentv1.PersonalMountCommand{Action: agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP})
	if err == nil && st.State == "unmounted" {
		h.mu.Lock()
		if h.personalMounts[personalMountKey(agentID, id)] == m {
			delete(h.personalMounts, personalMountKey(agentID, id))
		}
		h.mu.Unlock()
	}
	if err != nil {
		h.revokePersonalMount(m, "cleanup_failed")
	}
	return st, err
}
func (h *Hub) PersonalMountStatus(agentID, id string) (personalspace.Status, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	m := h.personalMounts[personalMountKey(agentID, id)]
	if m == nil {
		return personalspace.Status{}, false
	}
	return m.status, true
}
func (h *Hub) personalMountCommand(ctx context.Context, m *personalMount, cmd *agentv1.PersonalMountCommand) (personalspace.Status, error) {
	request, err := mountNonce()
	if err != nil {
		return personalspace.Status{}, err
	}
	cmd.RequestId = request
	cmd.MountId = m.id
	cmd.Token = m.token
	waiter := &personalMountWaiter{agent: m.agent, mountID: m.id, result: make(chan personalspace.Status, 1)}
	h.mu.Lock()
	if h.conns[m.agent.agentID] != m.agent {
		h.mu.Unlock()
		return personalspace.Status{}, errors.New("agent_disconnected")
	}
	h.mountWaiters[request] = waiter
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.mountWaiters, request)
		h.mu.Unlock()
	}()
	var revoked <-chan struct{}
	if cmd.Action != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
		revoked = m.ctx.Done()
	}
	commandCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	send := func(sendCtx context.Context) error {
		select {
		case m.agent.outCh <- &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_PersonalMount{PersonalMount: cmd}}:
			return nil
		case <-m.agent.stop:
			return errors.New("agent_disconnected")
		case <-revoked:
			return errors.New("mount_access_ended")
		case <-sendCtx.Done():
			return sendCtx.Err()
		}
	}
	if cmd.Action == agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
		err = send(commandCtx)
	} else {
		admitCtx, stopAdmission := context.WithTimeout(commandCtx, 3*time.Second)
		queued := false
		err = h.withActiveAgent(admitCtx, m.agent.agentID, func(c *agentConn) error {
			if c != m.agent {
				return errors.New("agent_disconnected")
			}
			if err := send(admitCtx); err != nil {
				return err
			}
			queued = true
			return nil
		})
		stopAdmission()
		if cmd.Action == agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_START {
			// Only a dispatched START needs a watcher and a compensating STOP,
			// including when the guard failed to commit after enqueue.
			if queued {
				go h.watchPersonalMount(m)
			} else {
				h.mu.Lock()
				key := personalMountKey(m.agent.agentID, m.id)
				if h.personalMounts[key] == m {
					delete(h.personalMounts, key)
				}
				h.mu.Unlock()
			}
		}
	}
	if err != nil {
		return personalspace.Status{}, err
	}
	select {
	case st := <-waiter.result:
		return st, nil
	case <-m.agent.stop:
		return personalspace.Status{}, errors.New("agent_disconnected")
	case <-revoked:
		return personalspace.Status{}, errors.New("mount_access_ended")
	case <-commandCtx.Done():
		return personalspace.Status{}, commandCtx.Err()
	}
}
func (h *Hub) deliverPersonalMountStatus(a *agentConn, msg *agentv1.PersonalMountStatus) {
	if msg == nil || !personalspace.ValidID(msg.MountId) || !personalspace.ValidState(msg.State) || len(msg.Code) > 64 || strings.ContainsAny(msg.Code, "\r\n\x00") {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.personalMounts[personalMountKey(a.agentID, msg.MountId)]
	if m == nil || m.agent != a || h.conns[a.agentID] != a {
		return
	}
	if msg.Path != "" {
		if a.personalMountDarwin {
			if !personalspace.ValidDarwinPath(msg.Path, msg.MountId) {
				return
			}
		} else if msg.Path != "/mnt/opscairn/"+msg.MountId &&
			!(msg.Path == "/mnt/opscairn" && a.personalMountNamespace && (m.terminalScoped || m.stopping)) {
			return
		}
	}
	m.status = personalspace.Status{ID: m.id, State: msg.State, Path: msg.Path, Code: msg.Code, ExpiresAtUnix: m.expires.Unix()}
	if waiter := h.mountWaiters[msg.RequestId]; waiter != nil && waiter.agent == a && waiter.mountID == m.id {
		select {
		case waiter.result <- m.status:
		default:
		}
	}
}
func (h *Hub) revokePersonalMount(m *personalMount, code string) {
	m.cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.personalMounts[personalMountKey(m.agent.agentID, m.id)] == m && m.status.State != "unmounted" {
		m.status.State = "failed"
		m.status.Code = code
	}
}
func (h *Hub) watchPersonalMount(m *personalMount) {
	defer func() {
		h.mu.RLock()
		stopping := m.stopping
		h.mu.RUnlock()
		if stopping {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		_, _ = h.personalMountCommand(cleanup, m, &agentv1.PersonalMountCommand{Action: agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP})
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			h.mu.Lock()
			if !m.stopping && (m.status.State == "mounted" || m.status.State == "mounting") {
				m.status.State = "failed"
				m.status.Code = "mount_access_ended"
			}
			h.mu.Unlock()
			return
		case <-m.agent.stop:
			h.revokePersonalMount(m, "agent_disconnected")
			return
		case <-ticker.C:
			h.mu.RLock()
			expired := !time.Now().Before(m.expires)
			h.mu.RUnlock()
			if expired {
				h.revokePersonalMount(m, "lease_expired")
				return
			}
		}
	}
}

// SpaceTunnel is Agent initiated. Its only destination is registered server-side.
func (s *Server) SpaceTunnel(stream agentv1.AgentChannel_SpaceTunnelServer) error {
	a := agentFromContext(stream.Context())
	if a == nil {
		return status.Error(codes.Unauthenticated, "缺少 Agent 身份")
	}
	h := s.hub
	h.mu.Lock()
	if h.admissions[a.ID] >= 16 {
		h.mu.Unlock()
		return status.Error(codes.ResourceExhausted, "TCP 通道已满")
	}
	h.admissions[a.ID]++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.admissions[a.ID]--
		if h.admissions[a.ID] == 0 {
			delete(h.admissions, a.ID)
		}
		h.mu.Unlock()
	}()
	type admission struct {
		frame *agentv1.TunnelFrame
		err   error
	}
	first := make(chan admission, 1)
	go func() {
		f, e := stream.Recv()
		first <- admission{f, e}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	var frame *agentv1.TunnelFrame
	select {
	case r := <-first:
		if r.err != nil {
			return r.err
		}
		frame = r.frame
	case <-timer.C:
		return status.Error(codes.DeadlineExceeded, "TCP 通道认证超时")
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	if !frame.GetOpened() || frame.GetSshExec() || frame.GetEof() || len(frame.GetData()) != 0 || !personalspace.ValidID(frame.GetMountId()) || !personalspace.ValidID(frame.GetSessionId()) {
		return status.Error(codes.InvalidArgument, "无效的个人空间通道首帧")
	}
	var m *personalMount
	var pending *pendingTunnel
	var lifetime context.Context
	var cancel context.CancelFunc
	defer func() {
		if cancel != nil {
			cancel()
		}
		h.mu.Lock()
		if pending != nil && h.tunnels[frame.SessionId] == pending {
			delete(h.tunnels, frame.SessionId)
		}
		h.mu.Unlock()
	}()
	admitCtx, stopAdmission := context.WithTimeout(stream.Context(), 3*time.Second)
	err := h.withActiveAgent(admitCtx, a.ID, func(current *agentConn) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		m = h.personalMounts[personalMountKey(a.ID, frame.MountId)]
		if m == nil || m.agent != current || m.stopping || (m.status.State != "mounting" && m.status.State != "mounted") || m.ctx.Err() != nil || !time.Now().Before(m.expires) || h.conns[a.ID] != m.agent || subtle.ConstantTimeCompare([]byte(frame.Token), []byte(m.token)) != 1 {
			return status.Error(codes.PermissionDenied, "个人空间通道身份不匹配")
		}
		count := 0
		for _, p := range h.tunnels {
			if p.agent == m.agent {
				count++
			}
		}
		if len(h.tunnels) >= 64 || count >= 16 || h.tunnels[frame.SessionId] != nil {
			return status.Error(codes.ResourceExhausted, "TCP 通道已满或已消费")
		}
		lifetime, cancel = context.WithCancel(m.ctx)
		pending = &pendingTunnel{agent: m.agent, ctx: lifetime, cancel: cancel, personal: true}
		h.tunnels[frame.SessionId] = pending
		return nil
	})
	stopAdmission()
	if err != nil {
		if status.Code(err) != codes.Unknown {
			return err
		}
		return status.Error(codes.PermissionDenied, "个人空间通道身份已失效")
	}
	stopStream := context.AfterFunc(stream.Context(), cancel)
	defer stopStream()
	authCtx, authCancel := context.WithTimeout(lifetime, 3*time.Second)
	err = m.access.Authorize(authCtx)
	authCancel()
	if err != nil || lifetime.Err() != nil {
		return status.Error(codes.PermissionDenied, "个人空间授权已失效")
	}
	// Owner connections may remain bound to their context after Dial returns.
	// Bound only admission with the timer; preserve the context for the full flow.
	dialCtx, dialCancel := context.WithCancel(lifetime)
	dialTimer := time.AfterFunc(5*time.Second, dialCancel)
	target, err := m.access.Dial(dialCtx)
	dialTimer.Stop()
	defer dialCancel()
	if err != nil || target == nil || dialCtx.Err() != nil {
		if target != nil {
			target.Close()
		}
		return status.Error(codes.Unavailable, "个人空间 SMB 暂不可用")
	}
	defer target.Close()
	// A manual update may have cancelled the pending flow while the owner
	// authorized or dialled it. Never acknowledge a revoked flow.
	h.mu.Lock()
	if lifetime.Err() != nil || m.stopping || h.conns[a.ID] != m.agent {
		h.mu.Unlock()
		return status.Error(codes.PermissionDenied, "个人空间通道身份已失效")
	}
	pending.claimed = true
	h.mu.Unlock()
	closeTarget := context.AfterFunc(lifetime, func() { target.Close() })
	defer closeTarget()
	// Periodic authorization also fences active connections after revocation.
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
				checkCtx, c := context.WithTimeout(lifetime, 3*time.Second)
				err := m.access.Authorize(checkCtx)
				c()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	if err := stream.Send(&agentv1.TunnelFrame{Opened: true}); err != nil {
		return err
	}
	conn := tcpstream.New(lifetime, cancel, stream)
	defer conn.Close()
	tcpstream.Relay(conn, target)
	return nil
}
