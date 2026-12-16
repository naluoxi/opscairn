package api

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
)

func writeAgentUpdating(c *gin.Context) {
	c.JSON(503, gin.H{"code": "agent_updating", "error": agentapi.ErrAgentUpdating.Error()})
}

func (s *Server) registerAgentUpdates(admin *gin.RouterGroup) {
	routes := admin.Group("/hosts/:host_id", sameOriginMutation(), func(c *gin.Context) {
		if s.hub.Updates() == nil {
			c.AbortWithStatusJSON(503, gin.H{"error": "Agent 更新服务不可用"})
		}
	})
	routes.PUT("/agent-auto-update", func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if !decodeEnrollmentInput(c, &input) {
			return
		}
		if input.Enabled == nil {
			enrollmentError(c, enrollment.ErrAgentLifecycleInvalid)
			return
		}
		if err := s.hub.Updates().Enable(c.Request.Context(), id, actorFrom(c), *input.Enabled); err != nil {
			enrollmentError(c, err)
			return
		}
		c.JSON(200, gin.H{"auto_update_enabled": *input.Enabled})
	})
	routes.POST("/agent-updates", func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		var input struct {
			Agent   string `json:"agent_id"`
			From    string `json:"from_version"`
			To      string `json:"to_version"`
			SHA     string `json:"sha256"`
			Confirm bool   `json:"confirm_interrupt"`
		}
		if !decodeEnrollmentInput(c, &input) {
			return
		}
		if !input.Confirm {
			enrollmentError(c, enrollment.ErrAgentLifecycleInvalid)
			return
		}
		task, err := s.hub.Updates().Start(c.Request.Context(), id, actorFrom(c).ID, input.Agent, input.From, input.To, input.SHA)
		if err != nil {
			enrollmentError(c, err)
			return
		}
		c.JSON(202, task)
	})
	routes.POST("/agent-updates/:task_id/resolve", func(c *gin.Context) {
		id, ok := resourceID(c, "host_id")
		if !ok {
			return
		}
		var input struct {
			Agent   string `json:"agent_id"`
			Confirm bool   `json:"confirm_unresolved"`
		}
		if !decodeEnrollmentInput(c, &input) {
			return
		}
		taskID, err := uuid.Parse(c.Param("task_id"))
		if err != nil || !input.Confirm {
			enrollmentError(c, enrollment.ErrAgentLifecycleInvalid)
			return
		}
		task, err := s.hub.Updates().Resolve(c.Request.Context(), id, actorFrom(c).ID, input.Agent, taskID.String())
		if err != nil {
			enrollmentError(c, err)
			return
		}
		c.JSON(200, task)
	})
}
