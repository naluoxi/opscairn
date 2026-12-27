package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func preferencesError(c *gin.Context, err error) {
	status, message, code := http.StatusServiceUnavailable, "请刷新查看个人偏好设置", "preferences_unavailable"
	switch {
	case errors.Is(err, auth.ErrPreferencesDenied):
		status, message, code = http.StatusForbidden, "无权访问个人偏好", "access_denied"
	case errors.Is(err, auth.ErrPreferencesInvalid):
		status, message, code = http.StatusBadRequest, "个人偏好无效", "invalid_preferences"
	case errors.Is(err, auth.ErrPreferencesConflict):
		status, message, code = http.StatusConflict, auth.ErrPreferencesConflict.Error(), "preferences_changed"
	case errors.Is(err, auth.ErrAuditUnavailable):
		message, code = auth.ErrAuditUnavailable.Error(), "audit_unavailable"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}

func (s *Server) registerPreferenceRoutes(group *gin.RouterGroup) {
	preferences := group.Group("/account/preferences", func(c *gin.Context) {
		if s.auth == nil || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "个人偏好需要登录认证", "code": "access_denied"})
			return
		}
		c.Header("Cache-Control", "private, no-store")
	})
	preferences.GET("", func(c *gin.Context) {
		value, err := s.auth.Preferences(c.Request.Context(), actorFrom(c))
		if err != nil {
			preferencesError(c, err)
			return
		}
		c.JSON(http.StatusOK, value)
	})
	preferences.PUT("/asset-order/:kind", sameOriginMutation(), s.putAssetOrder)
	preferences.PUT("/locale", sameOriginMutation(), func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
		var input struct {
			Locale      string   `json:"locale"`
			AccountID   idgen.ID `json:"account_id"`
			OnlyIfUnset bool     `json:"only_if_unset"`
		}
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			preferencesError(c, auth.ErrPreferencesInvalid)
			return
		}
		locale, err := s.auth.SetLocale(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), input.AccountID, input.Locale, input.OnlyIfUnset)
		if err != nil {
			preferencesError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"locale": locale})
	})
	preferences.PUT("", sameOriginMutation(), func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
		var input struct {
			TerminalFontFamily *string     `json:"terminal_font_family"`
			TerminalFontSize   *int        `json:"terminal_font_size"`
			Version            *idgen.Long `json:"version"`
		}
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&input)
		if err == nil {
			var extra any
			if decoder.Decode(&extra) != io.EOF {
				err = auth.ErrPreferencesInvalid
			}
		}
		if err != nil || input.TerminalFontFamily == nil || input.TerminalFontSize == nil || input.Version == nil {
			preferencesError(c, auth.ErrPreferencesInvalid)
			return
		}
		value, err := s.auth.PutPreferences(c.Request.Context(), actorFrom(c), auth.Preferences{
			TerminalFontFamily: *input.TerminalFontFamily,
			TerminalFontSize:   *input.TerminalFontSize,
			Version:            *input.Version,
		})
		if err != nil {
			preferencesError(c, err)
			return
		}
		c.JSON(http.StatusOK, value)
	})
}
