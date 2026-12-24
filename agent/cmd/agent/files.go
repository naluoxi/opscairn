package main

import (
	"context"
	"os"
	"runtime"

	"github.com/naluoxi/opscairn/agent/internal/filemanager"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"github.com/pkg/sftp"
)

// This manager coordinates only this Agent's native human file requests.
var humanFiles = filemanager.New()

func init() {
	agentCapabilities = append(agentCapabilities, filemanagement.SFTPEOFCapability)
	if filemanager.Supported() {
		agentCapabilities = append(agentCapabilities, filemanagement.Capability)
	}
	if filemanager.UploadSupported() {
		agentCapabilities = append(agentCapabilities, filemanagement.UploadCapability)
	}
	if runtime.GOOS == "linux" {
		agentCapabilities = append(agentCapabilities, filemanagement.MoveCapability)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		agentCapabilities = append(agentCapabilities, filemanagement.TextCapability)
	}
}

// SFTP runs inside authenticated mTLS; it never opens a local TCP listener.
// HOME is the initial directory, not an access sandbox.
func runFiles(ctx context.Context, client agentv1.AgentChannelClient, open *agentv1.FileOpen) {
	if open.GetSessionId() == "" || open.GetToken() == "" {
		return
	}
	var home string
	var err error
	if !open.GetNativeOperations() {
		home, err = os.UserHomeDir()
		if err != nil {
			return
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.Files(ctx)
	if err != nil {
		return
	}
	if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.GetSessionId(), Token: open.GetToken(), Opened: true}); err != nil {
		return
	}
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	if open.GetNativeOperations() {
		humanFiles.Serve(ctx, conn)
		return
	}
	server, err := sftp.NewServer(conn, sftp.WithServerWorkingDirectory(home), sftp.WindowsRootEnumeratesDrives())
	if err != nil {
		return
	}
	defer server.Close()
	if err := server.Serve(); err == nil && ctx.Err() == nil && conn.CloseWrite() == nil {
		// The receive pump has consumed EOF. Wait for the panel to finish
		// the RPC so cancellation cannot discard the last replies or EOF.
		_, _ = stream.Recv()
	}
}
