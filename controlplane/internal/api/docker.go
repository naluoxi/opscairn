package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

func (s *Server) registerDockerRoutes(group *gin.RouterGroup) {
	group.GET("/hosts/:host_id/docker", s.handleDocker)
	group.GET("/hosts/:host_id/docker/containers", s.handleDocker)
	group.GET("/hosts/:host_id/docker/containers/:container_id", s.handleDocker)
	group.GET("/hosts/:host_id/docker/containers/:container_id/logs", s.handleDocker)
	group.POST("/hosts/:host_id/docker/containers/:container_id/actions/:action", sameOriginMutation(), s.handleDocker)
}

// The action suffix and the stored result must agree, including when the
// connection drops after dispatch but before an acknowledgement arrives.
func dockerAuditResult(code string) (phase, outcome string) {
	switch code {
	case "":
		return "completed", "succeeded"
	case "outcome_unknown":
		return "outcome_unknown", "unknown"
	default:
		return "failed", "failed"
	}
}

func (s *Server) handleDocker(c *gin.Context) {
	actor := actorFrom(c)
	if s.authDisabled || actor == nil || actor.ID <= 0 {
		c.JSON(403, gin.H{"error": "Docker 管理需要登录认证"})
		return
	}
	host, ok := resourceID(c, "host_id")
	if !ok {
		return
	}
	agent := c.Query("agent_id")
	actual, err := s.inventory.HostIDByAgent(c.Request.Context(), agent)
	if err != nil || actual != host {
		userError(c, authz.ErrDenied)
		return
	}
	request := dockermanagement.Request{Operation: "status", ID: c.Param("container_id")}
	action := authz.DockerView
	switch {
	case c.Param("action") != "":
		request.Operation = c.Param("action")
		action = authz.DockerControl
		if request.Operation != "start" && request.Operation != "stop" && request.Operation != "restart" {
			c.JSON(400, gin.H{"error": "不支持的Docker操作"})
			return
		}
		var input struct {
			Confirmed bool `json:"confirmed"`
		}
		decoder := json.NewDecoder(io.LimitReader(c.Request.Body, 1024))
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&input) != nil || !input.Confirmed || decoder.Decode(&extra) != io.EOF {
			c.JSON(400, gin.H{"error": "需要明确确认容器操作"})
			return
		}
	case c.FullPath() == "/api/hosts/:host_id/docker/containers/:container_id/logs":
		request.Operation = "logs"
		action = authz.DockerLogs
		request.Tail = 200
		if c.Query("tail") != "" {
			request.Tail, err = strconv.Atoi(c.Query("tail"))
			if err != nil {
				request.Tail = 0
			}
		}
		if c.Query("follow") != "" && c.Query("follow") != "true" && c.Query("follow") != "false" {
			c.JSON(400, gin.H{"error": "无效日志参数"})
			return
		}
		request.Follow = c.Query("follow") == "true"
	case request.ID != "":
		request.Operation = "inspect"
	case c.FullPath() == "/api/hosts/:host_id/docker/containers":
		request.Operation = "list"
	}
	if !request.Valid() {
		c.JSON(400, gin.H{"error": "无效的Docker请求"})
		return
	}
	allowed, err := s.authz.CanPerformHost(c.Request.Context(), actor, host, action)
	if err != nil || !allowed {
		userError(c, authz.ErrDenied)
		return
	}
	if !s.hub.SupportsDocker(agent) && !s.hub.Updating(agent) {
		c.JSON(200, dockermanagement.Response{Code: "unsupported_or_offline", Done: true, SampledAt: time.Now().UTC().Format(time.RFC3339Nano)})
		return
	}
	select {
	case s.fileSlots <- struct{}{}:
		defer func() { <-s.fileSlots }()
	default:
		c.JSON(429, gin.H{"error": "操作并发已满"})
		return
	}
	hostName, err := s.inventory.HostName(c.Request.Context(), host)
	if err != nil {
		userError(c, authz.ErrNotFound)
		return
	}
	operationID := auth.NewAuditOperation("docker")
	record := func(phase, outcome, code string) error {
		// Do not include log text, Engine errors, inspect payloads, env or secrets.
		detail, _ := json.Marshal(map[string]string{"container_id": request.ID, "code": code})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		audit := auth.AuditDetail{OperationID: operationID, Outcome: outcome, ActorID: actor.ID, ActorType: "user", ResourceType: "asset", ResourceName: hostName, HostID: host, HostName: hostName, Context: string(detail)}
		if code == "agent_updating" {
			audit.ReasonCode = code
		}
		return s.auth.AuditEvent(ctx, actor.Username, "docker."+request.Operation+"."+phase, strconv.FormatInt(int64(host), 10), audit)
	}
	recordResult := func(code string) error {
		phase, outcome := dockerAuditResult(code)
		return record(phase, outcome, code)
	}
	timeout := 30 * time.Second
	if request.Operation == "logs" {
		timeout = 65 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	var connection net.Conn
	dispatched := false
	lease, release, err := s.beginTerminal(ctx, c, host, action, func(lease context.Context) error {
		if e := record("requested", "requested", ""); e != nil {
			return auth.ErrAuditUnavailable
		}
		var e error
		connection, e = s.hub.OpenDocker(lease, agent)
		if e != nil {
			return e
		}
		_ = connection.SetWriteDeadline(time.Now().Add(10 * time.Second))
		dispatched = true
		return json.NewEncoder(connection).Encode(request)
	})
	mutation := action == authz.DockerControl
	if err != nil {
		if connection != nil {
			connection.Close()
		}
		if errors.Is(err, authz.ErrDenied) || errors.Is(err, auth.ErrAuditUnavailable) {
			fileError(c, err)
			return
		}
		if !dispatched && errors.Is(err, agentapi.ErrAgentUpdating) {
			_ = recordResult("agent_updating")
			fileError(c, err)
			return
		}
		code := "unavailable"
		if dispatched && mutation {
			code = "outcome_unknown"
		}
		_ = recordResult(code)
		c.JSON(502, gin.H{"code": code, "error": "请刷新查看 Docker 状态"})
		return
	}
	defer release()
	defer connection.Close()
	stop := context.AfterFunc(lease, func() { connection.Close() })
	defer stop()
	decoder := json.NewDecoder(io.LimitReader(connection, 16<<20))
	stream := request.Operation == "logs"
	if stream {
		c.Header("Content-Type", "application/x-ndjson")
		c.Header("Cache-Control", "no-store")
		c.Header("X-Accel-Buffering", "no")
	}
	total := 0
	for {
		var result dockermanagement.Response
		if err := decoder.Decode(&result); err != nil {
			code := "unavailable"
			if mutation {
				code = "outcome_unknown"
			}
			if stream {
				code = "stream_interrupted"
			}
			result = dockermanagement.Response{Code: code, Done: true, SampledAt: time.Now().UTC().Format(time.RFC3339Nano)}
		}
		total += len(result.Chunk)
		if total > dockermanagement.MaxLogBytes || len(result.Containers) > dockermanagement.MaxContainers {
			result = dockermanagement.Response{Code: "invalid_response", Done: true}
		}
		if !stream && !result.Done {
			result = dockermanagement.Response{Code: "invalid_response", Done: true}
		}
		if result.Done {
			_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = connection.Write([]byte{1})
			if recordResult(result.Code) != nil {
				result.Code = "audit_unavailable"
				if mutation {
					result.Code = "outcome_unknown"
				}
			}
		}
		if stream {
			if json.NewEncoder(c.Writer).Encode(result) != nil {
				return
			}
			if flusher, ok := c.Writer.(http.Flusher); ok {
				flusher.Flush()
			}
		} else {
			c.Header("Cache-Control", "no-store")
			c.JSON(200, result)
		}
		if result.Done {
			return
		}
	}
}
