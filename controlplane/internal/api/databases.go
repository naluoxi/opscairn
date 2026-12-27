package api

import (
	"errors"
	"log"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func (s *Server) WithDatabase(service *dbworkspace.Service) *Server {
	s.database = service
	return s
}

func databaseError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, agentapi.ErrAgentUpdating):
		writeAgentUpdating(c)
	case errors.Is(err, dbworkspace.ErrGridReadonly):
		c.JSON(422, gin.H{"error": err.Error(), "code": "grid_readonly"})
	case errors.Is(err, dbworkspace.ErrGridTxnRolledBack):
		c.JSON(409, gin.H{"error": err.Error(), "code": "grid_tx_rolled_back"})
	case errors.Is(err, dbworkspace.ErrGridStale):
		c.JSON(409, gin.H{"error": err.Error(), "code": "grid_stale"})
	case errors.Is(err, dbworkspace.ErrGridConflict):
		c.JSON(409, gin.H{"error": err.Error(), "code": "grid_conflict"})
	case errors.Is(err, dbworkspace.ErrGridRejected):
		c.JSON(422, gin.H{"error": err.Error(), "code": "grid_rejected"})
	case errors.Is(err, dbworkspace.ErrGridUnknown):
		c.JSON(409, gin.H{"error": err.Error(), "code": "grid_unknown"})
	case errors.Is(err, auth.ErrAuditUnavailable):
		c.JSON(503, gin.H{"error": auth.ErrAuditUnavailable.Error(), "code": "audit_unavailable"})
	case errors.Is(err, authz.ErrDenied):
		c.JSON(403, gin.H{"error": "无权使用此数据库或执行 SQL"})
	case errors.Is(err, authz.ErrNotFound):
		c.JSON(404, gin.H{"error": "数据库连接或执行记录不存在"})
	case errors.Is(err, gateway.ErrInvalid):
		c.JSON(400, gin.H{"error": err.Error()})
	case errors.Is(err, dbworkspace.ErrTransactionControl):
		c.JSON(400, gin.H{"error": err.Error()})
	case errors.Is(err, dbworkspace.ErrSQLReturningUnsupported):
		c.JSON(400, gin.H{"error": err.Error(), "code": "sql_returning_unsupported"})
	case errors.Is(err, dbworkspace.ErrJDBCAdmission):
		c.JSON(503, gin.H{"error": err.Error(), "code": "jdbc_admission_unavailable"})
	case errors.Is(err, jdbcworker.ErrDriverMissing):
		c.JSON(400, gin.H{"error": "请先下载所选数据库驱动", "code": "jdbc_driver_missing"})
	case errors.Is(err, jdbcworker.ErrDriverIntegrity):
		c.JSON(409, gin.H{"error": "数据库驱动校验失败，请重新下载", "code": "jdbc_driver_integrity"})
	case errors.Is(err, outboundproxy.ErrRoute):
		c.JSON(502, gin.H{"error": outboundproxy.ErrRoute.Error(), "code": "jdbc_proxy_failed"})
	case errors.Is(err, jdbcworker.ErrDriverDownload):
		c.JSON(502, gin.H{"error": "数据库驱动下载失败", "code": "jdbc_driver_download"})
	case errors.Is(err, dbworkspace.ErrReadOnlySQL):
		c.JSON(400, gin.H{"error": "此连接仅支持只读查询", "code": "sql_read_only_required"})
	case errors.Is(err, dbworkspace.ErrQueryCapability):
		c.JSON(400, gin.H{"error": "此数据库不支持该 SQL 语句", "code": "sql_capability_unavailable"})
	case errors.Is(err, dbworkspace.ErrDDLUnavailable):
		c.JSON(422, gin.H{"error": "当前对象定义不可用", "code": "database_ddl_unavailable"})
	case errors.Is(err, dbworkspace.ErrDDLTooLarge):
		c.JSON(422, gin.H{"error": "对象定义超过读取上限", "code": "database_ddl_too_large"})
	case errors.Is(err, dbworkspace.ErrInvalid), errors.Is(err, authz.ErrInvalid):
		c.JSON(400, gin.H{"error": "数据库参数无效"})
	case errors.Is(err, authz.ErrGrantConflict):
		grantConflict(c)
	case errors.Is(err, dbworkspace.ErrReadOnlyEngineChange):
		c.JSON(409, gin.H{"error": "请先移除只读授权，再切换数据库引擎", "code": "database_engine_read_only_grants"})
	case errors.Is(err, dbworkspace.ErrConflict):
		c.JSON(409, gin.H{"error": err.Error()})
	case errors.Is(err, dbworkspace.ErrBusy):
		c.JSON(429, gin.H{"error": err.Error()})
	case errors.Is(err, dbworkspace.ErrUnavailable):
		c.JSON(503, gin.H{"error": err.Error()})
	case errors.Is(err, dbworkspace.ErrRemote):
		c.JSON(502, gin.H{"error": err.Error()})
	default:
		// Driver errors may contain SQL, rows, hosts and passwords. Do not log
		// them or pass them through to the client.
		log.Print("[database] internal operation failed")
		c.JSON(500, gin.H{"error": "数据库操作失败"})
	}
}

func (s *Server) registerDatabaseRoutes(group *gin.RouterGroup) {
	db := group.Group("", func(c *gin.Context) {
		if s.database == nil || !s.database.Enabled() || s.authDisabled {
			c.AbortWithStatusJSON(503, gin.H{"error": "数据库服务需要登录认证和凭据主密钥"})
		}
	})
	s.registerDatabaseTransactions(db)
	s.registerQueryWorkspaces(db)
	s.registerDatabaseHistory(db)
	db.POST("/databases/:database_id/sql-plan", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		var input struct {
			SQL string `json:"sql"`
		}
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		plan, err := s.database.PlanSQL(c.Request.Context(), actorFrom(c), id, input.SQL)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, plan)
	})
	db.GET("/databases", func(c *gin.Context) {
		items, err := s.database.List(c.Request.Context(), actorFrom(c))
		if err != nil {
			databaseError(c, err)
			return
		}
		writeOrderedAssets(c, s, "databases", items, func(item dbworkspace.Connection) idgen.ID { return item.ID })
	})
	db.GET("/databases/:database_id/metadata", func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		result, err := s.database.MetadataForSession(c.Request.Context(), actorFrom(c), token, id, c.DefaultQuery("kind", "tables"), c.Query("schema"), c.Query("table"))
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, result)
	})
	db.POST("/databases/:database_id/executions", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		var input struct {
			SQL           string   `json:"sql"`
			TransactionID idgen.ID `json:"transaction_id"`
			TimeoutMS     int      `json:"timeout_ms"`
			Command       bool     `json:"command"`
		}
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		execution, err := s.database.PrepareWithTimeout(c.Request.Context(), actorFrom(c), token, id, input.SQL, input.Command, input.TransactionID, input.TimeoutMS)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(201, execution)
	})
	db.GET("/database-executions/:execution_id", s.handleDatabaseStatus)
	s.registerDatabaseCursors(db)
	db.POST("/database-executions/:execution_id/confirm", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		var input struct {
			Digest string `json:"digest"`
		}
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.database.Run(c.Request.Context(), actorFrom(c), token, id, input.Digest); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(202)
	})
	db.POST("/database-executions/:execution_id/cancel", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "execution_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		if err := s.database.Cancel(c.Request.Context(), actorFrom(c), token, id); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(202)
	})
	admin := db.Group("", s.requireUserAdmin())
	admin.GET("/database-drivers", func(c *gin.Context) {
		items, err := s.database.JDBCDrivers(c.Request.Context(), actorFrom(c))
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, items)
	})
	admin.POST("/database-drivers/:driver_id/install", sameOriginMutation(), func(c *gin.Context) {
		token, _ := c.Cookie(sessionCookie)
		if err := s.database.InstallJDBCDriver(c.Request.Context(), actorFrom(c), token, c.Param("driver_id")); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(204)
	})
	admin.POST("/databases", sameOriginMutation(), s.handleDatabaseSave)
	admin.PUT("/databases/:database_id", sameOriginMutation(), s.handleDatabaseSave)
	admin.DELETE("/databases/:database_id", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		if err := s.database.Archive(c.Request.Context(), actorFrom(c), id); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(204)
	})
	admin.POST("/databases/:database_id/test", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		token, _ := c.Cookie(sessionCookie)
		result, err := s.database.TestForSession(c.Request.Context(), actorFrom(c), token, id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, result)
	})
	admin.GET("/databases/:database_id/grants", func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		items, err := s.accessManager().DatabaseGrants(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, items)
	})
	admin.PUT("/databases/:database_id/grants", sameOriginMutation(), func(c *gin.Context) {
		id, ok := resourceID(c, "database_id")
		if !ok {
			return
		}
		var input struct {
			Grants []authz.DatabaseGrant `json:"grants"`
		}
		if c.ShouldBindJSON(&input) != nil || input.Grants == nil {
			databaseError(c, dbworkspace.ErrInvalid)
			return
		}
		if err := s.accessManager().SetDatabaseGrants(c.Request.Context(), actorFrom(c), id, input.Grants); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(204)
	})
	admin.GET("/users/:user_id/database-grants", func(c *gin.Context) {
		id, ok := targetUser(c)
		if !ok {
			return
		}
		items, err := s.accessManager().UserDatabaseGrants(c.Request.Context(), actorFrom(c), id)
		if err != nil {
			databaseError(c, err)
			return
		}
		c.JSON(200, items)
	})
	admin.PATCH("/users/:user_id/database-grants", sameOriginMutation(), s.patchDatabaseGrants("user_id"))
	admin.PATCH("/databases/:database_id/grants", sameOriginMutation(), s.patchDatabaseGrants("database_id"))
}

func grantConflict(c *gin.Context) {
	c.JSON(409, gin.H{"error": "授权已更改，请重新打开授权设置。", "code": "grant_conflict"})
}

func (s *Server) patchDatabaseGrants(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := resourceID(c, scope)
		if !ok {
			return
		}
		var input struct {
			Edits []authz.DatabaseGrantEdit `json:"edits"`
		}
		if c.ShouldBindJSON(&input) != nil {
			databaseError(c, authz.ErrInvalid)
			return
		}
		ctx, actor := c.Request.Context(), actorFrom(c)
		patch := s.accessManager().PatchConnectionDatabaseGrants
		if scope == "user_id" {
			patch = s.accessManager().PatchUserDatabaseGrants
		}
		if err := patch(ctx, actor, id, input.Edits); err != nil {
			databaseError(c, err)
			return
		}
		c.Status(204)
	}
}

func (s *Server) handleDatabaseSave(c *gin.Context) {
	var id idgen.ID
	if c.Param("database_id") != "" {
		var ok bool
		id, ok = resourceID(c, "database_id")
		if !ok {
			return
		}
	}
	var input dbworkspace.Input
	if c.ShouldBindJSON(&input) != nil {
		databaseError(c, dbworkspace.ErrInvalid)
		return
	}
	id, err := s.database.Save(c.Request.Context(), actorFrom(c), id, input)
	if err != nil {
		databaseError(c, err)
		return
	}
	c.JSON(200, gin.H{"id": id})
}

func (s *Server) handleDatabaseStatus(c *gin.Context) {
	id, ok := resourceID(c, "execution_id")
	if !ok {
		return
	}
	token, _ := c.Cookie(sessionCookie)
	execution, err := s.database.Status(c.Request.Context(), actorFrom(c), token, id)
	if err != nil {
		databaseError(c, err)
		return
	}
	c.JSON(200, execution)
}
