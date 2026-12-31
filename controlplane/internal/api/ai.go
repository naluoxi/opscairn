package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func (s *Server) WithAI(service *aichat.Service) *Server {
	s.ai = service
	return s
}

func aiError(c *gin.Context, err error) {
	status, message, code := aiErrorDetails(err)
	c.JSON(status, gin.H{"error": message, "code": code})
}

func aiErrorDetails(err error) (int, string, string) {
	status, message := 500, "AI 操作失败"
	code := "internal_error"
	if specific := operation.ExecutionErrorCode(err); specific != "execution_failed" {
		code = specific
	}
	switch {
	case errors.Is(err, ailibrary.ErrInvalid):
		return 400, "文件无效", "library_invalid"
	case errors.Is(err, ailibrary.ErrQuota):
		return 409, "文件库额度不足", "library_quota"
	case errors.Is(err, ailibrary.ErrTooLarge):
		return 413, "文件过大", "library_too_large"
	case errors.Is(err, ailibrary.ErrUnconfirmed):
		return 503, "请先核对文件库", "outcome_unknown"
	case errors.Is(err, agentapi.ErrAgentUpdating):
		return http.StatusServiceUnavailable, agentapi.ErrAgentUpdating.Error(), "agent_updating"
	case errors.Is(err, aichat.ErrMessageStale):
		status, message, code = 409, "本轮已结束，消息未发送", "input_target_finished"
	case errors.Is(err, aichat.ErrMessageConflict):
		status, message, code = 409, "消息状态已变化，请刷新对话", "input_conflict"
	case errors.Is(err, aichat.ErrMessageOutcomeUnknown):
		status, message, code = 503, "请用原请求查询消息状态", "input_outcome_unknown"
	case errors.Is(err, aitools.ErrContextRevoked):
		status, message = 403, aitools.ErrContextRevoked.Error()
		code = "context_revoked"
	case errors.Is(err, authz.ErrDenied):
		status, message = 403, "无权访问"
		code = "access_denied"
	case errors.Is(err, authz.ErrNotFound):
		status, message = 404, "对话或模型不存在"
		code = "not_found"
	case errors.Is(err, aichat.ErrUnavailable):
		status, message = 503, err.Error()
		code = "ai_unavailable"
	case errors.Is(err, aichat.ErrRemote):
		status, message, code = 502, aichat.ErrRemote.Error(), "model_request_failed"
	case errors.Is(err, aichat.ErrIncomplete):
		status, message, code = 502, aichat.ErrIncomplete.Error(), "model_response_incomplete"
	case errors.Is(err, operation.ErrExecution), errors.Is(err, operation.ErrPending):
		status, message = 409, operation.ExecutionErrorMessage(err)
		code = operation.ExecutionErrorCode(err)
	case errors.Is(err, outboundproxy.ErrRoute):
		status, message, code = 502, outboundproxy.ErrRoute.Error(), "model_proxy_failed"
	case errors.Is(err, outboundproxy.ErrInvalid):
		status, message, code = 400, outboundproxy.ErrInvalid.Error(), "invalid_proxy"
	case errors.Is(err, aichat.ErrInvalid):
		status, message = 400, err.Error()
		code = "invalid_arguments"
	case errors.Is(err, aichat.ErrChanged):
		status, message = 409, err.Error()
		code = "configuration_changed"
	case errors.Is(err, aichat.ErrBusy):
		status, message = 429, err.Error()
		code = "ai_busy"
	case errors.Is(err, aichat.ErrLimit):
		status, message = 413, err.Error()
		code = "ai_limit_exceeded"
	}
	return status, message, code
}

func (s *Server) registerAIRoutes(group *gin.RouterGroup) {
	ai := group.Group("/ai", func(c *gin.Context) {
		if s.ai == nil || !s.ai.Enabled() || s.authDisabled {
			c.AbortWithStatusJSON(503, gin.H{"error": "AI 服务需要登录认证和凭据主密钥"})
			return
		}
		limit := int64(128 * 1024)
		if c.Request.Method == "POST" && strings.HasSuffix(c.FullPath(), "/ai/library") {
			limit = 1 << 30
		}
		if c.Request.Method == "POST" && strings.HasSuffix(c.Request.URL.Path, "/messages") {
			limit = 57 * 1024 * 1024
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	})
	s.registerLibrary(ai)
	s.registerAIExecutionRoutes(ai)
	ai.GET("/conversations/:conversation_id/workspace-files/:file_id", s.downloadWorkspace)
	s.registerConversationWorkspace(ai)
	s.registerAIInputRoutes(ai)
	ai.GET("/models", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		items, err := s.ai.Models(c.Request.Context(), actorFrom(c), c.Query("manage") == "1")
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, items)
	})
	save := func(c *gin.Context) {
		var id idgen.ID
		if c.Param("model_id") != "" {
			var ok bool
			id, ok = resourceID(c, "model_id")
			if !ok {
				return
			}
		}
		var in aichat.ModelInput
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		saved, err := s.ai.SaveModel(c.Request.Context(), actorFrom(c), id, in)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, gin.H{"id": saved})
	}
	ai.PUT("/models/:model_id/enabled", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "model_id")
		if !ok {
			return
		}
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if c.ShouldBindJSON(&in) != nil || in.Enabled == nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		if err := s.ai.SetModelEnabled(c.Request.Context(), actorFrom(c), id, *in.Enabled); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
	ai.POST("/models", sameOriginMutation(), save)
	ai.PUT("/models/:model_id", sameOriginMutation(), save)
	ai.GET("/web-source-icons/:source_id", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("Cross-Origin-Resource-Policy", "same-origin")
		c.Header("X-Content-Type-Options", "nosniff")
		site := c.GetHeader("Sec-Fetch-Site")
		if c.Request.URL.RawQuery != "" || (site != "" && site != "same-origin") {
			c.Status(http.StatusNotFound)
			return
		}
		icon, err := s.ai.SourceIcon(c.Request.Context(), actorFrom(c), c.Param("source_id"))
		if err != nil {
			aiError(c, err)
			return
		}
		if len(icon) == 0 {
			c.Status(http.StatusNoContent)
			return
		}
		c.Data(http.StatusOK, "image/png", icon)
	})
	ai.GET("/images/:image_id", func(c *gin.Context) {
		id, ok := resourceID(c, "image_id")
		if !ok {
			return
		}
		media, raw, err := s.ai.Image(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(200, media, raw)
	})
	ai.GET("/conversations", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		archived := c.Query("archived")
		if archived != "" && archived != "false" && archived != "true" {
			aiError(c, aichat.ErrInvalid)
			return
		}
		limit, hasLimit := c.GetQuery("limit")
		cursor, hasCursor := c.GetQuery("cursor")
		search, hasSearch := c.GetQuery("search")
		if hasLimit || hasCursor || hasSearch {
			size := aichat.ConversationPageSize
			if hasLimit {
				var err error
				size, err = strconv.Atoi(limit)
				if err != nil {
					aiError(c, aichat.ErrInvalid)
					return
				}
			}
			page, err := s.ai.ConversationPage(c.Request.Context(), actorFrom(c), archived == "true", cursor, search, c.Query("untitled_label"), size)
			if err != nil {
				aiError(c, err)
				return
			}
			c.JSON(200, page)
			return
		}
		var items []aichat.Conversation
		var err error
		if archived == "true" {
			items, err = s.ai.ArchivedConversations(c.Request.Context(), actorFrom(c))
		} else {
			items, err = s.ai.Conversations(c.Request.Context(), actorFrom(c))
		}
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, items)
	})
	ai.POST("/conversations", sameOriginMutation(), func(c *gin.Context) {
		var in struct {
			ModelID idgen.ID `json:"model_id"`
		}
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		item, err := s.ai.Create(c.Request.Context(), actorFrom(c), in.ModelID)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(201, item)
	})
	ai.GET("/conversations/:conversation_id/metadata", func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		item, err := s.ai.Conversation(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.Header("Cache-Control", "private, no-store")
		c.JSON(200, item)
	})
	ai.GET("/conversations/:conversation_id", func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		items, err := s.ai.Turns(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, items)
	})
	ai.PATCH("/conversations/:conversation_id", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in aichat.ConversationUpdate
		if c.ShouldBindJSON(&in) != nil {
			aiError(c, aichat.ErrInvalid)
			return
		}
		if err := s.ai.UpdateConversation(c.Request.Context(), actorFrom(c), id, in); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
	ai.DELETE("/conversations/:conversation_id", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		if err := s.ai.DeleteConfirmed(c.Request.Context(), actorFrom(c), id, c.GetHeader("X-Confirm-Workspace")); err != nil {
			var pinned *aichat.PinnedWorkspace
			if errors.As(err, &pinned) {
				c.Header("Cache-Control", "private, no-store")
				c.JSON(409, gin.H{"code": "workspace_pinned", "error": pinned.Error(), "guard": pinned.Guard})
				return
			}
			aiError(c, err)
			return
		}
		c.Status(204)
	})
	ai.POST("/conversations/:conversation_id/stop", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.Stop(c.Request.Context(), actorFrom(c), id, token); err != nil {
			aiError(c, err)
			return
		}
		c.Status(202)
	})
	ai.POST("/conversations/:conversation_id/compact", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if c.Query("async") == "1" {
			state, err := s.ai.BeginCompact(c.Request.Context(), actorFrom(c), token, id)
			if err != nil {
				aiError(c, err)
				return
			}
			status := http.StatusAccepted
			if state.Status != "running" {
				status = http.StatusOK
			}
			c.JSON(status, state)
			return
		}
		result, err := s.ai.Compact(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(http.StatusOK, result)
	})
	ai.GET("/conversations/:conversation_id/turns/:turn_id/events", s.handleAITurnEvents)
	ai.POST("/conversations/:conversation_id/messages", sameOriginMutation(), s.handleAIMessage)
}

func (s *Server) handleAIMessage(c *gin.Context) {
	id, ok := resourceID(c, "conversation_id")
	if !ok {
		return
	}
	var in struct {
		Content string `json:"content"`
		aichat.SendOptions
	}
	if c.ShouldBindJSON(&in) != nil {
		aiError(c, aichat.ErrInvalid)
		return
	}
	token, _ := c.Cookie(sessionCookie)
	run, err := s.ai.Start(c.Request.Context(), actorFrom(c), token, id, in.Content, in.SendOptions)
	if err != nil {
		status, message, code := aiErrorDetails(err)
		reason := aichat.DescribeTurnError(message)
		response := gin.H{"error": message, "code": code}
		if reason.ErrorCode != "" && reason.ErrorCode != code {
			response["reason_code"] = reason.ErrorCode
		} else if reason.ErrorCode == "" && code != "access_denied" && code != "not_found" && code != "execution_mode_changed" {
			response["error"] = http.StatusText(status)
		}
		c.JSON(status, response)
		return
	}
	events := make(chan aichat.Event, 8)
	detached := make(chan struct{})
	defer close(detached)
	go func() {
		run.Execute(func(event aichat.Event) error {
			select {
			case <-detached:
				return nil
			default:
			}
			select {
			case events <- event:
				return nil
			case <-detached:
				return nil
			}
		})
		close(events)
	}()
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(200)
	controller := http.NewResponseController(c.Writer)
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	write := func(data string) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprint(c.Writer, data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if !write(": connected\n\n") {
		return
	}
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return
			}
			data, err := json.Marshal(event)
			if err != nil || !write("data: "+string(data)+"\n\n") {
				return
			}
		case <-heartbeat.C:
			if !write(": heartbeat\n\n") {
				return
			}
		case <-c.Request.Context().Done():
			return
		}
	}
}
