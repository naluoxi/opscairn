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

// The same final reasoning part can be repeated in the part, the item and
// the aggregate response. A second item here has no streamed text deltas.
const deepseekThinkingFixture = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"r0"}}

data: {"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"reasoning_text","text":""}}

data: {"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"first"}

data: {"type":"response.reasoning_text.done","output_index":0,"content_index":0,"text":"first part"}

data: {"type":"response.content_part.done","output_index":0,"content_index":0,"part":{"type":"reasoning_text","text":"first part"}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"r0","content":[{"type":"reasoning_text","text":"first part"}]}}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"reasoning","id":"r1"}}

data: {"type":"response.output_item.done","output_index":1,"item":{"type":"reasoning","id":"r1","content":[{"type":"reasoning_text","text":"second part"}]}}

data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"r0","content":[{"type":"reasoning_text","text":"first part"}]},{"type":"reasoning","id":"r1","content":[{"type":"reasoning_text","text":"second part"}]},{"type":"message","content":[{"type":"output_text","text":"answer"}]}]}}

`

func thinkingFixtureClient(stream string) *http.Client {
	return &http.Client{Transport: backgroundResultTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(stream)),
		}, nil
	})}
}

func TestDeepSeekThinkingWireBoundaries(t *testing.T) {
	const official = "https://api.deepseek.com"
	for _, tc := range []struct {
		name, protocol, endpoint, model, stream string
		visible                                 bool
		want                                    []string
	}{
		{"official Responses", "responses", official, "deepseek-flash", deepseekThinkingFixture, true, []string{"first", " part", "END"}},
		{"lookalike", "responses", official + ".example/v1", "deepseek-flash", deepseekThinkingFixture, true, nil},
		{"unknown model", "responses", official, "other", deepseekThinkingFixture, true, nil},
		{"internal", "responses", official, "deepseek-flash", deepseekThinkingFixture, false, nil},
		{"completed only", "responses", official, "deepseek-flash", deepseekThinkingFixture[strings.LastIndex(deepseekThinkingFixture, "data: "):], true, nil},
		{"official Chat", "chat-completions", official + "/v1", "deepseek-flash", fixture("chat-completions"), true, []string{"private thinking", "END"}},
		{"third-party Chat", "chat-completions", "https://custom.invalid", "deepseek-flash", fixture("chat-completions"), true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := Model{Protocol: tc.protocol, BaseURL: tc.endpoint, Model: tc.model}
			var live []string
			result, err := callProvider(context.Background(), thinkingFixtureClient(tc.stream), model, nil, "hello", func(e Event) error {
				switch e.Type {
				case "thinking":
					live = append(live, e.Text)
				case "thinking_done":
					live = append(live, "END")
				case "reasoning":
					t.Error("original thinking misclassified as a summary")
				}
				return nil
			}, requestOptions{visibleSummary: tc.visible})
			if err != nil || !reflect.DeepEqual(live, tc.want) || result.reasoning != "" || result.output == "" {
				t.Fatalf("unexpected live display %q, %v", live, err)
			}
			items, err := resultItems(tc.protocol, result)
			raw, _ := json.Marshal(items)
			if err != nil || !(strings.Contains(string(raw), "first part") || strings.Contains(string(raw), "private thinking")) {
				t.Fatal("lost native provider continuation", err)
			}
			if tc.protocol == "responses" && tc.endpoint == official && tc.model == "deepseek-flash" && tc.visible {
				if result.nativeThinkingBytes != len("first partsecond part") || !strings.Contains(string(raw), "second part") {
					t.Fatal("done-only text was dropped or counted twice")
				}
			}
		})
	}
}

func TestDeepSeekThinkingExpiresOnStreamFailure(t *testing.T) {
	model := Model{Protocol: "responses", BaseURL: "https://api.deepseek.com", Model: "deepseek-flash"}
	stream, _, _ := strings.Cut(deepseekThinkingFixture, `data: {"type":"response.reasoning_text.done"`)
	var last string
	result, err := callProvider(context.Background(), thinkingFixtureClient(stream), model, nil, "hello", func(e Event) error {
		last = e.Type
		return nil
	}, requestOptions{visibleSummary: true})
	if err == nil || last != "thinking_done" || result.reasoning != "" || len(result.native) != 0 {
		t.Fatal("incomplete stream retained readable original thinking")
	}
}

func TestDeepSeekThinkingLiveSnapshotAndExpiry(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	// All requests stay in the synthetic transport, including this named
	// official endpoint. No real key or external network is used.
	f.service.client = thinkingFixtureClient(deepseekThinkingFixture)
	if _, err := f.db.Exec(`UPDATE ai_models SET base_url='https://api.deepseek.com',model='deepseek-flash'`); err != nil {
		t.Fatal(err)
	}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "hello")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := f.service.SubscribeTurn(ctx, f.actor, f.conversation, run.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	var active string
	var parts int
	var sawNextBlock bool
	final := run.Execute(func(e Event) error {
		switch e.Type {
		case "thinking":
			active += e.Text
			events, _ := sub.Read(e.Sequence - 1)
			if len(events) != 1 || events[0].Type != "thinking" || events[0].Text != e.Text {
				t.Error("current live delta unavailable for reconnect")
			}
		case "thinking_done":
			active = ""
			parts++
			events, _ := sub.Read(e.Sequence - 2)
			if len(events) != 1 || events[0].Type != "sync" || events[0].Text != "" {
				t.Error("stale cursor could replay completed thinking")
			}
		case "phase":
			if parts != 1 || e.Phase != "reasoning" {
				return nil
			}
			sawNextBlock = true
		default:
			return nil
		}
		turns, err := f.service.Turns(ctx, f.actor, f.conversation)
		if err != nil || len(turns) != 1 || turns[0].PublicThinking != active || turns[0].ReasoningSummary != "" {
			t.Error("in-flight snapshot diverged from active thinking", err)
		}
		return nil
	})
	turns, err := f.service.Turns(ctx, f.actor, f.conversation)
	raw, _ := json.Marshal(append(turns, final))
	if err != nil || parts != 1 || !sawNextBlock || final.Status != "completed" || strings.Contains(string(raw), "first part") || strings.Contains(string(raw), "second part") || strings.Contains(string(raw), "public_thinking") {
		t.Fatal("terminal or historical view retained original thinking", err)
	}
	var segments, summary string
	if err := f.db.QueryRow("SELECT segments::text,reasoning_summary FROM ai_turns WHERE id=$1", final.ID).Scan(&segments, &summary); err != nil ||
		summary != "" || strings.Contains(segments, "first part") || strings.Contains(segments, "second part") {
		t.Fatal("original thinking reached persistent display fields", err)
	}
	replay, err := f.service.loadTurns(ctx, f.db, f.conversation, true)
	if err != nil || len(replay) != 1 || !strings.Contains(string(replay[0].native), "second part") {
		t.Fatal("same-provider encrypted continuation lost original thinking", err)
	}
	converted := string(portableHistory("chat-completions", replay[0]))
	if strings.Contains(converted, "first part") || strings.Contains(converted, "second part") || !strings.Contains(converted, "answer") {
		t.Fatal("cross-provider history included original thinking or lost the answer")
	}
}
