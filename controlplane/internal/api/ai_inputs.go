package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
)

func (s *Server) registerAIInputRoutes(ai *gin.RouterGroup) {
	routes := ai.Group("/conversations/:conversation_id/inputs", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
	})
	routes.GET("", func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		items, err := s.ai.Messages(c.Request.Context(), actorFrom(c), conversation)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(http.StatusOK, items)
	})
	routes.POST("", sameOriginMutation(), func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var input aichat.MessageInput
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil || !utf8.Valid(raw) {
			aiError(c, aichat.ErrInvalid)
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			aiError(c, aichat.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		item, err := s.ai.SubmitMessage(c.Request.Context(), actorFrom(c), token, conversation, input)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(http.StatusAccepted, item)
	})
	routes.DELETE("/:input_id", sameOriginMutation(), func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		message, ok := resourceID(c, "input_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.CancelMessage(c.Request.Context(), actorFrom(c), token, conversation, message); err != nil {
			aiError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
}
