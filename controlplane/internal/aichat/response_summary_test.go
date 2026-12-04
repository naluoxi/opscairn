package aichat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestResponsesPublicSummaryEvents(t *testing.T) {
	var events []Event
	collector := streamCollector{protocol: "responses", emit: func(event Event) error { events = append(events, event); return nil }}
	accept := func(raw string) {
		t.Helper()
		if err := collector.accept([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	accept(`{"type":"response.created"}`)
	accept(`{"type":"response.in_progress"}`)
	accept(`{"type":"response.reasoning_text.delta","delta":"private fixture"}`)
	if len(events) != 0 {
		t.Fatal("generic lifecycle or non-summary text changed the display")
	}
	accept(`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"r"}}`)
	accept(`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"先"}`)
	accept(`{"type":"response.reasoning_summary_text.done","output_index":0,"summary_index":0,"text":"先算"}`)
	accept(`{"type":"response.reasoning_summary_part.done","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":"先算"}}`)
	const item = `{"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"先算"},{"type":"summary_text","text":"再验"}],"content":[{"type":"reasoning_text","text":"private fixture"}],"encrypted_content":"private fixture"}`
	accept(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`)
	accept(`{"type":"response.completed","response":{"status":"completed","output":[` + item + `,{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`)
	if err := collector.finalize(); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	if !reflect.DeepEqual(types, []string{"phase", "reasoning", "reasoning", "summary_done", "reasoning", "summary_done"}) || events[0].Phase != "reasoning" || collector.result().reasoning != "先算再验" {
		t.Fatalf("public summary event order %v", types)
	}
	raw, _ := json.Marshal(events)
	if strings.Contains(string(raw), "private fixture") {
		t.Fatal("private field reached the display")
	}
}

func TestResponsesOptionalSummaryAdmission(t *testing.T) {
	model := Model{Protocol: "responses", BaseURL: "https://api.openai.com/v1", Model: "gpt-6.2-sol", Reasoning: "medium", MaxOutputTokens: 512}
	for _, tc := range []struct {
		name, effort, url string
		visible, want     bool
	}{
		{"chat", "medium", model.BaseURL, true, true}, {"default", "", model.BaseURL, true, true},
		{"disabled", "none", model.BaseURL, true, false}, {"internal", "medium", model.BaseURL, false, false},
		{"compatible", "medium", "https://provider.invalid/v1", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := model
			m.BaseURL = tc.url
			m.Reasoning = tc.effort
			_, body, err := buildRequest(m, nil, "fixture", requestOptions{visibleSummary: tc.visible})
			if err != nil {
				t.Fatal(err)
			}
			reasoning, _ := body["reasoning"].(map[string]any)
			if (reasoning["summary"] == "concise") != tc.want {
				t.Fatal("incorrect optional summary request")
			}
		})
	}
	for _, tc := range []struct {
		parameter         string
		status, wantCalls int
	}{{"reasoning.summary", 400, 2}, {"input", 400, 1}, {"reasoning.summary", 500, 1}} {
		calls := 0
		transport := backgroundResultTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			var in struct {
				Reasoning struct{ Summary, Effort string }
			}
			if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
				t.Fatal(err)
			}
			if in.Reasoning.Effort != "medium" {
				t.Fatal("lost configured effort")
			}
			if calls == 1 {
				if in.Reasoning.Summary != "concise" {
					t.Fatal("missing concise request")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"unsupported_value","param":"` + tc.parameter + `"}}`))}, nil
			}
			if in.Reasoning.Summary != "" {
				t.Fatal("unsupported parameter retained")
			}
			response := "data: " + `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}` + "\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
		})
		result, err := callProvider(context.Background(), &http.Client{Transport: transport}, model, nil, "fixture", func(Event) error { return nil }, requestOptions{visibleSummary: true})
		if calls != tc.wantCalls || (err == nil) != (tc.wantCalls == 2) || (err == nil && (result.output != "ok" || result.reasoning != "")) {
			t.Fatalf("fallback admission %s %d, calls=%d", tc.parameter, tc.status, calls)
		}
	}
}

func TestResponsesCompletedOnlyPublicSummary(t *testing.T) {
	var events []Event
	s := streamCollector{protocol: "responses", emit: func(e Event) error { events = append(events, e); return nil }}
	err := s.accept([]byte(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"public"}]},{"type":"reasoning","content":[{"type":"reasoning_text","text":"unpublished"}]},{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.finalize(); err != nil {
		t.Fatal(err)
	}
	if s.reasoning.String() != "public" || len(events) != 2 || events[1].Type != "summary_done" {
		t.Fatal("completed-only public part was not delimited")
	}
}

func TestResponsesFailedFinalItemRetainsPublicPrefix(t *testing.T) {
	const stream = "data: " + `{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"public prefix"}]},{"type":"unknown_fixture"}]}}` + "\n\n"
	transport := backgroundResultTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})
	visible := ""
	result, err := callProvider(context.Background(), &http.Client{Transport: transport}, Model{Protocol: "responses", BaseURL: "https://provider.invalid/v1", Model: "fixture"}, nil, "fixture", func(e Event) error {
		if e.Type == "reasoning" {
			visible += e.Text
		}
		return nil
	})
	if err == nil || visible != "public prefix" || result.reasoning != visible {
		t.Fatal("failed final payload discarded already delivered summary")
	}
}

func TestAnthropicPublishesOnlyOfficialSummary(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, model, effort string
		visible, wantSummary          bool
	}{
		{"official", "https://api.anthropic.com/v1", "claude-sonnet-4-6", "adaptive", true, true},
		{"provider default", "https://api.anthropic.com/v1", "claude-sonnet-4-6", "", true, true},
		{"compatible", "https://compatible.invalid/v1", "claude-sonnet-4-6", "adaptive", true, false},
		{"legacy", "https://api.anthropic.com/v1", "claude-3-7-sonnet", "adaptive", true, false},
		{"internal", "https://api.anthropic.com/v1", "claude-sonnet-4-6", "adaptive", false, false},
		{"disabled", "https://api.anthropic.com/v1", "claude-sonnet-4-6", "none", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := Model{Protocol: "anthropic", Model: tc.model, BaseURL: tc.endpoint, Reasoning: tc.effort}
			transport := backgroundResultTransport(func(req *http.Request) (*http.Response, error) {
				var body struct{ Thinking struct{ Display string } }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				wantOptIn := tc.wantSummary && tc.effort != ""
				if (body.Thinking.Display == "summarized") != wantOptIn {
					t.Fatalf("unexpected display selection %q", body.Thinking.Display)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fixture("anthropic")))}, nil
			})
			var events []Event
			result, err := callProvider(context.Background(), &http.Client{Transport: transport}, model, nil, "hello", func(e Event) error {
				events = append(events, e)
				return nil
			}, requestOptions{visibleSummary: tc.visible})
			if err != nil || result.output != "hello" || !strings.Contains(string(result.native), "provider thinking") {
				t.Fatal("lost assistant output or native history", err)
			}
			var summary strings.Builder
			var done int
			for _, event := range events {
				if event.Type == "reasoning" {
					if event.SummaryState != "streaming" {
						t.Fatal("untagged reasoning sent to the browser")
					}
					summary.WriteString(event.Text)
				}
				if event.Type == "summary_done" {
					done++
				}
			}
			wantText, wantDone := "", 0
			if tc.wantSummary {
				wantText, wantDone = "provider thinking", 1
			}
			if result.reasoning != wantText || summary.String() != wantText || done != wantDone {
				t.Fatal("wrong visible thinking or part boundary")
			}
		})
	}
}

func TestAnthropicPrivateBlocksCannotEmitDisplayText(t *testing.T) {
	var events []Event
	s := streamCollector{protocol: "anthropic", blocks: map[int]map[string]json.RawMessage{}, emit: func(e Event) error {
		events = append(events, e)
		return nil
	}}
	if err := s.accept([]byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"private","text":"private"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.accept([]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"private"}}`)); err != ErrIncomplete {
		t.Fatal("accepted text delta on thinking block", err)
	}
	if len(events) != 1 || events[0].Type != "phase" || events[0].Text != "" {
		t.Fatal("private thinking reached display", events)
	}
}
