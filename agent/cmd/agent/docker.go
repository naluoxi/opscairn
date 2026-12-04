package main

import (
	"context"
	"runtime"

	"github.com/naluoxi/opscairn/agent/internal/dockermanager"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

var dockerManager dockermanager.Manager

func init() {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		agentCapabilities = append(agentCapabilities, dockermanagement.Capability, dockermanagement.QueryCapability)
	}
}
func runDocker(ctx context.Context, client agentv1.AgentChannelClient, open *agentv1.FileOpen) {
	if (runtime.GOOS != "linux" && runtime.GOOS != "darwin") || open.GetSessionId() == "" || open.GetToken() == "" {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.Docker(ctx)
	if err != nil {
		return
	}
	if stream.Send(&agentv1.TunnelFrame{SessionId: open.GetSessionId(), Token: open.GetToken(), Opened: true}) != nil {
		return
	}
	connection := tcpstream.New(ctx, cancel, stream)
	defer connection.Close()
	dockerManager.Serve(ctx, connection)
}
