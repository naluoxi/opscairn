package api

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

func (s *Server) WithAgentEnrollment(service *enrollment.Service, installer *agentinstall.Service, settings config.Enrollment) *Server {
	s.enrollment, s.installer = service, installer
	s.installationWebURL = settings.PublicURL
	s.installationEndpointError = settings.ValidateAgentEndpoint()
	return s
}

const noTrustedInstallationOrigin = "请从 Panel 页面同源生成命令，或配置 enrollment.public_url 为可下载 Agent 的完整 HTTP 或 HTTPS 地址"

func (s *Server) installationConfigurationError() string {
	if s.installationEndpointError != nil {
		return s.installationEndpointError.Error()
	}
	if s.installer == nil {
		return "请提供匹配的 Agent 安装产物，或配置 enrollment.artifacts_dir"
	}
	return ""
}

func (s *Server) installationURL(request *http.Request, pageOrigin string) string {
	if s.installationWebURL != "" {
		return s.installationWebURL
	}
	return verifiedInstallationOrigin(request, pageOrigin)
}

func verifiedInstallationOrigin(request *http.Request, pageOrigin string) string {
	origins := request.Header.Values("Origin")
	if len(origins) != 1 || origins[0] != pageOrigin {
		return ""
	}
	if site := request.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return ""
	}
	u, err := config.ParseInstallationWebURL(pageOrigin)
	if err != nil || u.Path != "" || pageOrigin != u.Scheme+"://"+u.Host || !strings.EqualFold(u.Host, request.Host) ||
		(request.TLS != nil && u.Scheme != "https") {
		return ""
	}
	return pageOrigin
}

func (s *Server) installationRequiresCAPin(request *http.Request, pageOrigin, publicURL string) bool {
	// Behind a TLS terminator, the validated HTTPS Origin and Secure session
	// cookie establish the browser delivery boundary. Never infer it from
	// forwarded headers or a client assertion about a secure context.
	verifiedHTTPS := strings.HasPrefix(verifiedInstallationOrigin(request, pageOrigin), "https://") &&
		(request.TLS != nil || s.cookieSecure)
	return !strings.HasPrefix(publicURL, "https://") || !verifiedHTTPS
}

func (s *Server) registerAgentDownloads(group *gin.RouterGroup) {
	group.GET("/agent/ca.pem", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil || s.enrollment == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		bundle, err := s.enrollment.Authorities().EnrollmentPublicBundle(c.Request.Context())
		if err != nil {
			c.JSON(503, gin.H{"error": "Agent 公共 CA 暂不可用"})
			return
		}
		c.Data(200, "application/x-pem-file", bundle)
	})
	group.GET("/agent/install.sh", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		script, err := s.installer.Script()
		if err != nil {
			c.JSON(503, gin.H{"error": "安装脚本不可用"})
			return
		}
		c.Data(200, "text/x-shellscript; charset=utf-8", script)
	})
	group.GET("/agent/install-macos.sh", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		targets := s.installer.MacOSTargets()
		if len(targets) == 0 {
			c.JSON(503, gin.H{"error": "macOS Agent 安装脚本不可用"})
			return
		}
		c.Data(200, "text/x-shellscript; charset=utf-8", s.installer.MacOSScript(targets))
	})
	group.GET("/agent/update-windows.ps1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		c.Data(200, "text/x-shellscript; charset=utf-8", []byte(agentinstall.WindowsUpdateScript()))
	})
	group.GET("/agent/install-windows.ps1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		targets := s.installer.WindowsTargets()
		if len(targets) == 0 {
			c.JSON(503, gin.H{"error": "Windows Agent 安装脚本不可用"})
			return
		}
		c.Data(200, "text/plain; charset=utf-8", agentinstall.WindowsScript(targets))
	})
	group.GET("/agent/manifest", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		c.JSON(200, s.installer.Manifest())
	})
	group.GET("/agent/artifacts/:filename", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.installer == nil {
			c.JSON(503, gin.H{"error": "Agent 安装服务未配置"})
			return
		}
		select {
		case s.fileSlots <- struct{}{}:
			defer func() { <-s.fileSlots }()
		default:
			c.Status(http.StatusTooManyRequests)
			return
		}
		file, target, err := s.installer.OpenArtifact(c.Param("filename"))
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(404, gin.H{"error": "该平台 Agent 产物尚未提供"})
			return
		}
		if err != nil {
			c.JSON(503, gin.H{"error": "Agent 产物校验失败或暂不可用"})
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			c.Status(503)
			return
		}
		c.Header("ETag", "\""+target.SHA256+"\"")
		http.ServeContent(c.Writer, c.Request, target.Filename, info.ModTime(), file)
	})
}

func enrollmentError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, enrollment.ErrAgentLifecycleInvalid):
		c.JSON(400, gin.H{"error": err.Error(), "code": "invalid_agent_lifecycle"})
	case errors.Is(err, enrollment.ErrAgentLifecycleConflict):
		c.JSON(409, gin.H{"error": err.Error(), "code": "agent_lifecycle_changed"})
	case errors.Is(err, enrollment.ErrAgentReplacementRequired):
		c.JSON(409, gin.H{"error": err.Error(), "code": "agent_replacement_required"})
	case errors.Is(err, pki.ErrLifecycleDenied):
		c.JSON(403, gin.H{"error": "仅管理员可管理 Agent 接入与证书"})
	case errors.Is(err, sql.ErrNoRows):
		c.JSON(404, gin.H{"error": "资产不存在"})
	case errors.Is(err, enrollment.ErrEnrollmentPending):
		c.JSON(409, gin.H{"error": err.Error(), "code": "enrollment_pending"})
	case errors.Is(err, enrollment.ErrAgentBound):
		c.JSON(409, gin.H{"error": err.Error(), "code": "agent_bound"})
	case errors.Is(err, pki.ErrLifecycleConflict):
		c.JSON(409, gin.H{"error": err.Error()})
	case errors.Is(err, auth.ErrAuditUnavailable):
		c.JSON(503, gin.H{"error": auth.ErrAuditUnavailable.Error()})
	default:
		c.JSON(503, gin.H{"error": "操作结果未确认，请刷新状态核实，勿自动重试"})
	}
}

func decodeEnrollmentInput(c *gin.Context, value any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		enrollmentError(c, enrollment.ErrAgentLifecycleInvalid)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		enrollmentError(c, enrollment.ErrAgentLifecycleInvalid)
		return false
	}
	return true
}

func (s *Server) registerAgentEnrollmentRoutes(group *gin.RouterGroup) {
	admin := group.Group("", s.requireUserAdmin(), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if s.enrollment == nil {
			c.AbortWithStatusJSON(503, gin.H{"error": "Agent 接入服务不可用"})
		}
	})
	s.registerAgentUpdates(admin)
	admin.GET("/hosts/:host_id/agent-enrollment", func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		status, err := s.enrollment.WebStatus(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			enrollmentError(c, err)
			return
		}
		version := ""
		platforms := []string{}
		windows := []string{}
		macOS := []string{}
		if s.installer != nil {
			manifest := s.installer.Manifest()
			version = manifest.Version
			for _, target := range manifest.Targets {
				if target.OS != "linux" {
					continue
				}
				if s.installer.Available(target) {
					platforms = append(platforms, target.Arch)
				}
			}
			for _, target := range s.installer.WindowsTargets() {
				windows = append(windows, target.Arch)
			}
			for _, target := range s.installer.MacOSTargets() {
				macOS = append(macOS, target.Arch)
			}
		}
		configurationError := s.installationConfigurationError()
		response := gin.H{"bound": status.Bound, "pending": status.Pending, "agent_id": status.AgentID,
			"retired_agent_id": status.RetiredAgentID, "configured": configurationError == "", "configuration_error": configurationError,
			"version": version, "platforms": platforms, "windows_available": len(windows) != 0, "windows_architectures": windows,
			"macos_architectures": macOS,
			"agent_version":       status.AgentVersion, "agent_os": status.AgentOS, "agent_arch": status.AgentArch}
		if updates := s.hub.Updates(); updates != nil {
			enabled, state, task, err := updates.Status(c.Request.Context(), id, status.AgentID)
			if err != nil {
				enrollmentError(c, err)
				return
			}
			response["auto_update_enabled"] = enabled
			response["remote_update_state"] = state
			if task != nil {
				response["update_task"] = task
			}
		}
		if target, action := s.installer.UpdateTarget(status.AgentVersion, status.AgentOS, status.AgentArch); status.Bound && action != "" {
			supported := agentinstall.SupportsManualUpdate(target, status.AgentInstallMethod, action, action != agentinstall.Upgrade)
			update := gin.H{"version": version, "command_available": supported}
			if status.AgentInstallMethod == "darwin-launchdaemon" {
				update["macos_system_service"] = true
			}
			if action == agentinstall.Upgrade {
				update["sha256"] = target.SHA256
				response["update"] = update
			} else if supported {
				update["action"] = action
				response["force_update"] = update
			}
		}
		c.JSON(200, response)
	})
	admin.POST("/hosts/:host_id/agent-update-command", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		var request struct {
			AgentID             string `json:"agent_id"`
			DisableRemoteUpdate bool   `json:"disable_remote_update"`
			FromVersion         string `json:"from_version"`
			ToVersion           string `json:"to_version"`
			Force               bool   `json:"force"`
			PageOrigin          string `json:"page_origin"`
		}
		if !decodeEnrollmentInput(c, &request) {
			return
		}
		publicURL := s.installationURL(c.Request, request.PageOrigin)
		if publicURL == "" {
			c.JSON(400, gin.H{"error": noTrustedInstallationOrigin, "code": "enrollment_configuration"})
			return
		}
		status, err := s.enrollment.WebStatus(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			enrollmentError(c, err)
			return
		}
		if !status.Bound || request.AgentID != status.AgentID || request.FromVersion != status.AgentVersion ||
			s.installer == nil || request.ToVersion != s.installer.Manifest().Version {
			enrollmentError(c, enrollment.ErrAgentLifecycleConflict)
			return
		}
		target, action := s.installer.UpdateTarget(status.AgentVersion, status.AgentOS, status.AgentArch)
		if !agentinstall.SupportsManualUpdate(target, status.AgentInstallMethod, action, request.Force) {
			enrollmentError(c, enrollment.ErrAgentLifecycleConflict)
			return
		}
		command, err := s.installer.UpdateCommandWithOptions(publicURL, status.AgentID, status.AgentVersion, target.OS, target.Arch, status.AgentInstallMethod, request.Force, request.DisableRemoteUpdate)
		if err != nil {
			c.JSON(503, gin.H{"error": "Agent 更新包校验失败或暂不可用"})
			return
		}
		c.JSON(200, gin.H{"command": command, "http_download": strings.HasPrefix(publicURL, "http://")})
	})
	admin.POST("/hosts/:host_id/agent-retirement", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		var request struct {
			AgentID string `json:"agent_id"`
		}
		if !decodeEnrollmentInput(c, &request) {
			return
		}
		retirement, err := s.enrollment.RetireAgent(c.Request.Context(), actorFrom(c), id, request.AgentID)
		if err != nil {
			enrollmentError(c, err)
			return
		}
		s.hub.DisconnectAgent(retirement.AgentID)
		c.JSON(200, retirement)
	})
	admin.POST("/hosts/:host_id/agent-enrollment", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		if message := s.installationConfigurationError(); message != "" {
			c.JSON(400, gin.H{"error": message, "code": "enrollment_configuration"})
			return
		}
		var request struct {
			DisableRemoteUpdate bool   `json:"disable_remote_update"`
			Replace             bool   `json:"replace"`
			ReplaceAgentID      string `json:"replace_agent_id"`
			PageOrigin          string `json:"page_origin"`
			Platform            string `json:"platform"`
		}
		if !decodeEnrollmentInput(c, &request) {
			return
		}
		publicURL := s.installationURL(c.Request, request.PageOrigin)
		if publicURL == "" {
			c.JSON(400, gin.H{"error": noTrustedInstallationOrigin, "code": "enrollment_configuration"})
			return
		}
		windows := request.Platform == "windows"
		macOS := request.Platform == "darwin"
		if request.Platform != "" && request.Platform != "linux" && !windows && !macOS {
			c.JSON(400, gin.H{"error": "此平台没有安装命令", "code": "enrollment_platform_unsupported"})
			return
		}
		var windowsTargets, macOSTargets []agentinstall.Target
		if windows {
			windowsTargets = s.installer.WindowsTargets()
			if len(windowsTargets) == 0 {
				c.JSON(503, gin.H{"error": "请先提供包含安装脚本的 Windows Agent 产物"})
				return
			}
			for _, target := range windowsTargets {
				file, _, err := s.installer.OpenArtifact(target.Filename)
				if err != nil {
					c.JSON(503, gin.H{"error": "Windows Agent 产物校验失败"})
					return
				}
				_ = file.Close()
			}
		} else if macOS {
			macOSTargets = s.installer.MacOSTargets()
			if len(macOSTargets) == 0 {
				c.JSON(503, gin.H{"error": "请先提供 macOS Agent 产物"})
				return
			}
			for _, target := range macOSTargets {
				file, _, err := s.installer.OpenArtifact(target.Filename)
				if err != nil {
					c.JSON(503, gin.H{"error": "macOS Agent 产物校验失败"})
					return
				}
				_ = file.Close()
			}
		} else if !s.installer.Ready() {
			c.JSON(503, gin.H{"error": "请先提供校验通过的 Linux Agent 产物"})
			return
		}
		bundle, err := s.enrollment.Authorities().EnrollmentPublicBundle(c.Request.Context())
		if err != nil {
			enrollmentError(c, err)
			return
		}
		pin := ""
		if s.installationRequiresCAPin(c.Request, request.PageOrigin, publicURL) {
			pin = fmt.Sprintf("%x", sha256.Sum256(bundle))
		}
		token, expiry, err := s.enrollment.IssueWebToken(c.Request.Context(), actorFrom(c), id, request.Replace, request.ReplaceAgentID)
		if err != nil {
			enrollmentError(c, err)
			return
		}
		var command string
		if windows {
			command = s.installer.WindowsRecoveryCommand(publicURL, token, pin, windowsTargets, request.ReplaceAgentID, request.DisableRemoteUpdate)
		} else if macOS {
			command = s.installer.MacOSRecoveryCommand(publicURL, token, pin, macOSTargets, request.ReplaceAgentID, request.DisableRemoteUpdate)
		} else if request.ReplaceAgentID != "" {
			command, err = s.installer.ReplacementCommandWithOptions(publicURL, token, pin, request.ReplaceAgentID, request.DisableRemoteUpdate)
			if err != nil {
				enrollmentError(c, err)
				return
			}
		} else {
			command = s.installer.CommandWithOptions(publicURL, token, pin, request.DisableRemoteUpdate)
		}
		c.JSON(201, gin.H{"command": command, "expires_at": expiry, "http_download": strings.HasPrefix(publicURL, "http://")})
	})
	admin.GET("/agent/ca", func(c *gin.Context) {
		status, err := s.enrollment.Authorities().Status(c.Request.Context(), actorFrom(c))
		if err != nil {
			enrollmentError(c, err)
			return
		}
		c.JSON(200, status)
	})
	admin.POST("/agent/ca/:action", sameOriginMutation(), func(c *gin.Context) {
		var request struct {
			Revision idgen.Long `json:"revision"`
		}
		if c.ShouldBindJSON(&request) != nil || request.Revision <= 0 {
			c.JSON(400, gin.H{"error": "请刷新证书状态后再操作"})
			return
		}
		if err := s.enrollment.Authorities().Advance(c.Request.Context(), actorFrom(c), c.Param("action"), request.Revision); err != nil {
			enrollmentError(c, err)
			return
		}
		c.Status(204)
	})
}
