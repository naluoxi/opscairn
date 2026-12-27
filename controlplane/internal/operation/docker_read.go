package operation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

type DockerReadHub interface {
	SupportsDockerRead(string) bool
	Updating(string) bool
	OpenDocker(context.Context, string) (net.Conn, error)
}

type DockerContainerFact struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Health string `json:"health"`
}

type DockerFacts struct {
	Code       string                `json:"code"`
	SampledAt  *time.Time            `json:"sampled_at"`
	ExpiresAt  *time.Time            `json:"expires_at"`
	Stale      bool                  `json:"stale"`
	Containers []DockerContainerFact `json:"containers"`
	Truncated  bool                  `json:"truncated"`
}

type cachedDockerFacts struct {
	agent string
	facts DockerFacts
}

type dockerReader struct {
	inventory *inventory.Store
	hub       DockerReadHub
	mu        sync.Mutex
	cache     map[idgen.ID]cachedDockerFacts
	slots     chan struct{}
}

func (s *Service) WithDocker(inv *inventory.Store, hub DockerReadHub) *Service {
	s.docker = &dockerReader{inventory: inv, hub: hub, cache: make(map[idgen.ID]cachedDockerFacts), slots: make(chan struct{}, 8)}
	return s
}

func boundedDockerText(text string, limit int) string {
	runes := []rune(text)
	out := make([]rune, 0, min(len(runes), limit))
	for _, r := range runes {
		if !unicode.IsControl(r) {
			out = append(out, r)
		}
		if len(out) == limit {
			break
		}
	}
	return string(out)
}

func dockerFact(item dockermanagement.Container) DockerContainerFact {
	state, health := "unknown", "unknown"
	switch item.State {
	case "running", "created", "paused", "restarting", "removing", "exited", "dead":
		state = item.State
	}
	switch item.Health {
	case "healthy", "unhealthy", "starting", "not_configured":
		health = item.Health
	}
	return DockerContainerFact{ID: item.ID, Name: boundedDockerText(item.Name, 128), State: state, Health: health}
}

// DockerOverview never contacts an Agent or Engine. No permission means no data.
func (s *Service) DockerOverview(ctx context.Context, actor *auth.User, host inventory.HostView) (any, error) {
	allowed, err := s.access.CanPerformHost(ctx, actor, host.HostID, authz.DockerView)
	if err != nil || !allowed {
		return nil, err
	}
	out := map[string]any{"code": "not_queried", "known_count": nil, "running_count": nil, "sampled_at": nil, "stale": true}
	if s.docker == nil || host.AgentID == nil {
		out["code"] = "unavailable"
		return out, nil
	}
	updating := s.docker.hub.Updating(*host.AgentID)
	if updating {
		out["code"] = "agent_updating"
	} else if !host.Online {
		out["code"] = "agent_offline"
	} else if !s.docker.hub.SupportsDockerRead(*host.AgentID) {
		out["code"] = "unsupported"
	}
	s.docker.mu.Lock()
	cache, ok := s.docker.cache[host.HostID]
	s.docker.mu.Unlock()
	if !ok || cache.agent != *host.AgentID {
		return out, nil
	}
	facts := cache.facts
	running := 0
	for _, item := range facts.Containers {
		if item.State == "running" {
			running++
		}
	}
	out["sampled_at"], out["expires_at"] = facts.SampledAt, facts.ExpiresAt
	out["stale"] = updating || !host.Online || facts.ExpiresAt == nil || !time.Now().Before(*facts.ExpiresAt)
	out["known_count"], out["running_count"] = len(facts.Containers), running
	out["count_truncated"] = facts.Truncated
	items := append([]DockerContainerFact{}, facts.Containers[:min(2, len(facts.Containers))]...)
	for i := range items {
		items[i].Name = boundedDockerText(items[i].Name, 48)
	}
	out["containers"], out["truncated"] = items, facts.Truncated || len(facts.Containers) > len(items)
	if !updating && host.Online && s.docker.hub.SupportsDockerRead(*host.AgentID) {
		out["code"] = "ok"
	}
	return out, nil
}

// ReadDocker accepts only query with an exact optional container ID. It
// shares human DockerView session admission, but cannot request logs or writes.
func (s *Service) ReadDocker(ctx context.Context, actor *auth.User, token string, host inventory.HostView, container string) (DockerFacts, error) {
	return s.readDocker(ctx, actor, token, nil, host, container)
}

func (s *Service) ReadDockerWithGrant(ctx context.Context, actor *auth.User, check func(context.Context) error, host inventory.HostView, container string) (DockerFacts, error) {
	if check == nil {
		return DockerFacts{}, authz.ErrDenied
	}
	return s.readDocker(ctx, actor, "", check, host, container)
}

func (s *Service) readDocker(ctx context.Context, actor *auth.User, token string, check func(context.Context) error, host inventory.HostView, container string) (DockerFacts, error) {
	result := DockerFacts{Code: "unavailable", Stale: true, Containers: []DockerContainerFact{}}
	allowed, err := s.access.CanPerformHost(ctx, actor, host.HostID, authz.DockerView)
	if err != nil {
		return result, err
	}
	if !allowed || actor == nil || actor.ID <= 0 {
		return result, authz.ErrDenied
	}
	if container != "" && !dockermanagement.ValidID(container) {
		return result, authz.ErrDenied
	}
	if host.AgentID != nil && s.docker != nil && s.docker.hub.Updating(*host.AgentID) {
		result.Code = "agent_updating"
		return result, nil
	}
	if !host.Online || host.AgentID == nil {
		result.Code = "agent_offline"
		return result, nil
	}
	if s.docker == nil || !s.docker.hub.SupportsDockerRead(*host.AgentID) {
		result.Code = "unsupported"
		return result, nil
	}
	select {
	case s.docker.slots <- struct{}{}:
		defer func() { <-s.docker.slots }()
	default:
		result.Code = "busy"
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := dockermanagement.Request{Operation: "query", ID: container}
	operationID := auth.AuditOperation(ctx)
	if operationID == "" {
		operationID = auth.NewAuditOperation("docker")
	}
	record := func(phase, code string) error {
		auditCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		detail, _ := json.Marshal(map[string]string{"container_id": container, "code": code})
		outcome := "requested"
		if phase != "requested" {
			outcome = "failed"
			if code == "ok" {
				outcome = "succeeded"
			}
		}
		source := "ai"
		if check != nil {
			source = "mcp"
		}
		return s.audit.AuditEvent(auditCtx, actor.Username, source+".docker.read."+phase, strconv.FormatInt(int64(host.HostID), 10), auth.AuditDetail{OperationID: operationID, ResourceName: host.Name, ActorID: actor.ID, ActorType: "user", HostID: host.HostID, ResourceType: "asset", Context: string(detail), Outcome: outcome})
	}
	var connection net.Conn
	start := func(admitted context.Context) error {
		actual, e := s.docker.inventory.HostIDByAgent(admitted, *host.AgentID)
		if e != nil || actual != host.HostID {
			return authz.ErrDenied
		}
		if e = record("requested", ""); e != nil {
			return auth.ErrAuditUnavailable
		}
		connection, e = s.docker.hub.OpenDocker(admitted, *host.AgentID)
		if e != nil {
			return e
		}
		_ = connection.SetDeadline(time.Now().Add(9 * time.Second))
		return json.NewEncoder(connection).Encode(request)
	}
	var lease context.Context
	var release func()
	if check != nil {
		lease, release, err = s.access.BeginGrantedSession(ctx, actor, host.HostID, authz.DockerView, 0, check, start)
	} else {
		lease, release, err = s.access.BeginSession(ctx, actor, host.HostID, authz.DockerView, token, start)
	}
	if connection != nil {
		defer connection.Close()
	}
	if err != nil {
		if errors.Is(err, authz.ErrDenied) || errors.Is(err, auth.ErrAuditUnavailable) {
			return result, err
		}
		result.Code = "unavailable"
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			result.Code = "agent_updating"
		}
		_ = record("failed", result.Code)
		return result, nil
	}
	defer release()
	stop := context.AfterFunc(lease, func() { connection.Close() })
	defer stop()
	var wire dockermanagement.Response
	if err = json.NewDecoder(io.LimitReader(connection, 256*1024)).Decode(&wire); err != nil {
		result.Code = "unavailable"
		if lease.Err() != nil || ctx.Err() != nil {
			result.Code = "timeout"
		} else if e, ok := err.(net.Error); ok && e.Timeout() {
			result.Code = "timeout"
		}
	} else if !wire.Done || len(wire.Containers) > dockermanagement.MaxContainers || wire.Chunk != "" {
		result.Code = "invalid_response"
	} else if wire.Code != "" {
		switch wire.Code {
		case "socket_missing", "permission_denied", "not_found", "invalid_socket", "unsupported", "changed":
			result.Code = wire.Code
		default:
			result.Code = "unavailable"
		}
	} else {
		at, e := time.Parse(time.RFC3339Nano, wire.SampledAt)
		if e != nil || at.After(time.Now().Add(time.Minute)) || at.Before(time.Now().Add(-time.Minute)) {
			result.Code = "invalid_response"
		} else {
			items := wire.Containers
			if container != "" {
				if wire.Container == nil || wire.Container.ID != container {
					result.Code = "invalid_response"
				} else {
					items = []dockermanagement.Container{*wire.Container}
				}
			} else {
				result.Code = "ok"
			}
			if container != "" && wire.Container != nil && wire.Container.ID == container {
				result.Code = "ok"
			}
			for _, item := range items {
				if !dockermanagement.ValidID(item.ID) {
					result.Code = "invalid_response"
					break
				}
				result.Containers = append(result.Containers, dockerFact(item))
			}
			if result.Code == "ok" {
				expires := at.Add(30 * time.Second)
				result.SampledAt, result.ExpiresAt = &at, &expires
				result.Stale, result.Truncated = !time.Now().Before(expires), wire.Truncated
			}
		}
	}
	_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = connection.Write([]byte{1})
	checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer checkCancel()
	allowed, err = s.access.CanPerformHost(checkCtx, actor, host.HostID, authz.DockerView)
	actual, bindingErr := s.docker.inventory.HostIDByAgent(checkCtx, *host.AgentID)
	if err != nil || !allowed || check != nil && check(checkCtx) != nil || bindingErr != nil || actual != host.HostID || (lease.Err() != nil && ctx.Err() == nil) {
		return DockerFacts{}, authz.ErrDenied
	}
	if err := record("completed", result.Code); err != nil {
		return DockerFacts{}, auth.ErrAuditUnavailable
	}
	if result.Code != "ok" {
		result.Containers = []DockerContainerFact{}
		if container == "" {
			s.docker.mu.Lock()
			delete(s.docker.cache, host.HostID)
			s.docker.mu.Unlock()
		}
	} else if container == "" {
		s.docker.mu.Lock()
		if len(s.docker.cache) >= 128 {
			clear(s.docker.cache)
		}
		s.docker.cache[host.HostID] = cachedDockerFacts{agent: *host.AgentID, facts: result}
		s.docker.mu.Unlock()
	}
	return result, nil
}
