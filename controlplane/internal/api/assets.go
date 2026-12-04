package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func (s *Server) registerAssetRoutes(group *gin.RouterGroup) {
	group.GET("/asset-groups", s.handleGroups)
	admin := group.Group("", s.requireUserAdmin())
	admin.POST("/hosts", sameOriginMutation(), s.handleHostSave)
	admin.PUT("/hosts/:host_id", sameOriginMutation(), s.handleHostSave)
	admin.DELETE("/hosts/:host_id", sameOriginMutation(), s.handleHostRemove)
	admin.PATCH("/hosts/:host_id/group", sameOriginMutation(), s.handleHostMove)
	admin.POST("/asset-groups", sameOriginMutation(), s.handleGroupSave)
	admin.PUT("/asset-groups/:group_id", sameOriginMutation(), s.handleGroupSave)
	admin.DELETE("/asset-groups/:group_id", sameOriginMutation(), s.handleGroupDelete)
	admin.PUT("/hosts/:host_id/grants/:user_id", sameOriginMutation(), s.handleHostGrant)
	admin.POST("/hosts/:host_id/rdp/certificate-review", sameOriginMutation(), s.handleRDPCertificateReview)
	admin.POST("/hosts/:host_id/rdp/certificate", sameOriginMutation(), s.handleRDPCertificateConfirm)
	group.GET("/hosts/:host_id/desktops", s.handleDesktopConnections)
	admin.POST("/hosts/:host_id/rdp/:connection_id/certificate-review", sameOriginMutation(), s.handleRDPCertificateReview)
	admin.POST("/hosts/:host_id/rdp/:connection_id/certificate", sameOriginMutation(), s.handleRDPCertificateConfirm)
	admin.POST("/hosts/:host_id/rdp", sameOriginMutation(), s.handleRDPConfig)
	admin.GET("/hosts/:host_id/rdp/:connection_id", s.handleRDPConfig)
	admin.PUT("/hosts/:host_id/rdp/:connection_id", sameOriginMutation(), s.handleRDPConfig)
	admin.DELETE("/hosts/:host_id/rdp/:connection_id", sameOriginMutation(), s.handleRDPConfig)
	admin.POST("/hosts/:host_id/vnc", sameOriginMutation(), s.handleVNCConfig)
	admin.GET("/hosts/:host_id/vnc/:connection_id", s.handleVNCConfig)
	admin.PUT("/hosts/:host_id/vnc/:connection_id", sameOriginMutation(), s.handleVNCConfig)
	admin.DELETE("/hosts/:host_id/vnc/:connection_id", sameOriginMutation(), s.handleVNCConfig)
	admin.GET("/hosts/:host_id/rdp", s.handleRDPConfig)
	admin.PUT("/hosts/:host_id/rdp", sameOriginMutation(), s.handleRDPConfig)
	admin.DELETE("/hosts/:host_id/rdp", sameOriginMutation(), s.handleRDPConfig)
	admin.GET("/hosts/:host_id/vnc", s.handleVNCConfig)
	admin.PUT("/hosts/:host_id/vnc", sameOriginMutation(), s.handleVNCConfig)
	admin.DELETE("/hosts/:host_id/vnc", sameOriginMutation(), s.handleVNCConfig)
	admin.GET("/credentials", s.handleCredentials)
	admin.POST("/credentials", sameOriginMutation(), s.handleCredentialCreate)
	admin.PATCH("/credentials/:credential_id", sameOriginMutation(), s.handleCredentialRename)
	admin.DELETE("/credentials/:credential_id", sameOriginMutation(), s.handleCredentialDelete)
}

func resourceID(c *gin.Context, key string) (idgen.ID, bool) {
	value, err := strconv.ParseInt(c.Param(key), 10, 64)
	if err != nil || value <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "资源 ID 无效"})
		return 0, false
	}
	return idgen.ID(value), true
}

func assetError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrAuditUnavailable):
		c.JSON(503, gin.H{"error": auth.ErrAuditUnavailable.Error(), "code": "audit_unavailable"})
	case errors.Is(err, inventory.ErrInvalid):
		c.JSON(400, gin.H{"error": err.Error()})
	case errors.Is(err, inventory.ErrConflict):
		c.JSON(409, gin.H{"error": err.Error()})
	case errors.Is(err, inventory.ErrNotFound):
		c.JSON(404, gin.H{"error": err.Error()})
	case errors.Is(err, authz.ErrDenied):
		c.JSON(403, gin.H{"error": "仅管理员可管理资产"})
	default:
		log.Printf("[assets] operation failed: %v", err)
		c.JSON(500, gin.H{"error": "资产管理操作失败"})
	}
}

func (s *Server) handleGroups(c *gin.Context) {
	groups, err := s.inventory.Groups(c.Request.Context(), actorFrom(c))
	if err != nil {
		assetError(c, err)
		return
	}
	c.JSON(200, groups)
}

func (s *Server) handleHostSave(c *gin.Context) {
	var id idgen.ID
	if c.Param("host_id") != "" {
		var ok bool
		id, ok = resourceID(c, "host_id")
		if !ok {
			return
		}
	}
	var input inventory.HostInput
	if c.ShouldBindJSON(&input) != nil {
		assetError(c, inventory.ErrInvalid)
		return
	}
	id, err := s.inventory.SaveHost(c.Request.Context(), actorFrom(c), id, input)
	if err != nil {
		assetError(c, err)
		return
	}
	if input.AllowPersonalSpaceMount != nil && !*input.AllowPersonalSpaceMount {
		s.personalSpace.RevokeAssetMounts(id)
	}
	c.JSON(200, gin.H{"host_id": id})
}

func (s *Server) handleHostMove(c *gin.Context) {
	id, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	var input struct {
		GroupID json.RawMessage `json:"group_id"`
	}
	var groupID *idgen.ID
	if c.ShouldBindJSON(&input) != nil || json.Unmarshal(input.GroupID, &groupID) != nil || (groupID != nil && *groupID <= 0) {
		assetError(c, inventory.ErrInvalid)
		return
	}
	if err := s.inventory.MoveHost(c.Request.Context(), actorFrom(c), id, groupID); err != nil {
		assetError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleGroupSave(c *gin.Context) {
	var id idgen.ID
	if c.Param("group_id") != "" {
		var ok bool
		id, ok = resourceID(c, "group_id")
		if !ok {
			return
		}
	}
	var input inventory.Group
	if c.ShouldBindJSON(&input) != nil {
		assetError(c, inventory.ErrInvalid)
		return
	}
	id, err := s.inventory.SaveGroup(c.Request.Context(), actorFrom(c), id, input)
	if err != nil {
		assetError(c, err)
		return
	}
	c.JSON(200, gin.H{"id": id})
}

func (s *Server) handleGroupDelete(c *gin.Context) {
	id, ok := resourceID(c, "group_id")
	if !ok {
		return
	}
	if err := s.inventory.DeleteGroup(c.Request.Context(), actorFrom(c), id); err != nil {
		assetError(c, err)
		return
	}
	c.Status(204)
}

func (s *Server) handleHostRemove(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	agents, err := s.inventory.RemoveHost(c.Request.Context(), actorFrom(c), host)
	var dependencies *inventory.GatewayDependenciesError
	if errors.As(err, &dependencies) {
		c.JSON(http.StatusConflict, gin.H{"error": dependencies.Error(), "code": "asset_gateway_in_use", "dependencies": dependencies.Items})
		return
	}
	if err != nil {
		assetError(c, err)
		return
	}
	for _, agent := range agents {
		s.hub.DisconnectAgent(agent)
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handleHostGrant(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	user, ok := resourceID(c, "user_id")
	if !ok {
		return
	}
	var input struct {
		Visible          *bool      `json:"visible"`
		AgentTerminal    bool       `json:"agent_terminal"`
		SSHConnectionIDs []idgen.ID `json:"ssh_connection_ids"`
		VNCDesktop       bool       `json:"vnc_desktop"`
		RDPDesktop       bool       `json:"rdp_desktop"`
		DockerView       bool       `json:"docker_view"`
		DockerLogs       bool       `json:"docker_logs"`
		DockerControl    bool       `json:"docker_control"`
		VNCConnectionIDs []idgen.ID `json:"vnc_connection_ids"`
		RDPConnectionIDs []idgen.ID `json:"rdp_connection_ids"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Visible == nil {
		userError(c, authz.ErrInvalid)
		return
	}
	err := s.accessManager().SetHostGrant(c.Request.Context(), actorFrom(c), user, authz.Grant{HostID: host, AgentTerminal: input.AgentTerminal, SSHConnectionIDs: input.SSHConnectionIDs, VNCDesktop: input.VNCDesktop, RDPDesktop: input.RDPDesktop, VNCConnectionIDs: input.VNCConnectionIDs, RDPConnectionIDs: input.RDPConnectionIDs, DockerView: input.DockerView, DockerLogs: input.DockerLogs, DockerControl: input.DockerControl}, *input.Visible)
	if err != nil {
		userError(c, err)
		return
	}
	c.Status(204)
}

func (s *Server) handleCredentials(c *gin.Context) {
	if s.ssh == nil {
		c.JSON(503, gin.H{"error": "SSH 服务未配置"})
		return
	}
	items, err := s.ssh.Credentials(c.Request.Context(), actorFrom(c))
	if err != nil {
		sshError(c, err)
		return
	}
	c.JSON(200, gin.H{"enabled": s.ssh.Enabled(), "credentials": items})
}

func (s *Server) handleCredentialCreate(c *gin.Context) {
	if s.ssh == nil {
		c.JSON(503, gin.H{"error": "SSH 服务未配置"})
		return
	}
	var input sshaccess.CredentialInput
	if c.ShouldBindJSON(&input) != nil {
		sshError(c, sshaccess.ErrInvalid)
		return
	}
	item, err := s.ssh.CreateCredential(c.Request.Context(), actorFrom(c), input)
	if err != nil {
		sshError(c, err)
		return
	}
	c.JSON(201, item)
}

func (s *Server) handleCredentialRename(c *gin.Context) {
	if s.ssh == nil {
		c.JSON(503, gin.H{"error": "SSH 服务未配置"})
		return
	}
	id, ok := resourceID(c, "credential_id")
	if !ok {
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if c.ShouldBindJSON(&input) != nil {
		sshError(c, sshaccess.ErrInvalid)
		return
	}
	if err := s.ssh.RenameCredential(c.Request.Context(), actorFrom(c), id, input.Name); err != nil {
		sshError(c, err)
		return
	}
	c.Status(204)
}

func (s *Server) handleCredentialDelete(c *gin.Context) {
	if s.ssh == nil {
		c.JSON(503, gin.H{"error": "SSH 服务未配置"})
		return
	}
	id, ok := resourceID(c, "credential_id")
	if !ok {
		return
	}
	if err := s.ssh.DeleteCredential(c.Request.Context(), actorFrom(c), id); err != nil {
		sshError(c, err)
		return
	}
	c.Status(204)
}

func desktopRouteID(c *gin.Context, host idgen.ID) (idgen.ID, bool) {
	if c.Param("connection_id") == "" {
		return host, true
	}
	return resourceID(c, "connection_id")
}

func (s *Server) handleDesktopConnections(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	manager, ok := s.authz.(*authz.Service)
	if !ok {
		c.JSON(http.StatusOK, []authz.DesktopConnection{})
		return
	}
	items, err := manager.DesktopConnections(c.Request.Context(), actorFrom(c), host)
	if err != nil {
		userError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, items)
}
