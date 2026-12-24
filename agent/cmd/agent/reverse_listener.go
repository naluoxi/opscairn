package main

import (
	"context"
	"net"
	"sync"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

// The Connect handshake and accepted heartbeats refresh this shared lease.
// If only Connect stalls, healthy data RPCs must not keep sockets open.
// The session loop owns these fields. Timers only cancel their own context.
type reverseControlLease struct {
	ctx    context.Context
	cancel context.CancelFunc
	expiry *time.Timer
}

func (c *reverseControlLease) renew(parent context.Context) {
	if c.expiry != nil && c.expiry.Stop() {
		c.expiry.Reset(tcpstream.ReverseLease)
		return
	}
	c.close()
	c.ctx, c.cancel = context.WithCancel(parent)
	c.expiry = time.AfterFunc(tcpstream.ReverseLease, c.cancel)
}

func (c *reverseControlLease) close() {
	if c.expiry != nil {
		c.expiry.Stop()
		c.cancel()
		*c = reverseControlLease{}
	}
}

// A Connect command alone never opens a port. Exchange its one-time ticket
// for the authorized endpoint. No listener survives a stalled control RPC.
func runReverseListener(parent context.Context, client agentv1.AgentChannelClient, ticket *agentv1.ReverseTicket, slots chan struct{}) {
	if ticket.GetSessionId() == "" || ticket.GetToken() == "" {
		return
	}
	lease, cancel := context.WithCancel(parent)
	defer cancel()
	watchdog := time.AfterFunc(tcpstream.ReverseLease, cancel)
	defer watchdog.Stop()
	stream, err := client.ReverseListen(lease)
	if err != nil || stream.Send(tcpstream.ReverseClaim(ticket)) != nil {
		return
	}
	bind, err := stream.Recv()
	if err != nil || lease.Err() != nil {
		return
	}
	endpoint := bind.GetBind()
	addr, err := tcpstream.ReverseAddr(endpoint.GetAddress(), int(endpoint.GetPort()))
	if err != nil {
		return
	}
	network := "tcp6"
	if addr.IP.To4() != nil {
		network = "tcp4"
	}
	config := net.ListenConfig{KeepAlive: 15 * time.Second}
	ln, err := config.Listen(lease, network, addr.String())
	if err != nil {
		return
	}

	// The socket lifetime ends before acknowledging STOP. Keep only the
	// control stream alive until the Agent has confirmed the port is free.
	ctx, stop := context.WithCancel(lease)
	closeOnExpiry := context.AfterFunc(ctx, func() { ln.Close() })
	var workers sync.WaitGroup
	stopped := make(chan struct{})
	defer func() {
		stop()
		closeOnExpiry()
		ln.Close()
		workers.Wait()
		select {
		case <-stopped:
			if stream.Send(tcpstream.ReverseRequest(agentv1.ReverseListenRequest_SIGNAL_CLOSED)) == nil {
				// Wait for the Panel to consume the acknowledgement before
				// cancelling this RPC. The lease still bounds this wait.
				_, _ = stream.Recv()
			}
		default:
		}
	}()
	if ln.Addr().String() != addr.String() {
		return
	}
	replies := make(chan *agentv1.ReverseListenResponse)
	go func() {
		defer stop()
		for {
			frame, err := stream.Recv()
			if err != nil {
				return
			}
			if frame.GetState() == agentv1.ReverseListenResponse_SIGNAL_STOP {
				close(stopped)
				return
			}
			select {
			case replies <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()

	// Exactly one request is outstanding, including renewals. A successful
	// Send alone cannot extend a lease after network loss.
	exchange := func(request *agentv1.ReverseListenRequest) *agentv1.ReverseListenResponse {
		if ctx.Err() != nil || stream.Send(request) != nil {
			return nil
		}
		select {
		case frame := <-replies:
			watchdog.Reset(tcpstream.ReverseLease)
			return frame
		case <-ctx.Done():
			return nil
		}
	}
	confirm := func(signal agentv1.ReverseListenRequest_Signal) bool {
		reply := exchange(tcpstream.ReverseRequest(signal))
		return reply.GetState() == agentv1.ReverseListenResponse_SIGNAL_ACTIVE
	}
	if !confirm(agentv1.ReverseListenRequest_SIGNAL_READY) {
		return
	}

	incoming := make(chan net.Conn)
	workers.Go(func() { acceptReverse(ctx, ln, slots, incoming) })
	tick := time.NewTicker(tcpstream.ReverseRenewInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !confirm(agentv1.ReverseListenRequest_SIGNAL_RENEW) {
				return
			}
		case socket, ok := <-incoming:
			if !ok {
				return
			}
			reply := exchange(tcpstream.ReversePeer(socket.RemoteAddr().(*net.TCPAddr)))
			child := reply.GetChild()
			if child.GetSessionId() == "" || child.GetToken() == "" {
				socket.Close()
				<-slots
				if reply.GetState() != agentv1.ReverseListenResponse_SIGNAL_BUSY {
					return
				}
				continue
			}
			workers.Go(func() {
				defer func() { <-slots }()
				bridgeTunnel(ctx, client, socket, child.SessionId, child.Token)
			})
		}
	}
}

func acceptReverse(ctx context.Context, ln net.Listener, slots chan struct{}, incoming chan<- net.Conn) {
	defer close(incoming)
	ipv4 := ln.Addr().(*net.TCPAddr).IP.To4() != nil
	for {
		socket, err := ln.Accept()
		if err != nil {
			return
		}
		if (socket.RemoteAddr().(*net.TCPAddr).IP.To4() != nil) != ipv4 {
			socket.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			socket.Close()
			continue
		}
		select {
		case incoming <- socket:
		case <-ctx.Done():
			socket.Close()
			<-slots
			return
		}
	}
}
