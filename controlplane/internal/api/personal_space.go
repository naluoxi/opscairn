package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
)

func (s *Server) registerPersonalSpaceRoutes(group *gin.RouterGroup) {
	group.GET("/personal-space", s.handlePersonalSpace)
	group.GET("/personal-space/files", s.handlePersonalFiles)
	group.GET("/personal-space/download", s.handlePersonalDownload)
	group.POST("/personal-space/upload", personalUploadOrigin(), s.handlePersonalUpload)
	group.POST("/personal-space/mkdir", sameOriginMutation(), s.handlePersonalMkdir)
	group.DELETE("/personal-space/files", sameOriginMutation(), s.handlePersonalRemove)
	group.PUT("/personal-space/capacity", sameOriginMutation(), s.handlePersonalCapacity)
	group.DELETE("/personal-space/capacity", sameOriginMutation(), s.handlePersonalCapacityClear)
	admin := group.Group("/users", s.requireUserAdmin())
	admin.GET("/:user_id/personal-space", s.handlePersonalSpace)
	admin.PUT("/:user_id/personal-space/capacity", sameOriginMutation(), s.handlePersonalCapacity)
	admin.DELETE("/:user_id/personal-space/capacity", sameOriginMutation(), s.handlePersonalCapacityClear)
}

func personalUploadOrigin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if origin := c.GetHeader("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, c.Request.Host) {
				c.AbortWithStatusJSON(403, gin.H{"error": "不允许跨来源上传"})
			}
		}
	}
}

func (s *Server) personalReady(c *gin.Context) bool {
	if !s.personalSpace.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "个人空间未启用", "code": "disabled"})
		return false
	}
	return true
}

func personalError(c *gin.Context, err error) {
	status, message, code := personalErrorDetail(err)
	c.JSON(status, gin.H{"error": message, "code": code})
}

func personalErrorDetail(err error) (int, string, string) {
	status, message, code := http.StatusServiceUnavailable, "个人空间暂不可用", "unavailable"
	switch {
	case errors.Is(err, auth.ErrAuditUnavailable):
		message, code = auth.ErrAuditUnavailable.Error(), "audit_unavailable"
	case errors.Is(err, authz.ErrDenied):
		status, message, code = 403, "无权访问个人空间", "denied"
	case errors.Is(err, authz.ErrInvalid), spaceowner.Code(err) == "invalid":
		status, message, code = 400, "路径或容量参数无效", "invalid"
	case errors.Is(err, authz.ErrNotFound), spaceowner.Code(err) == "not_found":
		status, message, code = 404, "文件或用户不存在", "not_found"
	case spaceowner.Code(err) == "exists":
		status, message, code = 409, "同名文件已存在", "exists"
	case spaceowner.Code(err) == "conflict":
		status, message, code = 409, "文件已存在、正在使用，或容量无法调整", "conflict"
	case spaceowner.Code(err) == "no_space":
		status, message, code = 507, "个人空间或存储卷容量不足", "no_space"
	case errors.Is(err, personalspace.ErrDisabled):
		message, code = "个人空间未启用", "disabled"
	}
	return status, message, code
}

func personalTarget(c *gin.Context) (idgen.ID, bool) {
	if c.Param("user_id") != "" {
		return targetUser(c)
	}
	actor := actorFrom(c)
	if actor == nil || actor.ID <= 0 {
		personalError(c, authz.ErrDenied)
		return 0, false
	}
	return actor.ID, true
}

func (s *Server) handlePersonalSpace(c *gin.Context) {
	if !s.personalSpace.Enabled() {
		c.JSON(200, personalspace.View{State: "disabled"})
		return
	}
	target, ok := personalTarget(c)
	if !ok {
		return
	}
	view, err := s.personalSpace.View(c.Request.Context(), actorFrom(c), target)
	if err != nil {
		personalError(c, err)
		return
	}
	c.JSON(200, view)
}

func (s *Server) handlePersonalCapacity(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	target, ok := personalTarget(c)
	if !ok {
		return
	}
	var input struct {
		Capacity string `json:"capacity_bytes"`
	}
	if c.ShouldBindJSON(&input) != nil {
		personalError(c, authz.ErrInvalid)
		return
	}
	capacity, err := strconv.ParseInt(input.Capacity, 10, 64)
	if err != nil || strconv.FormatInt(capacity, 10) != input.Capacity {
		personalError(c, authz.ErrInvalid)
		return
	}
	view, err := s.personalSpace.SetCapacity(c.Request.Context(), actorFrom(c), target, capacity)
	if err != nil {
		personalError(c, err)
		return
	}
	c.JSON(200, view)
}

func (s *Server) handlePersonalCapacityClear(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	target, ok := personalTarget(c)
	if !ok {
		return
	}
	view, err := s.personalSpace.ClearCapacity(c.Request.Context(), actorFrom(c), target)
	if err != nil {
		personalError(c, err)
		return
	}
	c.JSON(200, view)
}

func personalPath(c *gin.Context) string {
	value := c.Query("path")
	if value == "" {
		return "/"
	}
	return value
}

func (s *Server) handlePersonalFiles(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	value := personalPath(c)
	entries, err := s.personalSpace.List(c.Request.Context(), actorFrom(c), value)
	if err != nil {
		personalError(c, err)
		return
	}
	c.JSON(200, gin.H{"path": value, "entries": entries})
}

func (s *Server) personalIntent(c *gin.Context, action, value string) func(error) error {
	actor := actorFrom(c)
	target := strconv.FormatInt(int64(actor.ID), 10)
	operationID := auth.NewAuditOperation("personal_space")
	if err := s.personalSpace.Record(c.Request.Context(), actor, operationID, action+".requested", target, value, "requested"); err != nil {
		personalError(c, err)
		return nil
	}
	return func(operationErr error) error {
		outcome := "succeeded"
		if operationErr != nil {
			outcome = "unknown"
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		defer cancel()
		if err := s.personalSpace.Record(ctx, actor, operationID, action+".result", target, value, outcome); err != nil {
			return err
		}
		return operationErr
	}
}

func (s *Server) personalTransfer(c *gin.Context) func() {
	ctx, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	token, _ := c.Cookie(sessionCookie)
	actor := actorFrom(c)
	body := c.Request.Body
	stopBody := context.AfterFunc(ctx, func() { _ = body.Close() })
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(ctx, 3*time.Second)
				current, err := s.auth.ResolveSession(checkCtx, token)
				valid := err == nil && current.ID == actor.ID
				if valid {
					valid = s.personalSpace.Authorize(checkCtx, current, actor.ID) == nil
				}
				stop()
				if !valid {
					cancel()
					return
				}
			}
		}
	}()
	return func() {
		stopBody()
		cancel()
	}
}

func (s *Server) handlePersonalUpload(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	defer s.personalTransfer(c)()
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(429, gin.H{"error": "文件传输并发已满"})
		return
	}
	value := personalPath(c)
	overwrite := c.Query("overwrite") == "true"
	capacity, err := s.personalSpace.Capacity(c.Request.Context(), actorFrom(c).ID)
	if err != nil {
		personalError(c, err)
		return
	}
	if c.Request.ContentLength > capacity {
		personalError(c, spaceowner.ErrNoSpace)
		return
	}
	// A single upload can use the configured soft allowance, independently of
	// the remote editor's 1 GiB limit. The Owner reserves concurrent web uploads.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, capacity)
	finish := s.personalIntent(c, "upload", value)
	if finish == nil {
		return
	}
	entry, err := s.personalSpace.Upload(c.Request.Context(), actorFrom(c), value, overwrite, c.Request.ContentLength, c.Request.Body)
	err = finish(err)
	if err != nil {
		personalError(c, err)
		return
	}
	c.JSON(200, entry)
}

func (s *Server) handlePersonalDownload(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	defer s.personalTransfer(c)()
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(429, gin.H{"error": "文件传输并发已满"})
		return
	}
	value := personalPath(c)
	finish := s.personalIntent(c, "download", value)
	if finish == nil {
		return
	}
	body, entry, err := s.personalSpace.Download(c.Request.Context(), actorFrom(c), value)
	if err != nil {
		personalError(c, finish(err))
		return
	}
	defer body.Close()
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(value)}))
	c.Header("Content-Length", strconv.FormatInt(int64(entry.Size), 10))
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(200)
	_, err = io.Copy(c.Writer, body)
	_ = finish(err)
}

func (s *Server) handlePersonalMkdir(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if c.ShouldBindJSON(&input) != nil {
		personalError(c, authz.ErrInvalid)
		return
	}
	finish := s.personalIntent(c, "mkdir", input.Path)
	if finish == nil {
		return
	}
	err := s.personalSpace.Mkdir(c.Request.Context(), actorFrom(c), input.Path)
	if err = finish(err); err != nil {
		personalError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handlePersonalRemove(c *gin.Context) {
	if !s.personalReady(c) {
		return
	}
	value := personalPath(c)
	finish := s.personalIntent(c, "remove", value)
	if finish == nil {
		return
	}
	err := s.personalSpace.Remove(c.Request.Context(), actorFrom(c), value)
	if err = finish(err); err != nil {
		personalError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
