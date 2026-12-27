package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

func (s *Server) sshProtectionSettings(c *gin.Context) {
	ctx, actor := c.Request.Context(), actorFrom(c)
	if c.Request.Method == http.MethodGet {
		cfg, err := s.sshGateway.Protection(ctx, actor)
		if err != nil {
			s.gatewayError(c, err, "ssh_gateway.protection.read")
			return
		}
		c.JSON(http.StatusOK, cfg)
		return
	}
	const action = "ssh_gateway.protection.update"
	var input struct {
		sshgate.ProtectionConfig
		Ticket string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	cfg, err := s.sshGateway.SaveProtection(ctx, actor, cookieValue(c, sessionCookie), input.ProtectionConfig, input.Ticket)
	if err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.JSON(http.StatusOK, cfg)
}

func (s *Server) sshProtectionBans(c *gin.Context) {
	const action = "ssh_gateway.protection.read"
	history := c.DefaultQuery("history", "false")
	page, pageErr := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, sizeErr := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if history != "true" && history != "false" || pageErr != nil || sizeErr != nil {
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	out, err := s.sshGateway.ProtectionBans(c.Request.Context(), actorFrom(c), history == "true", page, size)
	if err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) sshChangeBan(c *gin.Context) {
	var input struct {
		IP        string `json:"ip"`
		Minutes   *int   `json:"minutes"`
		Reason    string `json:"reason"`
		ReleaseID string `json:"release_id"`
		Ticket    string `json:"ticket"`
	}
	action := "ssh_gateway.ban.create"
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	change := sshgate.BanChange{IP: input.IP, Reason: input.Reason, ReleaseID: input.ReleaseID}
	switch {
	case input.ReleaseID != "" && input.Minutes == nil:
		action = "ssh_gateway.ban.release"
	case input.ReleaseID == "" && input.Minutes != nil:
		// Zero means permanent, so a missing duration must never default to zero.
		change.Minutes = *input.Minutes
	default:
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	if err := s.sshGateway.ChangeBan(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), change, input.Ticket); err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.Status(http.StatusNoContent)
}
