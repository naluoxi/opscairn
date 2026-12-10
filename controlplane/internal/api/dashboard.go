package api

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
)

func (s *Server) registerDashboardRoutes(group *gin.RouterGroup) {
	group.GET("/dashboard/traffic", s.handleDashboardTraffic)
	group.GET("/dashboard/storage", s.handleDashboardStorage)
}

func (s *Server) dashboardHostIDs(ctx context.Context, actor *auth.User) ([]idgen.ID, error) {
	if manager, ok := s.authz.(*authz.Service); ok {
		return manager.VisibleHostIDs(ctx, actor)
	}
	// Preserve the Authorizer contract in development and isolated adapters.
	hosts, err := s.inventory.ListHosts(ctx, s.onlineThreshold)
	if err != nil {
		return nil, err
	}
	var visible []idgen.ID
	for _, host := range hosts {
		allowed, err := s.authz.CanAccessHost(ctx, actor, host.HostID)
		if err != nil {
			return nil, err
		}
		if allowed {
			visible = append(visible, host.HostID)
		}
	}
	return visible, nil
}

func (s *Server) handleDashboardTraffic(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	visible, err := s.dashboardHostIDs(ctx, actorFrom(c))
	if err == nil {
		result, readErr := s.inventory.DashboardTraffic(ctx, visible, time.Now())
		if readErr == nil {
			c.JSON(http.StatusOK, result)
			return
		}
		err = readErr
	}
	log.Printf("[dashboard] traffic history unavailable: %v", err)
	c.JSON(http.StatusServiceUnavailable, gin.H{"code": "dashboard_traffic_unavailable"})
}

type dashboardStorage struct {
	PersonalSpace dashboardPersonalUsage  `json:"personal_space"`
	Database      *dashboardDatabaseUsage `json:"database,omitempty"`
}

type dashboardPersonalUsage struct {
	State string `json:"state"`
	*personalspace.Usage
}

type dashboardDatabaseUsage struct {
	UsedBytes *idgen.Long `json:"used_bytes,omitempty"`
}

func (s *Server) handleDashboardStorage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	actor := actorFrom(c)
	var result dashboardStorage

	// Check current grants in the Panel, independently of client presentation.
	if manager, ok := s.authz.(*authz.Service); ok && !s.authDisabled {
		admin, err := manager.IsAdmin(ctx, actor)
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "dashboard_storage_unavailable"})
			return
		}
		if admin {
			result.Database = &dashboardDatabaseUsage{}
			if size, err := s.inventory.PanelDatabaseBytes(ctx); err == nil {
				result.Database.UsedBytes = &size
			} else {
				log.Printf("[dashboard] database size unavailable: %v", err)
			}
		}
	}

	result.PersonalSpace.State = "disabled"
	if s.personalSpace.Enabled() {
		usage, err := s.personalSpace.OwnUsage(ctx, actor)
		if err == nil {
			result.PersonalSpace.State = "ready"
			result.PersonalSpace.Usage = &usage
		} else {
			result.PersonalSpace.State = "unavailable"
		}
	}
	c.JSON(http.StatusOK, result)
}
