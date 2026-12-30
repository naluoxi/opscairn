package api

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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func TestWorkspaceRevokeHTTPAndTLS(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ids, err := idgen.New(987)
	must(err)
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	_, admin, err := audit.Authenticate(ctx, f.admin.Username, f.adminPassword)
	must(err)
	_, member, err := audit.Authenticate(ctx, f.member.Username, f.memberPassword)
	must(err)
	settings := systemsettings.New(f.db, audit)
	ca := f.service.Authorities()
	node := sandboxapi.New(f.db, audit, ca, settings)
	router := gin.New()
	must(NewServer(f.metrics, time.Minute, agentapi.NewHub(), audit, authz.NewService(f.db, audit, ids), false, time.Hour, false).
		WithAgentEnrollment(f.service, nil, config.Enrollment{AgentEndpoint: "agent.example.com:19091"}).
		WithSettings(settings).WithSandbox(node, ":9091").Register(router))
	const base = "/api/settings/ai-workspace"
	const origin = "http://example.com"
	revoke := func(actor, from, identity string, want int) {
		t.Helper()
		body, err := json.Marshal(gin.H{"identity": identity})
		must(err)
		req := httptest.NewRequest(http.MethodPost, base+"/revoke", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", from)
		if actor != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: actor})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("revoke got %d, want %d: %s", rec.Code, want, rec.Body)
		}
	}
	current := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, base, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: admin})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var state struct {
			Identity   string `json:"identity"`
			Registered bool   `json:"registered"`
		}
		must(json.Unmarshal(rec.Body.Bytes(), &state))
		if rec.Code != 200 || state.Registered != (state.Identity != "") {
			t.Fatal("inconsistent Workspace registration", rec.Code, state)
		}
		return state.Identity
	}
	cfg, err := ca.ServerTLSConfig(ctx, []string{workspace.ServerName})
	must(err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), agentapi.StreamAuth(f.service))
	pb.RegisterSandboxChannelServer(server, node)
	go server.Serve(listener)
	defer server.Stop()
	dial := func(transport *tls.Config) pb.SandboxChannelClient {
		t.Helper()
		cc, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(transport)))
		must(err)
		t.Cleanup(func() { cc.Close() })
		return pb.NewSandboxChannelClient(cc)
	}
	enroll := func() *tls.Config {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(err)
		pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		must(err)
		req := httptest.NewRequest(http.MethodPost, base+"/registration", nil)
		req.Header.Set("Origin", origin)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: admin})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var registration struct {
			Token    string `json:"token"`
			Endpoint string `json:"grpc_endpoint"`
			Port     int    `json:"grpc_port"`
		}
		must(json.Unmarshal(rec.Body.Bytes(), &registration))
		if rec.Code != 200 || registration.Endpoint != "agent.example.com:19091" || registration.Port != 9091 {
			t.Fatal("missing advertised endpoint or listener port", rec.Code)
		}
		id, err := node.Enroll(ctx, workspace.Enrollment{Token: registration.Token, PublicKey: pub})
		must(err)
		der, err := x509.MarshalECPrivateKey(key)
		must(err)
		pair, err := tls.X509KeyPair([]byte(id.Certificate), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
		must(err)
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM([]byte(id.TrustBundle))
		return &tls.Config{RootCAs: roots, ServerName: workspace.ServerName, MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	}
	hello := &pb.Event{Body: &pb.Event_Hello{Hello: &pb.Hello{Version: "test", Protocol: workspace.Protocol}}}
	connect := func(client pb.SandboxChannelClient) pb.SandboxChannel_ConnectClient {
		t.Helper()
		stream, err := client.Connect(ctx)
		must(err)
		must(stream.Send(hello))
		config, err := stream.Recv()
		must(err)
		must(stream.Send(&pb.Event{Id: config.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true}`)}}))
		for !node.Available() && ctx.Err() == nil {
			time.Sleep(5 * time.Millisecond)
		}
		must(ctx.Err())
		return stream
	}
	// Use the same chat before and after revocation. The replacement must
	// receive a fresh workspace ID, never an old volume or its cleanup request.
	_, err = f.db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
VALUES(1,'test','responses','http://127.0.0.1:1/v1','test','test',1,'default','')`)
	must(err)
	_, err = f.db.Exec("INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(8,$1,1,1,'test')", f.admin.ID)
	must(err)
	list := func(stream pb.SandboxChannel_ConnectClient) string {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			res, err := node.Execute(ctx, f.admin.ID, 8, workspace.Request{Tool: "workspace_list"}, nil)
			if err == nil && (res.Code != "" || string(res.Value) != `{"entries":[]}`) {
				err = errors.New("missing empty workspace listing")
			}
			done <- err
		}()
		msg, err := stream.Recv()
		must(err)
		var request workspace.Request
		must(json.Unmarshal(msg.GetRequestJson(), &request))
		if request.Tool != "workspace_list" || request.WorkspaceID == "" {
			t.Fatal("unexpected command on Connector", request.Tool)
		}
		must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResultJson{ResultJson: []byte(`{"value":{"entries":[]}}`)}}))
		must(<-done)
		return request.WorkspaceID
	}
	previous := enroll()
	old := dial(previous)
	stream := connect(old)
	// Exercise administrator settings across HTTP, PostgreSQL and the live
	// authenticated stream. Legacy forms must not erase a configured policy.
	configure := func(actor string, withNetwork bool, want int) {
		t.Helper()
		state, err := node.Status(ctx, f.admin)
		must(err)
		c := state.Config
		if withNetwork {
			// Full-length notes and values can expand sixfold during JSON encoding.
			c.Network = &workspace.Network{Mode: "restricted"}
			for i := range 64 {
				c.Network.Rules = append(c.Network.Rules, workspace.Rule{
					IP: fmt.Sprintf("192.0.2.%d", i+1), Protocol: "tcp", Ports: "7890", Note: strings.Repeat("&", 256),
				})
				c.Network.Variables = append(c.Network.Variables, workspace.Variable{
					Name: fmt.Sprintf("QA%02d", i), Value: strings.Repeat("<", 252),
				})
			}
		} else {
			c.Network = nil
		}
		if !c.Valid() {
			t.Fatal("invalid fixture")
		}
		data, err := json.Marshal(struct {
			workspace.Config
			Revision idgen.Long `json:"config_revision"`
		}{c, state.ConfigRevision})
		must(err)
		req := httptest.NewRequest(http.MethodPut, base, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: actor})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("save settings got %d, want %d (%d bytes) %.120s", rec.Code, want, len(data), rec.Body.String())
		}
	}
	configure(member, true, 403)
	configure(admin, true, 200)
	msg, err := stream.Recv()
	must(err)
	var pushed workspace.Config
	must(json.Unmarshal(msg.GetConfigureJson(), &pushed))
	if pushed.Network == nil || pushed.Network.Mode != "restricted" ||
		len(pushed.Network.Rules) != 64 || pushed.Network.Rules[63].Note != strings.Repeat("&", 256) ||
		len(pushed.Network.Variables) != 64 || pushed.Network.Variables[63].Value != strings.Repeat("<", 252) {
		t.Fatal("missing network settings")
	}
	must(stream.Send(&pb.Event{Id: msg.Id, Body: &pb.Event_ResourcesJson{ResourcesJson: []byte(`{"ready":true}`)}}))
	for !node.Available() && ctx.Err() == nil {
		time.Sleep(5 * time.Millisecond)
	}
	must(ctx.Err())
	configure(admin, false, 409)
	id := current()
	if id == "" || id != previous.Certificates[0].Leaf.Subject.CommonName {
		t.Fatal("missing Connector identity")
	}
	_, err = old.RenewCertificate(ctx, &pb.RenewCertificateRequest{})
	must(err)
	volume := list(stream)
	_, err = f.db.Exec("INSERT INTO ai_workspace_volumes(workspace_id) VALUES('0123456789abcdef0123456789abcdef')")
	must(err)
	_, _, err = node.Registration(ctx, f.admin)
	must(err)
	revoke("", origin, id, 401)
	revoke(member, origin, id, 403)
	revoke(admin, "https://other.invalid", id, 403)
	revoke(admin, origin, "", 400)
	revoke(admin, origin, "sandbox:0123456789abcdef0123456789abcdef", 409)
	_, err = f.db.Exec("ALTER TABLE audit_logs ADD CONSTRAINT reject_revoke CHECK (action <> 'ai.workspace.revoke') NOT VALID")
	must(err)
	revoke(admin, origin, id, 500)
	if current() != id || !node.Available() || list(stream) != volume {
		t.Fatal("failed revoke changed the active binding")
	}
	_, err = f.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_revoke")
	must(err)
	revoke(admin, origin, id, 204)
	if _, err := stream.Recv(); err == nil || ctx.Err() != nil || node.Available() || current() != "" {
		t.Fatal("revoked stream still active or timed out", err)
	}
	revoke(admin, origin, id, 409)
	progress, err := ca.Status(ctx, f.admin)
	must(err)
	if progress.Workspace != nil {
		t.Fatal("revoked Connector still blocks CA rotation")
	}
	var cleared bool
	must(f.db.QueryRow("SELECT identity IS NULL AND key_hash IS NULL AND token_hash IS NULL FROM ai_workspace_node").Scan(&cleared))
	if !cleared {
		t.Fatal("stale enrollment state")
	}
	var count int
	must(f.db.QueryRow("SELECT count(*) FROM ai_workspace_volumes").Scan(&count))
	if count != 0 {
		t.Fatal("old volume mapping or cleanup request survived revocation", count)
	}
	must(f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='ai.workspace.revoke'
 AND actor=$1 AND detail->>'workspace_identity'=$2 AND detail->>'outcome'='succeeded'`, f.admin.Username, id).Scan(&count))
	if count != 1 {
		t.Fatal("expected exactly one committed revoke audit", count)
	}
	if _, err := old.RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("revoked certificate renewed on old transport", err)
	}
	replacement := connect(dial(enroll()))
	if next := current(); next == "" || next == id || list(replacement) == volume {
		t.Fatal("replacement inherited old identity or volume")
	}
	revoke(admin, origin, id, 409)
	if _, err := dial(previous).RenewCertificate(ctx, &pb.RenewCertificateRequest{}); status.Code(err) != codes.Unavailable && status.Code(err) != codes.Unauthenticated {
		t.Fatal("revoked certificate accepted on new transport", err)
	}
	replay, err := old.Connect(ctx)
	must(err)
	_ = replay.Send(hello)
	if _, err := replay.Recv(); status.Code(err) != codes.Unauthenticated || !node.Available() {
		t.Fatal("old Connector interfered with replacement", err)
	}
	must(f.db.QueryRow("SELECT count(*) FROM ai_workspace_volumes WHERE conversation_id IS NULL OR workspace_id=$1", volume).Scan(&count))
	if count != 0 {
		t.Fatal("old active or cleanup volume was exposed to new node", count)
	}
}
