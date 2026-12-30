package api

import (
	"database/sql"
	"fmt"
	"mime"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func (s *Server) registerLibrary(ai *gin.RouterGroup) {
	lib := ai.Group("/library", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("Cross-Origin-Resource-Policy", "same-origin")
		if err := s.ai.LibraryAccess(c.Request.Context(), actorFrom(c), false); err != nil {
			aiError(c, err)
			c.Abort()
		}
	})
	lib.GET("", func(c *gin.Context) {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
		list, err := s.ai.Library.List(c.Request.Context(), actorFrom(c).ID, c.Query("q"), c.Query("source"), page, limit)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, list)
	})
	lib.GET("/settings", func(c *gin.Context) {
		ctx := c.Request.Context()
		if err := s.ai.LibraryAccess(ctx, actorFrom(c), true); err != nil {
			aiError(c, err)
			return
		}
		v, err := s.ai.Library.Limits(ctx)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, v)
	})
	lib.PUT("/settings", sameOriginMutation(), func(c *gin.Context) {
		var in ailibrary.Limits
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, ailibrary.ErrInvalid)
			return
		}
		if err := s.ai.UpdateLibrary(c.Request.Context(), actorFrom(c), nil, &in); err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, in)
	})
	lib.POST("/delete", sameOriginMutation(), func(c *gin.Context) {
		var in struct {
			IDs []idgen.ID `json:"ids"`
		}
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, ailibrary.ErrInvalid)
			return
		}
		if err := s.ai.UpdateLibrary(c.Request.Context(), actorFrom(c), in.IDs, nil); err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, gin.H{"ok": true})
	})
	slot := func(c *gin.Context) {
		select {
		case s.fileSlots <- struct{}{}:
			defer func() { <-s.fileSlots }()
			c.Next()
		default:
			aiError(c, aichat.ErrBusy)
			c.Abort()
		}
	}
	lib.POST("", sameOriginMutationWithLimit(1<<30), slot, s.uploadLibrary)
	lib.GET("/:library_id", slot, s.downloadLibrary)
}

func (s *Server) uploadLibrary(c *gin.Context) {
	ctx, actor := c.Request.Context(), actorFrom(c)
	if c.ContentType() != "application/octet-stream" {
		aiError(c, ailibrary.ErrInvalid)
		return
	}
	token, _ := c.Cookie(sessionCookie)
	f, err := s.ai.Library.SaveUpload(ctx, actor.ID, c.Query("name"), c.Request.Body, c.Request.ContentLength, func(tx *sql.Tx, id idgen.ID) error {
		var valid bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM sessions WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp())", secrets.Hash(token), actor.ID).Scan(&valid); err != nil || !valid {
			return authz.ErrDenied
		}
		return s.auth.AuditEventInTx(ctx, tx, actor.Username, "ai.library.upload", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", ""))
	})
	if err != nil {
		aiError(c, err)
		return
	}
	c.JSON(http.StatusOK, f)
}

func (s *Server) downloadLibrary(c *gin.Context) {
	id, ok := resourceID(c, "library_id")
	if !ok {
		return
	}
	ctx, actor := c.Request.Context(), actorFrom(c)
	f, err := s.ai.Library.Owned(ctx, actor.ID, id)
	if err != nil {
		aiError(c, err)
		return
	}
	r, err := s.ai.Library.Reader(f)
	if err != nil {
		aiError(c, err)
		return
	}
	defer r.Close()
	if err = s.auth.AuditEvent(ctx, actor.Username, "ai.library.download", fmt.Sprint(id), auth.UserAudit(actor.ID, "dispatched", "")); err != nil {
		aiError(c, err)
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	c.DataFromReader(http.StatusOK, f.Size, "application/octet-stream", r, nil)
}
