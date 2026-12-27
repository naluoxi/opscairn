package api

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func (s *Server) registerAIExecutionRoutes(ai *gin.RouterGroup) {
	group := ai.Group("/conversations/:conversation_id/execution", func(c *gin.Context) {
		if s.ai.Execution() == nil {
			c.AbortWithStatusJSON(503, gin.H{"error": "执行服务未启用", "code": "execution_unavailable"})
		}
		c.Header("Cache-Control", "private, no-store")
	})
	group.GET("", func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		mode, version, err := s.ai.Execution().ModeState(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			aiError(c, err)
			return
		}
		items, err := s.ai.Execution().Approvals(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, gin.H{"mode": mode, "mode_version": version, "operations": items})
	})
	group.GET("/events", s.handleAIExecutionProgress)
	group.POST("/background/:execution_id/stop", sameOriginMutation(), func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		executionID, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		ctx, actor := c.Request.Context(), actorFrom(c)
		if err := s.ai.CheckConversation(ctx, actor, conversation); err != nil {
			aiError(c, err)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.Execution().CancelBackgroundShell(ctx, actor, token, conversation, executionID); err != nil {
			aiError(c, err)
			return
		}
		c.Status(http.StatusAccepted)
	})
	s.registerAIFileUndoRoutes(group)
	s.registerPrivateInputs(group)
	group.GET("/credentials/:credential_id/download", func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		id, ok := resourceID(c, "credential_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		data, err := s.ai.Execution().CredentialArtifact(c.Request.Context(), actorFrom(c), token, conversation, id)
		if err != nil {
			aiError(c, err)
			return
		}
		defer clear(data)
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="opscairn-credential-%d.txt"`, id))
		c.Data(200, "text/plain; charset=utf-8", data)
	})
	group.PUT("/mode", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in struct {
			Mode            operation.Mode `json:"mode"`
			Confirmed       bool           `json:"confirmed"`
			ExpectedVersion *idgen.Long    `json:"expected_mode_version"`
		}
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		var expected []idgen.Long
		if in.ExpectedVersion != nil {
			expected = append(expected, *in.ExpectedVersion)
		}
		if err := s.ai.Execution().SetMode(c.Request.Context(), actorFrom(c), token, id, in.Mode, in.Confirmed, expected...); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
	group.POST("/personal-access", sameOriginMutation(), func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in struct {
			Tool  idgen.ID                      `json:"tool_id"`
			Allow *bool                         `json:"allow"`
			Items []operation.PersonalSelection `json:"items"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
		if c.ShouldBindJSON(&in) != nil || in.Allow == nil || in.Tool <= 0 {
			aiError(c, aichat.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.Execution().DecidePersonalAccess(c.Request.Context(), actorFrom(c), token, conversation, in.Tool, *in.Allow, in.Items); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
	group.POST("/decisions", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in struct {
			ID                   idgen.ID `json:"id"`
			Digest               string   `json:"digest"`
			Approve              *bool    `json:"approve"`
			RegistrationPassword string   `json:"registration_password,omitempty"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024)
		if c.ShouldBindJSON(&in) != nil || in.ID <= 0 || in.Approve == nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.Execution().DecideWithPassword(c.Request.Context(), actorFrom(c), token, id, in.ID, in.Digest, *in.Approve, in.RegistrationPassword); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
}
