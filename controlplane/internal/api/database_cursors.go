package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerDatabaseCursors(db *gin.RouterGroup) {
	for _, action := range []string{"inspect", "save"} {
		db.POST("/database-executions/:execution_id/grid/"+action, sameOriginMutation(), func(c *gin.Context) {
			execution, ok := resourceID(c, "execution_id")
			if !ok {
				return
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*1024*1024)
			var input dbworkspace.GridInput
			if c.ShouldBindJSON(&input) != nil {
				databaseError(c, dbworkspace.ErrInvalid)
				return
			}
			token, _ := c.Cookie(sessionCookie)
			state, err := s.database.ResultGrid(c.Request.Context(), actorFrom(c), token, execution, input, action == "save")
			if action == "inspect" && (errors.Is(err, dbworkspace.ErrGridReadonly) || errors.Is(err, dbworkspace.ErrGridConflict) || errors.Is(err, dbworkspace.ErrGridStale)) {
				c.JSON(200, dbworkspace.GridState{})
				return
			}
			if err != nil {
				databaseError(c, err)
				return
			}
			c.JSON(200, state)
		})
	}
	db.POST("/database-executions/:execution_id/result-read", sameOriginMutation(), func(c *gin.Context) {
		execution, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		var input struct {
			Statement int    `json:"statement_index"`
			Action    string `json:"action"`
		}
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		prepared, err := s.database.PrepareResultRead(c.Request.Context(), actorFrom(c), token, execution, input.Statement, input.Action)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(201, prepared)
	})
	base := "/database-executions/:execution_id/cursors/:cursor_id"
	db.POST(base+"/fetch", sameOriginMutation(), func(c *gin.Context) {
		execution, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		cursor, ok := resourceID(c, "cursor_id")
		if !ok {
			return
		}
		var input struct {
			Page *idgen.Long `json:"page"`
		}
		if c.ShouldBindJSON(&input) != nil || input.Page == nil || *input.Page < 0 {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		result, err := s.database.FetchCursor(c.Request.Context(), actorFrom(c), token, execution, cursor, *input.Page)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, result)
	})
	db.DELETE(base, sameOriginMutation(), func(c *gin.Context) {
		execution, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		cursor, ok := resourceID(c, "cursor_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.database.CloseCursor(c.Request.Context(), actorFrom(c), token, execution, cursor); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(204)
	})
}
