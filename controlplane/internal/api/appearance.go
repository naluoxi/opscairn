package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var appearanceUploadSlots = make(chan struct{}, 2)

func (s *Server) appearanceError(c *gin.Context, err error) {
	status, message, code := 503, "外观保存结果未确认，请刷新后核实", "appearance_unavailable"
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		clearSessionCookie(c, s.cookieSecure)
		status, message, code = 401, "会话无效或已过期", "session_invalid"
	case errors.Is(err, auth.ErrPreferencesDenied):
		status, message, code = 403, "无权访问个人外观", "access_denied"
	case errors.Is(err, auth.ErrAppearanceNotFound):
		status, message, code = 404, "外观图片不存在", "appearance_media_not_found"
	case errors.Is(err, auth.ErrAppearanceTooLarge), errors.As(err, &tooLarge):
		status, message, code = 413, "图片超过大小或分辨率限额", "appearance_too_large"
	case errors.Is(err, auth.ErrAppearanceInvalid):
		status, message, code = 400, "外观设置或图片无效", "invalid_appearance"
	case errors.Is(err, auth.ErrPreferencesConflict):
		status, message, code = 409, "外观已变更，请重新加载", "appearance_changed"
	case errors.Is(err, auth.ErrAuditUnavailable):
		message, code = auth.ErrAuditUnavailable.Error(), "audit_unavailable"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}

// Token validation catches duplicate JSON members before typed decoding. Media
// actions are configuration, so accepting a last duplicate value is ambiguous.
func appearanceJSONMembers(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	if delimiter != '{' && delimiter != '[' {
		return auth.ErrAppearanceInvalid
	}
	seen := map[string]bool{}
	for decoder.More() {
		if delimiter == '{' {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return auth.ErrAppearanceInvalid
			}
			seen[name] = true
		}
		if err := appearanceJSONMembers(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

type appearanceOpacitySettings struct {
	PageMaskOpacity      *int `json:"page_mask_opacity"`
	WorkspaceMaskOpacity *int `json:"workspace_mask_opacity"`
	TerminalMaskOpacity  *int `json:"terminal_mask_opacity"`
	PageTextOpacity      *int `json:"page_text_opacity"`
	WorkspaceTextOpacity *int `json:"workspace_text_opacity"`
	TerminalTextOpacity  *int `json:"terminal_text_opacity"`
}

func (values appearanceOpacitySettings) opacities() *auth.AppearanceOpacities {
	if values.PageMaskOpacity == nil || values.WorkspaceMaskOpacity == nil || values.TerminalMaskOpacity == nil ||
		values.PageTextOpacity == nil || values.WorkspaceTextOpacity == nil || values.TerminalTextOpacity == nil {
		return nil
	}
	return &auth.AppearanceOpacities{
		PageMaskOpacity: *values.PageMaskOpacity, WorkspaceMaskOpacity: *values.WorkspaceMaskOpacity,
		TerminalMaskOpacity: *values.TerminalMaskOpacity, PageTextOpacity: *values.PageTextOpacity,
		WorkspaceTextOpacity: *values.WorkspaceTextOpacity, TerminalTextOpacity: *values.TerminalTextOpacity,
	}
}

func decodeAppearanceSettings(data []byte) (auth.AppearanceUpdate, error) {
	check := json.NewDecoder(bytes.NewReader(data))
	if err := appearanceJSONMembers(check); err != nil {
		return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
	}
	if _, err := check.Token(); err != io.EOF {
		return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
	}
	var input struct {
		appearanceOpacitySettings
		Version      *idgen.Long       `json:"version"`
		PrimaryColor *string           `json:"primary_color"`
		Mobile       json.RawMessage   `json:"mobile"`
		Media        map[string]string `json:"media"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || input.Version == nil || input.PrimaryColor == nil {
		return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
	}
	desktop := input.opacities()
	if desktop == nil {
		return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
	}
	var mobile *auth.AppearanceOpacities
	if len(input.Mobile) != 0 {
		var values appearanceOpacitySettings
		decoder := json.NewDecoder(bytes.NewReader(input.Mobile))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&values) != nil {
			return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
		}
		mobile = values.opacities()
		if mobile == nil {
			return auth.AppearanceUpdate{}, auth.ErrAppearanceInvalid
		}
	}
	return auth.AppearanceUpdate{
		Version: *input.Version, Media: input.Media, PrimaryColor: *input.PrimaryColor,
		AppearanceOpacities: *desktop, Mobile: mobile,
	}, nil
}

func readAppearanceForm(c *gin.Context) (auth.AppearanceUpdate, map[string][]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, auth.MaxAppearanceUploadBytes)
	reader, err := c.Request.MultipartReader()
	if err != nil {
		return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
	}
	var settings []byte
	files := map[string][]byte{}
	seen := map[string]bool{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return auth.AppearanceUpdate{}, nil, err
			}
			return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
		}
		name := part.FormName()
		if seen[name] {
			return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
		}
		seen[name] = true
		limit := int64(auth.MaxAppearanceImageBytes)
		switch name {
		case "settings":
			limit = 8192
			if part.FileName() != "" {
				return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
			}
		case "avatar", "page", "workspace", "terminal", "mobile_page", "mobile_workspace", "mobile_terminal":
			if part.FileName() == "" {
				return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
			}
		default:
			return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
		}
		data, err := io.ReadAll(io.LimitReader(part, limit+1))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return auth.AppearanceUpdate{}, nil, err
			}
			return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceInvalid
		}
		if int64(len(data)) > limit {
			return auth.AppearanceUpdate{}, nil, auth.ErrAppearanceTooLarge
		}
		part.Close()
		if name == "settings" {
			settings = data
		} else {
			files[name] = data
		}
	}
	input, err := decodeAppearanceSettings(settings)
	return input, files, err
}

func (s *Server) registerAppearanceRoutes(group *gin.RouterGroup) {
	appearance := group.Group("/account/appearance", func(c *gin.Context) {
		if s.auth == nil || s.authDisabled {
			c.AbortWithStatusJSON(403, gin.H{"error": "个人外观需要真实用户认证", "code": "access_denied"})
			return
		}
		c.Header("Cache-Control", "private, no-store")
	})
	appearance.GET("", func(c *gin.Context) {
		value, err := s.auth.Appearance(c.Request.Context(), actorFrom(c))
		if err != nil {
			s.appearanceError(c, err)
			return
		}
		c.JSON(200, value)
	})
	appearance.PUT("", func(c *gin.Context) {
		// Multipart owns its upload limit. The shared JSON mutation middleware
		// would retain an inner 128 KiB cap even after wrapping this body again.
		if origin := c.GetHeader("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, c.Request.Host) {
				c.AbortWithStatusJSON(403, gin.H{"error": "不允许跨来源修改资源", "code": "origin_denied"})
				return
			}
		}
		select {
		case appearanceUploadSlots <- struct{}{}:
			defer func() { <-appearanceUploadSlots }()
		case <-c.Request.Context().Done():
			s.appearanceError(c, c.Request.Context().Err())
			return
		}
		token, _ := c.Cookie(sessionCookie)
		current, err := s.auth.ResolveSession(c.Request.Context(), token)
		if err != nil || current.ID != actorFrom(c).ID {
			if err == nil {
				err = auth.ErrInvalidCredentials
			}
			s.appearanceError(c, err)
			return
		}
		input, files, err := readAppearanceForm(c)
		if err != nil {
			s.appearanceError(c, err)
			return
		}
		value, err := s.auth.PutAppearance(c.Request.Context(), actorFrom(c), token, input, files)
		if err != nil {
			s.appearanceError(c, err)
			return
		}
		c.JSON(200, value)
	})
	appearance.GET("/media/:id", func(c *gin.Context) {
		media, data, err := s.auth.AppearanceMedia(c.Request.Context(), actorFrom(c), c.Param("id"))
		if err != nil {
			s.appearanceError(c, err)
			return
		}
		servePrivateImage(c, media.ID, media.MediaType, data)
	})
}

// Call only after authorizing the current session and resolving the image.
// Matching validators save the response body, never the permission check.
func servePrivateImage(c *gin.Context, id, mediaType string, data []byte) {
	etag := `"` + id + `"`
	c.Header("Cache-Control", "private, no-cache")
	c.Header("ETag", etag)
	c.Header("Vary", "Cookie")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	for _, candidate := range strings.Split(c.GetHeader("If-None-Match"), ",") {
		candidate = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(candidate), "W/"))
		if candidate == "*" || candidate == etag {
			c.Status(http.StatusNotModified)
			return
		}
	}
	c.Data(200, mediaType, data)
}
