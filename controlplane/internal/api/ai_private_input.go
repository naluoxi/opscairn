package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/execution"
)

func (s *Server) registerPrivateInputs(group *gin.RouterGroup) {
	group.GET("/private-inputs", func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		views, err := s.ai.Execution().PrivateInputs(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(200, views)
	})
	group.POST("/private-inputs", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		var in struct {
			operation.PrivateInputSpec
			ID     idgen.ID               `json:"id"`
			Fields execution.PrivateInput `json:"fields"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
			c.JSON(400, gin.H{"code": "private_input_invalid"})
			return
		}
		token, _ := c.Cookie(sessionCookie)
		view, err := s.ai.Execution().SubmitPrivateInput(c.Request.Context(), actorFrom(c), token, id, in.ID, in.PrivateInputSpec, in.Fields)
		if err != nil {
			aiError(c, err)
			return
		}
		c.JSON(201, view)
	})
	group.DELETE("/private-inputs/:input_id", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "conversation_id")
		if !ok {
			return
		}
		input, ok := resourceID(c, "input_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.ai.Execution().RevokePrivateInput(c.Request.Context(), actorFrom(c), token, id, input); err != nil {
			aiError(c, err)
			return
		}
		c.Status(204)
	})
}
