package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	"golang.org/x/crypto/ssh"
)

type sshFixture struct {
	db     *sql.DB
	svc    *sshaccess.Service
	server *httptest.Server
	actor  *auth.User
	hostID idgen.ID
	cookie string
}

func newSSHFixture(t *testing.T) *sshFixture {
	t.Helper()
	db := terminalTestDB(t)
	ids, err := idgen.New(997)
	if err != nil {
		t.Fatal(err)
	}
	hostID := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts (id,name) VALUES ($1,'ssh-test')", hostID); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(key))
	clear(key)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(db, time.Hour, 4, ids)
	actor, password, err := authSvc.CreateUser(context.Background(), "ssh-user")
	if err != nil {
		t.Fatal(err)
	}
	svc := sshaccess.NewService(db, ids, vault, authz.AllowAll{}, authSvc)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), authSvc, authz.AllowAll{}, false, time.Hour, false).WithSSH(svc).Register(r)
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	body, _ := json.Marshal(map[string]string{"username": actor.Username, "password": password})
	resp, err := http.Post(server.URL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) == 0 {
		t.Fatal("登录测试用户失败")
	}
	cookie := resp.Cookies()[0]
	return &sshFixture{db: db, svc: svc, server: server, actor: actor, hostID: hostID, cookie: cookie.Name + "=" + cookie.Value}
}

func (f *sshFixture) path() string {
	return "/api/hosts/" + strconv.FormatInt(int64(f.hostID), 10) + "/ssh-connections"
}

func (f *sshFixture) request(t *testing.T, method, path string, input any, status int) []byte {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", f.cookie)
	req.Header.Set("Origin", f.server.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != status {
		t.Fatalf("%s %s: 期望 %d，实际 %d，响应 %s", method, path, status, resp.StatusCode, out)
	}
	return out
}

func assertSchemaUpToDate(t *testing.T, db *sql.DB) {
	t.Helper()
	result, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, store.MigrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Baseline || len(result.Applied) != 0 {
		t.Fatalf("restart unexpectedly applied migrations: %+v", result)
	}
}

func TestSSHConfiguration(t *testing.T) {
	f := newSSHFixture(t)
	assertSchemaUpToDate(t, f.db)
	ctx := context.Background()
	port, key := sshIdentityServer(t)
	pin := key.SHA256
	input := sshaccess.CreateRequest{Name: "password", Address: "127.0.0.1", Port: port, Username: "tester", AuthType: "ssh_password", Password: "isolated-test-secret"}
	createdJSON := f.request(t, http.MethodPost, f.path(), input, http.StatusCreated)
	var created sshaccess.Connection
	if err := json.Unmarshal(createdJSON, &created); err != nil {
		t.Fatal(err)
	}
	if created.HostKeySHA256 != key.SHA256 || created.HostKeyAlgorithm != key.Algorithm {
		t.Fatal("首次身份未自动保存")
	}
	listed := f.request(t, http.MethodGet, f.path(), nil, http.StatusOK)
	if bytes.Contains(createdJSON, []byte(input.Password)) || bytes.Contains(listed, []byte("\"password\":")) || bytes.Contains(listed, []byte("ciphertext")) {
		t.Fatal("连接接口返回了凭据")
	}
	var encrypted []byte
	if err := f.db.QueryRow("SELECT ciphertext FROM credentials").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(input.Password)) {
		t.Fatal("凭据明文入库")
	}
	var auditText string
	if err := f.db.QueryRow("SELECT string_agg(detail::text,',') FROM audit_logs").Scan(&auditText); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditText, input.Password) {
		t.Fatal("审计泄露凭据")
	}

	// 无权限时直接调用业务服务也必须拒绝，不依赖 HTTP 中间件。
	ids, _ := idgen.New(996)
	denied := sshaccess.NewService(f.db, ids, nil, denyAll{}, auth.NewService(f.db, time.Hour, 4, ids))
	if _, err := denied.List(ctx, f.actor, f.hostID); err != sshaccess.ErrDenied {
		t.Fatal("业务服务未校验资产权限")
	}
	if _, _, err := denied.OpenTerminal(ctx, f.actor, f.hostID, created.ID, 80, 24); err != sshaccess.ErrDenied {
		t.Fatal("终端未校验资产权限")
	}
	if err := denied.Delete(ctx, f.actor, f.hostID, created.ID); err != sshaccess.ErrDenied {
		t.Fatal("删除未校验资产权限")
	}

	// 错误资产 ID 不能引用另一主机的连接。
	other := ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts (id,name) VALUES ($1,'other')", other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.OpenTerminal(ctx, f.actor, other, created.ID, 80, 24); err != sshaccess.ErrNotFound {
		t.Fatal("跨资产连接 ID 被接受")
	}

	req, _ := http.NewRequest(http.MethodPost, f.server.URL+f.path(), bytes.NewReader(createdJSON))
	req.Header.Set("Cookie", f.cookie)
	req.Header.Set("Origin", "https://untrusted.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("跨站连接变更未拒绝")
	}

	t.Run("atomic_audit", func(t *testing.T) {
		if _, err := f.db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = f.db.Exec("ALTER TABLE audit_logs_unavailable RENAME TO audit_logs") }()
		input.Name = "must-rollback"
		if _, err := f.svc.Create(ctx, f.actor, f.hostID, input); err == nil {
			t.Fatal("审计失败仍保存连接")
		}
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM credentials").Scan(&count); err != nil || count != 1 {
			t.Fatal("事务回滚遗留凭据", err)
		}
		// 终端的审计准入失败时，不能向 SSH 目标发起 TCP 连接。
		if _, _, err := f.svc.OpenTerminal(ctx, f.actor, f.hostID, created.ID, 80, 24); err == nil || !strings.Contains(err.Error(), "审计") {
			t.Fatal("审计失败仍尝试 SSH 接入", err)
		}
	})

	newPin := "SHA256:" + base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	// 模拟数据库仍保存旧身份；目标实际密钥保持不变。
	if _, err := f.db.Exec("UPDATE ssh_connections SET host_key_sha256=$1 WHERE id=$2", newPin, created.ID); err != nil {
		t.Fatal(err)
	}
	path := f.path() + "/" + strconv.FormatInt(int64(created.ID), 10) + "/host-key"
	// 用户确认之外的值不能直接写入，必须与再次握手观察到的公钥一致。
	f.request(t, http.MethodPost, path, map[string]string{"previous_host_key_sha256": newPin, "host_key_sha256": "SHA256:" + base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)), "host_key_algorithm": key.Algorithm}, http.StatusBadRequest)
	var retained string
	if err := f.db.QueryRow("SELECT host_key_sha256 FROM ssh_connections WHERE id=$1", created.ID).Scan(&retained); err != nil || retained != newPin {
		t.Fatal("过期或伪造的确认覆盖了服务器身份", err)
	}
	review, err := f.svc.ReviewHostKey(ctx, f.actor, f.hostID, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, http.MethodPost, path, map[string]string{"previous_host_key_sha256": newPin, "host_key_sha256": pin, "host_key_algorithm": key.Algorithm, "token": review.Token}, http.StatusNoContent)
	f.request(t, http.MethodPost, path, map[string]string{"previous_host_key_sha256": newPin, "host_key_sha256": pin, "host_key_algorithm": key.Algorithm}, http.StatusBadRequest)
	f.request(t, http.MethodDelete, f.path()+"/"+strconv.FormatInt(int64(created.ID), 10), nil, http.StatusNoContent)
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM credentials").Scan(&count); err != nil || count != 0 {
		t.Fatal("连接删除未清理凭据")
	}
	if err := f.db.QueryRow("SELECT count(*) FROM hosts WHERE id=$1", f.hostID).Scan(&count); err != nil || count != 1 {
		t.Fatal("连接删除影响 Host")
	}
}

// TestSSHRealHost 仅在明确提供实验目标及私钥路径时运行，秘密不输出。
func TestSSHRealHost(t *testing.T) {
	address := os.Getenv("OPSCAIRN_TEST_SSH_HOST")
	keyPath := os.Getenv("OPSCAIRN_TEST_SSH_KEY")
	fingerprint := os.Getenv("OPSCAIRN_TEST_SSH_FINGERPRINT")
	if address == "" || keyPath == "" || fingerprint == "" {
		t.Skip("未配置真实 SSH 目标、私钥路径及可信指纹")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal("无法读取实验私钥")
	}
	defer clear(key)
	f := newSSHFixture(t)
	input := sshaccess.CreateRequest{Name: "real-host", Address: address, Port: 22, Username: "root", AuthType: "ssh_private_key", PrivateKey: string(key)}
	var c sshaccess.Connection
	if err := json.Unmarshal(f.request(t, http.MethodPost, f.path(), input, http.StatusCreated), &c); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/api/ws/ssh-terminal?host_id=" + strconv.FormatInt(int64(f.hostID), 10) + "&connection_id=" + strconv.FormatInt(int64(c.ID), 10)
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{f.server.URL}, "Cookie": []string{f.cookie}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText || !bytes.Contains(data, []byte("ready")) {
		t.Fatalf("SSH 未就绪: %s %v", data, err)
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":113,"rows":37}`)); err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("printf 'SSH_%s_%s\\n' REAL EXECUTED; stty size\n")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for !strings.Contains(output.String(), "SSH_REAL_EXECUTED") || !strings.Contains(output.String(), "37 113") {
		_, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatal("没有收到命令实际输出或窗口尺寸", err)
		}
		output.Write(data)
	}
	if c.HostKeySHA256 != fingerprint {
		t.Fatal("自动识别的主机密钥与可信指纹不一致")
	}
	// 模拟存储中的旧身份；不会改变目标主机的真实密钥。
	wrong := "SHA256:" + base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	if _, err := f.db.Exec("UPDATE ssh_connections SET host_key_sha256=$1 WHERE id=$2", wrong, c.ID); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.svc.OpenTerminal(ctx, f.actor, f.hostID, c.ID, 80, 24)
	var change *sshaccess.HostKeyChange
	if !errors.As(err, &change) || change.SHA256 != fingerprint || change.Previous != wrong {
		t.Fatal("身份变化未在认证前返回确认信息", err)
	}
	if files, closer, err := f.svc.OpenFiles(ctx, f.actor, f.hostID, c.ID, true); err == nil {
		files.Close()
		closer.Close()
		t.Fatal("file channel accepted a changed host identity")
	}
	if status, err := f.svc.OpenStatus(ctx, f.actor, f.hostID, c.ID); err == nil {
		status.Close()
		t.Fatal("status channel accepted a changed host identity")
	}
	if client, err := f.svc.GatewayClient(ctx, c.ID); err == nil {
		client.Close()
		t.Fatal("gateway channel accepted a changed host identity")
	}
	changedWS, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{f.server.URL}, "Cookie": []string{f.cookie}}})
	if err != nil {
		t.Fatal(err)
	}
	_, changedFrame, err := changedWS.Read(ctx)
	changedWS.CloseNow()
	if err != nil || !bytes.Contains(changedFrame, []byte(`"type":"host_key_changed"`)) || !bytes.Contains(changedFrame, []byte(fingerprint)) {
		t.Fatal("浏览器未收到服务器身份变化控制帧", err)
	}
	review, err := f.svc.ReviewHostKey(ctx, f.actor, f.hostID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.UpdateHostKey(ctx, f.actor, f.hostID, c.ID, wrong, change.HostKey, review.Token); err != nil {
		t.Fatal(err)
	}
	for {
		if _, _, err := ws.Read(ctx); err != nil {
			break
		}
	}
	terminal, sessionID, err := f.svc.OpenTerminal(ctx, f.actor, f.hostID, c.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	terminal.Close()
	f.svc.RecordClose(f.actor, c.ID, sessionID)
	waitTerminal(t, func() bool {
		var count int
		_ = f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='ssh.terminal.close'").Scan(&count)
		return count == 2
	})
	t.Log("真实 SSH：私钥认证、WebSocket、PTY 命令输出、窗口调整、主机密钥变化拒绝与显式更新通过")
}

// 真实 SSH 握手服务，仅用于无凭据的身份探测；不提供远端 Shell。
func sshIdentityServer(t *testing.T) (int, sshaccess.HostKey) {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(private)
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			_, _, _, _ = ssh.NewServerConn(conn, cfg)
			conn.Close()
		}
	}()
	t.Cleanup(func() { lis.Close(); wg.Wait() })
	return lis.Addr().(*net.TCPAddr).Port, sshaccess.HostKey{SHA256: ssh.FingerprintSHA256(signer.PublicKey()), Algorithm: signer.PublicKey().Type()}
}
