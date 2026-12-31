package api

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
)

func (s *Server) registerConversationWorkspace(ai *gin.RouterGroup) {
	group := ai.Group("/conversations/:conversation_id/workspace")
	group.GET("", s.workspaceInventory(false))
	group.POST("", sameOriginMutation(), s.workspaceAction(false))
}

func workspaceManagementError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, sandboxapi.ErrOffline):
		c.JSON(503, gin.H{"code": "workspace_unavailable", "error": err.Error()})
	case errors.Is(err, sandboxapi.ErrUnknown):
		c.JSON(503, gin.H{"code": "workspace_outcome_unknown", "error": err.Error()})
	default:
		aiError(c, err)
	}
}

func (s *Server) workspaceInventory(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		var chat idgen.ID
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		defer cancel()
		if !admin {
			var ok bool
			if chat, ok = resourceID(c, "conversation_id"); !ok {
				return
			}
			if err := s.ai.CheckConversation(ctx, actorFrom(c), chat); err != nil {
				aiError(c, err)
				return
			}
		}
		if s.sandbox == nil {
			c.JSON(200, []any{})
			return
		}
		list, err := s.sandbox.Inventory(ctx, actorFrom(c), chat)
		if err != nil {
			workspaceManagementError(c, err)
			return
		}
		c.JSON(200, list)
	}
}

func (s *Server) workspaceAction(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		chat, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		if s.sandbox == nil {
			workspaceManagementError(c, sandboxapi.ErrOffline)
			return
		}
		var in sandboxapi.Management
		if c.ShouldBindJSON(&in) != nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		var export func(context.Context, int64, []byte) error
		var last []byte
		var received int64
		limit := 4 * time.Minute
		if in.Action == "download" {
			limit = time.Hour
			select {
			case s.fileSlots <- struct{}{}:
				defer func() { <-s.fileSlots }()
			default:
				c.JSON(429, gin.H{"code": "workspace_busy", "error": "文件传输繁忙"})
				return
			}
			export = func(ctx context.Context, size int64, data []byte) error {
				if !c.Writer.Written() {
					c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(in.Path)}))
					c.Header("Content-Length", strconv.FormatInt(size, 10))
					c.Header("Content-Type", "application/octet-stream")
					c.Header("X-Content-Type-Options", "nosniff")
					c.Header("Cross-Origin-Resource-Policy", "same-origin")
				}
				received += int64(len(data))
				// Withhold the last block until the Connector confirms completion.
				// A dropped channel must not produce a complete-looking download.
				if received == size {
					last = data
					return nil
				}
				_, err := c.Writer.Write(data)
				return err
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), limit)
		defer cancel()
		res, err := s.sandbox.Manage(ctx, actorFrom(c), chat, admin, in, export)
		if export != nil {
			if err == nil && res.Code == "" {
				_, _ = c.Writer.Write(last)
				return
			}
			if c.Writer.Written() {
				return
			}
			c.Writer.Header().Del("Content-Length")
			c.Writer.Header().Del("Content-Disposition")
			c.Writer.Header().Del("Content-Type")
		}
		if err != nil {
			workspaceManagementError(c, err)
			return
		}
		if res.Code != "" {
			c.JSON(409, gin.H{"code": res.Code, "error": res.Message})
			return
		}
		if len(res.Value) == 0 {
			c.Status(http.StatusNoContent)
			return
		}
		c.Data(200, "application/json", res.Value)
	}
}
