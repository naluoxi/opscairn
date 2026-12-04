package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerQueryWorkspaces(db *gin.RouterGroup) {
	const route = "/databases/:database_id/query-workspace"
	db.GET(route, func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		c.Header("Cache-Control", "no-store")
		actor := actorFrom(c)
		if expected, sent := c.GetQuery("owner_id"); sent && (actor == nil || expected != strconv.FormatInt(int64(actor.ID), 10)) {
			databaseError(c, authz.ErrDenied)
			return
		}
		w, err := s.database.QueryWorkspace(c.Request.Context(), actor, id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, w)
	})
	db.PUT(route, sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		var input struct {
			Owner idgen.ID `json:"owner_id"`
			dbworkspace.QueryWorkspace
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<20)
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		actor := actorFrom(c)
		if actor == nil || actor.ID != input.Owner {
			databaseError(c, authz.ErrDenied)
			return
		}
		revision, err := s.database.SaveQueryWorkspace(c.Request.Context(), actor, id, input.QueryWorkspace)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, gin.H{"revision": revision})
	})
}
