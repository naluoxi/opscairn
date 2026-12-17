package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	mountmanager "github.com/naluoxi/opscairn/agent/internal/personalspace"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Model a connection which remains healthy after receiving committed but
// never delivers its terminal receipt. Heartbeats must not extend the wait.
type lostReceiptClient struct {
	agentv1.AgentChannelClient
}

func (lostReceiptClient) Connect(ctx context.Context, _ ...grpc.CallOption) (agentv1.AgentChannel_ConnectClient, error) {
	return &lostReceiptStream{ctx: ctx}, nil
}

type lostReceiptStream struct {
	grpc.ClientStream
	ctx  context.Context
	sent int
}

func (s *lostReceiptStream) Send(*agentv1.AgentMessage) error { return nil }
func (s *lostReceiptStream) CloseSend() error                 { return nil }
func (s *lostReceiptStream) Recv() (*agentv1.ControlMessage, error) {
	s.sent++
	switch s.sent {
	case 1:
		return &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_ServerHello{ServerHello: &agentv1.ServerHello{AllowedCapabilities: []string{updateCapability}}}}, nil
	case 2:
		return &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_Update{Update: &agentv1.UpdateCommand{Action: "commit"}}}, nil
	}
	select {
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case <-time.After(time.Second):
		return &agentv1.ControlMessage{Payload: &agentv1.ControlMessage_Ack{Ack: &agentv1.Ack{Accepted: true}}}, nil
	}
}

type committedTestUpdater struct{ *serviceUpdater }

func (u committedTestUpdater) command(ctx context.Context, cmd *agentv1.UpdateCommand, s *updateSession) {
	if cmd.Action == "commit" {
		u.record.Phase = "committed"
		u.digest = u.record.Target.BinarySha256
		if err := u.persist(); err != nil {
			panic(err)
		}
		s.send(ctx, u.report())
	}
}

func TestUpdateMissingReceiptReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		u := committedTestUpdater{testUpdater(t, "trial")}
		start := time.Now()
		err := runSession(ctx, lostReceiptClient{}, &agentState{}, &executionManager{instance: "trial"}, u, func() *mountmanager.Manager {
			t.Fatal("trial admitted business before acknowledgement")
			return nil
		})
		if err == nil || err.Error() != "update receipt timed out" || time.Since(start) != 15*time.Second {
			t.Fatalf("did not reconnect after missing receipt: %v, wait %s", err, time.Since(start))
		}
		if u.hello().Phase != "committed" || u.blocked() {
			t.Fatal("lost committed evidence or blocked old Panel")
		}
	})
}

func TestUpdateApplyRechecksBusyAndPermit(t *testing.T) {
	u := testUpdater(t, "staged")
	out := make(chan *agentv1.AgentMessage, 1)
	s := &updateSession{instance: "old", output: out, busy: func() bool { return true }}
	target := u.record.Target
	cmd := &agentv1.UpdateCommand{Action: "apply", TaskId: target.TaskId, Attempt: target.Attempt, Instance: target.Instance,
		Version: target.Version, Commit: target.Commit, BinarySha256: target.BinarySha256, ExpiresUnix: time.Now().Add(-time.Minute).Unix()}
	u.command(t.Context(), cmd, s)
	if len(out) != 0 || !u.blocked() {
		t.Fatal("accepted expired permit")
	}
	cmd.ExpiresUnix = time.Now().Add(time.Minute).Unix()
	cmd.Manual = true
	u.command(t.Context(), cmd, s)
	if len(out) != 0 || !u.blocked() {
		t.Fatal("accepted different actor")
	}
	cmd.Manual = false
	u.command(t.Context(), cmd, s)
	if len(out) != 1 || (<-out).GetUpdate().Reason != "active_sessions" || u.blocked() {
		t.Fatal("did not release automatic upgrade when busy")
	}
}

type updateReceiptServer struct {
	agentv1.UnimplementedAgentChannelServer
}

func (updateReceiptServer) Connect(stream agentv1.AgentChannel_ConnectServer) error {
	msg, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := msg.GetHello()
	report := hello.GetUpdate()
	if report.GetTaskId() != "task" || report.GetAttempt() != "attempt" {
		return errors.New("lost update record")
	}
	welcome := &agentv1.ServerHello{}
	if hello.ExecutionInstance != "legacy" {
		welcome.AllowedCapabilities = []string{updateCapability}
	}
	if err := stream.Send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_ServerHello{ServerHello: welcome}}); err != nil {
		return err
	}
	send := func(action string) error {
		cmd := &agentv1.UpdateCommand{Action: action, Instance: hello.ExecutionInstance, TaskId: report.TaskId, Attempt: report.Attempt}
		return stream.Send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_Update{Update: cmd}})
	}
	if report.Phase == "trial" {
		if err := send("commit"); err != nil {
			return err
		}
		msg, err = stream.Recv()
		if err != nil || msg.GetUpdate().GetPhase() != "committed" {
			return errors.New("missing committed report")
		}
		return nil // Deliberately disconnect before sending receipt.
	}
	if report.Phase != "committed" || report.State != "disabled" {
		return errors.New("expected committed build with local veto")
	}
	if hello.ExecutionInstance != "legacy" {
		if err := send("receipt"); err != nil {
			return err
		}
	}
	// An invalid mount command receives a status without performing any mount.
	if err := stream.Send(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_PersonalMount{PersonalMount: &agentv1.PersonalMountCommand{}}}); err != nil {
		return err
	}
	for {
		msg, err = stream.Recv()
		if err != nil {
			return err
		}
		if msg.GetPersonalMountStatus().GetCode() == "invalid_mount_command" {
			return nil
		}
	}
}

func TestUpdateCommittedReconnectMTLS(t *testing.T) {
	ca := newTestCA(t)
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	cert := func(client bool) []tls.Certificate {
		pair, err := tls.X509KeyPair(ca.leaf(t, client, false, false))
		if err != nil {
			t.Fatal(err)
		}
		return []tls.Certificate{pair}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: cert(false), ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12})))
	agentv1.RegisterAgentChannelServer(server, updateReceiptServer{})
	go server.Serve(listener)
	defer server.Stop()
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, Certificates: cert(true), MinVersion: tls.VersionTLS12})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	u := testUpdater(t, "trial")
	connect := func(instance string, updater remoteUpdater) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := runSession(ctx, agentv1.NewAgentChannelClient(conn), &agentState{AgentID: u.agentID}, &executionManager{instance: instance}, updater, func() *mountmanager.Manager { return nil })
		if !errors.Is(err, io.EOF) {
			t.Fatalf("%s did not finish: %v", instance, err)
		}
	}
	connect("trial", committedTestUpdater{u})
	u.options.disabled = true
	for _, instance := range []string{"legacy", "current"} {
		u.record = nil
		if err := u.restore(u.live, updateHandoff{}); err != nil {
			t.Fatal(err)
		}
		connect(instance, u)
	}
	if u.record != nil {
		t.Fatal("committed record was not acknowledged")
	}
	if _, err := os.Stat(u.journal); !os.IsNotExist(err) {
		t.Fatal("journal retained after receipt")
	}
}

func TestUpdateOpenRCOverrides(t *testing.T) {
	for _, name := range []string{"opscairn-agent", "opscairn-agent.default"} {
		dir := t.TempDir()
		if openRCOverride(dir) {
			t.Fatal("unmodified configuration rejected")
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if !openRCOverride(dir) {
			t.Fatalf("ignored override %s", name)
		}
	}
}
