package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// terminalTestDB 在显式指定的测试库中创建独立 schema，故障注入不触及已有表。
func terminalTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 OPSCAIRN_TEST_DSN，跳过真实库终端测试")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("测试数据库配置无效")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	schema := "terminal_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("清理测试 schema: %v", err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	if _, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// Real Agent fixtures can span several minutes. Run the production writer
// against the same inventory used by the gRPC stream and HTTP handlers.
func startFixtureMetrics(t *testing.T, inv *inventory.Store) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		inv.RunMetrics(t.Context())
	}()
	t.Cleanup(func() {
		<-done
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inv.DrainMetrics(ctx); err != nil {
			t.Errorf("drain fixture metrics: %v", err)
		}
	})
}

type terminalFixture struct {
	db            *sql.DB
	server        *httptest.Server
	cookie        string
	agentID       string
	hub           *agentapi.Hub
	auth          *auth.Service
	inv           *inventory.Store
	messages      chan *agentv1.ControlMessage
	disconnect    func()
	dropTransport func()
}

func newTerminalFixture(t *testing.T, realAgent bool) *terminalFixture {
	t.Helper()
	if realAgent && os.Getenv("OPSCAIRN_TEST_AGENT_BINARY") == "" {
		t.Skip("未设置 OPSCAIRN_TEST_AGENT_BINARY，跳过真实 Agent 测试")
	}
	lifetime := 90 * time.Second
	if os.Getenv("OPSCAIRN_EXECUTION_BROWSER_FILE") != "" {
		lifetime = 20 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	t.Cleanup(cancel)
	db := terminalTestDB(t)
	ids, err := idgen.New(998)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(db, time.Hour, ca, ids)
	_, token, _, err := enroll.AddHost(ctx, "terminal-security")
	if err != nil {
		t.Fatal(err)
	}
	hub := agentapi.NewHub()
	authSvc := auth.NewService(db, time.Hour, 4, ids)
	_, password, err := authSvc.CreateUser(ctx, "terminal-user")
	if err != nil {
		t.Fatal(err)
	}

	// 正常测试使用回环 mTLS；可选 host 仅用于外部设备访问这个临时服务。
	host := "127.0.0.1"
	listenAddr := "127.0.0.1:0"
	if realAgent && os.Getenv("OPSCAIRN_TEST_AGENT_HOST") != "" {
		host = os.Getenv("OPSCAIRN_TEST_AGENT_HOST")
		listenAddr = ":0"
	}
	lis, err := net.Listen("tcp", listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	tracked := &executionTrackingListener{Listener: lis}
	lis = tracked
	cert, err := ca.IssueServerCert([]string{host})
	if err != nil {
		lis.Close()
		t.Fatal(err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    ca.CertPool(),
		MinVersion:   tls.VersionTLS12,
	})), agentapi.StreamAuth(enroll))
	inv := inventory.NewStore(db, ids)
	if realAgent {
		startFixtureMetrics(t, inv)
	}
	agentv1.RegisterAgentChannelServer(gs, agentapi.NewServer(enroll, inv, hub))
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	_, port, err := net.SplitHostPort(lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	endpoint := net.JoinHostPort(host, port)
	messages := make(chan *agentv1.ControlMessage, 32)

	var disconnect func()
	if realAgent {
		caFile := filepath.Join(t.TempDir(), "trusted-ca.pem")
		if err := os.WriteFile(caFile, []byte(ca.CACertPEM()), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Getenv("OPSCAIRN_TEST_AGENT_BINARY"),
			"-endpoint", endpoint, "-token", token, "-ca", caFile, "-state", filepath.Join(t.TempDir(), "agent-state.json"))
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		disconnect = func() { _ = cmd.Process.Kill() }
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if t.Failed() {
				t.Logf("Agent 日志: %s", output.String())
			}
		})
	} else {
		// 模拟端只替代 PTY，用真实注册服务、证书、gRPC 和数据库检查派发边界。
		result, err := enroll.Enroll(ctx, token, enrollment.EnrollReported{})
		if err != nil {
			t.Fatal(err)
		}
		pair, err := tls.X509KeyPair([]byte(result.ClientCert), []byte(result.ClientKey))
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(result.CACert))
		conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			Certificates: []tls.Certificate{pair}, RootCAs: pool, MinVersion: tls.VersionTLS12,
		})))
		if err != nil {
			t.Fatal(err)
		}
		disconnect = func() { _ = conn.Close() }
		t.Cleanup(func() { conn.Close() })
		stream, err := agentv1.NewAgentChannelClient(conn).Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.AgentHello{AgentId: result.Agent.ID}}}); err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				msg, err := stream.Recv()
				if err != nil {
					return
				}
				select {
				case messages <- msg:
				case <-ctx.Done():
					return
				}
				if probe := msg.GetTerminalProbe(); probe != nil {
					_ = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_TerminalProbe{TerminalProbe: probe}})
				}
				if open := msg.GetTerminalOpen(); open != nil {
					var count int
					err := db.QueryRowContext(ctx, "SELECT count(*) FROM audit_logs WHERE action='terminal.open.requested' AND detail::text LIKE $1", "%"+open.SessionId+"%").Scan(&count)
					if err != nil || count != 1 {
						t.Errorf("Agent 收到派发时执行意图尚未持久化: count=%d err=%v", count, err)
					}
					_ = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_TerminalOutput{TerminalOutput: &agentv1.TerminalOutput{SessionId: open.SessionId, Data: []byte("ready\n")}}})
				}
			}
		}()
	}

	var agentID string
	waitTerminal(t, func() bool {
		if err := db.QueryRowContext(ctx, "SELECT id FROM agents LIMIT 1").Scan(&agentID); err != nil {
			return false
		}
		_, ok := hub.Conn(agentID)
		return ok
	})
	f := &terminalFixture{db: db, agentID: agentID, hub: hub, auth: authSvc, inv: inv, messages: messages, disconnect: disconnect}
	f.dropTransport = tracked.drop
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewServer(f.inv, time.Minute, hub, authSvc, authz.AllowAll{}, false, time.Hour, false).Register(r)
	f.server = httptest.NewServer(r)
	t.Cleanup(f.server.Close)
	body, _ := json.Marshal(map[string]string{"username": "terminal-user", "password": password})
	resp, err := http.Post(f.server.URL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) == 0 {
		t.Fatal("测试用户登录失败")
	}
	f.cookie = resp.Cookies()[0].Name + "=" + resp.Cookies()[0].Value
	return f
}

func waitTerminal(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待终端事件超时")
}

func (f *terminalFixture) dial(ctx context.Context, origin, cookie string) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/ws/terminal?agent="+f.agentID,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{origin}, "Cookie": []string{cookie}}})
}

func TestTerminalSecurity(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name, origin, cookie string
		status               int
	}{
		{"unauthenticated", f.server.URL, "", http.StatusUnauthorized},
		{"cross_origin", "https://untrusted.example", f.cookie, http.StatusForbidden},
		{"null_origin", "null", f.cookie, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, resp, err := f.dial(ctx, tc.origin, tc.cookie)
			if ws != nil {
				ws.CloseNow()
			}
			if err == nil || resp == nil || resp.StatusCode != tc.status {
				t.Fatalf("应拒绝为 %d，实际 response=%v err=%v", tc.status, resp, err)
			}
		})
	}

	t.Run("invalid_size_before_upgrade", func(t *testing.T) {
		for _, query := range []string{"cols=2147483649", "rows=4294967297", "cols=1001", "rows=-1", "cols=0", "rows=x"} {
			ws, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/ws/terminal?agent="+f.agentID+"&"+query,
				&websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{f.server.URL}, "Cookie": []string{f.cookie}}})
			if ws != nil {
				ws.CloseNow()
			}
			if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("invalid terminal size %s accepted: %v", query, err)
			}
		}
	})

	t.Run("audit_failure_blocks_dispatch", func(t *testing.T) {
		// 仅修改独立 schema 的表，用真实数据库写入失败验证准入。
		if _, err := f.db.Exec("ALTER TABLE audit_logs RENAME TO audit_logs_unavailable"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := f.db.Exec("ALTER TABLE audit_logs_unavailable RENAME TO audit_logs"); err != nil {
				t.Error(err)
			}
		}()
		ws, _, err := f.dial(ctx, f.server.URL, f.cookie)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		_, _, err = ws.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusInternalError {
			t.Fatalf("审计故障应关闭终端: %v", err)
		}
	})

	t.Run("audit_timeout_blocks_dispatch", func(t *testing.T) {
		tx, err := f.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "LOCK TABLE audit_logs IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		ws, _, err := f.dial(ctx, f.server.URL, f.cookie)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		_, _, err = ws.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusInternalError {
			t.Fatalf("审计超时应关闭终端: %v", err)
		}
	})

	// 以上请求均不得向 Agent 派发开终端消息。
	for len(f.messages) > 0 {
		if msg := <-f.messages; msg.GetTerminalOpen() != nil {
			t.Fatal("被拒绝的请求派发了 TerminalOpen")
		}
	}

	t.Run("same_origin_and_disconnect", func(t *testing.T) {
		ws, _, err := f.dial(ctx, f.server.URL, f.cookie)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal(err)
		}
		var open *agentv1.TerminalOpen
		waitTerminal(t, func() bool {
			select {
			case msg := <-f.messages:
				open = msg.GetTerminalOpen()
				return open != nil
			default:
				return false
			}
		})
		var detail string
		if err := f.db.QueryRow("SELECT detail FROM audit_logs WHERE action='terminal.open.requested' AND detail::jsonb->>'session_id'=$1", open.SessionId).Scan(&detail); err != nil {
			t.Fatal(err)
		}
		var intent struct {
			SessionID string `json:"session_id"`
			HostID    string `json:"host_id"`
			Cols      int    `json:"cols"`
			Rows      int    `json:"rows"`
		}
		if err := json.Unmarshal([]byte(detail), &intent); err != nil || intent.SessionID != open.SessionId || intent.HostID == "" || intent.Cols != 80 || intent.Rows != 24 {
			t.Fatalf("执行意图未绑定派发内容: %s", detail)
		}
		_ = ws.CloseNow() // 无关闭握手的浏览器断线也必须结束桥。
		waitTerminal(t, func() bool {
			select {
			case msg := <-f.messages:
				return msg.GetTerminalClose() != nil && msg.GetTerminalClose().SessionId == open.SessionId
			default:
				return false
			}
		})
		waitTerminal(t, func() bool {
			var count int
			_ = f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='terminal.close' AND detail->>'session_id'=$1", open.SessionId).Scan(&count)
			return count == 1
		})
	})

	t.Run("asset_denied", func(t *testing.T) {
		r := gin.New()
		NewServer(f.inv, time.Minute, f.hub, f.auth, denyAll{}, false, time.Hour, false).Register(r)
		srv := httptest.NewServer(r)
		defer srv.Close()
		request, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/ws/terminal?agent="+f.agentID, nil)
		request.Header.Set("Cookie", f.cookie)
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("资产拒绝应返回 403，实际 %d", resp.StatusCode)
		}
	})
	t.Run("agent_disconnect", func(t *testing.T) {
		ws, _, err := f.dial(ctx, f.server.URL, f.cookie)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal(err)
		}
		f.disconnect()
		if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Fatalf("Agent 断开未结束终端桥: %v", err)
		}
		waitTerminal(t, func() bool {
			var count int
			_ = f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='terminal.close'").Scan(&count)
			return count == 2
		})
	})
}

// TestTerminalRealAgent 可由本地可执行文件或外部设备启动器运行真实 Agent。
// 启动器须原样传递参数并在退出时终止 Agent；日志不能打印注册令牌。
func TestTerminalRealAgent(t *testing.T) {
	f := newTerminalFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ws, _, err := f.dial(ctx, f.server.URL, f.cookie)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := ws.Read(ctx); err != nil {
		t.Fatal(err)
	}
	// 输出标记拆开传入：避免把 PTY 对输入的回显误判为命令执行成功。
	if err := ws.Write(ctx, websocket.MessageText, []byte("printf 'OPS_%s_%s\\n' REAL EXECUTED\n")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for !strings.Contains(output.String(), "OPS_REAL_EXECUTED") {
		_, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("未收到实际命令输出: %v", err)
		}
		output.Write(data)
	}
	_ = ws.CloseNow()
	waitTerminal(t, func() bool {
		var count int
		_ = f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='terminal.close'").Scan(&count)
		return count == 1
	})
	waitTerminal(t, func() bool {
		hosts, err := f.inv.ListHosts(ctx, time.Minute)
		return err == nil && len(hosts) == 1 && hosts[0].Online && hosts[0].LatestMetric != nil
	})
	t.Log("真实 Agent：mTLS 注册、登录、同源终端、命令实际输出及断线审计通过")
}
