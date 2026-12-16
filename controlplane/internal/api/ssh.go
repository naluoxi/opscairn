package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func (s *Server) registerSSHRoutes(group *gin.RouterGroup) {
	group.POST("/hosts/:host_id/ssh-connections/:connection_id/status", sameOriginMutation(), s.handleSSHStatus)
	group.GET("/hosts/:host_id/ssh-connections", s.handleSSHList)
	group.PUT("/hosts/:host_id/ssh-connections/:connection_id", sameOriginMutation(), s.handleSSHUpdate)
	group.POST("/hosts/:host_id/ssh-connections", sameOriginMutation(), s.handleSSHCreate)
	group.POST("/hosts/:host_id/ssh-connections/:connection_id/host-key/review", sameOriginMutation(), s.handleSSHHostKeyReview)
	group.POST("/hosts/:host_id/ssh-connections/:connection_id/host-key", sameOriginMutation(), s.handleSSHHostKey)
	group.DELETE("/hosts/:host_id/ssh-connections/:connection_id", sameOriginMutation(), s.handleSSHDelete)
	group.GET("/ws/ssh-terminal", s.handleSSHTerminal)
}

// Cookie 认证的变更接口同样检查来源；原生客户端仍须携带有效会话。
func sameOriginMutation() gin.HandlerFunc {
	return sameOriginMutationWithLimit(128 * 1024)
}

func sameOriginMutationWithLimit(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if origin := c.GetHeader("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, c.Request.Host) {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "不允许跨来源修改资源"})
				return
			}
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	}
}

func (s *Server) sshHost(c *gin.Context) (idgen.ID, bool) {
	if s.ssh == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "SSH 服务未配置"})
		return 0, false
	}
	id, err := strconv.ParseInt(c.Param("host_id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "资产 ID 无效"})
		return 0, false
	}
	return idgen.ID(id), true
}

func sshError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, agentapi.ErrAgentUpdating):
		writeAgentUpdating(c)
		return
	case errors.Is(err, auth.ErrAuditUnavailable):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": auth.ErrAuditUnavailable.Error(), "code": "audit_unavailable"})
		return
	case errors.Is(err, sshaccess.ErrDenied):
		status = http.StatusForbidden
	case errors.Is(err, sshaccess.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, credential.ErrUnavailable):
		status = http.StatusServiceUnavailable
	}
	c.JSON(status, gin.H{"error": err.Error()})
}

func (s *Server) handleSSHList(c *gin.Context) {
	hostID, ok := s.sshHost(c)
	if !ok {
		return
	}
	items, err := s.ssh.List(c.Request.Context(), actorFrom(c), hostID)
	if err != nil {
		sshError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": s.ssh.Enabled(), "connections": items})
}

func (s *Server) handleSSHCreate(c *gin.Context) {
	hostID, ok := s.sshHost(c)
	if !ok {
		return
	}
	var req sshaccess.CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "SSH 连接参数无效"})
		return
	}
	item, err := s.ssh.Create(c.Request.Context(), actorFrom(c), hostID, req)
	if err != nil {
		sshError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

func (s *Server) handleSSHDelete(c *gin.Context) {
	hostID, ok := s.sshHost(c)
	if !ok {
		return
	}
	connectionID, err := strconv.ParseInt(c.Param("connection_id"), 10, 64)
	if err != nil || connectionID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "连接 ID 无效"})
		return
	}
	if err := s.ssh.Delete(c.Request.Context(), actorFrom(c), hostID, idgen.ID(connectionID)); err != nil {
		sshError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleSSHTerminal(c *gin.Context) {
	if s.ssh == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "SSH 服务未配置"})
		return
	}
	hostID, errHost := strconv.ParseInt(c.Query("host_id"), 10, 64)
	connectionID, errConn := strconv.ParseInt(c.Query("connection_id"), 10, 64)
	cols, errCols := strconv.Atoi(c.DefaultQuery("cols", "80"))
	rows, errRows := strconv.Atoi(c.DefaultQuery("rows", "24"))
	if errHost != nil || errConn != nil || errCols != nil || errRows != nil || hostID <= 0 || connectionID <= 0 || cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "终端参数无效"})
		return
	}
	// 先完成来源检查，任何跨站请求都不会建立 SSH 网络连接。
	ws, err := websocket.Accept(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	defer cancel()
	actor := actorFrom(c)
	var terminal *sshaccess.Terminal
	var sessionID string
	sessionCtx, release, err := s.beginTargetSession(ctx, c, idgen.ID(hostID), authz.SSHTerminal, idgen.ID(connectionID), func(startCtx context.Context) error {
		var openErr error
		terminal, sessionID, openErr = s.ssh.OpenTerminal(startCtx, actor, idgen.ID(hostID), idgen.ID(connectionID), cols, rows)
		return openErr
	})
	if err != nil {
		// 错误由 SSH 服务脱敏；以控制消息呈现，绝不回显请求或凭据。
		var changed *sshaccess.HostKeyChange
		if errors.As(err, &changed) {
			data, _ := json.Marshal(struct {
				Type string `json:"type"`
				*sshaccess.HostKeyChange
			}{"host_key_changed", changed})
			_ = ws.Write(ctx, websocket.MessageText, data)
		} else if errors.Is(err, agentapi.ErrAgentUpdating) {
			data, _ := json.Marshal(gin.H{"type": "error", "code": "agent_updating", "message": agentapi.ErrAgentUpdating.Error()})
			_ = ws.Write(ctx, websocket.MessageText, data)
		} else {
			_ = ws.Write(ctx, websocket.MessageText, mustSSHJSON("error", err.Error()))
		}
		_ = ws.Close(websocket.StatusPolicyViolation, "SSH connection rejected")
		return
	}
	defer release()
	ctx = sessionCtx
	stopClose := context.AfterFunc(ctx, func() { terminal.Close(); _ = ws.CloseNow() })
	defer stopClose()
	defer func() {
		terminal.Close()
		s.ssh.RecordClose(actor, idgen.ID(connectionID), sessionID)
	}()
	_ = ws.Write(ctx, websocket.MessageText, mustSSHJSON("ready", ""))
	latency := &terminalLatency{}
	if c.Query("latency") == "1" {
		if err := ws.Write(ctx, websocket.MessageText, mustSSHJSON("latency_ready", "")); err != nil {
			return
		}
	}
	go func() {
		defer cancel()
		defer terminal.Close()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := terminal.Write(data); err != nil {
					return
				}
				continue
			}
			if latency.handle(ctx, ws, data, func(ctx context.Context, _ uint32) error {
				return terminal.Probe(ctx)
			}) {
				continue
			}
			var control struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(data, &control) != nil {
				_ = ws.Close(websocket.StatusPolicyViolation, "invalid terminal control")
				return
			}
			if control.Type == "close" {
				return
			}
			if control.Type != "resize" || terminal.Resize(control.Cols, control.Rows) != nil {
				_ = ws.Close(websocket.StatusPolicyViolation, "invalid terminal control")
				return
			}
		}
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := terminal.Read(buf)
		if n > 0 {
			if err := ws.Write(ctx, websocket.MessageBinary, buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			_ = ws.Close(websocket.StatusNormalClosure, "SSH terminal ended")
			return
		}
	}
}

func mustSSHJSON(kind, message string) []byte {
	data, _ := json.Marshal(struct {
		Type    string `json:"type"`
		Message string `json:"message,omitempty"`
	}{kind, message})
	return data
}

func (s *Server) handleSSHHostKey(c *gin.Context) {
	hostID, ok := s.sshHost(c)
	if !ok {
		return
	}
	connectionID, err := strconv.ParseInt(c.Param("connection_id"), 10, 64)
	var req struct {
		Previous string `json:"previous_host_key_sha256"`
		Token    string `json:"token"`
		sshaccess.HostKey
	}
	if err != nil || connectionID <= 0 || c.ShouldBindJSON(&req) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "主机密钥更新参数无效"})
		return
	}
	if err := s.ssh.UpdateHostKey(c.Request.Context(), actorFrom(c), hostID, idgen.ID(connectionID), req.Previous, req.HostKey, req.Token); err != nil {
		sshError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleSSHUpdate(c *gin.Context) {
	host, ok := s.sshHost(c)
	if !ok {
		return
	}
	id, ok := resourceID(c, "connection_id")
	if !ok {
		return
	}
	var input sshaccess.CreateRequest
	if c.ShouldBindJSON(&input) != nil {
		sshError(c, sshaccess.ErrInvalid)
		return
	}
	item, err := s.ssh.Update(c.Request.Context(), actorFrom(c), host, id, input)
	if err != nil {
		sshError(c, err)
		return
	}
	c.JSON(200, item)
}

func (s *Server) handleSSHHostKeyReview(c *gin.Context) {
	host, ok := s.sshHost(c)
	if !ok {
		return
	}
	connection, ok := resourceID(c, "connection_id")
	if !ok {
		return
	}
	review, err := s.ssh.ReviewHostKey(c.Request.Context(), actorFrom(c), host, connection)
	if err != nil {
		sshError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, review)
}
