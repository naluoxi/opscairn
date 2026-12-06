package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// sessionCookie 是会话 Cookie 名。HttpOnly + SameSite=Lax；
// Secure 由配置控制（HTTPS 部署必须开，见 config.example.yaml）。
const sessionCookie = "opscairn_session"

// actorKey 是 gin context 里当前用户的键。
// 必须用字符串：gin 的 Context.Value 只查字符串键，非字符串键静默丢失。
const actorKey = "opscairn.actor"

// registerAuthRoutes 挂认证路由。登录/登出免鉴权，me 和改密需要会话。
func (s *Server) registerAuthRoutes(r *gin.RouterGroup) {
	r.POST("/auth/login", sameOriginMutation(), s.authRate(), s.handleLogin)
	s.registerSecurityRoutes(r)
	r.POST("/auth/logout", s.handleLogout)
	r.GET("/auth/me", s.RequireAuth(), s.handleMe)
	r.POST("/auth/password", s.RequireAuth(), sameOriginMutation(), s.handlePasswordChange)
}

func (s *Server) handlePasswordChange(c *gin.Context) {
	manager, ok := s.authz.(*authz.Service)
	actor := actorFrom(c)
	if !ok || s.authDisabled || actor == nil || actor.ID <= 0 {
		c.JSON(http.StatusForbidden, gin.H{"error": "当前身份不能修改密码", "code": "password_change_denied"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	var input struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
		OTP             string `json:"otp"`
		Ticket          string `json:"ticket"`
	}
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = authz.ErrInvalid
		}
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "密码参数无效", "code": "invalid_password_change"})
		return
	}
	token, _ := c.Cookie(sessionCookie)
	err = manager.ChangePassword(c.Request.Context(), actor, token, input.CurrentPassword, input.NewPassword, auth.Reauthentication{OTP: input.OTP, Ticket: input.Ticket})
	switch {
	case err == nil:
		clearSessionCookie(c, s.cookieSecure)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	case errors.Is(err, auth.ErrAuditUnavailable):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": auth.ErrAuditUnavailable.Error(), "code": "audit_unavailable"})
	case errors.Is(err, authz.ErrDenied):
		clearSessionCookie(c, s.cookieSecure)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "会话无效或已过期", "code": "session_invalid"})
	case errors.Is(err, auth.ErrFactor), errors.Is(err, auth.ErrRateLimited), errors.Is(err, auth.ErrStepUpRequired):
		s.securityError(c, err, "user.password.change")
	case errors.Is(err, authz.ErrCurrentPassword):
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前密码不正确", "code": "current_password_invalid"})
	case errors.Is(err, authz.ErrInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": "新密码须为 12–72 字节", "code": "invalid_password_change"})
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "密码修改未确认，请重新登录验证", "code": "password_change_unavailable"})
	}
}

// devActor 是开发豁免模式下的固定身份。id=0 不指向任何真实用户，
// 审计里以 "dev" 出现，便于与真实用户区分。
func devActor() *auth.User {
	return &auth.User{ID: 0, Username: "dev", Role: "admin", Enabled: true}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func loginLocaleContext(c *gin.Context) (context.Context, bool) {
	ctx := c.Request.Context()
	locale := c.GetHeader("X-OpsCairn-Locale")
	if locale != "" && !auth.ValidLocale(locale) {
		preferencesError(c, auth.ErrPreferencesInvalid)
		return ctx, false
	}
	return auth.WithLoginLocale(ctx, locale), true
}

func (s *Server) handleLogin(c *gin.Context) {
	if s.authDisabled {
		c.JSON(http.StatusOK, userJSON(devActor()))
		return
	}

	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}

	ctx, ok := loginLocaleContext(c)
	if !ok {
		return
	}
	user, token, err := s.auth.Authenticate(ctx, req.Username, req.Password)
	if errors.Is(err, auth.ErrSecondFactor) {
		clearSessionCookie(c, s.cookieSecure)
		s.clearAuthFlows(c)
		s.setFlowCookie(c, pendingCookie, token)
		valid, passkey := s.auth.PendingStatus(c.Request.Context(), token)
		c.JSON(http.StatusOK, gin.H{"second_factor": valid, "passkey": passkey})
		return
	}
	if errors.Is(err, auth.ErrAuditUnavailable) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "登录未确认，审计未持久化", "code": "audit_unavailable"})
		return
	}
	if errors.Is(err, auth.ErrInvalidCredentials) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		log.Printf("[api] login failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "登录失败"})
		return
	}

	setSessionCookie(c, token, s.sessionTTL, s.cookieSecure)
	s.clearAuthFlows(c)
	c.JSON(http.StatusOK, userJSON(user))
}

func (s *Server) handleLogout(c *gin.Context) {
	if !s.authDisabled {
		if token, err := c.Cookie(sessionCookie); err == nil {
			if err := s.auth.RevokeSession(c.Request.Context(), token); err != nil {
				log.Printf("[api] failed to persist logout revocation or audit event")
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "登出未确认，请重试", "code": "logout_unconfirmed"})
				return
			}
		}
		clearSessionCookie(c, s.cookieSecure)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleMe(c *gin.Context) {
	user := actorFrom(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "未登录"})
		return
	}
	c.JSON(http.StatusOK, userJSON(user))
}

// RequireAuth 校验会话 Cookie：通过则把 User 注入 context，
// 失败一律 401（并清掉失效 Cookie，让前端回到登录态）。
// 开发豁免（auth.disabled）开启时直接放行为 dev 身份。
func (s *Server) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.authDisabled {
			c.Set(actorKey, devActor())
			return
		}

		token, err := c.Cookie(sessionCookie)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "未登录"})
			c.Abort()
			return
		}
		user, err := s.auth.ResolveSession(c.Request.Context(), token)
		if err != nil {
			clearSessionCookie(c, s.cookieSecure)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "会话无效或已过期"})
			c.Abort()
			return
		}
		c.Set(actorKey, user)
	}
}

func actorFrom(c *gin.Context) *auth.User {
	user, _ := c.Value(actorKey).(*auth.User)
	return user
}

func setSessionCookie(c *gin.Context, token string, ttl time.Duration, secure bool) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookie, token, int(ttl.Seconds()), "/", "", secure, true)
}

func clearSessionCookie(c *gin.Context, secure bool) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookie, "", -1, "/", "", secure, true)
}

// userView 是用户信息的出网结构。id 用 idgen.ID 字符串化（D045）。
type userView struct {
	ID          idgen.ID `json:"id"`
	Username    string   `json:"username"`
	Nickname    string   `json:"nickname"`
	Locale      string   `json:"locale"`
	LocaleUnset bool     `json:"locale_unset,omitempty"`
	Role        string   `json:"role"`
	Enabled     bool     `json:"enabled"`
}

func userJSON(u *auth.User) userView {
	locale := u.Locale
	if locale == "" {
		locale = auth.DefaultLocale
	}
	return userView{ID: u.ID, Username: u.Username, Nickname: u.Nickname, Locale: locale, LocaleUnset: u.LocaleUnset, Role: u.Role, Enabled: u.Enabled}
}
