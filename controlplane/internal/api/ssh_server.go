package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

func (s *Server) sshGatewaySettings(c *gin.Context) {
	ctx, actor := c.Request.Context(), actorFrom(c)
	if c.Request.Method == http.MethodGet {
		out, err := s.sshGateway.Settings(ctx, actor)
		if err != nil {
			s.gatewayError(c, err, "ssh_gateway.server.read")
			return
		}
		c.JSON(200, out)
		return
	}
	rotate := c.Request.Method == http.MethodPost
	var input struct {
		sshgate.Config
		Ticket string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, "ssh_gateway.server.update")
		return
	}
	action := "ssh_gateway.server.update"
	if rotate {
		action = "ssh_gateway.host_key.rotate"
	}
	out, err := s.sshGateway.Save(ctx, actor, cookieValue(c, sessionCookie), input.Config, rotate, input.Ticket)
	if err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.JSON(200, out)
}

func (s *Server) sshGatewayTargets(c *gin.Context) {
	var host int64
	if name, ok := c.GetQuery("host_id"); ok {
		var err error
		host, err = strconv.ParseInt(name, 10, 64)
		if err != nil || host <= 0 {
			s.gatewayError(c, sshgate.ErrInvalid, "ssh_gateway.targets")
			return
		}
	}
	ctx, actor := c.Request.Context(), actorFrom(c)
	items, err := s.sshGateway.Targets(ctx, actor, idgen.ID(host))
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.targets")
		return
	}
	endpoint, err := s.sshGateway.Endpoint(ctx, actor)
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.targets")
		return
	}
	c.JSON(200, struct {
		sshgate.Endpoint
		Items []sshgate.Target `json:"items"`
	}{endpoint, items})
}

func (s *Server) sshGatewaySessions(c *gin.Context) {
	items, err := s.sshGateway.Sessions(c.Request.Context(), actorFrom(c), c.Query("all") == "true")
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.sessions")
		return
	}
	c.JSON(200, gin.H{"items": items})
}

func (s *Server) sshGatewayDisconnect(c *gin.Context) {
	if err := s.sshGateway.Disconnect(c.Request.Context(), actorFrom(c), c.Param("session_id")); err != nil {
		s.gatewayError(c, err, "ssh_gateway.disconnect")
		return
	}
	c.Status(204)
}

func (s *Server) sshListenerPolicies(c *gin.Context) {
	ctx, actor := c.Request.Context(), actorFrom(c)
	const action = "ssh_gateway.listen.policy"
	if c.Request.Method == http.MethodGet {
		items, err := s.sshGateway.ListenerPolicies(ctx, actor)
		if err != nil {
			s.gatewayError(c, err, action)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
		return
	}
	var input struct {
		sshgate.PolicyChange
		Ticket string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	if err := s.sshGateway.SaveListenerPolicy(ctx, actor, cookieValue(c, sessionCookie), input.PolicyChange, input.Ticket); err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.Status(http.StatusNoContent)
}
