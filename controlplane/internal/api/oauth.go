package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
)

func (s *Server) WithOAuth(service *oauth.Service) *Server {
	s.oauth = service
	return s
}

func (s *Server) registerOAuthRoutes(r *gin.Engine, api, authed *gin.RouterGroup) {
	// OAuth discovery lives at these two well-known paths even with an /api
	// resource path. Never let the SPA history fallback consume the probes.
	r.GET("/.well-known/oauth-protected-resource"+oauth.ResourcePath, s.oauthEndpoint(0, resourceMetadata))
	r.GET("/.well-known/oauth-authorization-server", s.oauthEndpoint(0, authorizationMetadata))

	api.POST("/oauth/register", s.oauthEndpoint(30, s.registerClient))
	api.GET("/oauth/authorize", s.oauthEndpoint(30, s.authorizeClient))
	api.POST("/oauth/token", s.oauthEndpoint(120, s.exchangeToken))
	api.POST("/oauth/revoke", s.oauthEndpoint(120, s.revokeToken))

	panel := authed.Group("", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("Referrer-Policy", "no-referrer")
		if s.oauth == nil || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "MCP 服务不可用", "code": "unavailable"})
		}
	})
	panel.GET("/settings/mcp", s.mcpSettings)
	panel.PUT("/settings/mcp", sameOriginMutation(), s.mcpSettings)
	panel.GET("/oauth/grants", s.mcpGrants)
	panel.GET("/oauth/grants/:grant_id/logo", s.grantLogo)
	panel.PUT("/oauth/grants/:grant_id/note", sameOriginMutation(), s.updateGrantNote)
	panel.PUT("/oauth/grants/:grant_id/permissions", sameOriginMutation(), s.updateGrantPermissions)
	panel.PUT("/oauth/grants/:grant_id/expiry", sameOriginMutation(), s.renewGrant)
	panel.GET("/oauth/consent/logo", s.oauthEndpoint(0, s.consentLogo))
	panel.DELETE("/oauth/grants/:grant_id", sameOriginMutation(), s.revokeGrant)
	panel.GET("/oauth/consent", s.oauthEndpoint(0, s.consentInfo))
	panel.POST("/oauth/consent", sameOriginMutation(), s.oauthEndpoint(0, s.consentDecision))
}

func (s *Server) oauthEndpoint(limit int, handle func(*gin.Context, oauth.Settings)) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("Pragma", "no-cache")
		c.Header("Referrer-Policy", "no-referrer")
		if s.oauth == nil || s.authDisabled {
			oauthError(c, oauth.ErrDisabled)
			return
		}
		ctx := c.Request.Context()
		v, err := s.oauth.Settings(ctx)
		if err != nil {
			oauthError(c, err)
			return
		}
		if !v.MatchHost(c.Request.Host) {
			oauthError(c, oauth.ErrDisabled)
			return
		}
		if limit > 0 {
			if err := s.auth.RateLimit(ctx, "mcp-oauth:"+c.FullPath()+":"+authRateIP(c), limit); err != nil {
				oauthError(c, err)
				return
			}
		}
		handle(c, v)
	}
}

func resourceMetadata(c *gin.Context, v oauth.Settings) {
	c.JSON(200, gin.H{
		"resource":                 v.Origin + oauth.ResourcePath,
		"authorization_servers":    []string{v.Origin},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         oauth.Scopes(),
	})
}

func authorizationMetadata(c *gin.Context, v oauth.Settings) {
	c.JSON(200, gin.H{
		"issuer":                                         v.Origin,
		"authorization_endpoint":                         v.Origin + "/api/oauth/authorize",
		"registration_endpoint":                          v.Origin + "/api/oauth/register",
		"token_endpoint":                                 v.Origin + "/api/oauth/token",
		"revocation_endpoint":                            v.Origin + "/api/oauth/revoke",
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"code_challenge_methods_supported":               []string{"S256"},
		"scopes_supported":                               append(oauth.Scopes(), "offline_access"),
	})
}

func readLimitedJSON(c *gin.Context, target any, strict bool) bool {
	contentType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || contentType != "application/json" {
		return false
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	d := json.NewDecoder(body)
	if strict {
		d.DisallowUnknownFields()
	}
	return d.Decode(target) == nil && d.Decode(new(any)) == io.EOF
}

func (s *Server) registerClient(c *gin.Context, v oauth.Settings) {
	var input oauth.Client
	if !readLimitedJSON(c, &input, false) {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	result, err := s.oauth.Register(c.Request.Context(), v, input)
	if errors.Is(err, oauth.ErrInvalidClient) {
		c.JSON(400, gin.H{"error": "invalid_client_metadata"})
		return
	}
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (s *Server) authorizeClient(c *gin.Context, v oauth.Settings) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	handle, err := s.oauth.Authorize(c.Request.Context(), v, params)
	if err != nil {
		oauthError(c, err)
		return
	}
	c.Redirect(http.StatusFound, "/oauth/consent?request_id="+url.QueryEscape(handle))
}

func oauthForm(c *gin.Context) (url.Values, bool) {
	contentType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || contentType != "application/x-www-form-urlencoded" || c.Request.URL.RawQuery != "" ||
		c.GetHeader("Authorization") != "" {
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10))
	if err != nil {
		return nil, false
	}
	params, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, false
	}
	for _, values := range params {
		if len(values) != 1 {
			return nil, false
		}
	}
	return params, true
}

func (s *Server) exchangeToken(c *gin.Context, v oauth.Settings) {
	params, ok := oauthForm(c)
	if !ok {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	token, err := s.oauth.Exchange(c.Request.Context(), v, params)
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(200, token)
}

func (s *Server) revokeToken(c *gin.Context, v oauth.Settings) {
	params, ok := oauthForm(c)
	if !ok {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	if err := s.oauth.RevokeToken(c.Request.Context(), v, params.Get("client_id"), params.Get("token")); err != nil {
		oauthError(c, err)
		return
	}
	c.Status(http.StatusOK)
}

func (s *Server) mcpSettings(c *gin.Context) {
	ctx := c.Request.Context()
	actor := actorFrom(c)
	var v oauth.Settings
	var err error
	if c.Request.Method == http.MethodPut {
		var input struct {
			Enabled *bool      `json:"enabled"`
			Origin  string     `json:"origin"`
			Version idgen.Long `json:"version"`
		}
		if !readLimitedJSON(c, &input, true) || input.Enabled == nil || input.Version < 1 {
			oauthError(c, oauth.ErrInvalid)
			return
		}
		v, err = s.oauth.SaveSettings(ctx, actor, oauth.Settings{Enabled: *input.Enabled, Origin: input.Origin, Version: input.Version})
	} else {
		v, err = s.oauth.AdminSettings(ctx, actor)
	}
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(200, gin.H{"version": v.Version, "enabled": v.Enabled, "origin": v.Origin, "ready": s.mcp != nil})
}

func (s *Server) mcpGrants(c *gin.Context) {
	ctx := c.Request.Context()
	v, err := s.oauth.Settings(ctx)
	if err != nil {
		oauthError(c, err)
		return
	}
	items, err := s.oauth.Grants(ctx, actorFrom(c))
	if err != nil {
		oauthError(c, err)
		return
	}
	if !v.Enabled {
		v.Origin = ""
	}
	c.JSON(200, gin.H{
		"items": items, "origin": v.Origin, "ready": v.Enabled && s.mcp != nil,
		"max_grant_expiry": oauth.MaxGrantExpiry(time.Now()), "scopes": oauth.ScopesFor(actorFrom(c)),
	})
}

func (s *Server) grantLogo(c *gin.Context) {
	id, ok := resourceID(c, "grant_id")
	if !ok {
		return
	}
	data, err := s.oauth.GrantLogo(c.Request.Context(), actorFrom(c), id)
	clientLogo(c, data, err)
}

func (s *Server) consentLogo(c *gin.Context, _ oauth.Settings) {
	data, err := s.oauth.ConsentLogo(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), c.Query("request_id"))
	clientLogo(c, data, err)
}

func clientLogo(c *gin.Context, data []byte, err error) {
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.Header("X-Content-Type-Options", "nosniff")
	if errors.Is(err, authz.ErrNotFound) {
		c.Status(http.StatusNotFound)
	} else if err != nil {
		oauthError(c, err)
	} else if len(data) == 0 {
		c.Status(http.StatusNoContent)
	} else {
		c.Data(http.StatusOK, "image/png", data)
	}
}

func (s *Server) updateGrantNote(c *gin.Context) {
	id, ok := resourceID(c, "grant_id")
	if !ok {
		return
	}
	var input struct {
		Note     *string `json:"note"`
		Previous *string `json:"previous_note"`
	}
	if !readLimitedJSON(c, &input, true) || input.Note == nil || input.Previous == nil {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	note, err := s.oauth.UpdateGrantNote(c.Request.Context(), actorFrom(c), id, *input.Previous, *input.Note)
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"note": note})
}

// Require complete snapshots. An omitted field must not silently remove
// access, even when an empty selection would be valid for memory.
type permissionInput struct {
	Scopes       []string   `json:"scopes"`
	AllResources *bool      `json:"all_resources"`
	HostIDs      []idgen.ID `json:"host_ids"`
	DatabaseIDs  []idgen.ID `json:"database_ids"`
}

func (p permissionInput) complete() bool {
	return p.Scopes != nil && p.AllResources != nil && p.HostIDs != nil && p.DatabaseIDs != nil
}

func (p permissionInput) permissions() oauth.GrantPermissions {
	return oauth.GrantPermissions{
		Scopes: p.Scopes, AllResources: *p.AllResources, HostIDs: p.HostIDs, DatabaseIDs: p.DatabaseIDs,
	}
}

func (s *Server) updateGrantPermissions(c *gin.Context) {
	id, ok := resourceID(c, "grant_id")
	if !ok {
		return
	}
	var input struct {
		permissionInput
		Previous permissionInput `json:"previous"`
	}
	if !readLimitedJSON(c, &input, true) || !input.complete() || !input.Previous.complete() {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	app, err := s.oauth.UpdateGrantPermissions(c.Request.Context(), actorFrom(c), id, input.Previous.permissions(), input.permissions())
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (s *Server) renewGrant(c *gin.Context) {
	id, ok := resourceID(c, "grant_id")
	if !ok {
		return
	}
	var input struct {
		Previous  time.Time `json:"previous_expires_at"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if !readLimitedJSON(c, &input, true) || input.Previous.IsZero() || input.ExpiresAt.IsZero() {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	app, err := s.oauth.RenewGrant(c.Request.Context(), actorFrom(c), id, input.Previous, input.ExpiresAt)
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (s *Server) revokeGrant(c *gin.Context) {
	id, ok := resourceID(c, "grant_id")
	if !ok {
		return
	}
	if err := s.oauth.RevokeGrant(c.Request.Context(), actorFrom(c), id); err != nil {
		oauthError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) consentInfo(c *gin.Context, _ oauth.Settings) {
	item, err := s.oauth.Consent(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), c.Query("request_id"))
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(200, item)
}

func (s *Server) consentDecision(c *gin.Context, v oauth.Settings) {
	origins := c.Request.Header.Values("Origin")
	if len(origins) != 1 || origins[0] != v.Origin || strings.EqualFold(c.GetHeader("Sec-Fetch-Site"), "cross-site") {
		oauthError(c, authz.ErrDenied)
		return
	}
	var decision oauth.Decision
	if !readLimitedJSON(c, &decision, true) {
		oauthError(c, oauth.ErrInvalid)
		return
	}
	redirect, err := s.oauth.Decide(c.Request.Context(), v, actorFrom(c), cookieValue(c, sessionCookie), decision)
	if err != nil {
		oauthError(c, err)
		return
	}
	c.JSON(200, gin.H{"redirect_uri": redirect})
}

func oauthError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	code := "invalid_request"
	switch err {
	case oauth.ErrInvalid, oauth.ErrInvalidGrant, oauth.ErrInvalidScope, oauth.ErrInvalidClient, oauth.ErrInvalidTarget, oauth.ErrOrigin, oauth.ErrUnsupportedGrant:
		code = err.Error()
	case oauth.ErrDisabled:
		status, code = 404, "mcp_disabled"
	case oauth.ErrExpired:
		status, code = 410, "request_expired"
	case oauth.ErrConflict:
		status, code = 409, "conflict"
	case authz.ErrDenied:
		status, code = 403, "access_denied"
	case auth.ErrRateLimited:
		status, code = 429, "temporarily_unavailable"
	default:
		status, code = 503, "server_error"
	}
	c.JSON(status, gin.H{"error": code, "code": code})
}
