package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func (s *Server) WithSettings(settings *systemsettings.Service) *Server {
	s.settings = settings
	return s
}

func settingError(c *gin.Context, err error) {
	status, message, code := 500, "系统设置操作失败", "internal_error"
	switch {
	case errors.Is(err, authz.ErrDenied):
		status, message, code = 403, "无权访问", "access_denied"
	case errors.Is(err, outboundproxy.ErrInvalid), errors.Is(err, jdbcworker.ErrRepository):
		status, message, code = 400, err.Error(), "invalid_setting"
	case errors.Is(err, credential.ErrUnavailable):
		status, message, code = 503, err.Error(), "credentials_unavailable"
	case errors.Is(err, systemsettings.ErrInvalid):
		status, message, code = 400, "系统设置无效", "invalid_setting"
	case errors.Is(err, systemsettings.ErrConflict):
		status, message, code = 409, systemsettings.ErrConflict.Error(), "setting_changed"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}

func (s *Server) registerSettingRoutes(group *gin.RouterGroup) {
	settings := group.Group("/settings", func(c *gin.Context) {
		if s.settings == nil || s.authDisabled {
			c.AbortWithStatusJSON(503, gin.H{"error": "系统设置服务未启用", "code": "settings_unavailable"})
			return
		}
		c.Header("Cache-Control", "private, no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	})
	settings.GET("/jdbc-download", func(c *gin.Context) {
		item, err := s.settings.JDBCDownload(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.PUT("/jdbc-download", sameOriginMutation(), func(c *gin.Context) {
		var in systemsettings.JDBCDownloadInput
		if c.ShouldBindJSON(&in) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.SaveJDBCDownload(c.Request.Context(), actorFrom(c), in)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.GET("/github-download", func(c *gin.Context) {
		item, err := s.settings.GitHubDownload(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.PUT("/github-download", sameOriginMutation(), func(c *gin.Context) {
		var in systemsettings.GitHubDownloadInput
		if c.ShouldBindJSON(&in) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.SaveGitHubDownload(c.Request.Context(), actorFrom(c), in)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.GET("/icon-service", func(c *gin.Context) {
		item, err := s.settings.IconService(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.PUT("/icon-service", sameOriginMutation(), func(c *gin.Context) {
		var input systemsettings.IconServiceInput
		if c.ShouldBindJSON(&input) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.SaveIconService(c.Request.Context(), actorFrom(c), input)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.GET("/web-search", func(c *gin.Context) {
		item, err := s.settings.WebSearch(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.PUT("/web-search", sameOriginMutation(), func(c *gin.Context) {
		var input systemsettings.WebSearchInput
		if c.ShouldBindJSON(&input) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.SaveWebSearch(c.Request.Context(), actorFrom(c), input)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
	settings.GET("/memory-embeddings", func(c *gin.Context) {
		item, err := s.settings.MemoryEmbedding(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(http.StatusOK, item)
	})
	settings.PUT("/memory-embeddings", sameOriginMutation(), func(c *gin.Context) {
		var input systemsettings.MemoryEmbeddingInput
		if c.ShouldBindJSON(&input) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.SaveMemoryEmbedding(c.Request.Context(), actorFrom(c), input)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(http.StatusOK, item)
	})
	settings.POST("/memory-embeddings/test", sameOriginMutation(), func(c *gin.Context) {
		var input systemsettings.MemoryEmbeddingInput
		if c.ShouldBindJSON(&input) != nil {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		ctx := c.Request.Context()
		cfg, err := s.settings.MemoryEmbeddingProbe(ctx, actorFrom(c), input)
		if err != nil {
			settingError(c, err)
			return
		}
		defer clear(cfg.APIKey)
		if err := memory.TestEmbedding(ctx, cfg); err != nil {
			if errors.Is(err, outboundproxy.ErrRoute) {
				c.JSON(http.StatusBadGateway, gin.H{"error": outboundproxy.ErrRoute.Error(), "code": "embedding_proxy_failed"})
			} else {
				c.JSON(http.StatusBadGateway, gin.H{"error": "嵌入连接测试失败，请检查地址、模型、维数和密钥", "code": "embedding_test_failed"})
			}
			return
		}
		c.Status(http.StatusNoContent)
	})
	settings.GET("/sql-editor", func(c *gin.Context) {
		config, err := s.settings.SQLEditor(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, config)
	})
	settings.GET("/watermark", func(c *gin.Context) {
		config, err := s.settings.Watermark(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, config)
	})
	settings.GET("", func(c *gin.Context) {
		items, err := s.settings.List(c.Request.Context(), actorFrom(c))
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, items)
	})
	settings.PUT("/:key", sameOriginMutation(), func(c *gin.Context) {
		var in struct {
			Value   json.RawMessage `json:"value"`
			Version idgen.Long      `json:"version"`
		}
		if c.ShouldBindJSON(&in) != nil || len(in.Value) == 0 {
			settingError(c, systemsettings.ErrInvalid)
			return
		}
		item, err := s.settings.Put(c.Request.Context(), actorFrom(c), c.Param("key"), in.Value, in.Version)
		if err != nil {
			settingError(c, err)
			return
		}
		c.JSON(200, item)
	})
}
