package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/alertnotify"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func (s *Server) WithMonitoringAlerts(alerts *monitoralerts.Service, notifications *alertnotify.Service) *Server {
	s.alerts, s.alertNotify = alerts, notifications
	return s
}

func alertError(c *gin.Context, err error) {
	status, message, code := http.StatusServiceUnavailable, "监控告警暂不可用", "alerts_unavailable"
	switch {
	case errors.Is(err, authz.ErrDenied):
		status, message, code = 403, "无权访问", "access_denied"
	case errors.Is(err, monitoralerts.ErrInvalid), errors.Is(err, alertnotify.ErrInvalid):
		status, message, code = 400, "告警参数或 Webhook 配置无效", "invalid_alert_setting"
	case errors.Is(err, monitoralerts.ErrConflict), errors.Is(err, alertnotify.ErrConflict):
		status, message, code = 409, "配置已变更，请刷新后重试", "alert_setting_changed"
	case errors.Is(err, auth.ErrAuditUnavailable):
		message, code = auth.ErrAuditUnavailable.Error(), "audit_unavailable"
	case errors.Is(err, credential.ErrUnavailable):
		message, code = "未配置凭据主密钥，Webhook 暂不可用", "credentials_unavailable"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}

func decodeAlertInput(c *gin.Context, value any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		alertError(c, monitoralerts.ErrInvalid)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		alertError(c, monitoralerts.ErrInvalid)
		return false
	}
	return true
}

func (s *Server) registerAlertRoutes(group *gin.RouterGroup) {
	alerts := group.Group("/alerts", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if s.alerts == nil || s.authDisabled {
			c.AbortWithStatusJSON(503, gin.H{"error": "监控告警服务未启用", "code": "alerts_unavailable"})
		}
	})
	alerts.GET("/events", s.handleAlertEvents)
	alerts.GET("/active-hosts", func(c *gin.Context) {
		hosts, err := s.alerts.ActiveHostIDs(c.Request.Context(), actorFrom(c))
		if err != nil {
			alertError(c, err)
			return
		}
		c.JSON(http.StatusOK, hosts)
	})
	alerts.POST("/events/:event_id/ai", sameOriginMutation(), s.handleAlertDiagnostic)
	alerts.GET("/hosts/:host_id", s.handleHostAlertSettings)
	admin := alerts.Group("", s.requireUserAdmin())
	admin.GET("/rules", s.handleAlertRules)
	admin.PUT("/hosts/:host_id/rules/:kind", sameOriginMutation(), s.handleHostAlertRule)
	admin.PUT("/hosts/:host_id/maintenance", sameOriginMutation(), s.handleHostMaintenance)
	admin.POST("/hosts/:host_id/maintenance/end", sameOriginMutation(), s.handleHostMaintenanceEnd)
	admin.PUT("/rules/:kind", sameOriginMutation(), s.handleAlertRuleUpdate)
	webhook := admin.Group("", func(c *gin.Context) {
		if s.alertNotify == nil {
			c.AbortWithStatusJSON(503, gin.H{"error": "Webhook 服务未启用", "code": "webhook_unavailable"})
		}
	})
	webhook.GET("/webhook", s.handleAlertWebhook)
	webhook.PUT("/webhook", sameOriginMutation(), s.handleAlertWebhookUpdate)
	webhook.POST("/webhook/test", sameOriginMutation(), s.handleAlertWebhookTest)
	webhook.GET("/deliveries", s.handleAlertDeliveries)
}

func (s *Server) handleAlertDiagnostic(c *gin.Context) {
	id, ok := resourceID(c, "event_id")
	if !ok {
		return
	}
	if s.ai == nil {
		c.JSON(503, gin.H{"error": "AI 服务未启用", "code": "ai_unavailable"})
		return
	}
	var input struct {
		ModelID idgen.ID `json:"model_id"`
	}
	if !decodeAlertInput(c, &input) {
		return
	}
	if _, err := s.alerts.Event(c.Request.Context(), actorFrom(c), id); err != nil {
		alertError(c, err)
		return
	}
	item, err := s.ai.CreateAlertDiagnostic(c.Request.Context(), actorFrom(c), input.ModelID)
	if err != nil {
		aiError(c, err)
		return
	}
	c.JSON(201, item)
}

func (s *Server) handleAlertEvents(c *gin.Context) {
	query := monitoralerts.EventQuery{Kind: c.Query("kind"), DeviceID: c.Query("device_id"), State: c.DefaultQuery("state", "all"), Limit: 50}
	for _, parameter := range []struct {
		name string
		dest *idgen.ID
	}{{"host_id", &query.HostID}, {"before_id", &query.BeforeID}} {
		if value := c.Query(parameter.name); value != "" {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				alertError(c, monitoralerts.ErrInvalid)
				return
			}
			*parameter.dest = idgen.ID(id)
		}
	}
	if value := c.Query("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			alertError(c, monitoralerts.ErrInvalid)
			return
		}
		query.Limit = limit
	}
	page, err := s.alerts.Events(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, page)
}

func (s *Server) handleAlertRules(c *gin.Context) {
	rules, err := s.alerts.Rules(c.Request.Context(), actorFrom(c))
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, rules)
}

func (s *Server) handleAlertRuleUpdate(c *gin.Context) {
	var input monitoralerts.RuleInput
	if !decodeAlertInput(c, &input) {
		return
	}
	input.Kind = c.Param("kind")
	rule, err := s.alerts.UpdateRule(c.Request.Context(), actorFrom(c), input)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, rule)
}

func (s *Server) handleAlertWebhook(c *gin.Context) {
	config, err := s.alertNotify.Get(c.Request.Context(), actorFrom(c))
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, config)
}

func (s *Server) handleAlertWebhookUpdate(c *gin.Context) {
	var input alertnotify.ConfigInput
	if !decodeAlertInput(c, &input) {
		return
	}
	config, err := s.alertNotify.Put(c.Request.Context(), actorFrom(c), input)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, config)
}

func (s *Server) handleAlertWebhookTest(c *gin.Context) {
	var input struct {
		Version idgen.Long `json:"version"`
	}
	if !decodeAlertInput(c, &input) {
		return
	}
	result, err := s.alertNotify.Test(c.Request.Context(), actorFrom(c), input.Version)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, result)
}

func (s *Server) handleAlertDeliveries(c *gin.Context) {
	limit := 50
	if value := c.Query("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 100 {
			alertError(c, monitoralerts.ErrInvalid)
			return
		}
		limit = parsed
	}
	page, err := s.alertNotify.ListDeliveries(c.Request.Context(), actorFrom(c), limit, c.Query("cursor"))
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(200, page)
}

func (s *Server) handleHostAlertSettings(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	result, err := s.alerts.HostSettings(c.Request.Context(), actorFrom(c), host)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) handleHostAlertRule(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	var input monitoralerts.HostRuleInput
	if !decodeAlertInput(c, &input) {
		return
	}
	result, err := s.alerts.UpdateHostRule(c.Request.Context(), actorFrom(c), host, c.Param("kind"), input)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) handleHostMaintenance(c *gin.Context) {
	s.handleHostMaintenanceChange(c, false)
}

func (s *Server) handleHostMaintenanceEnd(c *gin.Context) {
	s.handleHostMaintenanceChange(c, true)
}

func (s *Server) handleHostMaintenanceChange(c *gin.Context, end bool) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	var input monitoralerts.MaintenanceInput
	if !decodeAlertInput(c, &input) {
		return
	}
	result, err := s.alerts.SetMaintenance(c.Request.Context(), actorFrom(c), host, input, end)
	if err != nil {
		alertError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
