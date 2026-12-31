package api

import (
	"context"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func (s *Server) WithSandbox(node *sandboxapi.Service, listen string) *Server {
	s.sandbox = node
	_, port, _ := net.SplitHostPort(listen)
	s.sandboxPort, _ = strconv.Atoi(port)
	return s
}

func (s *Server) enrollSandbox(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var in workspace.Enrollment
	if s.sandbox == nil || s.sandboxPort == 0 || s.authDisabled || c.ShouldBindJSON(&in) != nil {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	identity, err := s.sandbox.Enroll(c.Request.Context(), in)
	if err != nil {
		settingError(c, err)
		return
	}
	c.JSON(http.StatusOK, identity)
}

const workspaceSettingsLimit = 256 << 10

func (s *Server) registerWorkspaceSettings(settings *gin.RouterGroup) {
	group := settings.Group("/ai-workspace", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if err := s.settings.CheckAdmin(c.Request.Context(), actorFrom(c)); err != nil {
			settingError(c, err)
			c.Abort()
			return
		}
		if s.sandbox == nil {
			c.AbortWithStatusJSON(503, gin.H{"code": "settings_unavailable", "error": "AI Workspace 不可用"})
			return
		}
	})
	group.GET("/volumes", s.workspaceInventory(true))
	group.POST("/volumes/:conversation_id", sameOriginMutation(), s.workspaceAction(true))
	group.GET("", func(c *gin.Context) {
		out, err := s.sandbox.Status(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})
	group.PUT("", sameOriginMutationWithLimit(workspaceSettingsLimit), func(c *gin.Context) {
		var in struct {
			workspace.Config
			ConfigRevision idgen.Long `json:"config_revision"`
		}
		if c.ShouldBindJSON(&in) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		out, err := s.sandbox.Configure(c.Request.Context(), actorFrom(c), in.Config, in.ConfigRevision)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})
	group.POST("/revoke", sameOriginMutation(), func(c *gin.Context) {
		var in struct {
			Identity string `json:"identity"`
		}
		if c.ShouldBindJSON(&in) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		if err := s.sandbox.Revoke(c.Request.Context(), actorFrom(c), in.Identity); err != nil {
			settingError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
	group.POST("/registration", sameOriginMutation(), func(c *gin.Context) {
		if s.sandboxPort == 0 {
			c.AbortWithStatusJSON(503, gin.H{"code": "settings_unavailable", "error": "请启用 mTLS 监听"})
			return
		}
		token, expires, err := s.sandbox.Registration(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		var tag string
		if s.installer != nil && s.installer.UsesReleaseScripts() {
			tag = s.installer.Manifest().Version
		}
		c.JSON(http.StatusOK, gin.H{"token": token, "expires_at": expires, "grpc_port": s.sandboxPort,
			"grpc_endpoint": s.sandboxEndpoint, "panel_tag": tag})
	})
}

func (s *Server) PublishWorkspaceFile(ctx context.Context, actor *auth.User, name string, size int64, data io.Reader) error {
	if err := s.AuthorizePersonalFile(ctx, actor); err != nil {
		return err
	}
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		return errTransferBusy
	}
	_, err := s.personalSpace.Upload(ctx, actor, name, false, size, data)
	if err == nil {
		return nil
	}
	_, _, code := personalErrorDetail(err)
	if code == "unavailable" {
		return operation.ErrOutcomeUnknown
	}
	return err
}

func (s *Server) downloadWorkspace(c *gin.Context) {
	chat, ok := resourceID(c, "conversation_id")
	if !ok {
		return
	}
	file, ok := resourceID(c, "file_id")
	if !ok {
		return
	}
	if s.ai.Execution() == nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	token, _ := c.Cookie(sessionCookie)
	meta, data, err := s.ai.Execution().WorkspaceDownload(c.Request.Context(), actorFrom(c), token, chat, file)
	if err != nil {
		aiError(c, err)
		return
	}
	defer data.Close()
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name}))
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.DataFromReader(http.StatusOK, meta.Size, "application/octet-stream", data, nil)
}
