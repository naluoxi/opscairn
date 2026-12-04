package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestTurnExecutionModeFreezesAtUserAdmission(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	execution := f.service.Execution()
	_, initial, err := execution.ModeState(ctx, f.actor, f.token, f.conversation)
	if err != nil {
		t.Fatal(err)
	}
	if err := execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true, initial); err != nil {
		t.Fatal(err)
	}
	if err := execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false, initial); !errors.Is(err, operation.ErrModeChanged) {
		t.Fatalf("stale window changed mode: %v", err)
	}
	if _, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "inspect the database", SendOptions{ExpectedModeVersion: &initial}); !errors.Is(err, operation.ErrModeChanged) {
		t.Fatalf("stale window admitted: %v", err)
	}
	active := initial + 1
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "inspect the database", SendOptions{ExpectedModeVersion: &active})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Turn, 1)
	go func() { done <- run.Execute(func(Event) error { return nil }) }()
	first := f.next(t)
	assertPromptMode(t, first.body, operation.FullAccess)
	if err := execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.ApproveForMe, false, active); err != nil {
		t.Fatal(err)
	}
	queue := MessageInput{TargetTurnID: run.turn.ID, Mode: "queue", Content: "inspect the next one", RequestID: "frozen-queue", ExpectedModeVersion: &active}
	if _, err := f.service.SubmitMessage(ctx, f.actor, f.token, f.conversation, queue); !errors.Is(err, operation.ErrModeChanged) {
		t.Fatalf("stale queue admitted: %v", err)
	}
	queued := active + 1
	queue.ExpectedModeVersion = &queued
	if _, err := f.service.SubmitMessage(ctx, f.actor, f.token, f.conversation, queue); err != nil {
		t.Fatal(err)
	}
	if err := execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false, queued); err != nil {
		t.Fatal(err)
	}
	close(first.release)
	if turn := messageTurn(t, done); turn.ExecutionModeVersion != active || turn.ExecutionMode != operation.FullAccess {
		t.Fatalf("active turn changed to %s/%d", turn.ExecutionMode, turn.ExecutionModeVersion)
	}
	next := f.next(t)
	assertPromptMode(t, next.body, operation.ApproveForMe)
	close(next.release)
	turns := waitMessages(t, f, 2)
	if turns[1].ExecutionModeVersion != queued || turns[1].ExecutionMode != operation.ApproveForMe {
		t.Fatalf("queued turn changed to %s/%d", turns[1].ExecutionMode, turns[1].ExecutionModeVersion)
	}
	f.service.executionCompleted(f.actor, f.token, f.conversation, f.completion(t))
	notification := f.next(t)
	// The completion fixture records request/1; its notification inherits that
	// operation's mode even though the conversation preference is on revision 4.
	assertPromptMode(t, notification.body, operation.RequestApproval)
	close(notification.release)
	f.waitIdle(t)
	turns, err = f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(turns) != 3 || turns[2].ExecutionModeVersion != initial {
		t.Fatal("notification used the wrong mode revision", err)
	}
}

func assertPromptMode(t *testing.T, body []byte, want operation.Mode) {
	t.Helper()
	var request struct {
		Input []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	var last string
	for _, item := range request.Input {
		if item.Role == "developer" {
			if err := json.Unmarshal(item.Content, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !strings.Contains(last, "Platform execution mode for this turn: "+string(want)+".") {
		t.Fatalf("latest trusted mode %q does not match %s", last, want)
	}
}

func TestCurrentModeIsProviderContextOnAllProtocols(t *testing.T) {
	for mode, label := range map[operation.Mode]string{
		operation.RequestApproval: "请求批准",
		operation.ApproveForMe:    "帮我批准",
		operation.FullAccess:      "完全访问权限",
	} {
		if !strings.Contains(turnPolicyPrompt(mode), label) {
			t.Errorf("turn context for %s is missing its interface name %q", mode, label)
		}
	}
	for _, protocol := range []string{"responses", "chat-completions", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			model := Model{Protocol: protocol, Model: "fixture", SystemPrompt: "fixed system prompt"}
			_, body, err := buildRequest(model, nil, "discuss the service", requestOptions{executionMode: operation.FullAccess})
			if err != nil {
				t.Fatal(err)
			}
			if protocol == "responses" {
				encoded, _ := json.Marshal(body)
				assertPromptMode(t, encoded, operation.FullAccess)
				return
			}
			var system string
			if protocol == "chat-completions" {
				messages := body["messages"].([]json.RawMessage)
				var first struct{ Role, Content string }
				if err := json.Unmarshal(messages[0], &first); err != nil || first.Role != "system" {
					t.Fatal("missing system message", err)
				}
				system = first.Content
			} else {
				system = body["system"].(string)
			}
			if !strings.Contains(system, turnPolicyPrompt(operation.FullAccess)) {
				t.Fatal("current mode was missing from platform context")
			}
		})
	}
}
