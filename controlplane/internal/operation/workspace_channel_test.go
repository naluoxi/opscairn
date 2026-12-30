package operation_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// Exercise both identities on the production shared TLS listener. The peer
// emulates a Connector and returns synthetic results without running a shell.
func TestWorkspaceSharedListener(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ca, err := pki.LoadOrCreateCA(ctx, f.db)
	must(err)
	enroll := enrollment.NewService(f.db, time.Hour, ca, f.ids)
	node := sandboxapi.New(f.db, auth.NewService(f.db, time.Hour, 4, f.ids), enroll.Authorities(), f.settings)
	cfg, err := enroll.Authorities().ServerTLSConfig(ctx, []string{workspace.ServerName})
	must(err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), agentapi.StreamAuth(enroll))
	pb.RegisterSandboxChannelServer(server, node)
	agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(enroll, nil, agentapi.NewHub()))
	go server.Serve(listener)
	defer server.Stop()
	dial := func(cert, key string) *grpc.ClientConn {
		pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
		must(err)
		config := &tls.Config{RootCAs: ca.CertPool(), ServerName: workspace.ServerName, Certificates: []tls.Certificate{pair}}
		cc, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(config)))
		must(err)
		t.Cleanup(func() { cc.Close() })
		return cc
	}
	token, _, err := node.Registration(ctx, f.admin)
	must(err)
	if _, err = enroll.Enroll(ctx, token, enrollment.EnrollReported{}); err == nil {
		t.Fatal("agent accepted sandbox enrollment")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	must(err)
	id, err := node.Enroll(ctx, workspace.Enrollment{Token: token, PublicKey: pub})
	must(err)
	der, err := x509.MarshalECPrivateKey(key)
	must(err)
	cc := dial(id.Certificate, string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})))
	wrong, err := agentv1.NewAgentChannelClient(cc).Connect(ctx)
	must(err)
	if _, err = wrong.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Fatal("sandbox identity on AgentChannel", err)
	}
	_, err = f.db.Exec("INSERT INTO hosts(id,name) VALUES(500,'agent'); INSERT INTO agents(id,host_id,credential_hash) VALUES('test-agent',500,'fixture')")
	must(err)
	cert, private, err := ca.IssueClientCert("test-agent")
	must(err)
	other, err := pb.NewSandboxChannelClient(dial(cert, private)).Connect(ctx)
	must(err)
	if _, err = other.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Fatal("agent on SandboxChannel", err)
	}
	connect := func(protocol uint32) pb.SandboxChannel_ConnectClient {
		stream, err := pb.NewSandboxChannelClient(cc).Connect(ctx)
		must(err)
		must(stream.Send(&pb.Event{Body: &pb.Event_Hello{Hello: &pb.Hello{Version: "test", Protocol: protocol}}}))
		return stream
	}
	if _, err = connect(1).Recv(); status.Code(err) != codes.FailedPrecondition || node.Available() {
		t.Fatal("incompatible protocol", err)
	}
	stream := connect(workspace.Protocol)
	msg, err := stream.Recv()
	must(err)
	if len(msg.GetConfigureJson()) == 0 || node.Available() {
		t.Fatal("missing handshake gate")
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true}`)}}))
	for !node.Available() && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	initial, err := node.Status(ctx, f.admin)
	must(err)
	if initial.AppliedRevision == nil || *initial.AppliedRevision != initial.ConfigRevision ||
		initial.AppliedConfig == nil || *initial.AppliedConfig != initial.Config {
		t.Fatal("missing initial configuration acknowledgement", initial)
	}
	next := initial.Config
	next.CPU++
	pending, err := node.Configure(ctx, f.admin, next, initial.ConfigRevision)
	must(err)
	if pending.ConfigRevision != initial.ConfigRevision+1 || *pending.AppliedConfig != initial.Config || node.Available() {
		t.Fatal("unsynchronized settings reported as applied")
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true}`)}}))
	msg, err = stream.Recv()
	must(err)
	if len(msg.GetConfigureJson()) == 0 {
		t.Fatal("missing config update")
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true,"config_pending":true}`)}}))
	for ctx.Err() == nil {
		state, err := node.Status(ctx, f.admin)
		must(err)
		if state.Resources.ConfigPending {
			if state.Resources.Ready || node.Available() || *state.AppliedRevision != initial.ConfigRevision {
				t.Fatal("failed config persistence acknowledged")
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true}`)}}))
	for !node.Available() && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	applied, err := node.Status(ctx, f.admin)
	must(err)
	if applied.AppliedRevision == nil || *applied.AppliedRevision != pending.ConfigRevision ||
		applied.AppliedConfig == nil || *applied.AppliedConfig != next {
		t.Fatal("node did not acknowledge the latest revision", applied)
	}
	req := workspace.Request{Tool: "workspace_list"}
	if _, err = node.Execute(ctx, f.admin.ID, f.conversation, req, nil); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("cross-owner call", err)
	}
	done := make(chan error, 1)
	go func() { _, err := node.Execute(ctx, f.actor.ID, f.conversation, req, nil); done <- err }()
	msg, err = stream.Recv()
	must(err)
	var dispatched workspace.Request
	must(json.Unmarshal(msg.GetRequestJson(), &dispatched))
	if len(dispatched.WorkspaceID) != 32 || dispatched.Tool != req.Tool {
		t.Fatal("missing volume key")
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResultJson{ResultJson: []byte(`{"value":{"entries":[]}}`)}}))
	must(<-done)
	_, err = f.db.Exec("DELETE FROM ai_conversations WHERE id=$1", f.conversation)
	must(err)
	var detached bool
	must(f.db.QueryRow("SELECT conversation_id IS NULL FROM ai_workspace_volumes WHERE workspace_id=$1", dispatched.WorkspaceID).Scan(&detached))
	if !detached {
		t.Fatal("missing durable tombstone")
	}
}
