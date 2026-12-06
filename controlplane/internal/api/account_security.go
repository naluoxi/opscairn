package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const pendingCookie = "opscairn_pending"
const ceremonyCookie = "opscairn_ceremony"
const oauthCookie = "opscairn_oauth"
const oauthBindCookie = "opscairn_oauth_bind"

func authRateIP(c *gin.Context) string {
	// Equivalent IPv6 spellings in a forwarding header must share one counter.
	if ip := net.ParseIP(c.ClientIP()); ip != nil {
		return ip.String()
	}
	if host := c.RemoteIP(); host != "" {
		return host
	}
	return c.Request.RemoteAddr
}

func (s *Server) authRate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.authDisabled {
			c.Next()
			return
		}
		if err := s.auth.RateLimit(c.Request.Context(), "remote:"+authRateIP(c), 120); err != nil {
			s.securityError(c, err, "auth.rate")
			c.Abort()
			return
		}
		c.Next()
	}
}

func (s *Server) registerSecurityRoutes(r *gin.RouterGroup) {
	public := r.Group("/auth", s.authRate())
	public.GET("/options", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		options, err := s.auth.LoginOptions(c.Request.Context())
		if err != nil {
			s.securityError(c, err, "auth.options")
			return
		}
		c.JSON(http.StatusOK, options)
	})
	public.GET("/pending", func(c *gin.Context) {
		valid, passkey := s.auth.PendingStatus(c.Request.Context(), cookieValue(c, pendingCookie))
		c.JSON(http.StatusOK, gin.H{"pending": valid, "passkey": passkey})
	})
	public.POST("/cancel", sameOriginMutation(), func(c *gin.Context) {
		if err := s.auth.CancelFlows(c.Request.Context(), cookieValue(c, pendingCookie), cookieValue(c, ceremonyCookie), cookieValue(c, oauthCookie), cookieValue(c, oauthBindCookie)); err != nil {
			s.securityError(c, err, "auth.cancel")
			return
		}
		s.clearAuthFlows(c)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	public.POST("/totp/login", sameOriginMutation(), func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		ctx, ok := loginLocaleContext(c)
		if !ok {
			return
		}
		u, token, err := s.auth.FinishOTPLogin(ctx, cookieValue(c, pendingCookie), req.OTP)
		s.securityLoginResult(c, u, token, err)
	})
	public.POST("/passkeys/login/begin", sameOriginMutation(), func(c *gin.Context) {
		options, token, err := s.auth.BeginPasskeyLogin(c.Request.Context(), cookieValue(c, pendingCookie))
		if err != nil {
			s.securityError(c, err, "auth.passkey.login")
			return
		}
		s.setFlowCookie(c, ceremonyCookie, token)
		c.JSON(http.StatusOK, options)
	})
	public.POST("/passkeys/login/finish", sameOriginMutation(), func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 65536)
		ctx, ok := loginLocaleContext(c)
		if !ok {
			return
		}
		pending := cookieValue(c, pendingCookie)
		u, token, err := s.auth.FinishPasskeyLogin(ctx, cookieValue(c, ceremonyCookie), pending, c.Request)
		if err != nil && pending != "" {
			if valid, _ := s.auth.PendingStatus(ctx, pending); valid {
				c.SetCookie(ceremonyCookie, "", -1, "/api/auth", "", s.cookieSecure, true)
				s.securityError(c, err, "auth.factor")
				return
			}
		}
		s.securityLoginResult(c, u, token, err)
	})
	public.POST("/github/login", sameOriginMutation(), func(c *gin.Context) {
		ctx, ok := loginLocaleContext(c)
		if !ok {
			return
		}
		target, state, err := s.auth.BeginGitHub(ctx, 0, "", auth.Reauthentication{})
		if err != nil {
			s.securityError(c, err, "auth.github.login")
			return
		}
		s.setFlowCookie(c, oauthCookie, state)
		c.JSON(http.StatusOK, gin.H{"url": target})
	})
	public.GET("/github/callback", s.handleGitHubCallback)
	secured := r.Group("/auth/security", s.RequireAuth(), sameOriginMutation(), s.authRate())
	secured.Use(func(c *gin.Context) {
		if s.authDisabled || actorFrom(c) == nil || actorFrom(c).ID <= 0 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "需要真实用户认证"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	secured.GET("", func(c *gin.Context) {
		status, err := s.auth.Status(c.Request.Context(), actorFrom(c).ID)
		if err != nil {
			s.securityError(c, err, "auth.security.read")
			return
		}
		c.JSON(http.StatusOK, status)
	})
	secured.GET("/login-settings", s.getLoginSettings)
	secured.PUT("/login-settings", s.updateLoginSettings)
	type stepUpRequest struct {
		Scope *auth.StepUpScope `json:"scope"`
		auth.Reauthentication
	}
	secured.POST("/step-up/verify", func(c *gin.Context) {
		var req stepUpRequest
		if !decodeSecurityInput(c, &req) {
			return
		}
		if req.Scope == nil {
			s.securityError(c, auth.ErrFactor, "auth.step_up")
			return
		}
		ticket, err := s.auth.VerifyStepUp(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), *req.Scope, req.Reauthentication)
		if err != nil {
			s.securityError(c, err, "auth.step_up")
			return
		}
		c.JSON(http.StatusOK, gin.H{"ticket": ticket})
	})
	secured.POST("/step-up/passkey/begin", func(c *gin.Context) {
		var req stepUpRequest
		if c.Request.ContentLength != 0 && !decodeSecurityInput(c, &req) {
			return
		}
		options, flow, err := s.auth.BeginPasskeyStepUp(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.Scope)
		if err != nil {
			s.securityError(c, err, "auth.step_up")
			return
		}
		// Each tab keeps its own challenge while sharing the authenticated session.
		c.JSON(http.StatusOK, gin.H{"options": options, "flow": flow})
	})
	secured.POST("/step-up/passkey/finish", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 65536)
		ticket, err := s.auth.FinishPasskeyStepUp(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), c.GetHeader("X-OpsCairn-Flow"), c.Request)
		if err != nil {
			s.securityError(c, err, "auth.step_up")
			return
		}
		if ticket == "" {
			s.securityMutationResult(c, nil, "auth.step_up", false)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ticket": ticket})
	})
	secured.PUT("/profile", s.updateProfile)
	secured.POST("/totp/begin", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		setup, token, err := s.auth.BeginTOTP(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.Reauthentication)
		if err != nil {
			s.securityError(c, err, "auth.totp.begin")
			return
		}
		s.setFlowCookie(c, ceremonyCookie, token)
		c.JSON(http.StatusOK, setup)
	})
	secured.POST("/totp/finish", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		err := s.auth.FinishTOTP(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), cookieValue(c, ceremonyCookie), req.OTP)
		s.securityMutationResult(c, err, "auth.totp.enable", true)
	})
	secured.POST("/totp/disable", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		err := s.auth.DisableTOTP(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.OTP)
		s.securityMutationResult(c, err, "auth.totp.disable", true)
	})
	secured.POST("/passkeys/begin", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		options, token, err := s.auth.BeginPasskeyRegistration(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.Name, req.Reauthentication)
		if err != nil {
			s.securityError(c, err, "auth.passkey.begin")
			return
		}
		s.setFlowCookie(c, ceremonyCookie, token)
		c.JSON(http.StatusOK, options)
	})
	secured.POST("/passkeys/finish", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 65536)
		err := s.auth.FinishPasskeyRegistration(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), cookieValue(c, ceremonyCookie), c.Request)
		s.securityMutationResult(c, err, "auth.passkey.register", true)
	})
	secured.POST("/passkeys/:id/delete", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		err := s.auth.DeletePasskey(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), c.Param("id"), req.Reauthentication)
		s.securityMutationResult(c, err, "auth.passkey.delete", true)
	})
	secured.POST("/passkeys/:id/rename", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		err := s.auth.RenamePasskey(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), c.Param("id"), req.Name, req.Reauthentication)
		s.securityMutationResult(c, err, "auth.passkey.rename", false)
	})
	secured.POST("/github/bind", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		target, state, err := s.auth.BeginGitHub(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.Reauthentication)
		if err != nil {
			s.securityError(c, err, "auth.github.bind")
			return
		}
		s.setFlowCookie(c, oauthBindCookie, state)
		c.JSON(http.StatusOK, gin.H{"url": target})
	})
	secured.POST("/github/unbind", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		err := s.auth.UnbindGitHub(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), req.Reauthentication)
		s.securityMutationResult(c, err, "auth.github.unbind", true)
	})
	secured.POST("/users/:id/reset-mfa", func(c *gin.Context) {
		req, ok := securityInput(c)
		if !ok {
			return
		}
		var target idgen.ID
		if err := target.UnmarshalJSON([]byte(`"` + c.Param("id") + `"`)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "用户 ID 无效"})
			return
		}
		c.Set("opscairn.security_target", target)
		err := s.auth.ResetOtherMFA(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), target, req.Reauthentication)
		s.securityMutationResult(c, err, "user.mfa.reset", false)
	})
}

func (s *Server) updateProfile(c *gin.Context) {
	var input auth.ProfileUpdate
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || (input.Username == nil) == (input.Nickname == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定要修改的登录名或昵称", "code": "profile_invalid"})
		return
	}
	u, err := s.auth.UpdateProfile(c.Request.Context(), actorFrom(c).ID, cookieValue(c, sessionCookie), input)
	switch {
	case err == nil:
		c.JSON(http.StatusOK, userJSON(u))
	case errors.Is(err, auth.ErrProfileInvalid), errors.Is(err, auth.ErrProfileNickname):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "profile_invalid"})
	case errors.Is(err, auth.ErrProfileUsernameUsed):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "username_in_use"})
	default:
		action := "auth.profile.nickname"
		if input.Username != nil {
			action = "auth.profile.username"
		}
		s.securityError(c, err, action)
	}
}

func (s *Server) getLoginSettings(c *gin.Context) {
	settings, err := s.auth.GetLoginSettings(c.Request.Context(), actorFrom(c).ID)
	if err != nil {
		s.loginSettingsError(c, err)
		return
	}
	c.JSON(http.StatusOK, settings)
}

func (s *Server) updateLoginSettings(c *gin.Context) {
	actor := actorFrom(c)
	if actor.Role != "admin" {
		s.loginSettingsError(c, auth.ErrLoginSettingsDenied)
		return
	}
	var input auth.LoginSettingsUpdate
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 65536)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		s.loginSettingsError(c, auth.ErrLoginSettingsInvalid)
		return
	}
	settings, err := s.auth.UpdateLoginSettings(c.Request.Context(), actor.ID, cookieValue(c, sessionCookie), input)
	if err != nil {
		s.loginSettingsError(c, err)
		return
	}
	c.JSON(http.StatusOK, settings)
}

func (s *Server) loginSettingsError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrLoginSettingsDenied):
		c.JSON(http.StatusForbidden, gin.H{"error": auth.ErrLoginSettingsDenied.Error(), "code": "login_settings_denied"})
	case errors.Is(err, auth.ErrLoginSettingsInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "login_settings_invalid"})
	case errors.Is(err, auth.ErrLoginSettingsConflict):
		c.JSON(http.StatusConflict, gin.H{"error": auth.ErrLoginSettingsConflict.Error(), "code": "login_settings_conflict"})
	default:
		s.securityError(c, err, "auth.login_settings.update")
	}
}

type securityRequest struct {
	auth.Reauthentication
	Name string `json:"name"`
}

func securityInput(c *gin.Context) (securityRequest, bool) {
	var req securityRequest
	ok := decodeSecurityInput(c, &req)
	return req, ok
}

func decodeSecurityInput(c *gin.Context, input any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(input) != nil || decoder.Decode(new(any)) != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数无效"})
		return false
	}
	return true
}
func cookieValue(c *gin.Context, name string) string { value, _ := c.Cookie(name); return value }
func (s *Server) setFlowCookie(c *gin.Context, name, token string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(name, token, 300, "/api/auth", "", s.cookieSecure, true)
}
func (s *Server) clearAuthFlows(c *gin.Context) {
	for _, name := range []string{pendingCookie, ceremonyCookie, oauthCookie, oauthBindCookie} {
		c.SetSameSite(http.SameSiteLaxMode)
		c.SetCookie(name, "", -1, "/api/auth", "", s.cookieSecure, true)
	}
}
func (s *Server) securityError(c *gin.Context, err error, action string) {
	if errors.Is(err, auth.ErrStepUpRequired) {
		// A normal challenge precedes any mutation and is not a failed verification.
		var scope auth.StepUpScope
		if errors.As(err, &scope) {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "step_up_required", "scope": scope})
		} else {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "step_up_required"})
		}
		return
	}
	if target, ok := c.Get("opscairn.security_target"); ok {
		err = s.auth.SecurityFailure(c.Request.Context(), actorFrom(c), action, err, target.(idgen.ID))
	} else {
		err = s.auth.SecurityFailure(c.Request.Context(), actorFrom(c), action, err)
	}
	status := http.StatusBadRequest
	code := "authentication_failed"
	message := "验证失败或已过期，请重新开始"
	switch {
	case errors.Is(err, auth.ErrAuditUnavailable):
		status = http.StatusServiceUnavailable
		code = "audit_unavailable"
		message = "审计未持久化，请重新核实登录状态"
	case errors.Is(err, auth.ErrSecurityDenied):
		status = http.StatusForbidden
		code = "mfa_reset_denied"
		message = auth.ErrSecurityDenied.Error()
	case errors.Is(err, auth.ErrAdminRequired):
		status = http.StatusForbidden
		code = "admin_required"
		message = auth.ErrAdminRequired.Error()
	case action == "auth.login_settings.update" && errors.Is(err, auth.ErrFactor):
		status = http.StatusForbidden
		code = "factor_invalid"
	case errors.Is(err, auth.ErrRateLimited):
		status = http.StatusTooManyRequests
		code = "rate_limited"
		message = auth.ErrRateLimited.Error()
	case errors.Is(err, auth.ErrPasskeysRemain):
		status = http.StatusConflict
		code = "passkeys_remain"
		message = auth.ErrPasskeysRemain.Error()
	case errors.Is(err, auth.ErrSecurityUnavailable):
		status = http.StatusServiceUnavailable
		code = "authentication_unavailable"
		message = auth.ErrSecurityUnavailable.Error()
	case !errors.Is(err, auth.ErrFactor):
		status = http.StatusInternalServerError
		code = "authentication_unconfirmed"
		message = "结果未确认，请重新登录核实"
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"error": message, "code": code})
}
func (s *Server) securityMutationResult(c *gin.Context, err error, action string, relogin bool) {
	if err != nil {
		s.securityError(c, err, action)
		return
	}
	if relogin {
		clearSessionCookie(c, s.cookieSecure)
		s.clearAuthFlows(c)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "relogin": relogin})
}
func (s *Server) securityLoginResult(c *gin.Context, u *auth.User, token string, err error) {
	if err != nil {
		s.clearAuthFlows(c)
		s.securityError(c, err, "auth.factor")
		return
	}
	s.clearAuthFlows(c)
	setSessionCookie(c, token, s.sessionTTL, s.cookieSecure)
	c.JSON(http.StatusOK, userJSON(u))
}
func (s *Server) handleGitHubCallback(c *gin.Context) {
	state := c.Query("state")
	loginState := cookieValue(c, oauthCookie)
	bindState := cookieValue(c, oauthBindCookie)
	bind := state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(bindState)) == 1
	valid := bind || state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(loginState)) == 1
	s.clearAuthFlows(c)
	if !valid {
		c.Redirect(http.StatusSeeOther, "/login?oauth=failed")
		return
	}
	if c.Query("error") != "" || c.Query("code") == "" {
		_ = s.auth.CancelFlows(c.Request.Context(), state)
		_ = s.auth.SecurityFailure(c.Request.Context(), actorFrom(c), "auth.github", auth.ErrFactor)
		c.Redirect(http.StatusSeeOther, "/login?oauth=cancelled")
		return
	}
	u, token, err := s.auth.FinishGitHub(c.Request.Context(), state, cookieValue(c, sessionCookie), c.Query("code"), bind)
	_ = u
	if errors.Is(err, auth.ErrSecondFactor) {
		clearSessionCookie(c, s.cookieSecure)
		s.setFlowCookie(c, pendingCookie, token)
		c.Redirect(http.StatusSeeOther, "/login?oauth=mfa")
		return
	}
	if err != nil {
		_ = s.auth.SecurityFailure(c.Request.Context(), nil, "auth.github", err)
		c.Redirect(http.StatusSeeOther, "/login?oauth=failed")
		return
	}
	if bind {
		clearSessionCookie(c, s.cookieSecure)
		c.Redirect(http.StatusSeeOther, "/login?oauth=bound")
		return
	}
	setSessionCookie(c, token, s.sessionTTL, s.cookieSecure)
	c.Redirect(http.StatusSeeOther, "/login?oauth=success")
}
