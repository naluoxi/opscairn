// Package api 承载控制端 HTTP 入口处理器。
//
// 认证（Phase 2，D024）：登录/登出/me 三个路由 + RequireAuth 中间件；
// /api/hosts 与 /api/ws/terminal 在受保护组内。开发豁免（auth.disabled，
// 对应 .env 的 AUTH_DISABLED）开启时全部放行为 dev 身份。
//
// 资产与动作授权由注入的 Authorizer 执行。
package api

import (
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/alertnotify"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/panelrelease"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

// Server 是 HTTP API 处理器集合。
type Server struct {
	sandbox         *sandboxapi.Service
	sandboxPort     int
	sandboxEndpoint string
	releases        *panelrelease.Cache
	sshGateway      *sshgate.Service
	oauth           *oauth.Service
	mcp             http.Handler
	enrollment      *enrollment.Service
	installer       *agentinstall.Service
	settings        *systemsettings.Service
	statusSlots     chan struct{}
	fileSlots       chan struct{}
	fileUploadsMu   sync.Mutex
	fileUploads     map[string]*pendingFileUpload
	ai              *aichat.Service
	gateway         *gateway.Service
	guacdAddress    string
	rdpSlots        chan struct{}
	vncVault        *credential.Vault
	vncSessions     sync.Map // asset ID -> active VNC admission
	inventory       *inventory.Store
	onlineThreshold time.Duration
	hub             *agentapi.Hub
	auth            *auth.Service
	authz           authz.Authorizer
	authDisabled    bool
	sessionTTL      time.Duration
	ssh             *sshaccess.Service
	database        *dbworkspace.Service
	cookieSecure    bool
	personalSpace   *personalspace.Service
	memory          *memory.Service
	alerts          *monitoralerts.Service
	alertNotify     *alertnotify.Service
	webConsole      fs.FS
	webConsoleSet   bool

	installationWebURL        string
	installationEndpointError error
}

func NewServer(inv *inventory.Store, onlineThreshold time.Duration, hub *agentapi.Hub, authSvc *auth.Service, authorizer authz.Authorizer, authDisabled bool, sessionTTL time.Duration, cookieSecure bool) *Server {
	if manager, ok := authorizer.(*authz.Service); ok {
		inv.WithManagement(manager, authSvc)
	}
	return &Server{
		statusSlots:     make(chan struct{}, 8),
		rdpSlots:        make(chan struct{}, 8),
		fileSlots:       make(chan struct{}, 32),
		inventory:       inv,
		onlineThreshold: onlineThreshold,
		hub:             hub,
		auth:            authSvc,
		authz:           authorizer,
		authDisabled:    authDisabled,
		sessionTTL:      sessionTTL,
		cookieSecure:    cookieSecure,
	}
}

// WithSSH 在启动装配阶段注入 SSH 服务，不影响已有 Agent 路径。
func (s *Server) WithMCP(handler http.Handler) *Server {
	s.mcp = handler
	return s
}

func (s *Server) WithSSH(service *sshaccess.Service) *Server {
	s.ssh = service
	return s
}

func (s *Server) WithGateway(service *gateway.Service) *Server {
	s.gateway = service
	return s
}

func (s *Server) WithGuacd(loopbackAddress string) *Server {
	s.guacdAddress = loopbackAddress
	return s
}

func (s *Server) WithVNCVault(vault *credential.Vault) *Server {
	s.vncVault = vault
	return s
}

func (s *Server) WithPersonalSpace(service *personalspace.Service) *Server {
	s.personalSpace = service
	return s
}

func (s *Server) WithPanelReleases(releases *panelrelease.Cache) *Server {
	s.releases = releases
	return s
}

func (s *Server) handleAbout(c *gin.Context) {
	actor := actorFrom(c)
	admin := actor != nil && actor.ID > 0 && actor.Enabled && actor.Role == "admin"
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, s.releases.About(agentapi.ServerVersion(), admin))
}

// Register 把各处理器挂到 gin 引擎。
func (s *Server) Register(r *gin.Engine, trustedProxies ...string) error {
	// Gin trusts all peers by default. Apply the Panel's allowlist before registering auth routes.
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		return err
	}
	r.TrustedPlatform = ""
	r.AppEngine = false
	r.ForwardedByClientIP = len(trustedProxies) > 0
	r.RemoteIPHeaders = []string{"X-Forwarded-For"}
	api := r.Group("/api")
	s.registerAuthRoutes(api)
	api.POST("/sandbox/enroll", s.enrollSandbox)
	s.registerAgentDownloads(api)

	// 受保护组：会话认证（或开发豁免）。
	authed := api.Group("", s.RequireAuth())
	s.registerOAuthRoutes(r, api, authed)
	s.registerSSHGatewayRoutes(authed)
	if s.mcp != nil && !s.authDisabled {
		if err := s.registerAgentSetup(api); err != nil {
			return err
		}
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			api.Handle(method, "/mcp", gin.WrapH(s.mcp))
		}
	}
	s.registerPublicMonitor(api, authed)
	authed.GET("/about", s.handleAbout)
	authed.GET("/hosts", s.handleHosts)
	authed.GET("/ws/terminal", s.handleTerminalWS)
	authed.GET("/ws/vnc/:host_id/:connection_id", sameOriginMutation(), s.handleVNCWS)
	authed.GET("/ws/rdp/:host_id/:connection_id", sameOriginMutation(), s.handleRDPWS)
	authed.GET("/hosts/:host_id/rdp-access/:connection_id", s.handleRDPAccess)
	authed.GET("/ws/vnc/:host_id", sameOriginMutation(), s.handleVNCWS)
	authed.GET("/ws/rdp/:host_id", sameOriginMutation(), s.handleRDPWS)
	authed.GET("/hosts/:host_id/rdp-access", s.handleRDPAccess)
	s.registerSSHRoutes(authed)
	s.registerUserRoutes(authed)
	s.registerAssetRoutes(authed)
	s.registerMonitoringRoutes(authed)
	s.registerDashboardRoutes(authed)
	s.registerAlertRoutes(authed)
	s.registerDatabaseRoutes(authed)
	s.registerGatewayRoutes(authed)
	s.registerAIRoutes(authed)
	s.registerSettingRoutes(authed)
	s.registerPreferenceRoutes(authed)
	s.registerAIPreferenceRoutes(authed)
	s.registerAppearanceRoutes(authed)
	s.registerFileRoutes(authed)
	s.registerDockerRoutes(authed)
	s.registerPersonalSpaceRoutes(authed)
	s.registerMemoryRoutes(authed)
	s.registerAuditRoutes(authed)
	s.registerAgentEnrollmentRoutes(authed)

	// API 未匹配时始终返回 JSON，不能落到后续页面的 History 回退。
	r.NoRoute(func(c *gin.Context) {
		if strings.EqualFold(strings.TrimRight(c.Request.URL.Path, "/"), "/oauth/consent") {
			c.Header("Content-Security-Policy", "frame-ancestors 'none'")
			c.Header("X-Frame-Options", "DENY")
			c.Header("Referrer-Policy", "no-referrer")
		}
		if c.Request.URL.Path == "/api" || strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "API endpoint not found"})
			return
		}
		// 页面与构建资源：静态文件命中即返回，其余未知页面路径回退到
		// index.html 交给前端路由（无内嵌产物时保持 404）。
		if s.serveConsoleAsset(c) {
			return
		}
		c.Status(http.StatusNotFound)
	})

	// 公开：内嵌 Vue 产物存在时提供 Web Console 首页，否则保留既有
	// 零构建兜底页面（D109）。
	r.GET("/", s.handleRoot)
	return nil
}

func (s *Server) handleHosts(c *gin.Context) {
	hosts, err := s.inventory.ListHosts(c.Request.Context(), s.onlineThreshold)
	if err != nil {
		log.Printf("[api] failed to list hosts: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "query failed"})
		return
	}

	// 资产级授权（D046）：逐条过 Authorizer 过滤。
	// 具体动作权限单独返回供界面提示，后端仍逐次校验。
	actor := actorFrom(c)
	type hostView struct {
		inventory.HostView
		AgentTerminal   bool `json:"can_agent_terminal"`
		SSHTerminal     bool `json:"can_ssh_terminal"`
		ManageSSH       bool `json:"can_manage_ssh"`
		VNCDesktop      bool `json:"can_vnc"`
		RDPDesktop      bool `json:"can_rdp"`
		DockerView      bool `json:"can_docker_view"`
		DockerLogs      bool `json:"can_docker_logs"`
		DockerControl   bool `json:"can_docker_control"`
		DockerSupported bool `json:"docker_supported"`
	}
	visible := make([]hostView, 0, len(hosts))
	for _, h := range hosts {
		ok, err := s.authz.CanAccessHost(c.Request.Context(), actor, h.HostID)
		if err != nil {
			log.Printf("[api] authorization check failed host_id=%d: %v", h.HostID, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "authorization failed"})
			return
		}
		if ok {
			permissions := []bool{}
			for _, action := range []authz.Action{authz.AgentTerminal, authz.SSHTerminal, authz.ManageSSH, authz.DockerView, authz.DockerLogs, authz.DockerControl} {
				allowed, err := s.authz.CanPerformHost(c.Request.Context(), actor, h.HostID, action)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "authorization failed"})
					return
				}
				permissions = append(permissions, allowed)
			}
			if manager, ok := s.authz.(*authz.Service); ok && !permissions[2] {
				h.SSHCount, err = manager.SSHGrantCount(c.Request.Context(), actor.ID, h.HostID)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "authorization failed"})
					return
				}
				permissions[1] = h.SSHCount > 0
			}
			var vnc, rdp bool
			if !s.authDisabled {
				vnc, err = s.authz.CanPerformHost(c.Request.Context(), actor, h.HostID, authz.VNCDesktop)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "authorization failed"})
					return
				}
			}
			if !s.authDisabled {
				rdp, err = s.authz.CanPerformHost(c.Request.Context(), actor, h.HostID, authz.RDPDesktop)
				if err != nil {
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": "无法校验 RDP 授权"})
					return
				}
			}
			visible = append(visible, hostView{h, permissions[0], permissions[1], permissions[2], vnc, rdp, permissions[3], permissions[4], permissions[5], h.AgentID != nil && s.hub.SupportsDocker(*h.AgentID)})
		}
	}
	writeOrderedAssets(c, s, "hosts", visible, func(h hostView) idgen.ID { return h.HostID })
}

// handleDashboard 提供内嵌的开发版总览页面。
// 正式 Web Console 是 web/ 下的 Vue 工程（D038），本页面作为
// 零构建的兜底视图保留。
func (s *Server) handleDashboard(c *gin.Context) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", dashboardHTML)
}
