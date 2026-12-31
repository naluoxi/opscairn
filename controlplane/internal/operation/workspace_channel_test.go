package operation_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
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
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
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
	// Settings can manage the volume without reading another user's files.
	target := sandboxapi.Management{Instance: fmt.Sprintf("%032x", 1), Revision: fmt.Sprintf("%032x", 2)}
	_, err = f.db.Exec("UPDATE ai_conversations SET title='private' WHERE id=$1", f.conversation)
	must(err)
	for _, owner := range []bool{true, false} {
		actor, chat := f.actor, f.conversation
		if !owner {
			actor, chat = f.admin, 0
		}
		go func() {
			items, err := node.Inventory(ctx, actor, chat)
			if err == nil && (len(items) != 1 || items[0].Owned != owner || items[0].Conversation != f.conversation ||
				items[0].WorkspaceID != "" || items[0].Instance != target.Instance ||
				(owner && items[0].Title != "private") || (!owner && items[0].Title != "")) {
				err = errors.New("incorrect workspace inventory or exposed private metadata")
			}
			done <- err
		}()
		req, err := stream.Recv()
		must(err)
		var list workspace.Request
		must(json.Unmarshal(req.GetRequestJson(), &list))
		if list.Tool != "inventory" || len(list.IDs) != 1 || list.IDs[0] != dispatched.WorkspaceID {
			t.Fatal("wrong inventory dispatch")
		}
		value, err := json.Marshal([]workspace.Volume{{WorkspaceID: list.IDs[0], Instance: target.Instance}})
		must(err)
		reply, err := json.Marshal(workspace.Result{Value: value})
		must(err)
		must(stream.Send(&pb.Event{Id: req.Id, Body: &pb.Event_ResultJson{ResultJson: reply}}))
		must(<-done)
	}
	for _, action := range []string{"browse", "preview", "download"} {
		target.Action = action
		for _, asAdmin := range []bool{true, false} {
			var export func(context.Context, int64, []byte) error
			if action == "download" {
				export = func(context.Context, int64, []byte) error { return nil }
			}
			if _, err = node.Manage(ctx, f.admin, f.conversation, asAdmin, target, export); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("cross-user %s as admin=%v: %v", action, asAdmin, err)
			}
		}
	}
	// The guard must survive an uncertain pin and be cleared by a confirmed unpin.
	manage := func(action, code string) {
		t.Helper()
		input := target
		input.Action = action
		go func() {
			result, err := node.Manage(ctx, f.admin, f.conversation, true, input, nil)
			if err == nil && result.Code != code {
				err = errors.New("wrong management response")
			}
			done <- err
		}()
		req, err := stream.Recv()
		must(err)
		var command workspace.Request
		must(json.Unmarshal(req.GetRequestJson(), &command))
		if command.Tool != action || command.Instance != target.Instance || command.WorkspaceID != dispatched.WorkspaceID {
			t.Fatal("wrong management dispatch")
		}
		reply, err := json.Marshal(workspace.Result{Code: code})
		must(err)
		must(stream.Send(&pb.Event{Id: req.Id, Body: &pb.Event_ResultJson{ResultJson: reply}}))
		must(<-done)
	}
	guarded := func() bool {
		var ok bool
		must(f.db.QueryRow("SELECT pin_guard<>'' FROM ai_workspace_volumes WHERE workspace_id=$1", dispatched.WorkspaceID).Scan(&ok))
		return ok
	}
	manage("pin", "workspace_changed")
	if guarded() {
		t.Fatal("rejected pin changed deletion policy")
	}
	manage("pin", "workspace_timeout")
	if !guarded() {
		t.Fatal("lost confirmation guard on timeout")
	}
	manage("unpin", "")
	if guarded() {
		t.Fatal("confirmed unpin retained confirmation guard")
	}
	manage("pin", "")
	manage("remove_pinned", "workspace_storage_unavailable")
	if !guarded() {
		t.Fatal("failed deletion journal cleared confirmation guard")
	}
	manage("remove_pinned", "workspace_cleanup_pending")
	if guarded() {
		t.Fatal("journaled deletion carried the pin over to a future volume")
	}
	var pendingDeletions int
	must(f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='ai.workspace.remove_pinned'
 AND detail->>'outcome'='dispatched' AND detail->>'reason_code'='cleanup_pending'`).Scan(&pendingDeletions))
	if pendingDeletions != 1 {
		t.Fatal("pending volume deletion was not audited")
	}
	// Round-trip real encrypted storage over the shared mTLS channel.
	// The test peer sends deterministic binary data in bounded frames.
	f.execution.WithWorkspace(node).WithLibrary(ailibrary.New(f.db, f.ids, f.vault, t.TempDir()))
	_, err = f.db.Exec("UPDATE ai_conversations SET tool_version=$1 WHERE id=$2", operation.InlineSessionToolVersion, f.conversation)
	must(err)
	var output operation.ExecutionOutcome
	start := func(action, args string) uint64 {
		tool := f.ids.NewID()
		_, err := f.db.Exec("INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments) VALUES($1,$2,$3,$4,'running',$5)", tool, f.turn, fmt.Sprint(tool), action, f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), []byte(args)))
		must(err)
		go func() {
			out, e := f.execution.Execute(ctx, f.actor, f.token, f.conversation, tool, action, json.RawMessage(args), nil)
			output = out
			done <- e
		}()
		request, e := stream.Recv()
		must(e)
		var decoded workspace.Request
		must(json.Unmarshal(request.GetRequestJson(), &decoded))
		if decoded.Tool != action || decoded.WorkspaceID != dispatched.WorkspaceID {
			t.Fatal("wrong transfer binding")
		}
		return request.Id
	}
	complete := func(id uint64) {
		must(stream.Send(&pb.Event{Id: id, Body: &pb.Event_ResultJson{ResultJson: []byte(`{"value":{}}`)}}))
		must(<-done)
		if output.Failed {
			t.Fatal(string(output.Data))
		}
	}
	size := int64(2*workspace.TransferChunk + 3)
	if os.Getenv("OPSCAIRN_LARGE_FILE_TEST") == "1" {
		size = workspace.MaxTransferBytes
	}
	chunk := func(offset int64) []byte {
		return bytes.Repeat([]byte{byte(offset / workspace.TransferChunk)}, int(min(workspace.TransferChunk, size-offset)))
	}
	exportID := start("workspace_export", `{"path":"data.bin","description":"export","reason":"test"}`)
	for offset := int64(0); offset < size; offset += workspace.TransferChunk {
		must(stream.Send(&pb.Event{Id: exportID, Body: &pb.Event_ExportChunk{ExportChunk: &pb.ExportChunk{Size: size, Data: chunk(offset)}}}))
		ack, e := stream.Recv()
		must(e)
		if ack.Id != exportID || !ack.GetExportAck() {
			t.Fatal("missing export ack")
		}
	}
	complete(exportID)
	var delivered struct {
		ID string `json:"library_id"`
	}
	must(json.Unmarshal(output.Data, &delivered))
	if delivered.ID == "" {
		t.Fatal("no delivered file ID")
	}
	importID := start("workspace_import", fmt.Sprintf(`{"library_id":"%s","path":"copy.bin","description":"import","reason":"test"}`, delivered.ID))
	for offset := int64(0); offset < size; offset += workspace.TransferChunk {
		must(stream.Send(&pb.Event{Id: importID, Body: &pb.Event_PullImport{PullImport: true}}))
		block, e := stream.Recv()
		must(e)
		if block.Id != importID || !bytes.Equal(block.GetImportData(), chunk(offset)) {
			t.Fatalf("round trip mismatch at %d", offset)
		}
	}
	complete(importID)
	t.Logf("verified %d bytes via encrypted library and mTLS in each direction", size)
	// Even a complete last block must not be published until the final
	// result confirms the operation.
	broken := start("workspace_export", `{"path":"interrupted.bin","description":"export","reason":"test"}`)
	must(stream.Send(&pb.Event{Id: broken, Body: &pb.Event_ExportChunk{ExportChunk: &pb.ExportChunk{Size: 3, Data: []byte("abc")}}}))
	ack, e := stream.Recv()
	must(e)
	if ack.Id != broken || !ack.GetExportAck() {
		t.Fatal("missing export acknowledgement")
	}
	must(stream.Send(&pb.Event{Id: broken, Body: &pb.Event_ResultJson{ResultJson: []byte(`{"code":"workspace_cancelled","exit_code":-1}`)}}))
	must(<-done)
	var count int
	must(f.db.QueryRow("SELECT count(*) FROM ai_library_files WHERE name='interrupted.bin'").Scan(&count))
	if !output.Failed || count != 0 {
		t.Fatal("cancelled export published")
	}
	_, err = f.db.Exec("DELETE FROM ai_conversations WHERE id=$1", f.conversation)
	must(err)
	var detached bool
	must(f.db.QueryRow("SELECT conversation_id IS NULL FROM ai_workspace_volumes WHERE workspace_id=$1", dispatched.WorkspaceID).Scan(&detached))
	if !detached {
		t.Fatal("missing durable tombstone")
	}
}
