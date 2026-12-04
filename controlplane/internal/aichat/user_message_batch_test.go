package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

// Controlled tools locate the two-read completion window; PostgreSQL admission,
// tool records, source binding and all three provider serializers are real.
type steeringBatchRegistry struct {
	toolRegistry
	entered  chan string
	finished chan string
	fast     chan struct{}
	slow     chan struct{}
}

func (r steeringBatchRegistry) Execute(ctx context.Context, _ *auth.User, call aitools.Call) (aitools.Outcome, error) {
	if call.ID == "call-0" || call.ID == "call-1" {
		r.entered <- call.ID
		release := r.fast
		if call.ID == "call-1" {
			release = r.slow
		}
		select {
		case <-release:
		case <-ctx.Done():
			return aitools.Outcome{}, ctx.Err()
		}
		r.finished <- call.ID
	}
	return aitools.Outcome{Data: json.RawMessage(fmt.Sprintf(`{"marker":%q}`, call.ID))}, nil
}

func TestSteeringWaitsForCompleteToolBatchAndSealsLaterToolBoundary(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			f := newBackgroundFixture(t)
			if _, err := f.db.Exec("UPDATE ai_models SET protocol=$1", protocol); err != nil {
				t.Fatal(err)
			}
			registry := steeringBatchRegistry{toolRegistry: f.service.tools, entered: make(chan string, 2), finished: make(chan string, 2), fast: make(chan struct{}), slow: make(chan struct{})}
			f.service.tools = registry
			requests := make(chan map[string]json.RawMessage, 4)
			f.service.client = &http.Client{Transport: backgroundResultTransport(func(request *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(request.Body)
				if err != nil {
					return nil, err
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal(raw, &body); err != nil {
					return nil, err
				}
				requests <- body
				ordinal := f.calls.Add(1)
				response := fixture(protocol)
				if ordinal == 1 {
					response, _ = toolBatchFixture(protocol, 2)
				}
				if ordinal == 2 {
					response, _ = toolBatchFixture(protocol, 1)
					response = strings.ReplaceAll(response, "call-0", "after-steering")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response)), Request: request}, nil
			})}
			run, err := f.service.Start(context.Background(), f.actor, f.token, f.conversation, "Inspect the two controlled readings")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan Turn, 1)
			go func() { done <- run.Execute(func(Event) error { return nil }) }()
			for i := 0; i < 2; i++ {
				select {
				case <-registry.entered:
				case <-time.After(10 * time.Second):
					t.Fatal("batch tool did not enter")
				}
			}
			message := submitMessage(t, f, run.turn.ID, "steer", "batch-steering-marker")
			close(registry.fast)
			select {
			case <-registry.finished:
			case <-time.After(10 * time.Second):
				t.Fatal("first tool did not finish")
			}
			var status string
			if err := f.db.QueryRow("SELECT status FROM ai_user_messages WHERE id=$1", message.ID).Scan(&status); err != nil || status != "pending" || f.calls.Load() != 1 {
				t.Fatal("steer split an unfinished tool batch", err)
			}
			close(registry.slow)
			if turn := messageTurn(t, done); turn.Status != "completed" {
				t.Fatal("batch continuation failed", turn.Error)
			}
			<-requests
			continued := <-requests
			_, calls := toolBatchFixture(protocol, 2)
			outcomes := []aitools.Outcome{{Data: json.RawMessage(`{"marker":"call-0"}`)}, {Data: json.RawMessage(`{"marker":"call-1"}`)}}
			assertToolBatchResults(t, protocol, continued, calls, outcomes)
			encoded, _ := json.Marshal(continued)
			if !strings.Contains(string(encoded), "batch-steering-marker") {
				t.Fatal("completed batch did not adopt steering")
			}
			var original, after int64
			if err := f.db.QueryRow("SELECT max(steering_through_id) FILTER(WHERE call_id IN ('call-0','call-1')),max(steering_through_id) FILTER(WHERE call_id='after-steering') FROM ai_tool_calls").Scan(&original, &after); err != nil || original != 0 || after != int64(message.ID) {
				t.Fatal("later steering rewrote an earlier tool boundary", original, after, err)
			}
		})
	}
}
