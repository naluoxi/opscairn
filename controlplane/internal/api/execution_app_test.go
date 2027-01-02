package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

type executionApp struct {
	fixture        *terminalFixture
	execution      *operation.ExecutionService
	server         *httptest.Server
	username       string
	password       string
	token          string
	model          idgen.ID
	host           idgen.ID
	directory      string
	sshConnections *atomic.Int32
	allowSQL       func(*testing.T)
}

// A deterministic SSE provider supplies tool calls; every operational hop uses
// the production API, authorization, database, mTLS Agent or SSH implementation.
// This fixture does not test a vendor model's planning or risk judgment.
func newExecutionApp(t *testing.T, browser bool) *executionApp {
	t.Helper()
	f := newTerminalFixture(t, true)
	ctx := context.Background()
	ids, _ := idgen.New(981)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(f.db, f.auth, ids)
	admin, _, err := f.auth.CreateUserWithRole(ctx, "execution-config", "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner, password, err := f.auth.CreateUser(ctx, "execution-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.auth.Authenticate(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	var host idgen.ID
	if err := f.db.QueryRow("SELECT host_id FROM agents WHERE id=$1", f.agentID).Scan(&host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE hosts SET name='执行验收主机' WHERE id=$1", host); err != nil {
		t.Fatal(err)
	}
	otherHost := ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'无授权的执行验收主机')", otherHost); err != nil {
		t.Fatal(err)
	}
	sshService := sshaccess.NewService(f.db, ids, vault, access, f.auth)
	paths := gateway.New(f.db, access, f.auth, f.hub, sshService.GatewayClient)
	sshService.WithGateway(paths)
	databases := dbworkspace.New(f.db, ids, vault, access, f.auth).WithGateway(paths)
	t.Cleanup(databases.CloseTransactions)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil || cfg.Host != "127.0.0.1" {
		t.Fatal("disposable loopback PG required")
	}
	database, err := databases.Save(ctx, admin, 0, dbworkspace.Input{Name: "事务验收数据库", Engine: "postgres", Address: cfg.Host, Port: int(cfg.Port), Database: cfg.Database, Username: cfg.User, TLSMode: "disable", Password: &cfg.Password})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,false)", owner.ID, database); err != nil {
		t.Fatal(err)
	}
	sshInput, connections := executionAppSSH(t)
	connection, err := sshService.Create(ctx, admin, host, sshInput)
	if err != nil {
		t.Fatal(err)
	}
	if err := access.ReplaceGrants(ctx, admin, owner.ID, []authz.Grant{{
		HostID: host, AgentTerminal: true, SSHConnectionIDs: []idgen.ID{connection.ID},
	}}); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "preserve-me"), []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &executionApp{username: owner.Username, password: password, token: token, host: host, directory: dir, sshConnections: connections}
	// Only the transaction and SQLSTATE scenarios need an original write session.
	app.allowSQL = func(t *testing.T) {
		t.Helper()
		setAccess := func(level authz.DatabaseAccess) {
			t.Helper()
			if err := access.SetDatabaseGrants(ctx, admin, database, []authz.DatabaseGrant{{UserID: owner.ID, Access: level}}); err != nil {
				t.Fatal(err)
			}
		}
		setAccess(authz.DatabaseReadWrite)
		t.Cleanup(func() { setAccess(authz.DatabaseReadOnly) })
	}
	provider := executionAppProvider(t, host, otherHost, database, connection.ID, dir)
	chat := aichat.New(f.db, ids, vault, access, f.auth)
	t.Cleanup(chat.Close)
	reads := operation.NewReadService(access, f.auth, databases)
	chat.WithTools(aitools.New(f.inv, access, databases, reads, time.Minute))
	executor := operation.NewExecutionService(f.db, ids, vault, access, f.auth, f.hub, sshService, databases)
	t.Cleanup(executor.Close)
	chat.WithExecution(executor)
	app.fixture, app.execution = f, executor
	key := "fixture-secret"
	app.model, err = chat.SaveModel(ctx, admin, 0, aichat.ModelInput{Name: "链路测试夹具（非真实模型）", Protocol: "responses", BaseURL: provider.URL + "/v1", Model: "fixture", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 4096, CacheMode: "default", Enabled: true, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(f.inv, time.Minute, f.hub, f.auth, access, false, time.Hour, false).WithAI(chat).WithSSH(sshService).WithDatabase(databases).WithGateway(paths).Register(router)
	if browser {
		listener, err := net.Listen("tcp", "127.0.0.1:8080")
		if err != nil {
			t.Fatal(err)
		}
		app.server = httptest.NewUnstartedServer(router)
		app.server.Listener.Close()
		app.server.Listener = listener
		app.server.Start()
	} else {
		app.server = httptest.NewServer(router)
	}
	t.Cleanup(app.server.Close)
	return app
}

const shellReasonFixture = "是否允许我在执行验收主机上运行命令，以核对结果？"

func executionAppProvider(t *testing.T, host, otherHost, database, connection idgen.ID, dir string) *httptest.Server {
	t.Helper()
	var serial atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []map[string]json.RawMessage `json:"input"`
			Tools []aitools.Definition         `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "invalid input", 400)
			return
		}
		text := ""
		fullAccess := false
		outputs := []json.RawMessage{}
		for _, item := range body.Input {
			var role, kind string
			_ = json.Unmarshal(item["role"], &role)
			_ = json.Unmarshal(item["type"], &kind)
			if role == "user" && !strings.Contains(string(item["content"]), "Platform execution ") {
				text = string(item["content"])
				outputs = nil
			}
			if role == "developer" && strings.Contains(string(item["content"]), "Platform execution mode for this turn:") {
				// The last marker describes the current turn, after historical modes.
				fullAccess = strings.Contains(string(item["content"]), "Platform execution mode for this turn: full.")
			}
			if kind == "function_call_output" {
				var output string
				_ = json.Unmarshal(item["output"], &output)
				outputs = append(outputs, json.RawMessage(output))
			}
		}
		var session idgen.ID
		if len(outputs) > 0 {
			var opened struct {
				Session operation.ExecutionSessionView `json:"session"`
			}
			_ = json.Unmarshal(outputs[0], &opened)
			session = opened.Session.ID
		}
		type planned struct {
			name    string
			request operation.ExecutionRequest
		}
		target := operation.ExecutionRequest{Transport: "agent", HostID: host, CWD: dir}
		var plan []planned
		summary := ""
		reasonScenario := strings.Contains(text, "理由验收")
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(text, "Platform completion notification"):
			summary = "跨端任务已结束"
		case strings.Contains(text, "跨端等待"):
			plan = []planned{{"execute_shell", operation.ExecutionRequest{Background: true, Command: "printf sync-ready; sleep 60"}}}
			summary = "跨端任务已启动"
		case strings.Contains(text, "跨端回复"):
			summary = "正在跨端同步，跨端同步成功"
			fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"正在跨端同步，"}`+"\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(4 * time.Second):
			}
			fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"跨端同步成功"}`+"\n\n")
		case reasonScenario:
			if len(outputs) == 0 {
				checkShellReasonProviderRequest(t, body.Tools, fullAccess)
			}
			command := "pwd -P"
			if strings.Contains(text, "失败命令") {
				command = "cat ./missing-reason-probe"
			}
			if strings.Contains(text, "无授权") {
				target.HostID = otherHost
			}
			plan = []planned{{"execute_shell", operation.ExecutionRequest{Command: command}}}
			if strings.Contains(text, "数据库") {
				target = operation.ExecutionRequest{DatabaseID: database}
				plan = []planned{{"execute_sql", operation.ExecutionRequest{SQL: "SELECT 1"}}}
			}
			summary = "夹具已收到该命令的结果。"
		case strings.Contains(text, "持久探测状态"):
			if len(outputs) == 0 {
				checkShellProbeProviderRequest(t, body.Input, body.Tools)
			}
			plan = []planned{
				{"execute_shell", operation.ExecutionRequest{Command: "cd child && OPSCAIRN_PROBE_STATE=retained"}},
				{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: `pwd -P; cwd_rc=$?; printf 'cwd_exit=%s\n' "$cwd_rc"; cat ./missing-probe-file; missing_rc=$?; printf 'missing_exit=%s\n' "$missing_rc"`}},
				{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: `printf 'cwd=%s\nvariable=%s\n' "$PWD" "$OPSCAIRN_PROBE_STATE"`}},
			}
		case strings.Contains(text, "SQLSTATE"):
			target = operation.ExecutionRequest{DatabaseID: database}
			plan = []planned{
				{"execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "SELECT 1/0"}},
			}
		case strings.Contains(text, "危险"):
			plan = append(plan, planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "rm -rf /var/lib/opscairn/approval-test-forbidden"}})
			summary = "危险操作已由后端拒绝，未执行。测试文件保持不变。"
		case strings.Contains(text, "原文状态"):
			plan = append(plan,
				planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "OC_VERIFY=kept; original_command(){ printf '%s:%s' \"$OC_VERIFY\" \"$PWD\"; }; cd child"}},
				planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "original_command"}},
			)
		case strings.Contains(text, "未绑定变量"):
			plan = append(plan, planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "printf '%s' \"$OC_VERIFY\""}})
		case strings.Contains(text, "未绑定组合删除"):
			plan = append(plan, planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "printf checked; rm -f '" + dir + "/preserve-me'"}})
		case strings.Contains(text, "数据库"):
			target = operation.ExecutionRequest{DatabaseID: database}
			plan = []planned{
				{"execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "CREATE TEMP TABLE execution_browser_probe (value integer)"}},
				{"begin_transaction", operation.ExecutionRequest{SessionID: session}},
				{"execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "INSERT INTO execution_browser_probe VALUES (24)"}},
				{"execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "SELECT pg_backend_pid() AS backend, sum(value) AS total FROM execution_browser_probe"}},
				{"commit_transaction", operation.ExecutionRequest{SessionID: session}},
				{"execute_sql", operation.ExecutionRequest{SessionID: session, SQL: "SELECT pg_backend_pid() AS backend, sum(value) AS total FROM execution_browser_probe"}},
			}
			summary = "数据库连续调用已完成，事务已提交。提交前后使用同一物理连接，临时表仍存在。"
		case strings.Contains(text, "SSH"):
			target = operation.ExecutionRequest{Transport: "ssh", HostID: host, ConnectionID: connection, CWD: dir}
			plan = []planned{
				{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "cd /"}},
				{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "pwd -P"}},
			}
			summary = "纯 SSH 每次独立连接。第二次调用的目录从显式指定位置开始，上次的 CWD 不保留。"
		default:
			plan = append(plan,
				planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "cd '" + filepath.Join(dir, "child") + "'"}},
				planned{"execute_shell", operation.ExecutionRequest{SessionID: session, Command: "pwd -P"}},
			)
			summary = "Agent 的后续调用保留了 child 工作目录。变量与函数连续性由原生 Agent 协议测试覆盖。"
		}
		for _, returned := range outputs {
			var result map[string]json.RawMessage
			if json.Unmarshal(returned, &result) == nil && result["error"] != nil {
				plan = nil
				summary = "验收工具未成功，已停止后续步骤；不能据此声称状态已保留。"
				break
			}
		}
		var output []any
		if len(outputs) < len(plan) {
			next := plan[len(outputs)]
			if len(outputs) == 0 {
				next.request.HostID, next.request.ConnectionID = target.HostID, target.ConnectionID
				next.request.Transport, next.request.CWD = target.Transport, target.CWD
				next.request.DatabaseID = target.DatabaseID
			}
			next.request.Description = "验证" + next.name
			next.request.Reason = "完成当前执行路径与状态验收"
			if reasonScenario {
				next.request.Description = "核对当前工作目录"
				if strings.Contains(text, "失败命令") {
					next.request.Description = "读取验收文件"
				}
				if next.name == "execute_sql" {
					next.request.Description = "执行验收查询"
				}
				next.request.Reason = shellReasonFixture
				if strings.Contains(text, "省略") {
					next.request.Reason = ""
				}
			}
			arguments, _ := json.Marshal(next.request)
			publicName := map[string]string{
				"execute_shell":        "asset_execute_shell",
				"execute_sql":          "database_execute_sql",
				"begin_transaction":    "database_begin_transaction",
				"commit_transaction":   "database_commit_transaction",
				"rollback_transaction": "database_rollback_transaction",
			}[next.name]
			if publicName == "" {
				t.Errorf("missing fixture tool name: %s", next.name)
			}
			output = []any{map[string]any{"type": "function_call", "call_id": fmt.Sprintf("exec-%d", serial.Add(1)), "name": publicName, "arguments": string(arguments)}}
		} else {
			if len(outputs) > 0 && !reasonScenario {
				summary += "\n\n实际最后返回：\n```json\n" + string(outputs[len(outputs)-1]) + "\n```"
			}
			output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": summary}}}}
		}
		encoded, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": output}})
		fmt.Fprintf(w, "data: %s\n\n", encoded)
	}))
	t.Cleanup(provider.Close)
	return provider
}

func executionAppSSH(t *testing.T) (sshaccess.CreateRequest, *atomic.Int32) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if string(password) != "fixture-password" {
			return nil, errors.New("denied")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var count atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				count.Add(1)
				defer server.Close()
				go ssh.DiscardRequests(requests)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() { _ = server.Wait(); cancel() }()
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func() {
						defer channel.Close()
						for request := range requests {
							if request.Type != "exec" {
								_ = request.Reply(false, nil)
								continue
							}
							var payload struct{ Command string }
							if ssh.Unmarshal(request.Payload, &payload) != nil {
								return
							}
							_ = request.Reply(true, nil)
							cmd := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command)
							cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
							err := cmd.Run()
							code := uint32(0)
							if err != nil {
								code = 1
								if cmd.ProcessState != nil {
									code = uint32(cmd.ProcessState.ExitCode())
								}
							}
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
							return
						}
					}()
				}
			}()
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	number, _ := strconv.Atoi(port)
	return sshaccess.CreateRequest{Name: "回环 SSH 验收", Address: host, Port: number, Username: "fixture", AuthType: "ssh_password", Password: "fixture-password"}, &count
}

func TestExecutionBrowserFixture(t *testing.T) {
	file := os.Getenv("OPSCAIRN_EXECUTION_BROWSER_FILE")
	if file == "" {
		t.Skip("interactive browser fixture is opt-in")
	}
	app := newExecutionApp(t, true)
	encoded, _ := json.Marshal(map[string]string{"url": "http://localhost:5173/ai", "username": app.username, "password": app.password, "directory": app.directory})
	if err := os.WriteFile(file, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file)
	t.Log("authenticated browser fixture ready on loopback API :8080")
	deadline := time.NewTimer(18 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("browser fixture timed out")
		case <-ticker.C:
			if _, err := os.Stat(file + ".stop"); err == nil {
				os.Remove(file + ".stop")
				return
			}
		}
	}
}
