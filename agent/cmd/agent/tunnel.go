package main

import (
	"context"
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
	target, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(open.GetAddress(), strconv.Itoa(int(open.GetPort()))))
	if err != nil {
		return
	}
	defer target.Close()
	stop := context.AfterFunc(ctx, func() { target.Close() })
	defer stop()
	stream, err := client.Tunnel(ctx)
	if err != nil {
		return
	}
	if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.GetSessionId(), Token: open.GetToken(), Opened: true}); err != nil {
		return
	}
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	tcpstream.Relay(conn, target)
}
