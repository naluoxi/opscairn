package aichat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMeasuredContextCountsOnlyUnseenItems(t *testing.T) {
	r := Run{model: Model{ID: 1, Version: 3, Protocol: "responses", MaxContextTokens: 272000, CompactionPercent: 90}}
	o := requestOptions{items: []json.RawMessage{json.RawMessage(strings.Repeat("large historical record ", 50000)), json.RawMessage(`{"output":"new"}`)}, meter: contextMeter{tokens: 136897, covered: 1}, hasResponse: true}
	if estimateContext(r.model, nil, "", o) < 244800 {
		t.Fatal("fixture must cross threshold under full estimation")
	}
	if got := r.occupancy(o); got != 136897+itemCost(o.items[1:]) {
		t.Fatal(got)
	}
	total := providerResult{usage: Usage{ContextTokens: 136897, ModelRequests: 6}}
	if err := r.compact(&o, &total, func(Event) error { t.Fatal("unexpected compaction"); return nil }); err != nil {
		t.Fatal(err)
	}
	o.items = append(o.items, json.RawMessage(`{"role":"assistant","content":"no usage"}`))
	if got := r.occupancy(o); got != 136897+itemCost(o.items[1:]) {
		t.Fatal("usage gap lost", got)
	}
}

func TestContextMeterAcrossWakeAndModelChange(t *testing.T) {
	r := Run{model: Model{ID: 7, Version: 4, Protocol: "responses"}, turn: Turn{Source: "execution", Input: "background notification"}}
	o := requestOptions{personalMemory: "snapshot"}
	native, _ := json.Marshal(nativeHistory{Version: 1, Items: []json.RawMessage{json.RawMessage(`{"role":"assistant","content":"done"}`)}})
	r.history = []Turn{{ID: 1, Source: "user", Status: "completed", ModelID: 7, ModelVersion: 4, native: native, Usage: Usage{ModelRequests: 1, ContextReport: &ContextReport{ModelID: 7, ModelVersion: 4, RequestIndex: 1, ContextTokens: 84000}}}}
	r.history[0].replayCost = estimateContext(r.model, r.history, "", o)
	if got := r.previousMeter(o); got.tokens <= 84000 || got.tokens > 84100 {
		t.Fatal(got)
	}
	if r.previousMeter(requestOptions{personalMemory: "new snapshot"}).tokens <= r.previousMeter(o).tokens {
		t.Fatal("missing prompt delta")
	}
	r.history[0].Usage.ModelRequests++
	r.history[0].Usage.Reading = &ContextReading{ModelID: 7, ModelVersion: 4, Estimated: true, Tokens: 84500}
	if got := r.previousMeter(o); got.tokens <= 84500 || got.tokens > 84600 {
		t.Fatal("lost unmeasured tail", got)
	}
	r.model.ID++
	if r.previousMeter(o).tokens < 84500 {
		t.Fatal("lost estimate across models")
	}
	r.model.ID--
	r.model.Version++
	if r.previousMeter(o).tokens < 84500 {
		t.Fatal("lost estimate across versions")
	}
	r.model.Version--
	r.summaryThrough = 1
	if r.previousMeter(o).tokens != 0 {
		t.Fatal("reused across checkpoint")
	}
}

func TestOverflowHandoffResetsLiveReadingBeforeContinuation(t *testing.T) {
	f := newBackgroundFixture(t)
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=272000"); err != nil {
		t.Fatal(err)
	}
	priorDone := make(chan Turn, 1)
	run, err := f.service.Start(t.Context(), f.actor, f.token, f.conversation, "old unique marker")
	if err != nil {
		t.Fatal(err)
	}
	go func() { priorDone <- run.Execute(func(Event) error { return nil }) }()
	close(f.next(t).release)
	if messageTurn(t, priorDone).Status != "completed" {
		t.Fatal("fixture")
	}
	run, done, first := startMessageRun(t, f)
	first.reply <- contextReportToolResponse("once", 136897, 10, 100)
	const overflow = "data: " + `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded"}}}` + "\n\n"
	f.next(t).reply <- overflow
	summary := f.next(t)
	if !strings.Contains(string(summary.body), contextCompactionTask) {
		t.Fatal("missing overflow handoff")
	}
	summary.reply <- fixtureCompletedResponse(fixtureHandoff("done"))
	continuation := f.next(t)
	if !strings.Contains(string(continuation.body), inTurnCompactionNotice) {
		t.Fatal("missing continuation")
	}
	rows, err := f.service.Turns(t.Context(), f.actor, f.conversation)
	if err != nil || len(rows) != 2 {
		t.Fatal(err)
	}
	u := rows[1].Usage
	if u.Reading == nil || !u.Reading.Estimated || u.Reading.Tokens >= 136897 || u.ContextReport.ContextTokens != 136907 {
		t.Fatalf("stale reading %+v", u.Reading)
	}
	sub, err := f.service.SubscribeTurn(t.Context(), f.actor, f.conversation, run.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	batch, _ := sub.Read(*rows[1].Sequence - 1)
	sub.Close()
	found := false
	for _, event := range batch {
		if event.Type == "compacted" && event.Reading != nil && *event.Reading == *u.Reading {
			found = true
		}
	}
	if !found {
		t.Fatal("observer missed post-compaction reading")
	}
	close(continuation.release)
	final := messageTurn(t, done)
	if !final.Usage.Compacted || final.Status != "completed" || len(final.Tools) != 1 || final.Usage.ModelRequests != 4 {
		t.Fatal("replayed tool or lost continuation")
	}
	_, done, follow := startMessageRun(t, f)
	if strings.Contains(string(follow.body), "old unique marker") || !strings.Contains(string(follow.body), inTurnCompactionNotice) {
		t.Fatal("old context returned")
	}
	close(follow.release)
	messageTurn(t, done)
}

func TestOverflowRetryOnceAndNeverAfterOutput(t *testing.T) {
	const rejected = "data: " + `{"type":"error","code":"context_length_exceeded"}` + "\n\n"
	for _, partial := range []bool{false, true} {
		f := newBackgroundFixture(t)
		_, done, first := startMessageRun(t, f)
		first.reply <- contextReportToolResponse("read", 100, 5, 0)
		second := f.next(t)
		if partial {
			second.reply <- "data: " + `{"type":"response.output_text.delta","delta":"partial"}` + "\n\n" + rejected
		} else {
			second.reply <- rejected
			close(f.next(t).release)
			f.next(t).reply <- rejected
		}
		v := messageTurn(t, done)
		if v.Status != "failed" || len(v.Tools) != 1 || v.Usage.Compacted == partial {
			t.Fatal("unsafe overflow retry", v.Status, v.Usage.Compacted)
		}
	}
}

func TestContextOverflowClassification(t *testing.T) {
	for _, raw := range []string{`{"error":{"code":"context_length_exceeded"}}`, `{"error":{"type":"invalid_request_error","message":"prompt is too long: 9000 tokens"}}`} {
		if !contextOverflow([]byte(raw)) {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"error":{"code":"rate_limit_exceeded"}}`, `{"error":{"message":"context_length_exceeded"}}`, `{"error":{"param":"max_output_tokens"}}`} {
		if contextOverflow([]byte(raw)) {
			t.Fatal(raw)
		}
	}
}

func TestLongToolHistorySwitchWindows(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec("UPDATE ai_models SET max_context_tokens=272000"); err != nil {
		t.Fatal(err)
	}
	admin, _, err := f.audit.CreateUserWithRole(ctx, "switch-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	// The byte estimate of six results exceeds 272k, but the provider sees 130k.
	result, _ := json.Marshal(map[string]string{"padding": strings.Repeat(" international", 16000)})
	f.service.tools = backgroundResultRegistry{toolRegistry: f.service.tools, result: result}
	run, done, req := startMessageRun(t, f)
	for i := 0; i < 6; i++ {
		req.reply <- contextReportToolResponse(fmt.Sprintf("read-%d", i), 14000+i*19000, 20, 0)
		req = f.next(t)
		if strings.Contains(string(req.body), contextCompactionTask) {
			t.Fatal("premature compaction")
		}
	}
	response := strings.Replace(fixtureCompletedResponse("ok"), `"output":[`, `"usage":{"input_tokens":129900,"output_tokens":100},"output":[`, 1)
	req.reply <- response
	if v := messageTurn(t, done); v.Status != "completed" || v.Usage.Compacted || len(v.Tools) != 6 {
		t.Fatal("initial turn", v.Status)
	}
	for _, window := range []int{272000, 64000} {
		name := fmt.Sprintf("switch-%d", window)
		id, err := f.service.SaveModel(ctx, admin, 0, ModelInput{Name: name, Model: name, BaseURL: run.model.BaseURL, Protocol: "responses", MaxOutputTokens: 2048, MaxContextTokens: window, CacheMode: "default", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		next, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "continue", SendOptions{ModelID: id})
		if err != nil {
			t.Fatal(err)
		}
		finished := make(chan Turn, 1)
		go func() { finished <- next.Execute(func(Event) error { return nil }) }()
		request := f.next(t)
		if window == 64000 {
			if !strings.Contains(string(request.body), contextCompactionTask) || len(request.body) > 200000 {
				t.Fatal("summary missing or oversized", len(request.body))
			}
			close(request.release)
			request = f.next(t)
			if len(request.body) > 200000 {
				t.Fatal("oversized continuation")
			}
			close(request.release)
		} else {
			if strings.Contains(string(request.body), contextCompactionTask) || len(request.body) < 1200000 {
				t.Fatal("lost history on model switch")
			}
			rows, err := f.service.Turns(ctx, f.actor, f.conversation)
			if err != nil {
				t.Fatal(err)
			}
			reading := rows[len(rows)-1].Usage.Reading
			if reading == nil || reading.ModelID != id || !reading.Estimated || reading.Tokens < 125000 || reading.Tokens > 135000 {
				t.Fatal("stale or inflated estimate", reading)
			}
			request.reply <- response
		}
		if v := messageTurn(t, finished); v.Status != "completed" || v.Usage.Compacted != (window == 64000) {
			t.Fatal(name, v.Status, v.Error)
		}
	}
}

func TestMeterAfterCompactBelowEstimatedSystemCost(t *testing.T) {
	r := Run{model: Model{ID: 1, Version: 1, SystemPrompt: strings.Repeat("x", 80000)}, turn: Turn{Input: "more"}}
	o := requestOptions{}
	r.history = []Turn{{ID: 2, Status: "completed", ModelID: 1, ModelVersion: 1, Usage: Usage{Compacted: true, ModelRequests: 2, ContextReport: &ContextReport{ModelID: 1, ModelVersion: 1, RequestIndex: 2, ContextTokens: 15459}}}}
	r.history[0].replayCost = estimateContext(r.model, r.history, "", o)
	if got := r.previousMeter(o).tokens; got != 15460 {
		t.Fatal("lost measured prefix", got)
	}
	r.model.SystemPrompt += strings.Repeat("x", 4000)
	if got := r.previousMeter(o).tokens; got != 16460 {
		t.Fatal("missing system change", got)
	}
	r.history[0].Usage.ContextReport.ModelID = 9
	if got := r.previousMeter(o).tokens; got != 0 {
		t.Fatal("accepted mismatched report", got)
	}
}

func TestOverflowAfterPartialToolIsNotRetryable(t *testing.T) {
	for protocol, fragment := range map[string]string{
		"responses":        `{"type":"response.output_item.added","item":{"type":"function_call"}}`,
		"chat-completions": `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call","function":{"name":"asset_list"}}]}}]}`,
		"anthropic":        `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call","name":"asset_list"}}`,
	} {
		t.Run(protocol, func(t *testing.T) {
			c := streamCollector{protocol: protocol, allowTools: true, blocks: map[int]map[string]json.RawMessage{}, chatCalls: map[int]*chatCallDelta{}, emit: func(Event) error { return nil }}
			if err := c.accept([]byte(fragment)); err != nil {
				t.Fatal(err)
			}
			if err := c.accept([]byte(`{"type":"error","error":{"code":"context_length_exceeded"}}`)); err != ErrIncomplete {
				t.Fatalf("expected interrupted stream, got %v", err)
			}
		})
	}
}
