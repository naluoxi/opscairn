package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestLibraryAssetSFTP(t *testing.T)  { testLibraryAssetTransfer(t, false) }
func TestLibraryAssetAgent(t *testing.T) { testLibraryAssetTransfer(t, true) }

// Both paths exercise encrypted storage, real policy decisions, and a real
// transport. OPSCAIRN_TEST_LARGE_TRANSFER=1 runs the exact 1 GiB boundary.
func testLibraryAssetTransfer(t *testing.T, agent bool) {
	ctx := t.Context()
	f := newTerminalFixture(t, agent)
	ids, _ := idgen.New(813)
	access := authz.NewService(f.db, f.auth, ids)
	admin, _, err := f.auth.CreateUserWithRole(ctx, "transfer-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := f.auth.CreateUser(ctx, "transfer-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.auth.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.inv.HostIDByAgent(ctx, f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ssh := sshaccess.NewService(f.db, ids, vault, access, f.auth)
	target := fmt.Sprintf(`"agent_id":%q`, f.agentID)
	grant := authz.Grant{HostID: host, AgentTerminal: agent}
	if !agent {
		conn, err := ssh.Create(ctx, admin, host, sshaccess.CreateRequest{Name: "test", Address: "127.0.0.1", Port: workspaceSFTPServer(t, root), Username: "tester", AuthType: "ssh_password", Password: "test-only"})
		if err != nil {
			t.Fatal(err)
		}
		target = fmt.Sprintf(`"connection_id":"%d"`, conn.ID)
		grant.SSHConnectionIDs = []idgen.ID{conn.ID}
	}
	panel := NewServer(f.inv, time.Minute, f.hub, f.auth, access, false, time.Hour, false).WithSSH(ssh)
	lib := ailibrary.New(f.db, ids, vault, t.TempDir())
	executor := operation.NewExecutionService(f.db, ids, vault, access, f.auth, f.hub, ssh, nil).WithPersonalFileCopy(panel).WithLibrary(lib)
	t.Cleanup(executor.Close)
	chat := aichat.New(f.db, ids, vault, access, f.auth).WithTools(aitools.New(nil, access, nil, nil, time.Minute)).WithExecution(executor)
	t.Cleanup(chat.Close)
	key := "fixture-only"
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "transfer", Protocol: "responses", BaseURL: "http://127.0.0.1:1/v1", Model: "fixture", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 4096, CacheMode: "default", Enabled: true, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := chat.Create(ctx, user, model)
	if err != nil {
		t.Fatal(err)
	}
	turn := ids.NewID()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES($1,$2,$3,'transfer','running')`, turn, conv.ID, user.ID)

	// A sparse fixture keeps test memory bounded even at the maximum size.
	size := int64((3 << 20) + 7)
	if os.Getenv("OPSCAIRN_TEST_LARGE_TRANSFER") == "1" {
		size = 1 << 30
	}
	source, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if _, err := source.WriteAt([]byte("secret-content"), size-14); err != nil {
		t.Fatal(err)
	}
	want := sha256.New()
	file, err := lib.Upload(ctx, user.ID, "fixture.bin", io.TeeReader(source, want), size)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(root, "delivered.bin")
	imp := fmt.Sprintf(`{%s,"library_id":"%d","path":%q,"description":"import","reason":"test"}`, target, file.ID, name)
	exp := fmt.Sprintf(`{%s,"path":%q,"description":"export","reason":"test"}`, target, name)
	call := func(ctx context.Context, action, args string, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
		t.Helper()
		tool := ids.NewID()
		exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments) VALUES ($1,$2,$3,$4,'running',$5)`, tool, turn, fmt.Sprint(tool), action, vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), []byte(args)))
		return executor.Execute(ctx, user, token, conv.ID, tool, action, json.RawMessage(args), emit)
	}
	approve := func(v operation.ApprovalView) error {
		if v.Decision != "pending" || v.Request.Path != name || v.Request.HostID != host {
			return errors.New("approval target mismatch")
		}
		return executor.Decide(ctx, user, token, conv.ID, v.ID, v.Digest, true)
	}
	if _, err := call(ctx, "asset_export_file", exp, approve); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ungranted asset: %v", err)
	}
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(ctx, "asset_import_file", imp, approve); !errors.Is(err, authz.ErrNotFound) {
		t.Fatalf("unlinked library file: %v", err)
	}
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := lib.Link(ctx, tx, user.ID, conv.ID, turn, []idgen.ID{file.ID}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	deny := func(v operation.ApprovalView) error {
		return executor.Decide(ctx, user, token, conv.ID, v.ID, v.Digest, false)
	}
	if _, err := call(ctx, "asset_import_file", imp, deny); operation.ExecutionErrorCode(err) != "user_denied" {
		t.Fatalf("deny: %v", err)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatal("denied import wrote a file")
	}
	timeout, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := call(timeout, "asset_import_file", imp, func(operation.ApprovalView) error { <-timeout.Done(); return nil }); err == nil {
		t.Fatal("approval timeout accepted")
	}
	// Authorization is rechecked after approval, even when the login is live.
	revoke := func(v operation.ApprovalView) error {
		if err := approve(v); err != nil {
			return err
		}
		return access.ReplaceGrants(ctx, admin, user.ID, nil)
	}
	if _, err := call(ctx, "asset_import_file", imp, revoke); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("grant revoked during approval: %v", err)
	}
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE ai_library_settings SET max_bytes=1048576")
	out, err := call(ctx, "asset_import_file", imp, approve)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "library_too_large") {
		t.Fatalf("lowered file limit: %v %s", err, out.Data)
	}
	exec("UPDATE ai_library_settings SET max_bytes=1073741824")
	out, err = call(ctx, "asset_import_file", imp, approve)
	if err != nil || out.Failed || out.Stop {
		t.Fatalf("import: %v %s", err, out.Data)
	}
	out, err = call(ctx, "asset_import_file", imp, approve)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "destination_exists") {
		t.Fatalf("overwrite: %v %s", err, out.Data)
	}
	out, err = call(ctx, "asset_export_file", exp, approve)
	var response struct {
		LibraryID idgen.ID `json:"library_id"`
	}
	if err != nil || out.Failed || out.Stop || json.Unmarshal(out.Data, &response) != nil || response.LibraryID <= 0 || strings.Contains(string(out.Data), "secret-content") {
		t.Fatalf("export: %v %s", err, out.Data)
	}
	entry, body, err := lib.Open(ctx, user.ID, conv.ID, response.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got := sha256.New()
	n, err := io.Copy(got, body)
	if err != nil || entry.OriginHost != host || n != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatalf("round trip: %d bytes, origin %d: %v", n, entry.OriginHost, err)
	}
	t.Logf("verified %d bytes round trip, SHA256 %x", n, got.Sum(nil))
	var uploaded, downloaded, leaked bool
	if err := f.db.QueryRowContext(ctx, `SELECT bool_or(action='files.upload.completed'), bool_or(action='files.download.completed'), bool_or(detail::text LIKE '%secret-content%') FROM audit_logs WHERE actor=$1`, user.Username).Scan(&uploaded, &downloaded, &leaked); err != nil || !uploaded || !downloaded || leaked {
		t.Fatalf("file audit: upload %v, download %v, content exposed %v, error %v", uploaded, downloaded, leaked, err)
	}
	// Moving a delivered file to a different host requires human consent
	// even if the conversation would otherwise accept all operations.
	other := ids.NewID()
	exec("INSERT INTO hosts(id,name) VALUES($1,'prior host')", other)
	fromOther, err := lib.DeliverAsset(ctx, user.ID, conv.ID, other, "other.bin", strings.NewReader("data"), 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.SetMode(ctx, user, token, conv.ID, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	cross := fmt.Sprintf(`{%s,"library_id":"%d","path":%q,"description":"transfer"}`, target, fromOther.ID, filepath.Join(root, "cross.bin"))
	if _, err := call(ctx, "asset_import_file", cross, func(v operation.ApprovalView) error {
		if !v.Mandatory || v.Decision != "pending" || v.Request.LibraryOriginHost != other {
			return errors.New("cross-host approval missing")
		}
		return deny(v)
	}); operation.ExecutionErrorCode(err) != "user_denied" {
		t.Fatalf("cross-host refusal: %v", err)
	}
	if err := executor.SetMode(ctx, user, token, conv.ID, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}

	exec("UPDATE ai_library_settings SET quota_bytes=1048576")
	out, err = call(ctx, "asset_export_file", exp, approve)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), "library_quota") {
		t.Fatalf("quota: %v %s", err, out.Data)
	}
	exec("UPDATE ai_library_settings SET quota_bytes=10737418240")
	if agent {
		f.disconnect()
		waitTerminal(t, func() bool { _, ok := f.hub.Conn(f.agentID); return !ok })
		out, err = call(ctx, "asset_export_file", exp, approve)
		if err == nil && !out.Failed {
			t.Fatalf("disconnected agent: %s", out.Data)
		}
	} else {
		changed := func(v operation.ApprovalView) error {
			if err := approve(v); err != nil {
				return err
			}
			exec("UPDATE ssh_connections SET username='changed' WHERE id=$1", grant.SSHConnectionIDs[0])
			return nil
		}
		out, err = call(ctx, "asset_export_file", exp, changed)
		if err != nil || !out.Failed || !strings.Contains(string(out.Data), "connection_changed") {
			t.Fatalf("changed connection: %v %s", err, out.Data)
		}
	}
}
