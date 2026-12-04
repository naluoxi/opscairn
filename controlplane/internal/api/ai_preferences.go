package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerAIPreferenceRoutes(group *gin.RouterGroup) {
	routes := group.Group("/account/ai-preferences", func(c *gin.Context) {
		if s.auth == nil || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "个人偏好需要真实用户认证", "code": "access_denied"})
			return
		}
		c.Header("Cache-Control", "private, no-store")
	})
	routes.GET("", func(c *gin.Context) {
		value, err := s.auth.AIPreferences(c.Request.Context(), actorFrom(c))
		if err != nil {
			preferencesError(c, err)
			return
		}
		c.JSON(http.StatusOK, value)
	})
	routes.PUT("", sameOriginMutation(), func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
		var input struct {
			Mode    *string     `json:"running_input_mode"`
			Version *idgen.Long `json:"version"`
		}
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Mode == nil || input.Version == nil {
			preferencesError(c, auth.ErrPreferencesInvalid)
			return
		}
		value, err := s.auth.PutAIPreferences(c.Request.Context(), actorFrom(c), auth.AIPreferences{
			RunningInputMode: *input.Mode, Version: *input.Version,
		})
		if err != nil {
			preferencesError(c, err)
			return
		}
		c.JSON(http.StatusOK, value)
	})
}
