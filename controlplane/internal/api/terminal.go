package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	shared "github.com/naluoxi/opscairn/proto/personalspace"
)

// handleTerminalWS 把浏览器 WebSocket 桥接到 Agent 的 PTY 会话（D041）。
//
// 路由：GET /api/ws/terminal?agent=<agent_id>[&cols=80&rows=24&shell=/bin/bash]
//
// 会话认证与资产授权先于升级；浏览器必须同源（开发时经 Vite 代理）。
// Agent 开终端前必须持久化授权后的执行意图，审计失败不派发。
func (s *Server) handleTerminalWS(c *gin.Context) {
	agentID := c.Query("agent")
	if agentID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 agent 参数"})
		return
	}

	// 资产级授权（D046）：Agent → Host 反查后过 Authorizer。
	actor := actorFrom(c)
	hostID, err := s.inventory.HostIDByAgent(c.Request.Context(), agentID)
	if err != nil {
		log.Printf("[terminal] host lookup failed agent=%s: %v", agentID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "asset lookup failed"})
		return
	}
	allowed, err := s.authz.CanPerformHost(c.Request.Context(), actor, hostID, authz.AgentTerminal)
	if err != nil {
		log.Printf("[terminal] authorization check failed host_id=%d: %v", hostID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "authorization failed"})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权访问该资产"})
		return
	}
	hostName, err := s.inventory.HostName(c.Request.Context(), hostID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "asset lookup failed"})
		return
	}

	if _, ok := s.hub.Conn(agentID); !ok && !s.hub.Updating(agentID) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Agent 不在线"})
		return
	}

	cols, errCols := strconv.Atoi(c.DefaultQuery("cols", "80"))
	rows, errRows := strconv.Atoi(c.DefaultQuery("rows", "24"))
	if errCols != nil || errRows != nil || cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "终端参数无效"})
		return
	}
	shell := c.Query("shell")

	ws, err := websocket.Accept(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("[terminal] WebSocket handshake failed: %v", err)
		return
	}
	defer ws.CloseNow()
	// Hijack 后不依赖 HTTP 请求上下文；读连接退出时显式取消双向桥。
	wsCtx, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	defer cancel()

	sessionID := uuid.NewString()
	actorName := "dev"
	if actor != nil {
		actorName = actor.Username
	}
	detail := auth.AuditDetail{
		Outcome: "requested", ActorType: "unknown", AgentID: agentID,
		HostID: hostID, SessionID: sessionID, Shell: shell, Cols: cols, Rows: rows,
		ResourceType: "asset", ResourceName: hostName, HostName: hostName, AgentName: hostName,
	}
	if actor != nil && actor.ID > 0 {
		detail.ActorID, detail.ActorType = actor.ID, "user"
	}
	bridge := agentapi.NewTerminalBridge(sessionID, agentID)
	registered, dispatched := false, false
	defer func() {
		if !registered {
			return
		}
		s.hub.UnregisterBridge(sessionID)
		outcome := "unknown"
		if dispatched {
			_ = s.hub.CloseTerminal(agentID, sessionID)
		} else if detail.ReasonCode == "agent_updating" {
			outcome = "failed"
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		if err := s.auth.AuditEvent(closeCtx, actorName, "terminal.close", agentID, terminalAuditOutcome(detail, outcome)); err != nil {
			log.Printf("[terminal] failed to save session-end audit event agent=%s session=%s", agentID, sessionID)
		}
	}()
	spaceControls := c.Query("personal_space") == "explicit"
	mountAllowed := false
	if spaceControls && s.personalSpace.Enabled() && s.hub.SupportsPersonalMount(agentID) {
		mountAllowed, _ = s.inventory.AllowsPersonalSpaceMount(c.Request.Context(), hostID)
	}
	sessionCtx, release, err := s.beginTerminal(wsCtx, c, hostID, authz.AgentTerminal, func(ctx context.Context) error {
		auditCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		err := s.auth.AuditEvent(auditCtx, actorName, "terminal.open.requested", agentID, detail)
		stop()
		if err != nil {
			return err
		}
		s.hub.RegisterBridge(bridge)
		registered = true
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.hub.OpenTerminal(agentID, sessionID, shell, cols, rows, mountAllowed); err != nil {
			return err
		}
		dispatched = true
		auditCtx, stop = context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		return s.auth.AuditEvent(auditCtx, actorName, "terminal.open.dispatched", agentID, terminalAuditOutcome(detail, "dispatched"))
	})
	if err != nil {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			detail.ReasonCode = "agent_updating"
			_ = ws.Write(wsCtx, websocket.MessageText, []byte(`{"type":"error","code":"agent_updating"}`))
		}
		_ = ws.Close(websocket.StatusInternalError, "terminal admission failed")
		return
	}
	defer release()
	wsCtx = sessionCtx
	var spaceMount *personalMountSession
	var spaceUpdates <-chan shared.Status
	if mountAllowed {
		token, _ := c.Cookie(sessionCookie)
		spaceMount = newPersonalMountSession(wsCtx, func(ctx context.Context) (*personalspace.Reference, error) {
			return s.personalSpace.AttachTerminal(ctx, actor, hostID, agentID, token, sessionID)
		})
		spaceUpdates = spaceMount.updates
		defer spaceMount.Close()
	}
	stopClose := context.AfterFunc(wsCtx, func() { _ = ws.CloseNow() })
	defer stopClose()
	log.Printf("[terminal] session started agent=%s session=%s %dx%d actor=%s", agentID, sessionID, cols, rows, actorName)

	latencyEnabled := c.Query("latency") == "1"
	latency := &terminalLatency{}
	if latencyEnabled {
		if err := ws.Write(wsCtx, websocket.MessageText, mustSSHJSON("latency_ready", "")); err != nil {
			return
		}
	}
	// WS → Agent：用户输入与关闭意图下行。
	go func() {
		defer cancel()
		for {
			typ, data, err := ws.Read(wsCtx)
			if err != nil {
				return
			}
			if typ != websocket.MessageText && typ != websocket.MessageBinary {
				continue
			}
			if wsCtx.Err() != nil {
				return
			}
			if (latencyEnabled || spaceControls) && typ == websocket.MessageText {
				if latencyEnabled && latency.handle(wsCtx, ws, data, func(ctx context.Context, nonce uint32) error {
					return s.hub.ProbeTerminal(ctx, agentID, sessionID, nonce)
				}) {
					continue
				}
				var control struct {
					Type      string `json:"type"`
					Cols      int    `json:"cols"`
					Rows      int    `json:"rows"`
					Confirmed bool   `json:"confirmed"`
				}
				if json.Unmarshal(data, &control) != nil {
					_ = ws.Close(websocket.StatusPolicyViolation, "invalid terminal control")
					return
				}
				if spaceControls && control.Type == "close" {
					return
				}
				if spaceControls && spaceMount.handle(control.Type, control.Confirmed) {
					continue
				}
				if control.Type != "resize" || control.Cols < 1 || control.Cols > 1000 || control.Rows < 1 || control.Rows > 1000 {
					_ = ws.Close(websocket.StatusPolicyViolation, "invalid terminal control")
					return
				}
				if err := s.hub.SendTerminalResize(agentID, sessionID, control.Cols, control.Rows); err != nil {
					return
				}
				continue
			}
			if err := s.hub.SendTerminalInput(agentID, sessionID, data); err != nil {
				return
			}
		}
	}()

	// Agent → WS：PTY 输出上行；桥关闭（PTY 退出或 Agent 掉线）即收尾。
	for {
		select {
		case status := <-spaceUpdates:
			if err := writePersonalMountStatus(wsCtx, ws, status); err != nil {
				return
			}
		case data := <-bridge.Output():
			if err := ws.Write(wsCtx, websocket.MessageBinary, data); err != nil {
				return
			}
		case <-bridge.Closed():
			_ = ws.Close(websocket.StatusNormalClosure, "terminal closed")
			return
		case <-wsCtx.Done():
			return
		}
	}
}

func writePersonalMountStatus(ctx context.Context, ws *websocket.Conn, status shared.Status) error {
	data, err := json.Marshal(struct {
		Type  string `json:"type"`
		State string `json:"state"`
		Path  string `json:"path,omitempty"`
		Code  string `json:"code,omitempty"`
	}{Type: "personal_space", State: status.State, Path: status.Path, Code: status.Code})
	if err != nil {
		return err
	}
	return ws.Write(ctx, websocket.MessageText, data)
}

func terminalAuditOutcome(detail auth.AuditDetail, outcome string) auth.AuditDetail {
	detail.Outcome = outcome
	return detail
}
