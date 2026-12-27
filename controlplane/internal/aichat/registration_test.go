package aichat

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"

	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

const testRegistrationSecret = "fake-password-must-not-appear"

func registrationFixture(protocol, name, args string) string {
	text := strings.ReplaceAll(toolFixture(protocol), "list_assets", name)
	switch protocol {
	case "responses":
		return strings.Replace(text, `"arguments":"{}"`, fmt.Sprintf(`"arguments":%q`, args), 1)
	case "chat-completions":
		return strings.Replace(text, `"arguments":"{"`, fmt.Sprintf(`"arguments":%q`, strings.TrimSuffix(args, "}")), 1)
	case "anthropic":
		return strings.Replace(text, `"partial_json":"{"`, fmt.Sprintf(`"partial_json":%q`, strings.TrimSuffix(args, "}")), 1)
	}
	return ""
}

func TestRegistrationProviderProjection(t *testing.T) {
	for _, protocol := range []string{"chat-completions", "responses", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			args := `{"name":"test-db","engine":"postgres","address":"localhost","port":5432,"database":"demo","username":"example","password":"` + testRegistrationSecret + `","tls_mode":"require"}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, registrationFixture(protocol, aitools.DatabaseCreateConnectionTool, args))
			}))
			defer server.Close()
			model := Model{Protocol: protocol, BaseURL: server.URL, Model: "test", SystemPrompt: ToolPrompt, MaxOutputTokens: 4096}
			result, err := callProvider(t.Context(), server.Client(), model, nil, "register", func(event Event) error {
				if strings.Contains(event.Text, testRegistrationSecret) {
					t.Error("password in streamed event")
				}
				return nil
			}, requestOptions{definitions: aitools.RegistrationDefinitions()})
			if err != nil || len(result.calls) != 1 || string(result.calls[0].Arguments) != args {
				t.Fatal("dispatcher did not receive original arguments", err)
			}
			if bytes.Contains(result.native, []byte(testRegistrationSecret)) || !bytes.Contains(result.native, []byte("test-db")) || !bytes.Contains(result.native, []byte("call1")) {
				t.Fatal("unsafe or incomplete provider history")
			}
			if protocol != "chat-completions" && !bytes.Contains(result.native, []byte("opaque-tool-state")) {
				t.Fatal("lost signed thinking")
			}
		})
	}
	for _, args := range []string{`{"private_key":"sensitive"}`, `{"name":"x","address":"postgres://u:sensitive@host"}`, `{"password":"x","password":"sensitive"}`} {
		if string(registrationArguments(aitools.Call{Name: aitools.DatabaseCreateConnectionTool, Arguments: json.RawMessage(args)})) != "{}" {
			t.Fatal("invalid call retained")
		}
	}
}

func newRegistrationFixture(t *testing.T, admin bool) *backgroundFixture {
	t.Helper()
	f := newBackgroundFixture(t)
	s := f.service
	hosts := inventory.NewStore(f.db, s.ids)
	ssh := sshaccess.NewService(f.db, s.ids, s.vault, s.access, s.audit)
	dbs := dbworkspace.New(f.db, s.ids, s.vault, s.access, s.audit)
	s.WithRegistration(registration.New(f.db, s.access, hosts, ssh, dbs))
	if !admin {
		return f
	}
	actor, password, err := s.audit.CreateUserWithRole(t.Context(), "registration-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := s.audit.Authenticate(t.Context(), actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	var model idgen.ID
	if err := f.db.QueryRow("SELECT model_id FROM ai_conversations WHERE id=$1", f.conversation).Scan(&model); err != nil {
		t.Fatal(err)
	}
	conv, err := s.Create(t.Context(), actor, model)
	if err != nil {
		t.Fatal(err)
	}
	f.actor, f.token, f.conversation = actor, token, conv.ID
	return f
}

func TestRegistrationUserCatalogAndDeniedDispatch(t *testing.T) {
	f := newRegistrationFixture(t, false)
	run, err := f.service.Start(t.Context(), f.actor, f.token, f.conversation, "List credentials")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	first := f.next(t)
	if bytes.Contains(first.body, []byte(aitools.CredentialListTool)) || bytes.Contains(first.body, []byte("Administrator registration")) {
		t.Fatal("registration visible to regular user")
	}
	first.reply <- registrationFixture("responses", aitools.CredentialListTool, `{}`)
	last := f.next(t)
	if !bytes.Contains(last.body, []byte("access_denied")) {
		t.Fatal("undeclared tool was not denied")
	}
	close(last.release)
	if (<-done).Status != "completed" {
		t.Fatal("denied tool did not return a structured result")
	}
}

func TestRegistrationPrivateApprovalAndHistory(t *testing.T) {
	f := newRegistrationFixture(t, true)
	ctx := t.Context()
	exec := f.service.execution
	if err := exec.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Register the test database with a privately supplied password.")
	if err != nil {
		t.Fatal(err)
	}
	password := testRegistrationSecret
	host, port, user, database := "127.0.0.1", 1, "test-user", "demo"
	expect := "failed"
	if os.Getenv("OPSCAIRN_CI") == "1" && os.Getenv("OPSCAIRN_DATABASE_TEST_DSN") != "" {
		cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_DATABASE_TEST_DSN"))
		if err != nil || cfg.Host != "127.0.0.1" || cfg.Password == "" {
			t.Fatal("expected isolated loopback PostgreSQL")
		}
		host, port, user, database, password = cfg.Host, int(cfg.Port), cfg.User, cfg.Database, cfg.Password
		expect = "passed"
	}
	args := fmt.Sprintf(`{"name":"test-db","engine":"postgres","address":%q,"port":%d,"database":%q,"username":%q,"tls_mode":"require","jdbc_driver_id":"builtin"}`, host, port, database, user)
	done := make(chan Turn, 1)
	approval := make(chan operation.ApprovalView, 1)
	go func() {
		done <- run.Execute(func(event Event) error {
			raw, _ := json.Marshal(event)
			if bytes.Contains(raw, []byte(password)) {
				t.Error("password in live event")
			}
			if event.Approval != nil {
				approval <- *event.Approval
			}
			return nil
		})
	}()
	first := f.next(t)
	for _, def := range aitools.RegistrationDefinitions() {
		if !bytes.Contains(first.body, []byte(def.Name)) {
			t.Fatal("missing registration tool", def.Name)
		}
	}
	if !bytes.Contains(first.body, []byte("Obtain explicit user authorization")) {
		t.Fatal("missing consent instructions")
	}
	first.reply <- registrationFixture("responses", aitools.DatabaseCreateConnectionTool, args)
	var view operation.ApprovalView
	select {
	case view = <-approval:
	case <-time.After(5 * time.Second):
		t.Fatal("no private approval")
	}
	if view.Decision != "pending" || view.Mode != operation.FullAccess || !view.Mandatory || view.Request.Registration == nil || !view.Request.Registration.NeedsCredentials || view.Target != "test-db" || view.SessionID != 0 {
		t.Fatal("invalid private approval")
	}
	approve := func(digest, secret string) error {
		return exec.DecideWithPassword(ctx, f.actor, f.token, f.conversation, view.ID, digest, true, secret)
	}
	if !errors.Is(approve(view.Digest, ""), operation.ErrExecution) || !errors.Is(approve("wrong", password), operation.ErrExecution) {
		t.Fatal("missing password or stale digest accepted")
	}
	if err := approve(view.Digest, password); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(approve(view.Digest, "replacement"), operation.ErrExecution) {
		t.Fatal("approval replay accepted")
	}
	last := f.next(t)
	if bytes.Contains(last.body, []byte(password)) {
		t.Fatal("password in continuation")
	}
	close(last.release)
	turn := <-done
	if turn.Status != "completed" {
		t.Fatal(turn.Status)
	}
	tools, err := f.service.loadToolViews(ctx, turn.ID)
	if err != nil || len(tools) != 1 {
		t.Fatal("tool history missing", err)
	}
	var result struct {
		Status string `json:"status"`
		Test   string `json:"test_status"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(tools[0].Result, &result) != nil || result.Status != "created" || result.Test != expect {
		t.Fatalf("unexpected result status=%s test=%s code=%s", result.Status, result.Test, result.Error.Code)
	}
	approvals, err := exec.Approvals(ctx, f.actor, f.token, f.conversation)
	if err != nil || len(approvals) != 1 || approvals[0].Status != "completed" {
		t.Fatal("approval did not complete", err)
	}
	raw, _ := json.Marshal([]any{turn, tools, approvals})
	if bytes.Contains(raw, []byte(password)) {
		t.Fatal("password in history")
	}
	var leaked bool
	if err := f.db.QueryRow("SELECT EXISTS(SELECT 1 FROM audit_logs a WHERE strpos(to_jsonb(a)::text,$1)>0)", password).Scan(&leaked); err != nil || leaked {
		t.Fatal("audit credential check failed", err)
	}
	var native, request, receipt []byte
	if err := f.db.QueryRow(`SELECT t.encrypted_native,o.encrypted_request,o.encrypted_result FROM ai_turns t JOIN ai_tool_calls tc ON tc.turn_id=t.id JOIN execution_operations o ON o.tool_id=tc.id WHERE t.id=$1`, turn.ID).Scan(&native, &request, &receipt); err != nil {
		t.Fatal(err)
	}
	for aad, sealed := range map[string][]byte{fmt.Sprint("ai-turn:", turn.ID): native, fmt.Sprint("execution-operation:", view.ID): request, fmt.Sprint("execution-result:", view.ID): receipt} {
		plain, err := f.service.vault.Open(aad, sealed)
		if err != nil || bytes.Contains(plain, []byte(password)) {
			t.Fatal("unsafe encrypted history", aad, err)
		}
	}
}

type registrationReviewer struct {
	model  idgen.ID
	inputs []operation.ReviewInput
}

func (r *registrationReviewer) Configuration(context.Context) (operation.ReviewConfiguration, error) {
	return operation.ReviewConfiguration{ModelID: r.model, ModelVersion: 1, SettingsVersion: 1}, nil
}
func (*registrationReviewer) Check(context.Context, *sql.Tx, operation.ReviewConfiguration) error {
	return nil
}
func (r *registrationReviewer) Review(_ context.Context, _ operation.ReviewConfiguration, input operation.ReviewInput) (operation.ReviewResult, error) {
	r.inputs = append(r.inputs, input)
	return operation.ReviewResult{Decision: "approve", Risk: "medium", Explanation: "Authorized connection", Recommendation: "Add connection"}, nil
}

// Offer a real host key, then reject every login. This exercises the boundary
// between the pre-save host identity probe and post-save authentication.
func rejectingSSHServer(t *testing.T) int {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback:  func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, errors.New("denied") },
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, errors.New("denied") },
	}
	config.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			ssh.NewServerConn(conn, config)
			conn.Close()
		}
	}()
	t.Cleanup(func() { l.Close(); <-done })
	return l.Addr().(*net.TCPAddr).Port
}

func TestRegistrationSSHReviewAndPublicKey(t *testing.T) {
	port := rejectingSSHServer(t)
	f := newRegistrationFixture(t, true)
	ctx := t.Context()
	reviewer := new(registrationReviewer)
	if err := f.db.QueryRow("SELECT model_id FROM ai_conversations WHERE id=$1", f.conversation).Scan(&reviewer.model); err != nil {
		t.Fatal(err)
	}
	exec := f.service.execution.WithReviewer(reviewer)
	if err := exec.SetMode(ctx, f.actor, f.token, f.conversation, operation.ApproveForMe, false); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Add an SSH connection to the fixture host with the provided fake password and save it. Generate an ed25519 key named test-key for operator2, get the public key and register a second SSH connection using that key.")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() {
		done <- run.Execute(func(event Event) error {
			raw, _ := json.Marshal(event)
			if bytes.Contains(raw, []byte(testRegistrationSecret)) {
				t.Error("credential in streamed event")
			}
			if view := event.Approval; view != nil && view.ReviewStatus == "ask" {
				if !view.Mandatory || view.Decision != "pending" || view.Review == nil || view.Review.Purpose != "advice" || view.Review.Decision != "approve" {
					t.Error("reviewer must not replace the user's decision")
				}
				return exec.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true)
			}
			return nil
		})
	}()
	first := f.next(t)
	args := fmt.Sprintf(`{"host_id":"%d","name":"test-ssh","address":"127.0.0.1","port":%d,"username":"operator","password":%q}`, f.host, port, testRegistrationSecret)
	first.reply <- registrationFixture("responses", aitools.AssetAddSSHConnectionTool, args)
	second := f.next(t)
	if bytes.Contains(second.body, []byte(testRegistrationSecret)) {
		t.Fatal("unsafe continuation")
	}
	// The failed login must preserve the saved connection and not trigger a retry.
	if !bytes.Contains(second.body, []byte("test_status")) || !bytes.Contains(second.body, []byte("failed")) {
		t.Fatal("connection verification status missing")
	}
	keyCall := registrationFixture("responses", aitools.CredentialGenerateSSHKeyTool, `{"name":"test-key","username":"operator2"}`)
	second.reply <- strings.ReplaceAll(keyCall, "call1", "call2")
	third := f.next(t)
	if !bytes.Contains(third.body, []byte("ssh-ed25519")) || bytes.Contains(third.body, []byte("PRIVATE KEY")) {
		t.Fatal("public key not safely returned")
	}
	third.reply <- strings.ReplaceAll(registrationFixture("responses", aitools.CredentialListTool, `{}`), "call1", "call3")
	fourth := f.next(t)
	var keyID string
	if err := f.db.QueryRow("SELECT id FROM credentials WHERE name='test-key'").Scan(&keyID); err != nil {
		t.Fatal(err)
	}
	withKey := fmt.Sprintf(`{"host_id":"%d","name":"key-ssh","address":"127.0.0.1","port":%d,"credential_id":"%s"}`, f.host, port, keyID)
	fourth.reply <- strings.ReplaceAll(registrationFixture("responses", aitools.AssetAddSSHConnectionTool, withKey), "call1", "call4")
	last := f.next(t)
	close(last.release)
	turn := <-done
	if turn.Status != "completed" {
		t.Fatal(turn.Status)
	}
	approvals, err := exec.Approvals(ctx, f.actor, f.token, f.conversation)
	if err != nil || len(approvals) != 3 {
		t.Fatal("unexpected approval count", err)
	}
	for _, approval := range approvals {
		if !approval.Mandatory || approval.ReviewStatus != "ask" || approval.Decision != "allowed" || approval.Review == nil || approval.Review.Purpose != "advice" {
			t.Fatal("missing manual approval after review")
		}
	}
	tools, err := f.service.loadToolViews(ctx, turn.ID)
	if err != nil || len(tools) != 4 || tools[3].Status != "completed" || tools[2].Status != "completed" {
		t.Fatal("missing tool history", len(tools), err)
	}
	for _, saved := range []ToolView{tools[0], tools[3]} {
		var receipt struct {
			Status     string `json:"status"`
			TestStatus string `json:"test_status"`
			Connection string `json:"connection_id"`
		}
		if json.Unmarshal(saved.Result, &receipt) != nil || receipt.Status != "created" || receipt.TestStatus != "failed" || receipt.Connection == "" {
			t.Fatal("missing saved connection or verification failure")
		}
	}
	if len(reviewer.inputs) != 3 {
		t.Fatal("reviewer did not see all mutations")
	}
	if ref := reviewer.inputs[2].Request.Registration; ref == nil || ref.Username != "operator2" || ref.CredentialName != "test-key" || ref.CredentialID != keyID || ref.NeedsCredentials {
		t.Fatal("reviewer missing the managed key identity")
	}
	ssh := reviewer.inputs[0].Request.Registration
	key := reviewer.inputs[1].Request.Registration
	if ssh == nil || ssh.Name != "test-ssh" || ssh.Username != "operator" || ssh.HostID != fmt.Sprint(f.host) || ssh.Address != "127.0.0.1" || ssh.Port != port || ssh.AuthType != "password" || ssh.NeedsCredentials || key == nil || key.Algorithm != "ed25519" || key.Username != "operator2" {
		t.Fatal("reviewer lost public target details")
	}
	raw, _ := json.Marshal([]any{turn, reviewer.inputs, tools, approvals})
	if bytes.Contains(raw, []byte(testRegistrationSecret)) || bytes.Contains(raw, []byte("PRIVATE KEY")) || bytes.Contains(last.body, []byte(testRegistrationSecret)) {
		t.Fatal("credentials in results or approval history")
	}
}

func TestRegistrationFullAccessRequiresManualDecision(t *testing.T) {
	for _, tc := range []struct{ tool, args string }{
		{aitools.AssetCreateTool, `{"name":"test-target","address":"example.test"}`},
		{aitools.AssetAddSSHConnectionTool, `{"host_id":"HOST_ID","name":"test-ssh","address":"127.0.0.1","port":22,"username":"operator","password":"fixture-only"}`},
		{aitools.DatabaseCreateConnectionTool, `{"name":"test-db","engine":"postgres","address":"127.0.0.1","port":1,"database":"demo","username":"operator","password":"fixture-only","tls_mode":"require","jdbc_driver_id":"builtin"}`},
		{aitools.CredentialGenerateSSHKeyTool, `{"name":"test-key","username":"operator"}`},
		{aitools.DatabaseInstallDriverTool, `{"driver_id":"postgresql-42.7.14"}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			f := newRegistrationFixture(t, true)
			ctx := t.Context()
			exec := f.service.execution
			if err := exec.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "I authorize this registration. Proceed.")
			if err != nil {
				t.Fatal(err)
			}
			defer run.cancel()
			done := make(chan Turn, 1)
			approval := make(chan operation.ApprovalView, 1)
			go func() {
				done <- run.Execute(func(event Event) error {
					if event.Approval != nil {
						approval <- *event.Approval
					}
					return nil
				})
			}()
			first := f.next(t)
			first.reply <- registrationFixture("responses", tc.tool, strings.ReplaceAll(tc.args, "HOST_ID", fmt.Sprint(f.host)))
			var view operation.ApprovalView
			select {
			case view = <-approval:
			case <-time.After(5 * time.Second):
				t.Fatal("no manual approval")
			}
			if !view.Mandatory || view.Mode != operation.FullAccess || view.Decision != "pending" || view.Status != "prepared" || view.Action != tc.tool || view.Request.Registration == nil || view.Request.Registration.NeedsCredentials {
				t.Fatal("expected a mandatory decision even without private input")
			}
			if err := exec.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false); err != nil {
				t.Fatal(err)
			}
			last := f.next(t)
			if !bytes.Contains(last.body, []byte("user_denied")) {
				t.Error("denial missing from continuation")
			}
			close(last.release)
			<-done
		})
	}
}

func TestRegistrationDenyAndCancel(t *testing.T) {
	for _, action := range []string{"deny", "cancel", "revoke", "expire"} {
		t.Run(action, func(t *testing.T) {
			f := newRegistrationFixture(t, true)
			ctx := t.Context()
			exec := f.service.execution
			if err := exec.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
				t.Fatal(err)
			}
			run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Register test host.")
			if err != nil {
				t.Fatal(err)
			}
			approval := make(chan operation.ApprovalView, 1)
			done := make(chan Turn, 1)
			go func() {
				done <- run.Execute(func(event Event) error {
					if event.Approval != nil {
						approval <- *event.Approval
					}
					return nil
				})
			}()
			first := f.next(t)
			first.reply <- registrationFixture("responses", aitools.AssetCreateTool, `{"name":"test-target","address":"example.test"}`)
			var view operation.ApprovalView
			select {
			case view = <-approval:
			case <-time.After(5 * time.Second):
				t.Fatal("no approval")
			}
			if !view.Mandatory || view.Decision != "pending" || view.Target != "test-target" || view.Request.Registration == nil || view.Request.Registration.NeedsCredentials {
				t.Fatal("bad request approval state")
			}
			if err := exec.DecideWithPassword(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true, "unsolicited"); !errors.Is(err, operation.ErrExecution) {
				t.Fatal("accepted unexpected password")
			}
			switch action {
			case "deny":
				if err := exec.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false); err != nil {
					t.Fatal(err)
				}
				last := f.next(t)
				if !bytes.Contains(last.body, []byte("user_denied")) {
					t.Fatal("denial missing from continuation")
				}
				close(last.release)
			case "expire":
				if _, err := f.db.Exec("UPDATE execution_operations SET expires_at=now()-interval '1 second' WHERE id=$1", view.ID); err != nil {
					t.Fatal(err)
				}
				if err := exec.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true); err == nil {
					t.Fatal("expired decision accepted")
				}
				last := f.next(t)
				if !bytes.Contains(last.body, []byte("approval_expired")) {
					t.Fatal("missing expiry response")
				}
				close(last.release)
			case "cancel":
				run.cancel()
			case "revoke":
				if err := f.audit.RevokeSession(ctx, f.token); err != nil {
					t.Fatal(err)
				}
				if err := exec.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true); err == nil {
					t.Fatal("approval after session revocation")
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("approval did not terminate")
			}
			var count int
			if err := f.db.QueryRow("SELECT count(*) FROM hosts WHERE name='test-target'").Scan(&count); err != nil || count != 0 {
				t.Fatal("unauthorized host write", err)
			}
		})
	}
}

func TestRegistrationDemotionDuringTurn(t *testing.T) {
	f := newRegistrationFixture(t, true)
	ctx := t.Context()
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "List credential metadata.")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	first := f.next(t)
	first.reply <- registrationFixture("responses", aitools.CredentialListTool, `{}`)
	second := f.next(t)
	admin, _, err := f.audit.CreateUserWithRole(ctx, "other-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.access.UpdateUser(ctx, admin, f.actor.ID, "user", true, nil); err != nil {
		t.Fatal(err)
	}
	second.reply <- strings.ReplaceAll(registrationFixture("responses", aitools.CredentialListTool, `{}`), "call1", "call2")
	last := f.next(t)
	checkUserRequest := func(raw []byte) {
		var payload struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			Instructions string `json:"instructions"`
		}
		if json.Unmarshal(raw, &payload) != nil || strings.Contains(payload.Instructions, "Administrator registration") {
			t.Fatal("stale administrator prompt")
		}
		for _, tool := range payload.Tools {
			if aitools.IsRegistrationTool(tool.Name) {
				t.Fatal("administrator tool retained after demotion")
			}
		}
	}
	checkUserRequest(last.body)
	if !bytes.Contains(last.body, []byte("access_denied")) {
		t.Fatal("read after role change")
	}
	close(last.release)
	if (<-done).Status != "completed" {
		t.Fatal("stale context interrupted conversation")
	}
	history, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(history) != 1 || len(history[0].Tools) != 2 || history[0].Tools[0].Status != "completed" || history[0].Tools[1].Status != "failed" {
		t.Fatal("history or revocation result lost", err)
	}
	run, err = f.service.Start(ctx, f.actor, f.token, f.conversation, "Continue.")
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	next := f.next(t)
	checkUserRequest(next.body)
	close(next.release)
	if (<-done).Status != "completed" {
		t.Fatal("former admin could not continue the conversation")
	}
}
