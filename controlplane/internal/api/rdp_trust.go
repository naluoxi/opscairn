package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/guacamole"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
)

func (s *Server) probeRDPCertificate(ctx context.Context, actor *auth.User, host idgen.ID, target authz.RDPTarget) (string, error) {
	if s.gateway == nil {
		return "", guacamole.ErrConnection
	}
	conn, err := s.gateway.Dial(ctx, actor, "rdp", target.ID, target.Address, target.Port)
	if err != nil {
		return "", err
	}
	return guacamole.ProbeCertificate(ctx, conn)
}

func rdpReviewBinding(actor *auth.User, host idgen.ID) string {
	return fmt.Sprintf("rdp:%d:%d", actor.ID, host)
}

func (s *Server) handleRDPCertificateReview(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	connection, ok := desktopRouteID(c, host)
	if !ok {
		return
	}
	actor, ctx := actorFrom(c), c.Request.Context()
	manager := s.accessManager()
	admin, err := manager.IsAdmin(ctx, actor)
	if err != nil || !admin {
		userError(c, authz.ErrDenied)
		return
	}
	target, err := manager.RDPTarget(ctx, host, connection)
	if err != nil {
		userError(c, err)
		return
	}
	route, err := manager.RDPTrustRoute(ctx, host, target.Version, connection)
	if err != nil {
		userError(c, err)
		return
	}
	observed, err := s.probeRDPCertificate(ctx, actor, host, target)
	if err != nil {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			writeAgentUpdating(c)
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": "无法核对 RDP 服务器证书"})
		return
	}
	review, err := servertrust.Seal(s.vncVault, rdpReviewBinding(actor, connection), servertrust.Review{
		Address: target.Address, Port: target.Port, Previous: target.CertificateSHA256, Observed: observed, Revision: target.Version, Route: route,
	})
	if err != nil {
		userError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, review)
}

func (s *Server) handleRDPCertificateConfirm(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	connection, ok := desktopRouteID(c, host)
	if !ok {
		return
	}
	actor, ctx := actorFrom(c), c.Request.Context()
	manager := s.accessManager()
	admin, err := manager.IsAdmin(ctx, actor)
	if err != nil || !admin {
		userError(c, authz.ErrDenied)
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	if c.ShouldBindJSON(&input) != nil {
		userError(c, authz.ErrInvalid)
		return
	}
	review, err := servertrust.Open(s.vncVault, rdpReviewBinding(actor, connection), input.Token)
	if err != nil {
		s.rejectRDPCertificate(c, host, err)
		return
	}
	target, err := manager.RDPTarget(ctx, host, connection)
	if err == nil {
		var observed string
		observed, err = s.probeRDPCertificate(ctx, actor, host, target)
		if err == nil {
			_, err = manager.TrustRDPCertificate(ctx, actor, host, target, observed, &review)
		}
	}
	if err != nil {
		s.rejectRDPCertificate(c, host, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) rejectRDPCertificate(c *gin.Context, host idgen.ID, cause error) {
	actor := actorFrom(c)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	detail := auth.AuditDetail{ActorID: actor.ID, ActorType: "user", HostID: host, ResourceType: "asset", Outcome: "failed", ReasonCode: "conflict"}
	if errors.Is(cause, agentapi.ErrAgentUpdating) {
		detail.ReasonCode = "agent_updating"
	} else if errors.Is(cause, servertrust.ErrOutcomeUnknown) {
		detail.Outcome, detail.ReasonCode = "unknown", "storage_error"
	}
	if err := s.auth.AuditEvent(ctx, actor.Username, "rdp.certificate.update", fmt.Sprint(host), detail); err != nil {
		userError(c, auth.ErrAuditUnavailable)
		return
	}
	if errors.Is(cause, servertrust.ErrOutcomeUnknown) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": servertrust.ErrOutcomeUnknown.Error(), "code": "outcome_unknown"})
		return
	}
	if errors.Is(cause, agentapi.ErrAgentUpdating) {
		writeAgentUpdating(c)
		return
	}
	c.JSON(http.StatusConflict, gin.H{"error": "服务器身份已变化或核对已失效，请重新核对"})
}
