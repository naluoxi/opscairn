package api

import (
	"encoding/json"
	"io"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerAIFileUndoRoutes(group *gin.RouterGroup) {
	group.POST("/file-undos", sameOriginMutation(), func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in struct {
			SourceOperationID idgen.ID `json:"source_operation_id"`
			RequestID         string   `json:"request_id"`
		}
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF || in.SourceOperationID <= 0 || in.RequestID == "" {
			aiError(c, aichat.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		view, err := s.ai.Execution().StartFileUndo(c.Request.Context(), actorFrom(c), token, conversation, in.SourceOperationID, in.RequestID)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(202, view)
	})
	group.GET("/file-undos/by-request/:request_id", func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		view, err := s.ai.Execution().FileUndoRequest(c.Request.Context(), actorFrom(c), token, conversation, c.Param("request_id"))
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, view)
	})
	group.GET("/file-undos/:undo_id", func(c *gin.Context) {
		conversation, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		id, ok := resourceID(c, "undo_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		view, err := s.ai.Execution().FileUndo(c.Request.Context(), actorFrom(c), token, conversation, id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, view)
	})
}
