package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

const monitorFormLimit = 2*auth.MaxAppearanceImageBytes + 256*1024

func monitorNoStore(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
}

func monitorError(c *gin.Context, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		c.Status(http.StatusNotFound)
	case errors.Is(err, inventory.ErrConflict):
		c.JSON(409, gin.H{"code": "setting_changed", "error": "设置已变更，请重新加载"})
	case errors.Is(err, auth.ErrAppearanceTooLarge), errors.As(err, &tooLarge):
		c.JSON(413, gin.H{"error": "图片或请求超过大小限额"})
	case errors.Is(err, auth.ErrAppearanceInvalid), errors.Is(err, inventory.ErrInvalid):
		c.JSON(400, gin.H{"error": "公开监控页设置或参数无效"})
	default:
		assetError(c, err)
	}
}

func (s *Server) registerPublicMonitor(api, authed *gin.RouterGroup) {
	guest := api.Group("/public/monitor", monitorNoStore)
	guest.GET("", s.handlePublicMonitor)
	guest.GET("/nodes/:key", s.handlePublicMonitor)
	guest.GET("/nodes/:key/history", s.handlePublicHistory)
	guest.GET("/wallpaper/:id", s.monitorWallpaper(true))

	admin := authed.Group("/settings/public-monitor", s.requireUserAdmin(), monitorNoStore)
	admin.GET("", func(c *gin.Context) {
		settings, err := s.inventory.MonitorSettings(c.Request.Context(), actorFrom(c))
		if err != nil {
			monitorError(c, err)
			return
		}
		c.JSON(200, settings)
	})
	admin.PUT("", sameOriginMutationWithLimit(monitorFormLimit), s.saveMonitorSettings)
	admin.GET("/wallpaper/:id", s.monitorWallpaper(false))

}

func (s *Server) publicMonitorPage(c *gin.Context, key string) {
	monitorNoStore(c)
	if s.inventory == nil {
		c.Status(http.StatusNotFound)
		return
	}
	if _, ok := s.inventory.PublicMonitorJSON(key); !ok {
		c.String(http.StatusNotFound, "公开监控页不可用")
		return
	}
	if content, ok := s.readConsoleFile("index.html"); ok {
		c.Data(200, "text/html; charset=utf-8", content)
		return
	}
	c.Status(http.StatusNotFound)
}

func (s *Server) handlePublicMonitor(c *gin.Context) {
	data, ok := s.inventory.PublicMonitorJSON(c.Param("key"))
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", data)
}

func (s *Server) handlePublicHistory(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	if _, ok := s.inventory.PublicMonitorJSON(c.Param("key")); !ok {
		c.Status(http.StatusNotFound)
		return
	}
	hours, _ := strconv.Atoi(c.DefaultQuery("hours", "1"))
	switch hours {
	case 1, 6, 24, 168, 720:
	default:
		monitorError(c, inventory.ErrInvalid)
		return
	}
	end := time.Now()
	start := end.Add(-time.Duration(hours) * time.Hour)
	points, err := s.inventory.PublicHistory(ctx, c.Param("key"), start, end)
	if err != nil {
		monitorError(c, err)
		return
	}
	c.JSON(200, gin.H{"start": start, "end": end, "points": points})
}

func (s *Server) monitorWallpaper(public bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind, data, err := s.inventory.MonitorWallpaper(c.Request.Context(), c.Param("id"), public)
		if err != nil {
			monitorError(c, err)
			return
		}
		if !public {
			servePrivateImage(c, c.Param("id"), kind, data)
			return
		}
		// The uncached board selects the current UUID. Replacements get a new URL.
		c.Header("Cache-Control", "private, max-age=86400, immutable")
		c.Header("Cross-Origin-Resource-Policy", "same-origin")
		c.Data(200, kind, data)
	}
}

func (s *Server) saveMonitorSettings(c *gin.Context) {
	select {
	case appearanceUploadSlots <- struct{}{}:
		defer func() { <-appearanceUploadSlots }()
	case <-c.Request.Context().Done():
		return
	}
	if err := c.Request.ParseMultipartForm(monitorFormLimit); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			monitorError(c, err)
		} else {
			monitorError(c, inventory.ErrInvalid)
		}
		return
	}
	form := c.Request.MultipartForm
	defer form.RemoveAll()
	var input inventory.MonitorUpdate
	fields := form.Value["settings"]
	if len(form.Value) != 1 || len(fields) != 1 || len(fields[0]) > 256*1024 || json.Unmarshal([]byte(fields[0]), &input) != nil {
		monitorError(c, inventory.ErrInvalid)
		return
	}
	files := map[string][]byte{}
	for slot, parts := range form.File {
		if (slot != "desktop" && slot != "mobile") || len(parts) != 1 || input.Wallpapers[slot] != "replace" {
			monitorError(c, inventory.ErrInvalid)
			return
		}
		part := parts[0]
		if part.Size > auth.MaxAppearanceImageBytes {
			monitorError(c, auth.ErrAppearanceTooLarge)
			return
		}
		f, err := part.Open()
		if err != nil {
			monitorError(c, err)
			return
		}
		files[slot], err = io.ReadAll(f)
		f.Close()
		if err != nil {
			monitorError(c, err)
			return
		}
	}
	settings, err := s.inventory.SaveMonitorSettings(c.Request.Context(), actorFrom(c), input, files)
	if err != nil {
		monitorError(c, err)
		return
	}
	c.JSON(200, settings)
}
