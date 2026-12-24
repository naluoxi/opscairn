package agentapi

import (
	"context"
	"crypto/subtle"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ReverseListen is a lease for a single pending bind on this Connect generation.
// Forwarded bytes never enter this stream or the Connect heartbeat queue.
func (s *Server) ReverseListen(stream agentv1.AgentChannel_ReverseListenServer) error {
	agent := agentFromContext(stream.Context())
	if agent == nil {
		return status.Error(codes.Unauthenticated, "缺少 Agent 身份")
	}
	h := s.hub
	if !h.reserveStream(agent.ID) {
		return status.Error(codes.ResourceExhausted, "TCP 通道已满")
	}
	defer h.releaseStream(agent.ID)

	events := reverseEvents(stream)
	var ticket *agentv1.ReverseTicket
	select {
	case first := <-events:
		ticket = first.GetTicket()
		if ticket == nil {
			return status.Error(codes.InvalidArgument, "无效的 TCP 监听首帧")
		}
	case <-time.After(5 * time.Second):
		return status.Error(codes.DeadlineExceeded, "TCP 监听认证超时")
	case <-stream.Context().Done():
		return stream.Context().Err()
	}

	var owner *pendingTunnel
	denied := status.Error(codes.PermissionDenied, "TCP 监听身份已失效或令牌已消费")
	ctx, stop := context.WithTimeout(stream.Context(), 3*time.Second)
	err := h.withActiveAgent(ctx, agent.ID, func(c *agentConn) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		p := h.tunnels[ticket.SessionId]
		if p == nil || p.listener == nil || p.claimed || p.ctx.Err() != nil || p.agent != c || c != h.conns[agent.ID] ||
			subtle.ConstantTimeCompare([]byte(p.token), []byte(ticket.Token)) != 1 {
			return denied
		}
		p.claimed = true
		owner = p
		return nil
	})
	stop()
	if owner != nil {
		defer close(owner.listener.stopped)
		defer owner.cancel()
	}
	if err != nil || owner == nil || owner.ctx.Err() != nil {
		return denied
	}
	if err = sendReverse(stream, tcpstream.ReverseBind(owner.listener.addr)); err != nil {
		return err
	}
	return h.serveReverse(owner, stream, events)
}

func (h *Hub) serveReverse(owner *pendingTunnel, stream agentv1.AgentChannel_ReverseListenServer, events <-chan *agentv1.ReverseListenRequest) error {
	timer := time.NewTimer(tcpstream.ReverseLease)
	defer timer.Stop()
	l := owner.listener
	bound := false
	for {
		select {
		case <-l.ctx.Done():
			return l.stopRemote(stream, events)
		case <-owner.agent.stop:
			return status.Error(codes.Unavailable, "Agent 已断开")
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-timer.C:
			return status.Error(codes.DeadlineExceeded, "TCP 监听租约已过期")
		case frame := <-events:
			if frame == nil {
				return status.Error(codes.Unavailable, "Agent TCP 监听已断开")
			}
			if l.ctx.Err() != nil {
				return l.stopRemote(stream, events)
			}
			reply := tcpstream.ReverseResponse(agentv1.ReverseListenResponse_SIGNAL_ACTIVE)
			switch {
			case !bound:
				if frame.GetState() != agentv1.ReverseListenRequest_SIGNAL_READY {
					return status.Error(codes.FailedPrecondition, "Agent 未建立 TCP 监听")
				}
			case frame.GetPeer() != nil:
				e := frame.GetPeer()
				peer, err := tcpstream.ReverseAddr(e.Address, int(e.Port))
				if err != nil || peer.IP.IsUnspecified() || (peer.IP.To4() == nil) != (l.addr.IP.To4() == nil) {
					return status.Error(codes.InvalidArgument, "无效的 TCP 来源地址")
				}
				reply = h.reverseChild(owner, peer)
			case frame.GetState() != agentv1.ReverseListenRequest_SIGNAL_RENEW:
				return status.Error(codes.InvalidArgument, "无效的 TCP 监听请求")
			}
			if err := sendReverse(stream, reply); err != nil {
				return err
			}
			if !bound {
				bound = true
				close(l.ready)
			}
			timer.Reset(tcpstream.ReverseLease)
		}
	}
}

func (l *reverseListener) stopRemote(stream agentv1.AgentChannel_ReverseListenServer, events <-chan *agentv1.ReverseListenRequest) error {
	if err := sendReverse(stream, tcpstream.ReverseResponse(agentv1.ReverseListenResponse_SIGNAL_STOP)); err != nil {
		return err
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-events:
			if frame == nil {
				return status.Error(codes.Unavailable, "Agent 已断开")
			}
			// One peer or renewal may already have been sent before STOP arrived.
			if frame.GetState() == agentv1.ReverseListenRequest_SIGNAL_CLOSED {
				l.confirmed = true
				return nil
			}
		case <-timer.C:
			return status.Error(codes.DeadlineExceeded, "关闭 TCP 监听超时")
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

// Return the handler on timeout even when an authenticated peer stops reading.
// gRPC then cancels the stream, releasing blocked Send and Recv calls.
func sendReverse(stream agentv1.AgentChannel_ReverseListenServer, frame *agentv1.ReverseListenResponse) error {
	sent := make(chan error, 1)
	go func() { sent <- stream.Send(frame) }()
	select {
	case err := <-sent:
		return err
	case <-stream.Context().Done():
		return stream.Context().Err()
	case <-time.After(2 * time.Second):
		return status.Error(codes.DeadlineExceeded, "TCP 监听响应超时")
	}
}

func reverseEvents(stream agentv1.AgentChannel_ReverseListenServer) <-chan *agentv1.ReverseListenRequest {
	events := make(chan *agentv1.ReverseListenRequest)
	go func() {
		defer close(events)
		for {
			frame, err := stream.Recv()
			if err != nil {
				return
			}
			select {
			case events <- frame:
			case <-stream.Context().Done():
				return
			}
		}
	}()
	return events
}
