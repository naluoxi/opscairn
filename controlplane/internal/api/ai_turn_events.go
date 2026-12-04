package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

func (s *Server) handleAITurnEvents(c *gin.Context) {
	conversation, ok := resourceID(c, "conversation_id")
	if !ok {
		return
	}
	turn, ok := resourceID(c, "turn_id")
	if !ok {
		return
	}
	after, err := strconv.ParseUint(c.Query("after"), 10, 53)
	if err != nil {
		aiError(c, aichat.ErrInvalid)
		return
	}
	ctx := c.Request.Context()
	actor := actorFrom(c)
	sub, err := s.ai.SubscribeTurn(ctx, actor, conversation, turn)
	if err != nil {
		aiError(c, err)
		return
	}
	defer sub.Close()
	token, _ := c.Cookie(sessionCookie)
	check := func() error {
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		current, err := s.auth.InspectSession(checkCtx, token)
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return authz.ErrDenied
		}
		if err != nil {
			return err
		}
		if current.ID != actor.ID {
			return authz.ErrDenied
		}
		return s.ai.CheckConversation(checkCtx, current, conversation)
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Accel-Buffering", "no")
	controller := http.NewResponseController(c.Writer)
	write := func(frame string) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := fmt.Fprint(c.Writer, frame)
		return err == nil && controller.Flush() == nil
	}
	if !write(": connected\n\n") {
		return
	}
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	for {
		events, changed := sub.Read(after)
		if len(events) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			case <-heartbeat.C:
			}
		}
		if err := check(); err != nil {
			status, message, code := aiErrorDetails(err)
			data, _ := json.Marshal(gin.H{"type": "error", "status": status, "code": code, "error": message})
			write("data: " + string(data) + "\n\n")
			return
		}
		if len(events) == 0 {
			if !write(": heartbeat\n\n") {
				return
			}
			continue
		}
		// A caught-up reader normally has one frame. Bound the write time of
		// an entire catch-up batch before checking access again.
		var frames strings.Builder
		for _, event := range events {
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			frames.WriteString("data: ")
			frames.Write(data)
			frames.WriteString("\n\n")
			after = event.Sequence
		}
		if !write(frames.String()) || events[len(events)-1].Type == "sync" {
			return
		}
	}
}
