package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func (s *Server) handleSmart(c *gin.Context) {
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	actor := actorFrom(c)
	allowed, err := s.authz.CanAccessHost(c.Request.Context(), actor, host)
	if err != nil || !allowed {
		userError(c, authz.ErrDenied)
		return
	}
	current, err := s.inventory.Smart(c.Request.Context(), host)
	if err != nil {
		userError(c, err)
		return
	}
	current.PolicyState = s.hub.SmartPolicyState(current.AgentID, current.Enabled, current.Revision)
	if c.Param("device_id") == "" {
		c.Header("Cache-Control", "no-store")
		c.JSON(200, current)
		return
	}
	if !current.Enabled {
		c.JSON(409, gin.H{"error": "磁盘采集已关闭", "code": "collection_disabled"})
		return
	}
	if s.authDisabled || actor == nil || !diskhealth.ValidID(c.Param("device_id")) {
		userError(c, authz.ErrDenied)
		return
	}
	if current.PolicyState == "policy_unsupported" {
		c.JSON(409, gin.H{"error": "请升级 Agent 以支持采集策略", "code": "policy_unsupported"})
		return
	}
	found := false
	for _, disk := range current.Snapshot.Disks {
		if disk.ID == c.Param("device_id") {
			found = true
		}
	}
	if !found {
		c.JSON(404, gin.H{"error": "设备不在当前发现列表中"})
		return
	}
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(429, gin.H{"error": "读取并发已满"})
		return
	}
	operationID := auth.NewAuditOperation("smart")
	record := func(outcome, reason string) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		defer cancel()
		return s.auth.AuditEvent(ctx, actor.Username, "smart.raw.read", fmt.Sprint(host), auth.AuditDetail{OperationID: operationID, ActorID: actor.ID, ActorType: "user", HostID: host, ResourceType: "asset", ResourceContext: "SMART 原始输出", Context: c.Param("device_id"), Outcome: outcome, ReasonCode: reason})
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	var response diskhealth.RawResponse
	var connection net.Conn
	var release func()
	session, release, err := s.beginTerminal(ctx, c, host, authz.View, func(admitted context.Context) error {
		if err := record("requested", ""); err != nil {
			return auth.ErrAuditUnavailable
		}
		enabled, revision, err := s.inventory.SmartPolicy(admitted, current.AgentID)
		if err != nil || !enabled || revision != current.Revision {
			return authz.ErrDenied
		}
		connection, err = s.hub.OpenSmart(admitted, current.AgentID)
		if err != nil {
			return err
		}
		_ = connection.SetDeadline(time.Now().Add(25 * time.Second))
		if err := json.NewEncoder(connection).Encode(diskhealth.RawRequest{DeviceID: c.Param("device_id")}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		if connection != nil {
			connection.Close()
		}
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			_ = record("failed", "agent_updating")
			writeAgentUpdating(c)
			return
		}
		_ = record("failed", "operation_failed")
		c.JSON(503, gin.H{"error": "无法读取 SMART 原始输出，请检查 Agent 状态"})
		return
	}
	defer release()
	defer connection.Close()
	stop := context.AfterFunc(session, func() { connection.Close() })
	defer stop()
	if json.NewDecoder(io.LimitReader(connection, diskhealth.MaxBytes*2)).Decode(&response) != nil || len(response.Text) > diskhealth.MaxBytes {
		_ = record("failed", "operation_failed")
		c.JSON(503, gin.H{"error": "SMART 输出读取失败"})
		return
	}
	if session.Err() != nil {
		userError(c, authz.ErrDenied)
		return
	}
	outcome, reason := "succeeded", ""
	if response.Code != "" {
		outcome, reason = "failed", "operation_failed"
	}
	if record(outcome, reason) != nil {
		userError(c, auth.ErrAuditUnavailable)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, response)
}
