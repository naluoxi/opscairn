package api

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestTerminalWS 是终端闭环的环境变量门控 e2e：
//
//	OPSCAIRN_TERMINAL_AGENT=<agent_id> go test ./controlplane/internal/api/ -run TestTerminalWS -v
//
// 可选 OPSCAIRN_TERMINAL_WS 覆盖 WS 基址（默认 ws://127.0.0.1:8080；
// 传 ws://localhost:5173 可验证 vite 开发代理链路）。
// 前置：控制端在运行，且该 agent_id 已注册在线。
// 验证路径：WS 连接 → 收到 PTY 初始输出 → 发送 echo → 收到回显。
func TestTerminalWS(t *testing.T) {
	agentID := os.Getenv("OPSCAIRN_TERMINAL_AGENT")
	if agentID == "" {
		t.Skip("未设置 OPSCAIRN_TERMINAL_AGENT，跳过终端 e2e")
	}
	wsBase := os.Getenv("OPSCAIRN_TERMINAL_WS")
	if wsBase == "" {
		wsBase = "ws://127.0.0.1:8080"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	// 可选 OPSCAIRN_TERMINAL_COOKIE：认证开启时携带会话 Cookie
	// （形如 opscairn_session=<token>，从登录响应里取）。
	dialOpts := &websocket.DialOptions{}
	if cookie := os.Getenv("OPSCAIRN_TERMINAL_COOKIE"); cookie != "" {
		dialOpts.HTTPHeader = http.Header{}
		dialOpts.HTTPHeader.Set("Cookie", cookie)
	}

	ws, _, err := websocket.Dial(ctx, wsBase+"/api/ws/terminal?agent="+agentID+"&cols=100&rows=30", dialOpts)
	if err != nil {
		t.Fatalf("WS 连接失败: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	const marker = "OPS_TERM_OK"
	got := &strings.Builder{}

	// 先读到 PTY 初始输出（shell 提示符），确认会话真的打开了。
	for got.Len() == 0 {
		_, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("等待 PTY 初始输出失败: %v", err)
		}
		got.Write(data)
	}

	if err := ws.Write(ctx, websocket.MessageText, []byte("echo "+marker+"\n")); err != nil {
		t.Fatalf("发送命令失败: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(got.String(), marker) {
		if time.Now().After(deadline) {
			t.Fatalf("未在输出中见到 %s，已收到 %d 字节: %q", marker, got.Len(), got.String())
		}
		_, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("读取输出失败: %v", err)
		}
		got.Write(data)
	}
	t.Logf("终端闭环通过：收到 %d 字节输出（含 %s）", got.Len(), marker)
}
