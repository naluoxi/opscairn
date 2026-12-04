package api

import (
	"context"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func (s *Server) handleSmartHistoryDevices(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	items, err := s.inventory.SmartDevices(ctx, actorFrom(c), host)
	if err != nil {
		assetError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(200, gin.H{"items": items})
}

func (s *Server) handleSmartHistory(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	start, end, ok := smartHistoryRange(c)
	if !ok {
		return
	}
	limit := 200
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			assetError(c, inventory.ErrInvalid)
			return
		}
		limit = n
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	history := s.inventory.SmartHistory
	switch c.Query("family") {
	case "":
	case "full":
		history = s.inventory.SmartFullHistory
	default:
		assetError(c, inventory.ErrInvalid)
		return
	}
	page, err := history(ctx, actorFrom(c), host, c.Param("device_id"), start, end, c.Query("cursor"), limit)
	if err != nil {
		assetError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(200, page)
}

func (s *Server) handleSmartTemperature(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	start, end, ok := smartHistoryRange(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	points, err := s.inventory.SmartTemperature(ctx, actorFrom(c), host, c.Param("device_id"), start, end)
	if err != nil {
		assetError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(200, gin.H{"points": points})
}

func smartHistoryRange(c *gin.Context) (start, end time.Time, ok bool) {
	end = time.Now()
	start = end.Add(-24 * time.Hour)
	for _, param := range []struct {
		key  string
		dest *time.Time
	}{{"start", &start}, {"end", &end}} {
		if raw := c.Query(param.key); raw != "" {
			v, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				assetError(c, inventory.ErrInvalid)
				return start, end, false
			}
			*param.dest = v
		}
	}
	return start, end, true
}
