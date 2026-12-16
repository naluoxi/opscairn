package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func (s *Server) handleSSHStatus(c *gin.Context) {
	host, ok := s.sshHost(c)
	if !ok {
		return
	}
	connection, ok := resourceID(c, "connection_id")
	if !ok {
		return
	}
	select {
	case s.statusSlots <- struct{}{}:
		defer func() { <-s.statusSlots }()
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "状态采集并发已满", "code": "ssh_status_capacity"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	var session *sshaccess.StatusSession
	lease, release, err := s.beginTargetSession(ctx, c, host, authz.SSHTerminal, connection, func(ctx context.Context) error {
		var openErr error
		session, openErr = s.ssh.OpenStatus(ctx, actorFrom(c), host, connection)
		return openErr
	})
	if err != nil {
		sshStatusError(c, http.StatusForbidden, "ssh_status_open_failed", "SSH 状态连接未建立", err)
		return
	}
	defer release()
	defer session.Close()
	result, err := session.Sample(lease)
	if err != nil || lease.Err() != nil {
		// Only fixed errors leave this boundary; remote output and DB details do not.
		if lease.Err() != nil {
			err = lease.Err()
		}
		sshStatusError(c, http.StatusBadGateway, "ssh_status_sample_failed", "SSH 状态采集失败", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, result)
}

func sshStatusError(c *gin.Context, status int, code, message string, err error) {
	switch {
	case errors.Is(err, agentapi.ErrAgentUpdating):
		writeAgentUpdating(c)
		return
	case errors.Is(err, authz.ErrDenied), errors.Is(err, sshaccess.ErrDenied):
		code, message = "access_denied", "无权采集此资产状态"
	case errors.Is(err, context.DeadlineExceeded):
		code, message = "deadline_exceeded", "SSH 状态采集超时"
	case errors.Is(err, context.Canceled):
		code, message = "cancelled", "SSH 状态采集已中断"
	}
	c.JSON(status, gin.H{"error": message, "code": code})
}
