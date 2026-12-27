package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerUserRoutes(group *gin.RouterGroup) {
	admin := group.Group("/users", s.requireUserAdmin())
	admin.GET("", s.handleUsers)
	admin.POST("", sameOriginMutation(), s.handleUserCreate)
	admin.PATCH("/:user_id", sameOriginMutation(), s.handleUserUpdate)
	admin.DELETE("/:user_id", sameOriginMutation(), s.handleUserRemove)
	admin.POST("/:user_id/password", sameOriginMutation(), s.handleUserPassword)
	admin.GET("/:user_id/grants", s.handleUserGrants)
	admin.PUT("/:user_id/grants", sameOriginMutation(), s.handleUserGrantsReplace)
}

func (s *Server) requireUserAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		manager, ok := s.authz.(*authz.Service)
		if !ok || s.authDisabled {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "用户管理需要登录认证"})
			return
		}
		allowed, err := manager.IsAdmin(c.Request.Context(), actorFrom(c))
		if err != nil || !allowed {
			if auditErr := s.auditSensitiveAdminDenial(c, err); auditErr != nil {
				c.AbortWithStatusJSON(503, gin.H{"error": auth.ErrAuditUnavailable.Error(), "code": "audit_unavailable"})
				return
			}
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "仅管理员可管理用户及授权"})
		}
	}
}

func (s *Server) accessManager() *authz.Service {
	return s.authz.(*authz.Service)
}

func userError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := "用户管理操作失败"
	switch {
	case errors.Is(err, auth.ErrAuditUnavailable):
		status, message = http.StatusServiceUnavailable, auth.ErrAuditUnavailable.Error()
	case errors.Is(err, auth.ErrFactor):
		c.JSON(http.StatusBadRequest, gin.H{"error": "验证失败或已过期，请重新开始", "code": "authentication_failed"})
		return
	case errors.Is(err, authz.ErrDenied):
		status, message = http.StatusForbidden, err.Error()
	case errors.Is(err, authz.ErrInvalid):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, authz.ErrGrantConflict):
		grantConflict(c)
		return
	case errors.Is(err, authz.ErrConflict):
		status, message = http.StatusConflict, err.Error()
	case errors.Is(err, authz.ErrNotFound):
		status, message = http.StatusNotFound, err.Error()
	default:
		log.Printf("[users] operation failed: %v", err)
	}
	c.JSON(status, gin.H{"error": message})
}

func targetUser(c *gin.Context) (idgen.ID, bool) {
	id, err := strconv.ParseInt(c.Param("user_id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "用户 ID 无效"})
		return 0, false
	}
	return idgen.ID(id), true
}

func (s *Server) handleUsers(c *gin.Context) {
	users, err := s.accessManager().Users(c.Request.Context(), actorFrom(c))
	if err != nil {
		userError(c, err)
		return
	}
	c.JSON(http.StatusOK, users)
}

func (s *Server) handleUserCreate(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Role     string `json:"role"`
		Password string `json:"password"`
	}
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "用户参数无效"})
		return
	}
	user, err := s.accessManager().CreateUser(c.Request.Context(), actorFrom(c), req.Username, req.Role, req.Password)
	if err != nil {
		userError(c, err)
		return
	}
	c.JSON(http.StatusCreated, user)
}

func (s *Server) handleUserUpdate(c *gin.Context) {
	id, ok := targetUser(c)
	if !ok {
		return
	}
	var req struct {
		Role             string `json:"role"`
		Enabled          *bool  `json:"enabled"`
		SSHAccessEnabled *bool  `json:"ssh_access_enabled"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "角色与启用状态必须同时提供"})
		return
	}
	if err := s.accessManager().UpdateUser(c.Request.Context(), actorFrom(c), id, req.Role, *req.Enabled, req.SSHAccessEnabled); err != nil {
		userError(c, err)
		return
	}
	if s.sshGateway != nil && (!*req.Enabled || req.SSHAccessEnabled != nil && !*req.SSHAccessEnabled) {
		s.sshGateway.RecheckAccount(id)
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleUserPassword(c *gin.Context) {
	id, ok := targetUser(c)
	if !ok {
		return
	}
	var req struct {
		Password string `json:"password"`
		Ticket   string `json:"ticket"`
	}
	if !decodeSecurityInput(c, &req) {
		return
	}
	err := s.accessManager().ResetPassword(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), id, req.Password, req.Ticket)
	switch {
	case err == nil:
		c.Status(http.StatusNoContent)
	case errors.Is(err, auth.ErrStepUpRequired):
		s.securityError(c, err, "user.password.reset")
	default:
		userError(c, err)
	}
}

func (s *Server) handleUserRemove(c *gin.Context) {
	id, ok := targetUser(c)
	if !ok {
		return
	}
	err := s.accessManager().RemoveUser(c.Request.Context(), actorFrom(c), id)
	switch {
	case errors.Is(err, authz.ErrRemoveSelf):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "user_remove_self"})
	case errors.Is(err, authz.ErrConflict):
		c.JSON(http.StatusConflict, gin.H{"error": "不能移除最后一个可用管理员", "code": "user_remove_last_admin"})
	case err != nil:
		userError(c, err)
	default:
		c.Status(http.StatusNoContent)
	}
}

func (s *Server) handleUserGrants(c *gin.Context) {
	id, ok := targetUser(c)
	if !ok {
		return
	}
	grants, err := s.accessManager().Grants(c.Request.Context(), actorFrom(c), id)
	if err != nil {
		userError(c, err)
		return
	}
	c.JSON(http.StatusOK, grants)
}

func (s *Server) handleUserGrantsReplace(c *gin.Context) {
	id, ok := targetUser(c)
	if !ok {
		return
	}
	var req struct {
		Grants   []authz.Grant `json:"grants"`
		Expected []authz.Grant `json:"expected"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Grants == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供完整授权列表（空数组表示撤销全部）"})
		return
	}
	if err := s.accessManager().ReplaceGrantsIfCurrent(c.Request.Context(), actorFrom(c), id, req.Grants, req.Expected); err != nil {
		userError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Production uses the same authorization service for admission and revocation.
// Explicit development bypass/tests retain their injected authorizer.
func (s *Server) beginTerminal(ctx context.Context, c *gin.Context, host idgen.ID, action authz.Action, start func(context.Context) error) (context.Context, func(), error) {
	return s.beginTargetSession(ctx, c, host, action, 0, start)
}

func (s *Server) beginTargetSession(ctx context.Context, c *gin.Context, host idgen.ID, action authz.Action, connection idgen.ID, start func(context.Context) error) (context.Context, func(), error) {
	actor := actorFrom(c)
	if manager, ok := s.authz.(*authz.Service); ok {
		token, _ := c.Cookie(sessionCookie)
		if action == authz.SSHTerminal {
			return manager.BeginSSHSession(ctx, actor, host, connection, token, start)
		}
		return manager.BeginSession(ctx, actor, host, action, token, start)
	}
	var allowed bool
	var err error
	if action == authz.SSHTerminal {
		allowed, err = authz.CanUseSSH(ctx, s.authz, actor, host, connection)
	} else {
		allowed, err = s.authz.CanPerformHost(ctx, actor, host, action)
	}
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, authz.ErrDenied
	}
	if err := start(ctx); err != nil {
		return nil, nil, err
	}
	return ctx, func() {}, nil
}

// Sensitive write denials are events; ordinary read/poll denials are not a
// per-request audit stream. No body, credential value or cookie is recorded.
func (s *Server) auditSensitiveAdminDenial(c *gin.Context, authorizationErr error) error {
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
		return nil
	}
	path := c.FullPath()
	var key, resourceType, changeKind string
	switch {
	case path == "/api/hosts/:host_id" && c.Request.Method == http.MethodDelete:
		key, resourceType, changeKind = "host_id", "asset", "asset_removal"
	case path == "/api/users/:user_id" && c.Request.Method == http.MethodDelete:
		key, resourceType, changeKind = "user_id", "user", "user_removal"
	case strings.HasSuffix(path, "/rdp"), strings.HasSuffix(path, "/rdp/certificate"), strings.HasSuffix(path, "/rdp/certificate-review"):
		key, resourceType, changeKind = "host_id", "asset", "rdp_target"
	case strings.HasSuffix(path, "/vnc"):
		key, resourceType, changeKind = "host_id", "asset", "vnc_target"
	case strings.HasSuffix(path, "/agent-monitoring-cleanup"):
		key, resourceType, changeKind = "host_id", "asset", "agent_monitoring_cleanup"
	case strings.HasSuffix(path, "/agent-retirement"):
		key, resourceType, changeKind = "host_id", "asset", "agent_retirement"
	case strings.HasSuffix(path, "/agent-enrollment"):
		key, resourceType, changeKind = "host_id", "asset", "web_enrollment"
	case strings.HasPrefix(path, "/api/agent/ca"):
		resourceType, changeKind = "certificate_authority", "ca_management"
	case strings.HasPrefix(path, "/api/credentials"):
		key, resourceType, changeKind = "credential_id", "credential", "credential_management"
	case strings.HasPrefix(path, "/api/database-drivers"):
		resourceType, changeKind = "system_setting", "database_driver"
	case path == "/api/ssh-gateway/protection", path == "/api/ssh-gateway/protection/bans":
		resourceType, changeKind = "system_setting", "ssh_protection"
	case path == "/api/users/:user_id/database-grants":
		key, resourceType, changeKind = "user_id", "user", "database_management"
	case strings.HasPrefix(path, "/api/databases"):
		key, resourceType, changeKind = "database_id", "database_connection", "database_management"
	case strings.HasSuffix(path, "/password"):
		key, resourceType, changeKind = "user_id", "user", "password_reset"
	default:
		return nil
	}
	actor := actorFrom(c)
	if actor == nil || actor.ID <= 0 {
		return nil
	}
	target := c.Param(key)
	if id, err := strconv.ParseInt(target, 10, 64); err != nil || id <= 0 {
		target = ""
	} else {
		target = strconv.FormatInt(id, 10)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	detail := auth.AuditDetail{ActorID: actor.ID, ActorType: "user", Outcome: "denied", ReasonCode: "access_denied", Context: c.Request.Method + " " + path}
	// Do not look up a resource name for an unauthorized target ID.
	detail.ResourceType, detail.ChangeKind = resourceType, changeKind
	if authorizationErr != nil {
		detail.Outcome, detail.ReasonCode = "unknown", "storage_error"
	}
	return s.auth.AuditEvent(ctx, actor.Username, "authz.denied", target, detail)
}
