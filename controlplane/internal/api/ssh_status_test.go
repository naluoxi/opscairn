package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

// Loopback SSH, real exec protocol and the fixed read-only collector against the
// isolated test machine. Only the exact checked-in probe is accepted, no PTY.
func statusSSHServer(t *testing.T) (int, *atomic.Int32, *atomic.Bool) {
	t.Helper()
	command, err := os.ReadFile("../sshaccess/status-linux.sh")
	if err != nil {
		t.Fatal(err)
	}
	shellCommand, err := os.ReadFile("../sshaccess/shell-init.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if meta.User() != "tester" || string(password) != "isolated-test" {
			return nil, sshaccess.ErrDenied
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var hang atomic.Bool
	var mu sync.Mutex
	var connections []net.Conn
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections = append(connections, raw)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer raw.Close()
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						incoming.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					stream, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer stream.Close()
						for req := range requests {
							if req.Type == "pty-req" || req.Type == "window-change" {
								req.Reply(true, nil)
								continue
							}
							var args struct{ Command string }
							if req.Type == "exec" && ssh.Unmarshal(req.Payload, &args) == nil && args.Command == string(shellCommand) {
								req.Reply(true, nil)
								go func() {
									io.Copy(stream, stream)
									stream.Close()
								}()
								continue
							}
							var argsStatus struct{ Command string }
							if req.Type != "exec" || ssh.Unmarshal(req.Payload, &argsStatus) != nil || argsStatus.Command != string(command) {
								req.Reply(false, nil)
								continue
							}
							calls.Add(1)
							req.Reply(true, nil)
							if hang.Load() {
								io.Copy(io.Discard, stream)
								return
							}
							ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
							cmd := exec.CommandContext(ctx, "/bin/sh", "-c", string(command))
							cmd.Stdout = stream
							cmd.Stderr = io.Discard
							err := cmd.Run()
							cancel()
							code := uint32(0)
							if err != nil {
								code = 1
							}
							stream.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
							return
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		for _, c := range connections {
			c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return listener.Addr().(*net.TCPAddr).Port, &calls, &hang
}

func TestSSHStatusAuthorizationAuditAndCancellation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("loopback SSH fixture executes the real Linux-only collector")
	}
	db := terminalTestDB(t)
	ids, _ := idgen.New(974)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, _, err := audit.CreateUserWithRole(ctx, "status-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, pass, err := audit.CreateUserWithRole(ctx, "status-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, user.Username, pass)
	if err != nil {
		t.Fatal(err)
	}
	host := ids.NewID()
	if _, err := db.ExecContext(ctx, "INSERT INTO hosts(id,name) VALUES($1,'status-only-ssh')", host); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(key))
	service := sshaccess.NewService(db, ids, vault, access, audit)
	port, calls, hang := statusSSHServer(t)
	connection, err := service.Create(ctx, admin, host, sshaccess.CreateRequest{Name: "status", Address: "127.0.0.1", Port: port, Username: "tester", AuthType: "ssh_password", Password: "isolated-test"})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithSSH(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	path := "/api/hosts/" + strconv.FormatInt(int64(host), 10) + "/ssh-connections/" + strconv.FormatInt(int64(connection.ID), 10) + "/status"
	request := func(requestCtx context.Context, origin string) (int, []byte) {
		req, _ := http.NewRequestWithContext(requestCtx, "POST", server.URL+path, nil)
		req.Header.Set("Cookie", sessionCookie+"="+token)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	grant := func(sshAllowed bool) {
		ids := []idgen.ID{}
		if sshAllowed {
			ids = append(ids, connection.ID)
		}
		if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{{HostID: host, SSHConnectionIDs: ids}}); err != nil {
			t.Fatal(err)
		}
	}
	grant(false)
	if code, _ := request(ctx, ""); code != 403 || calls.Load() != 0 {
		t.Fatal("view permission dispatched SSH", code)
	}
	grant(true)
	if code, _ := request(ctx, "https://foreign.invalid"); code != 403 || calls.Load() != 0 {
		t.Fatal("cross origin dispatched SSH", code)
	}
	originalPath := path
	path = strings.Replace(path, strconv.FormatInt(int64(host), 10), strconv.FormatInt(int64(host+1), 10), 1)
	if code, _ := request(ctx, ""); code != 403 || calls.Load() != 0 {
		t.Fatal("foreign host accepted", code)
	}
	path = originalPath
	rejectAudit := func(pattern string) {
		query := `CREATE OR REPLACE FUNCTION reject_status_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action LIKE '` + pattern + `' THEN RAISE EXCEPTION 'audit offline'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_status_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_status_audit()`
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	dropAudit := func() {
		if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_status_audit ON audit_logs"); err != nil {
			t.Fatal(err)
		}
	}
	rejectAudit("ssh.status.requested")
	if code, _ := request(ctx, ""); code != 403 || calls.Load() != 0 {
		t.Fatal("audit failure dispatched SSH", code)
	}
	dropAudit()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/ws/ssh-terminal?host_id="+strconv.FormatInt(int64(host), 10)+"&connection_id="+strconv.FormatInt(int64(connection.ID), 10), &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {sessionCookie + "=" + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, data, err := ws.Read(ctx); err != nil || !strings.Contains(string(data), "ready") {
		t.Fatal("terminal not ready", err)
	}
	code, body := request(ctx, "")
	if code != 200 || calls.Load() != 2 {
		t.Fatal("real SSH sample failed", code)
	}
	var result sshaccess.Status
	if err := json.Unmarshal(body, &result); err != nil || result.Source != "ssh" || result.ConnectionID != connection.ID || result.CPUUsage == nil {
		t.Fatal("invalid sample", err)
	}
	const marker = "terminal-unaffected-by-status"
	if err := ws.Write(ctx, websocket.MessageBinary, []byte(marker)); err != nil {
		t.Fatal(err)
	}
	if typ, data, err := ws.Read(ctx); err != nil || typ != websocket.MessageBinary || string(data) != marker {
		t.Fatal("collector affected interactive terminal", err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(DISTINCT action) FROM audit_logs WHERE action IN ('ssh.status.requested','ssh.status.completed')
        AND detail ? 'operation_id' GROUP BY detail->>'operation_id'`).Scan(&count); err != nil || count != 2 {
		t.Fatal("missing result audit", err)
	}
	rejectAudit("ssh.status.completed")
	if code, body := request(ctx, ""); code != 502 || strings.Contains(string(body), "cpu_usage") {
		t.Fatal("result audit failure returned metrics", code)
	}
	dropAudit()
	forwardPort, _ := forwardingSSHServer(t)
	gatewayHost := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'status-gateway')", gatewayHost); err != nil {
		t.Fatal(err)
	}
	paths := gateway.New(db, access, audit, agentapi.NewHub(), service.GatewayClient)
	service.WithGateway(paths)
	source, err := service.Create(ctx, admin, gatewayHost, sshaccess.CreateRequest{Name: "gateway", Address: "127.0.0.1", Port: forwardPort, Username: "tester", AuthType: "ssh_password", Password: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := access.AdminTransaction(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.Save(ctx, tx, "ssh", connection.ID, gateway.Path{SSH: source.ID}, "127.0.0.1", port); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if code, _ := request(ctx, ""); code != 200 {
		t.Fatal("gateway status failed", code)
	}
	before := calls.Load()
	if _, err := db.Exec("UPDATE ssh_connections SET host_key_sha256='SHA256:changed' WHERE id=$1", connection.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := request(ctx, ""); code != 403 || calls.Load() != before {
		t.Fatal("changed pin dispatched command", code)
	}
	if _, err := db.Exec("UPDATE ssh_connections SET host_key_sha256=$1 WHERE id=$2", connection.HostKeySHA256, connection.ID); err != nil {
		t.Fatal(err)
	}
	hang.Store(true)
	short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	request(short, "")
	stop()
	// A second request must remain independently revocable while collection hangs.
	before = calls.Load()
	done := make(chan int, 1)
	go func() { code, _ := request(ctx, ""); done <- code }()
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() == before {
		t.Fatal("slow collection did not start")
	}
	grant(false)
	select {
	case code := <-done:
		if code == 200 {
			t.Fatal("revoked sample released")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revocation did not stop sample")
	}
	if code, _ := request(ctx, ""); code != 403 {
		t.Fatal("revoked client opened new sample", code)
	}
}
