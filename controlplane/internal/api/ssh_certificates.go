package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
)

func (s *Server) sshCASettings(c *gin.Context) {
	ctx, actor := c.Request.Context(), actorFrom(c)
	if c.Request.Method == http.MethodGet {
		out, err := s.sshGateway.CASettings(ctx, actor)
		if err != nil {
			s.gatewayError(c, err, "ssh_gateway.ca.read")
			return
		}
		c.JSON(http.StatusOK, out)
		return
	}
	rotate := c.Request.Method == http.MethodPost
	action := "ssh_gateway.ca.update"
	if rotate {
		action = "ssh_gateway.ca.rotate"
	}
	var input struct {
		sshgate.CAConfig
		Ticket string `json:"ticket"`
	}
	if !readLimitedJSON(c, &input, true) {
		s.gatewayError(c, sshgate.ErrInvalid, action)
		return
	}
	out, err := s.sshGateway.SaveCA(ctx, actor, cookieValue(c, sessionCookie), input.CAConfig, rotate, input.Ticket)
	if err != nil {
		s.gatewayError(c, err, action)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) sshCertificates(c *gin.Context) {
	var cursor idgen.ID
	if raw, ok := c.GetQueryArray("cursor"); ok {
		n, err := strconv.ParseInt(raw[0], 10, 64)
		if len(raw) != 1 || err != nil || n <= 0 || raw[0] != strconv.FormatInt(n, 10) {
			s.gatewayError(c, sshgate.ErrInvalid, "ssh_gateway.certificate.list")
			return
		}
		cursor = idgen.ID(n)
	}
	page, err := s.sshGateway.Certificates(c.Request.Context(), actorFrom(c), cursor)
	if err != nil {
		s.gatewayError(c, err, "ssh_gateway.certificate.list")
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *Server) revokeSSHCertificate(c *gin.Context) {
	id, ok := resourceID(c, "certificate_id")
	if !ok {
		return
	}
	if err := s.sshGateway.RevokeCertificate(c.Request.Context(), actorFrom(c), id); err != nil {
		s.gatewayError(c, err, "ssh_gateway.certificate.revoke")
		return
	}
	c.Status(http.StatusNoContent)
}
