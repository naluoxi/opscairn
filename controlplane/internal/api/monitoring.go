package api

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func (s *Server) registerMonitoringRoutes(group *gin.RouterGroup) {
	group.GET("/hosts/:host_id/metrics", s.handleHistory)
	group.GET("/hosts/:host_id/smart", s.handleSmart)
	group.GET("/hosts/:host_id/smart/devices", s.handleSmartHistoryDevices)
	group.GET("/hosts/:host_id/smart/:device_id/history", s.handleSmartHistory)
	group.GET("/hosts/:host_id/smart/:device_id/temperature", s.handleSmartTemperature)
	group.GET("/hosts/:host_id/smart/:device_id/raw", s.handleSmart)
}

func (s *Server) handleHistory(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	allowed, err := s.authz.CanAccessHost(c.Request.Context(), actorFrom(c), host)
	if err != nil || !allowed {
		c.JSON(403, gin.H{"error": "无权查看此资产监控"})
		return
	}
	end := time.Now()
	start := end.Add(-time.Hour)
	if value := c.Query("start"); value != "" {
		start, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			assetError(c, inventory.ErrInvalid)
			return
		}
	}
	if value := c.Query("end"); value != "" {
		end, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			assetError(c, inventory.ErrInvalid)
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	points, err := s.inventory.History(ctx, host, start, end)
	if err != nil {
		assetError(c, err)
		return
	}
	c.JSON(200, gin.H{"points": points, "start": start, "end": end, "max_retention_hours": 720})
}
