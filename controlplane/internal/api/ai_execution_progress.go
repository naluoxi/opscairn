package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

const maxExecutionProgressItems = 64

var errExecutionProgressLimit = errors.New("执行状态数量过多")

type executionProgressEvent struct {
	Head        *aichat.ConversationHead         `json:"head,omitempty"`
	ExecutionID idgen.ID                         `json:"execution_id,omitempty"`
	Type        string                           `json:"type"`
	Execution   *operation.ExecutionProgressView `json:"execution,omitempty"`
	Error       string                           `json:"error,omitempty"`
	Code        string                           `json:"code,omitempty"`
	Status      int                              `json:"status,omitempty"`
}

func executionProgressError(err error) (int, string, string) {
	if errors.Is(err, errExecutionProgressLimit) {
		return http.StatusRequestEntityTooLarge, err.Error(), "execution_progress_limit"
	}
	return aiErrorDetails(err)
}

// This is an observer of execution facts, independent of the chat waiter. It
// never starts a model request, acknowledges completion, or cancels a command.
func (s *Server) handleAIExecutionProgress(c *gin.Context) {
	id, ok := resourceID(c, "conversation_id")
	if !ok {
		return
	}
	token, _ := c.Cookie(sessionCookie)
	actor := actorFrom(c)
	var head aichat.ConversationHead
	load := func() ([]operation.ExecutionProgressView, error) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		if err := s.ai.CheckConversation(ctx, actor, id); err != nil {
			return nil, err
		}
		items, err := s.ai.Execution().ExecutionProgress(ctx, actor, token, id)
		if err != nil {
			return nil, err
		}
		if len(items) > maxExecutionProgressItems {
			return nil, errExecutionProgressLimit
		}
		head, err = s.ai.ConversationHead(ctx, actor, id)
		return items, err
	}
	items, err := load()
	if err != nil {
		status, message, code := executionProgressError(err)
		c.JSON(status, gin.H{"error": message, "code": code})
		return
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	controller := http.NewResponseController(c.Writer)
	write := func(event executionProgressEvent) bool {
		data, err := json.Marshal(event)
		if err != nil {
			return false
		}
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	unregister := s.ai.Execution().ObserveConversation(actor, id, token)
	defer unregister()
	sent := head
	if !write(executionProgressEvent{Type: "ready", Head: &head}) {
		return
	}
	previous := make(map[idgen.ID][32]byte)
	changed := func(items []operation.ExecutionProgressView) bool {
		current := make(map[idgen.ID][32]byte, len(items))
		// Oldest first keeps bounded client snapshots in observation order.
		for index := len(items) - 1; index >= 0; index-- {
			item := items[index]
			raw, err := json.Marshal(item)
			if err != nil {
				return false
			}
			digest := sha256.Sum256(raw)
			current[item.ExecutionID] = digest
			if old, exists := previous[item.ExecutionID]; (!exists || old != digest) && !write(executionProgressEvent{Type: "execution", Execution: &item}) {
				return false
			}
		}
		for id := range previous {
			if _, visible := current[id]; !visible && !write(executionProgressEvent{Type: "removed", ExecutionID: id}) {
				return false
			}
		}
		previous = current
		return true
	}
	if !changed(items) {
		return
	}
	updates := time.NewTicker(time.Second)
	defer updates.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-updates.C:
			items, err := load()
			if err != nil {
				if c.Request.Context().Err() == nil {
					status, message, code := executionProgressError(err)
					write(executionProgressEvent{Type: "error", Error: message, Code: code, Status: status})
				}
				return
			}
			if head != sent {
				if !write(executionProgressEvent{Type: "conversation", Head: &head}) {
					return
				}
				sent = head
			}
			if !changed(items) {
				return
			}
		case <-heartbeat.C:
			if !write(executionProgressEvent{Type: "ready"}) {
				return
			}
		}
	}
}
