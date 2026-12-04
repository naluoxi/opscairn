package api

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerDatabaseHistory(db *gin.RouterGroup) {
	history := db.Group("/databases/:database_id/execution-history", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		actor := actorFrom(c)
		if expected, supplied := c.GetQuery("owner_id"); supplied && (actor == nil || expected != strconv.FormatInt(int64(actor.ID), 10)) {
			databaseError(c, authz.ErrDenied)
			c.Abort()
		}
	})
	history.GET("", func(c *gin.Context) {
		connection, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		var before int64
		if raw, present := c.GetQuery("before"); present {
			var err error
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before <= 0 {
				databaseError(c, dbworkspace.ErrInvalid)
				return
			}
		}
		page, err := s.database.ExecutionHistory(c.Request.Context(), actorFrom(c), connection, idgen.ID(before))
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, page)
	})
	history.GET("/:execution_id", func(c *gin.Context) {
		connection, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		execution, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		statement, err := s.database.ExecutionHistorySQL(c.Request.Context(), actorFrom(c), connection, execution)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, gin.H{"sql": statement})
	})
}
