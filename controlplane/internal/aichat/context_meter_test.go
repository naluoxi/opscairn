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
