package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) handleVNCConfig(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	connection, ok := desktopRouteID(c, host)
	if !ok {
		return
	}
	manager := s.accessManager()
	if c.Request.Method == http.MethodPost {
		connection = manager.NewDesktopID()
	}
	var err error
	switch c.Request.Method {
	case http.MethodGet:
		var target authz.VNCTarget
		target, err = manager.VNCTarget(c.Request.Context(), host, connection)
		if err == nil && target.ID == 0 && c.Param("connection_id") != "" {
			err = authz.ErrNotFound
		}
		if err == nil {
			c.JSON(http.StatusOK, target)
			return
		}
	case http.MethodPut, http.MethodPost:
		var input struct {
			authz.VNCTarget
			Password *string `json:"password"`
		}
		if c.ShouldBindJSON(&input) != nil {
			userError(c, authz.ErrInvalid)
			return
		}
		input.RequireExisting = c.Request.Method == http.MethodPut && c.Param("connection_id") != ""
		var encrypted []byte
		if input.Password != nil && *input.Password != "" {
			if !validVNCPassword(*input.Password) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "VNC 密码须为 1–8 个可打印 ASCII 字符"})
				return
			}
			if s.vncVault == nil {
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": credential.ErrUnavailable.Error()})
				return
			}
			plain := []byte(*input.Password)
			encrypted = s.vncVault.Seal(vncPasswordAAD(connection, input.Port), plain)
			clear(plain)
		}
		err = manager.SetVNCTarget(c.Request.Context(), actorFrom(c), host, &input.VNCTarget, input.Password != nil, encrypted, connection)
	case http.MethodDelete:
		err = manager.SetVNCTarget(c.Request.Context(), actorFrom(c), host, nil, false, nil, connection)
	}
	if err != nil {
		userError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func vncPasswordAAD(host idgen.ID, port int) string {
	return fmt.Sprintf("vnc:%d:%d", host, port)
}

var errVNCBusy = errors.New("vnc_asset_busy")

var rfbGreeting = regexp.MustCompile(`^RFB [0-9]{3}\.[0-9]{3}\n$`)

func (s *Server) handleVNCWS(c *gin.Context) {
	manager, realAuth := s.authz.(*authz.Service)
	actor := actorFrom(c)
	if !realAuth || s.authDisabled || actor == nil || actor.ID <= 0 {
		c.JSON(http.StatusForbidden, gin.H{"error": "VNC 需要真实登录"})
		return
	}
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	connection, ok := desktopRouteID(c, host)
	if !ok {
		return
	}
	if c.Request.URL.RawQuery != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "只允许使用管理员登记的 VNC 目标"})
		return
	}
	detail := auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", HostID: host, ConnectionID: connection,
		ResourceType: "asset", SessionID: uuid.NewString(),
	}
	audit := func(ctx context.Context, action, outcome, reason string) error {
		ctx, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		event := detail
		event.Outcome, event.ReasonCode = outcome, reason
		return s.auth.AuditEvent(ctx, actor.Username, action, fmt.Sprint(host), event)
	}
	allowed, err := manager.CanUseDesktop(c.Request.Context(), actor, host, connection, authz.VNCDesktop)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "无法校验 VNC 授权"})
		return
	}
	if !allowed {
		if err := audit(c.Request.Context(), "vnc.open", "denied", "access_denied"); err != nil {
			userError(c, err)
			return
		}
		c.JSON(http.StatusForbidden, gin.H{"error": "没有该桌面的连接权限"})
		return
	}

	ws, err := websocket.Accept(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	lifetime, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	defer cancel()

	var target authz.VNCTarget
	var stream net.Conn
	var greeting [12]byte
	requested := false
	reserved := false
	defer func() {
		if reserved {
			s.vncSessions.Delete(host)
		}
	}()
	token, _ := c.Cookie(sessionCookie)
	session, release, err := manager.BeginDesktopSession(lifetime, actor, host, connection, authz.VNCDesktop, token, func(ctx context.Context) error {
		target, err = manager.VNCTarget(ctx, host, connection)
		if err != nil {
			return err
		}
		detail.HostName, detail.ResourceName = target.HostName, target.HostName
		detail.ConnectionName = target.Name
		detail.ResourceContext = "VNC · " + net.JoinHostPort(target.Address, strconv.Itoa(target.Port))
		if err := audit(ctx, "vnc.open.requested", "requested", ""); err != nil {
			return err
		}
		requested = true
		if _, occupied := s.vncSessions.LoadOrStore(host, struct{}{}); occupied {
			return errVNCBusy
		}
		reserved = true
		if s.gateway == nil {
			return errors.New("VNC 接入服务未配置")
		}
		stream, err = s.gateway.Dial(ctx, actor, "vnc", connection, target.Address, target.Port)
		if err != nil {
			return err
		}
		if err := stream.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if _, err := io.ReadFull(stream, greeting[:]); err != nil {
			return err
		}
		if !rfbGreeting.Match(greeting[:]) {
			return errors.New("目标未提供 RFB 握手")
		}
		if target.HasPassword {
			if s.vncVault == nil {
				return credential.ErrUnavailable
			}
			encrypted, err := manager.VNCTargetSecret(ctx, host, target.Version, connection)
			if err != nil {
				return err
			}
			plain, err := s.vncVault.Open(vncPasswordAAD(connection, target.Port), encrypted)
			if err != nil {
				return err
			}
			authErr := authenticateVNC(stream, string(greeting[:]), plain)
			clear(plain)
			if authErr != nil {
				return authErr
			}
		}
		if err := stream.SetDeadline(time.Time{}); err != nil {
			return err
		}
		checkCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		current, err := manager.VNCTarget(checkCtx, host, connection)
		stop()
		if err != nil || !sameVNCTarget(current, target) {
			return errors.New("VNC 目标已变化")
		}
		return audit(ctx, "vnc.open", "succeeded", "")
	})
	if err != nil {
		if stream != nil {
			_ = stream.Close()
		}
		code, outcome, reason := websocket.StatusInternalError, "failed", "operation_failed"
		if errors.Is(err, authz.ErrDenied) {
			code, outcome, reason = websocket.StatusPolicyViolation, "denied", "access_denied"
		} else if errors.Is(err, agentapi.ErrAgentUpdating) {
			code, reason = 4410, "agent_updating"
		} else if errors.Is(err, errVNCBusy) {
			code, reason = 4409, "conflict"
		} else if errors.Is(err, errVNCAuthentication) {
			reason = "authentication_failed"
		} else if errors.Is(err, credential.ErrUnavailable) {
			reason = "credential_unavailable"
		}
		if requested || outcome == "denied" {
			if auditErr := audit(context.Background(), "vnc.open", outcome, reason); auditErr != nil {
				log.Printf("[vnc] open outcome audit failed session=%s", detail.SessionID)
			}
		}
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			_ = ws.Close(code, reason)
		} else if errors.Is(err, errVNCBusy) {
			_ = ws.Close(code, "该资产已有 VNC 会话")
		} else {
			_ = ws.Close(code, "VNC connection unavailable")
		}
		return
	}
	defer release()

	bridge, stopBridge := context.WithCancel(session)
	socket := websocket.NetConn(bridge, ws, websocket.MessageBinary)
	ws.SetReadLimit(1024 * 1024)
	defer socket.Close()
	defer func() {
		stopBridge()
		_ = stream.Close()
		_ = ws.CloseNow()
		if err := audit(context.Background(), "vnc.close", "succeeded", ""); err != nil {
			log.Printf("[vnc] close audit failed session=%s", detail.SessionID)
		}
	}()
	stopClose := context.AfterFunc(bridge, func() {
		_ = stream.Close()
		_ = ws.CloseNow()
	})
	defer stopClose()

	go s.watchVNCTarget(bridge, stopBridge, manager, host, target, connection)
	if target.HasPassword {
		if err := socket.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return
		}
		if err := startAuthenticatedVNCClient(socket); err != nil {
			return
		}
		if err := socket.SetDeadline(time.Time{}); err != nil {
			return
		}
	} else if _, err := socket.Write(greeting[:]); err != nil {
		return
	}
	fromBrowser := make(chan struct{})
	go func() {
		defer close(fromBrowser)
		defer stopBridge()
		_, _ = io.Copy(stream, socket)
	}()
	_, _ = io.Copy(socket, stream)
	stopBridge()
	<-fromBrowser
}

func sameVNCTarget(a, b authz.VNCTarget) bool {
	return a.Version == b.Version && a.Address == b.Address && a.Port == b.Port &&
		a.SSHGatewayID == b.SSHGatewayID && a.AgentGatewayHost == b.AgentGatewayHost
}

func (s *Server) watchVNCTarget(ctx context.Context, cancel context.CancelFunc, manager *authz.Service, host idgen.ID, target authz.VNCTarget, connection idgen.ID) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checkCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			current, err := manager.VNCTarget(checkCtx, host, connection)
			stop()
			if err != nil || !sameVNCTarget(current, target) {
				cancel()
				return
			}
		}
	}
}
