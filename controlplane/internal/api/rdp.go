package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/guacamole"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
)

func rdpPasswordAAD(host idgen.ID, t authz.RDPTarget) string {
	value, _ := json.Marshal([]any{host, t.Address, t.Port, t.Username, t.Domain})
	sum := sha256.Sum256(value)
	return "rdp:" + hex.EncodeToString(sum[:])
}

func (s *Server) handleRDPConfig(c *gin.Context) {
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
		var target authz.RDPTarget
		target, err = manager.RDPTarget(c.Request.Context(), host, connection)
		if errors.Is(err, authz.ErrNotFound) && c.Param("connection_id") == "" {
			err = nil
		}
		if err == nil {
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusOK, target)
			return
		}
	case http.MethodDelete:
		err = manager.SetRDPTarget(c.Request.Context(), actorFrom(c), host, nil, nil, connection)
	case http.MethodPut, http.MethodPost:
		var input struct {
			Name              string   `json:"name"`
			Address           string   `json:"address"`
			Port              int      `json:"port"`
			Username          string   `json:"username"`
			Domain            string   `json:"domain"`
			CertificateSHA256 string   `json:"certificate_sha256"`
			SSHGatewayID      idgen.ID `json:"ssh_connection_id"`
			AgentGatewayHost  idgen.ID `json:"agent_host_id"`
			Password          *string  `json:"password"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 8192))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			userError(c, authz.ErrInvalid)
			return
		}
		target := authz.RDPTarget{RequireExisting: c.Request.Method == http.MethodPut && c.Param("connection_id") != "", Name: input.Name, Address: input.Address, Port: input.Port, Username: input.Username, Domain: input.Domain,
			CertificateSHA256: input.CertificateSHA256, SSHGatewayID: input.SSHGatewayID, AgentGatewayHost: input.AgentGatewayHost}
		if err := authz.NormalizeRDPTarget(&target); err != nil {
			userError(c, err)
			return
		}
		if input.CertificateSHA256 != "" {
			previous, err := manager.RDPTarget(c.Request.Context(), host, connection)
			if err != nil || (input.CertificateSHA256 != "" && previous.CertificateSHA256 != target.CertificateSHA256) {
				userError(c, authz.ErrInvalid)
				return
			}
		}
		var encrypted []byte
		if input.Password != nil {
			if len(*input.Password) < 1 || len(*input.Password) > 1024 || !utf8.ValidString(*input.Password) || strings.ContainsRune(*input.Password, 0) {
				userError(c, authz.ErrInvalid)
				return
			}
			if s.vncVault == nil {
				userError(c, credential.ErrUnavailable)
				return
			}
			plain := []byte(*input.Password)
			encrypted = s.vncVault.Seal(rdpPasswordAAD(connection, target), plain)
			clear(plain)
			input.Password = nil
		}
		err = manager.SetRDPTarget(c.Request.Context(), actorFrom(c), host, &target, encrypted, connection)
	}
	if err != nil {
		userError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleRDPAccess(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	connection, ok := desktopRouteID(c, host)
	if !ok {
		return
	}
	manager, realAuth := s.authz.(*authz.Service)
	if !realAuth {
		c.Status(http.StatusForbidden)
		return
	}
	allowed, err := manager.CanUseDesktop(c.Request.Context(), actorFrom(c), host, connection, authz.RDPDesktop)
	if err != nil || !allowed || s.authDisabled {
		c.JSON(http.StatusForbidden, gin.H{"error": "没有该桌面的连接权限"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"available": s.guacdAddress != "", "personal_space_available": s.personalSpace.Enabled()})
}

func rdpSpaceOption(raw string) (bool, error) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) > 1 {
		return false, authz.ErrInvalid
	}
	if len(values) == 0 {
		return true, nil
	}
	space, ok := values["space"]
	if !ok || len(space) != 1 || (space[0] != "0" && space[0] != "1") {
		return false, authz.ErrInvalid
	}
	return space[0] == "1", nil
}

func bridgePair(ctx context.Context, a, b net.Conn) {
	closeAll := func() { a.Close(); b.Close() }
	stop := context.AfterFunc(ctx, closeAll)
	defer stop()
	defer closeAll()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(a, b); closeAll(); close(done) }()
	_, _ = io.Copy(b, a)
	closeAll()
	<-done
}

// forwardRDP relays one guacd connection to the already authorized target.
func forwardRDP(ctx context.Context, upstream net.Conn) (int, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return 0, err
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	go func() {
		defer stop()
		peer, err := listener.AcceptTCP()
		listener.Close()
		if err == nil {
			bridgePair(ctx, upstream, peer)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func (s *Server) handleRDPWS(c *gin.Context) {
	actor := actorFrom(c)
	manager, real := s.authz.(*authz.Service)
	if !real || s.authDisabled || actor == nil || actor.ID <= 0 {
		c.JSON(http.StatusForbidden, gin.H{"error": "RDP 需要登录认证"})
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
	shareSpace, err := rdpSpaceOption(c.Request.URL.RawQuery)
	if err != nil {
		userError(c, err)
		return
	}
	id := uuid.NewString()
	detail := auth.AuditDetail{ActorID: actor.ID, ActorType: "user", HostID: host, ConnectionID: connection, ResourceType: "asset", SessionID: id}
	audit := func(action, outcome, reason string) error {
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		event := detail
		event.Outcome, event.ReasonCode = outcome, reason
		return s.auth.AuditEvent(ctx, actor.Username, action, fmt.Sprint(host), event)
	}
	allowed, err := manager.CanUseDesktop(c.Request.Context(), actor, host, connection, authz.RDPDesktop)
	if err != nil || !allowed {
		if audit("rdp.open", "denied", "access_denied") != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "无法记录连接审计"})
			return
		}
		c.JSON(http.StatusForbidden, gin.H{"error": "没有该桌面的连接权限"})
		return
	}
	if s.guacdAddress == "" || s.gateway == nil || s.vncVault == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "RDP 服务未就绪"})
		return
	}
	select {
	case s.rdpSlots <- struct{}{}:
		defer func() { <-s.rdpSlots }()
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "RDP 会话已满"})
		return
	}
	ws, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{Subprotocols: []string{"guacamole"}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(512 << 10)
	lifetime, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	defer cancel()
	socket := websocket.NetConn(lifetime, ws, websocket.MessageText)
	defer socket.Close()
	var writeMu sync.Mutex
	writeBrowser := func(in guacamole.Instruction) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return guacamole.Write(socket, in...)
	}
	incoming := make(chan guacamole.Instruction, 4)
	go func() {
		defer cancel()
		reader := guacamole.NewReader(socket)
		var filter guacamole.ClientFilter
		for {
			in, err := reader.Read()
			if err != nil || filter.Validate(in) != nil {
				return
			}
			if in[0] == "" {
				if writeBrowser(in) != nil {
					return
				}
				continue
			}
			select {
			case incoming <- in:
			case <-lifetime.Done():
				return
			}
		}
	}()
	var target authz.RDPTarget
	var guac net.Conn
	var reader *guacamole.Reader
	var firstFrame []guacamole.Instruction
	spaceUnavailable := shareSpace && !s.personalSpace.Enabled()
	if spaceUnavailable {
		shareSpace = false
	}
	requested, opened := false, false
	defer func() {
		cancel()
		ws.CloseNow()
		if opened {
			if audit("rdp.close", "succeeded", "") != nil {
				log.Printf("[rdp] close audit failed session=%s", id)
			}
		}
	}()
	token, _ := c.Cookie(sessionCookie)
	startCtx, startCancel := context.WithTimeout(lifetime, 35*time.Second)
	defer startCancel()
	session, release, err := manager.BeginDesktopSession(lifetime, actor, host, connection, authz.RDPDesktop, token, func(_ context.Context) error {
		ctx := startCtx
		target, err = manager.RDPTarget(ctx, host, connection)
		if err != nil {
			return err
		}
		detail.HostName, detail.ResourceName = target.HostName, target.HostName
		detail.ConnectionName = target.Name
		detail.ResourceContext = fmt.Sprintf("RDP · %s:%d", target.Address, target.Port)
		if err := audit("rdp.open.requested", "requested", ""); err != nil {
			return err
		}
		requested = true
		observed, err := s.probeRDPCertificate(ctx, actor, host, target)
		if err != nil {
			return err
		}
		target, err = manager.TrustRDPCertificate(ctx, actor, host, target, observed, nil)
		if err != nil {
			if errors.Is(err, servertrust.ErrReview) {
				return guacamole.ErrCertificate
			}
			return err
		}
		var drivePath string
		if shareSpace {
			drivePath, err = s.personalSpace.DesktopPath(ctx, actor)
			if errors.Is(err, spaceowner.ErrStorageUnavailable) {
				shareSpace, spaceUnavailable = false, true
			} else if err != nil {
				return err
			}
		}
		upstream, err := s.gateway.Dial(lifetime, actor, "rdp", connection, target.Address, target.Port)
		if err != nil {
			return err
		}
		context.AfterFunc(lifetime, func() { upstream.Close() })
		port, err := forwardRDP(lifetime, upstream)
		if err != nil {
			return err
		}
		guac, err = (&net.Dialer{}).DialContext(ctx, "tcp4", s.guacdAddress)
		if err != nil {
			return err
		}
		context.AfterFunc(lifetime, func() { guac.Close() })
		deadline, _ := ctx.Deadline()
		_ = guac.SetDeadline(deadline)
		plain, err := s.vncVault.Open(rdpPasswordAAD(connection, target), target.Password)
		if err != nil {
			return err
		}
		pin := make([]string, 0, 32)
		for i := 0; i < len(target.CertificateSHA256); i += 2 {
			pin = append(pin, target.CertificateSHA256[i:i+2])
		}
		params := map[string]string{"hostname": "127.0.0.1", "port": fmt.Sprint(port), "username": target.Username,
			"domain": target.Domain, "password": string(plain), "security": "nla", "ignore-cert": "false", "cert-tofu": "false",
			"cert-fingerprints": "sha256:" + strings.Join(pin, ":"), "disable-audio": "true", "enable-printing": "false",
			"disable-download": "true", "disable-upload": "true", "enable-drive": fmt.Sprint(shareSpace),
			"client-name": "OpsCairn", "server-layout": "en-us-qwerty", "resize-method": "display-update", "color-depth": "24"}
		if shareSpace {
			params["drive-name"], params["drive-path"] = "OpsCairn", drivePath
		}
		reader, err = guacamole.Handshake(guac, params)
		delete(params, "password")
		clear(plain)
		if err != nil {
			return err
		}
		firstFrame, err = guacamole.AwaitDisplay(reader)
		if err != nil {
			return err
		}
		current, err := manager.RDPTarget(ctx, host, connection)
		if err != nil || current.Version != target.Version {
			return authz.ErrDenied
		}
		currentUser, err := s.auth.ResolveSession(ctx, token)
		if err != nil || currentUser == nil || currentUser.ID != actor.ID {
			return authz.ErrDenied
		}
		allowed, err := manager.CanUseDesktop(ctx, actor, host, connection, authz.RDPDesktop)
		if err != nil || !allowed {
			return authz.ErrDenied
		}
		_ = guac.SetDeadline(time.Time{})
		reason := ""
		if spaceUnavailable {
			reason = "personal_space_unavailable"
		}
		if err := audit("rdp.open", "succeeded", reason); err != nil {
			return err
		}
		opened = true
		return nil
	})
	if err != nil {
		reason, message := guacamole.ErrorCode(err), guacamole.UserMessage(err)
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			reason, message = "agent_updating", "agent_updating"
		}
		if requested {
			if audit("rdp.open", "failed", reason) != nil {
				log.Printf("[rdp] open audit failed session=%s", id)
			}
		}
		if errors.Is(err, guacamole.ErrCertificate) {
			_ = writeBrowser(guacamole.Instruction{"opscairn-certificate-changed"})
		}
		_ = writeBrowser(guacamole.Instruction{"error", message, "519"})
		return
	}
	defer release()
	_ = writeBrowser(guacamole.Instruction{"", id})
	spaceStatus := "ready"
	if spaceUnavailable || !shareSpace {
		spaceStatus = "unavailable"
	}
	if writeBrowser(guacamole.Instruction{"opscairn-space-status", spaceStatus}) != nil {
		return
	}
	for _, in := range firstFrame {
		if writeBrowser(in) != nil {
			return
		}
	}
	go watchRDPSession(session, cancel, manager, host, target.Version, connection)
	go func() {
		defer cancel()
		for {
			select {
			case in := <-incoming:
				if guacamole.Write(guac, in...) != nil || in[0] == "disconnect" {
					return
				}
			case <-session.Done():
				return
			}
		}
	}()
	for {
		in, err := reader.Read()
		if err != nil || writeBrowser(in) != nil {
			return
		}
	}
}

func watchRDPSession(ctx context.Context, cancel context.CancelFunc, manager *authz.Service, host idgen.ID, version string, connection ...idgen.ID) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, stop := context.WithTimeout(ctx, 5*time.Second)
			target, err := manager.RDPTarget(check, host, connection...)
			stop()
			if err != nil || target.Version != version {
				return
			}
		}
	}
}
