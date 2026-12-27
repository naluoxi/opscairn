package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

func (s *Server) WithSSHGateway(gateway *sshgate.Service) *Server {
	s.sshGateway = gateway
	return s
}

func (s *Server) registerSSHGatewayRoutes(authed *gin.RouterGroup) {
	group := authed.Group("/ssh-gateway", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if s.sshGateway == nil || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "SSH 接入不可用", "code": "unavailable"})
		}
	})
	group.GET("/settings", s.requireUserAdmin(), s.sshGatewaySettings)
	group.PUT("/settings", s.requireUserAdmin(), sameOriginMutation(), s.sshGatewaySettings)
	group.POST("/rotate-host-key", s.requireUserAdmin(), sameOriginMutation(), s.sshGatewaySettings)
	protection := group.Group("/protection", s.requireUserAdmin())
	protection.GET("", s.sshProtectionSettings)
	protection.PUT("", sameOriginMutation(), s.sshProtectionSettings)
	protection.GET("/bans", s.sshProtectionBans)
	protection.POST("/bans", sameOriginMutation(), s.sshChangeBan)
	group.GET("/remote-listeners/policies", s.requireUserAdmin(), s.sshListenerPolicies)
	group.PUT("/remote-listeners/policies", s.requireUserAdmin(), sameOriginMutation(), s.sshListenerPolicies)
	group.GET("/certificates/settings", s.requireUserAdmin(), s.sshCASettings)
	group.PUT("/certificates/settings", s.requireUserAdmin(), sameOriginMutation(), s.sshCASettings)
	group.POST("/certificates/rotate", s.requireUserAdmin(), sameOriginMutation(), s.sshCASettings)
	group.GET("/certificates", s.sshCertificates)
	group.POST("/certificates/:certificate_id/revoke", sameOriginMutation(), s.revokeSSHCertificate)
	group.GET("/targets", s.sshGatewayTargets)
	group.GET("/sessions", s.sshGatewaySessions)
	group.POST("/sessions/:session_id/disconnect", sameOriginMutation(), s.sshGatewayDisconnect)
	group.GET("/keys", s.listGatewayKeys)
	group.POST("/keys", sameOriginMutation(), s.addGatewayKey)
	group.POST("/keys/:key_id/revoke", sameOriginMutation(), s.revokeGatewayKey)
}

func (s *Server) gatewayError(c *gin.Context, err error, action string) {
	switch {
	case errors.Is(err, auth.ErrStepUpRequired), errors.Is(err, auth.ErrFactor), errors.Is(err, auth.ErrRateLimited):
		s.securityError(c, err, action)
	case errors.Is(err, authz.ErrDenied):
		c.JSON(403, gin.H{"code": "access_denied", "error": "无权使用此 SSH 接入方式"})
	case errors.Is(err, sshgate.ErrInvalid):
		c.JSON(400, gin.H{"code": "invalid_input", "error": "SSH 接入参数无效"})
	case errors.Is(err, sshgate.ErrConflict):
		c.JSON(409, gin.H{"code": "conflict", "error": "SSH 接入配置已变更或公钥重复"})
	default:
		c.JSON(503, gin.H{"code": "unavailable", "error": "SSH 接入服务不可用"})
	}
}

func (s *Server) listGatewayKeys(c *gin.Context) {
	items, err := s.sshGateway.Keys(c.Request.Context(), actorFrom(c))
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.key.list")
		return
	}
	c.JSON(200, gin.H{"items": items})
}

func (s *Server) addGatewayKey(c *gin.Context) {
	var input struct {
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
		Ticket    string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, "ssh_gateway.key.add")
		return
	}
	key, err := s.sshGateway.AddKey(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), input.Name, input.PublicKey, input.Ticket)
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.key.add")
		return
	}
	c.JSON(201, key)
}

func (s *Server) revokeGatewayKey(c *gin.Context) {
	id, ok := resourceID(c, "key_id")
	if !ok {
		return
	}
	var input struct {
		Ticket string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, "ssh_gateway.key.revoke")
		return
	}
	if err := s.sshGateway.RevokeKey(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), id, input.Ticket); err != nil {
		s.gatewayError(c, err, "ssh_gateway.key.revoke")
		return
	}
	c.Status(204)
}
