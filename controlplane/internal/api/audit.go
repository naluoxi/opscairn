package api

import (
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) registerAuditRoutes(group *gin.RouterGroup) {
	group.GET("/audit-logs/options", s.requireUserAdmin(), func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if c.Query("view") == "operations" {
			c.JSON(200, auth.AuditOperationOptions())
			return
		}
		c.JSON(200, auth.AuditQueryOptions())
	})
	group.GET("/audit-logs", s.requireUserAdmin(), func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		filter := auth.AuditFilter{
			Actor: c.Query("actor"), Source: c.Query("source"), Action: c.Query("action"),
			Target: c.Query("target"), Cursor: c.Query("cursor"),
			ResourceType: c.Query("resource_type"), ResourceName: c.Query("resource_name"),
		}
		for _, parameter := range []struct {
			name string
			dest **time.Time
		}{{"start", &filter.Start}, {"end", &filter.End}} {
			if value := c.Query(parameter.name); value != "" {
				parsed, err := time.Parse(time.RFC3339Nano, value)
				if err != nil {
					c.JSON(400, gin.H{"error": "审计查询参数无效", "code": "invalid_audit_query"})
					return
				}
				*parameter.dest = &parsed
			}
		}
		page, limit, err := auditPagination(c)
		if err != nil {
			auditResponse(c, nil, err)
			return
		}
		filter.Limit = limit
		if c.Query("page") != "" || c.Query("snapshot") != "" {
			result, err := s.auth.AuditOperations(c.Request.Context(), actorFrom(c), filter, page, c.Query("snapshot"))
			auditResponse(c, result, err)
			return
		}
		// Clients that use cursors still see the original event stream.
		result, err := s.auth.AuditRecords(c.Request.Context(), actorFrom(c), filter)
		auditResponse(c, result, err)
	})
	group.GET("/audit-logs/:id/events", s.requireUserAdmin(), func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil || id <= 0 {
			auditResponse(c, nil, auth.ErrAuditQuery)
			return
		}
		page, limit, err := auditPagination(c)
		if err != nil {
			auditResponse(c, nil, err)
			return
		}
		result, err := s.auth.AuditTimeline(c.Request.Context(), actorFrom(c), idgen.ID(id), page, limit, c.Query("snapshot"))
		auditResponse(c, result, err)
	})
}

func auditPagination(c *gin.Context) (int, int, error) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		return 0, 0, auth.ErrAuditQuery
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		return 0, 0, auth.ErrAuditQuery
	}
	return page, limit, nil
}

func auditResponse(c *gin.Context, page any, err error) {
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrAuditDenied):
			c.JSON(403, gin.H{"error": "无权查询审计", "code": "access_denied"})
		case errors.Is(err, auth.ErrAuditQuery):
			c.JSON(400, gin.H{"error": "审计查询参数无效", "code": "invalid_audit_query"})
		default:
			c.JSON(503, gin.H{"error": "审计查询不可用", "code": "audit_unavailable"})
		}
		return
	}
	c.JSON(200, page)
}
