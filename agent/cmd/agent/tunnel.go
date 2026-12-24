package main

import (
	"context"
	"io"
	"net"
	"strconv"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

func runTunnel(ctx context.Context, client agentv1.AgentChannelClient, open *agentv1.TunnelOpen) {
	if net.ParseIP(open.GetAddress()) == nil || open.GetPort() == 0 || open.GetPort() > 65535 ||
		open.GetSessionId() == "" || open.GetToken() == "" {
		return
	}
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
	target, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(open.GetAddress(), strconv.Itoa(int(open.GetPort()))))
	if err != nil {
		return
	}
	bridgeTunnel(ctx, client, target, open.GetSessionId(), open.GetToken())
}

func bridgeTunnel(ctx context.Context, client agentv1.AgentChannelClient, target net.Conn, sessionID, token string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer target.Close()
	stop := context.AfterFunc(ctx, func() { target.Close() })
	defer stop()
	stream, err := client.Tunnel(ctx)
	if err != nil {
		return
	}
	if err := stream.Send(&agentv1.TunnelFrame{SessionId: sessionID, Token: token, Opened: true}); err != nil {
		return
	}
	conn := tcpstream.New(ctx, cancel, stream)
	finished := make(chan struct{})
	defer func() {
		conn.Close() // cancels ctx and unblocks the TCP read
		<-finished
	}()
	go func() {
		defer close(finished)
		if _, err := io.Copy(conn, target); err != nil || conn.CloseWrite() != nil {
			cancel()
		}
	}()
	if _, err := io.Copy(target, conn); err != nil || ctx.Err() != nil {
		return
	}
	tcp, ok := target.(interface{ CloseWrite() error })
	if !ok || tcp.CloseWrite() != nil {
		return
	}
	// tcpstream's receive pump has yielded EOF and will not read again.
	// Wait for the Panel to finish the RPC. Cancelling as soon as the last
	// Send returns can discard queued bytes. If the Panel closes the stream
	// before the target replies, this also wakes up a blocked TCP read.
	_, _ = stream.Recv()
}
