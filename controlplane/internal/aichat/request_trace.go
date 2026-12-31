package aichat

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// The comparison window is bounded independently of conversation length. Only
// keyed fingerprints survive a request. Restarting Panel discards the key.
type requestWindow struct {
	mu       sync.Mutex
	previous map[idgen.ID]requestShape
}

type digest [16]byte
type requestShape struct {
	settings, tools, messages digest
	items                     []digest
	count                     int
	marks                     []int
}

var traceKey = func() [32]byte {
	var k [32]byte
	rand.Read(k[:])
	return k
}()

func fingerprint(data []byte) digest {
	h := hmac.New(sha256.New, traceKey[:])
	h.Write(data)
	return digest(h.Sum(nil)[:16])
}

func shapeOf(payload map[string]any) requestShape {
	settings := make(map[string]any)
	for k, v := range payload {
		switch k {
		case "tools", "messages", "input":
			continue
		}
		settings[k] = v
	}
	raw, _ := json.Marshal(settings)
	tools, _ := json.Marshal(payload["tools"])
	s := requestShape{settings: fingerprint(raw), tools: fingerprint(tools)}
	items, _ := payload["input"].([]json.RawMessage)
	if items == nil {
		items, _ = payload["messages"].([]json.RawMessage)
	}
	s.count = len(items)
	s.items = make([]digest, 0, min(2048, len(items)))
	h := hmac.New(sha256.New, traceKey[:])
	// Cache directives move across the last three questions. Track those
	// positions separately from changes to model-visible content.
	marker := []byte(`"prompt_cache_breakpoint":{"mode":"explicit"},`)
	for index, item := range items {
		if payload["prompt_cache_options"] != nil && bytes.Contains(item, marker) {
			item = bytes.Replace(item, marker, nil, 1)
			if len(s.marks) < 3 {
				s.marks = append(s.marks, index+1)
			}
		}
		d := fingerprint(item)
		if len(s.items) < cap(s.items) {
			s.items = append(s.items, d)
		}
		h.Write(d[:])
	}
	s.messages = digest(h.Sum(nil)[:16])
	return s
}

func (w *requestWindow) observe(id idgen.ID, next requestShape) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	prev, ok := w.previous[id]
	if w.previous == nil {
		w.previous = make(map[idgen.ID]requestShape)
	}
	if !ok && len(w.previous) >= 128 {
		for old := range w.previous {
			delete(w.previous, old)
			break
		}
	}
	w.previous[id] = next
	switch {
	case !ok:
		return "cold"
	case prev.tools != next.tools:
		return "tools"
	case prev.settings != next.settings:
		return "settings"
	case prev.messages == next.messages:
		return "identical"
	}
	for i := 0; i < min(len(prev.items), len(next.items)); i++ {
		if prev.items[i] != next.items[i] {
			return fmt.Sprintf("item:%d", i+1)
		}
	}
	if min(prev.count, next.count) > 2048 {
		return "after:2048"
	}
	if prev.count < next.count {
		return fmt.Sprintf("append:%d", prev.count+1)
	}
	return fmt.Sprintf("truncate:%d", next.count+1)
}

// Standard service tier, implicit/default 30m retention. Do not guess at prices
// for other endpoints, other models or requests with incomplete counters.
func standardCost(m Model, u Usage) string {
	if !officialAstra(m) || !u.Reported || !u.CacheReadReported || !u.CacheWriteReported {
		return "unknown"
	}
	ordinary := u.InputTokens - u.CacheReadTokens - u.CacheWriteTokens
	if ordinary < 0 {
		return "unknown"
	}
	in, out := int64(1), int64(40)
	if u.InputTokens > 272000 {
		in, out = 2, 60
	}
	tenths := in*(80*int64(ordinary)+4*int64(u.CacheReadTokens)+100*int64(u.CacheWriteTokens)) + 10*out*int64(u.OutputTokens)
	return fmt.Sprintf("%.7f", float64(tenths)/1e7)
}

func (opt requestOptions) startTrace(m Model, payload map[string]any) func(Usage, error) {
	r := opt.trace
	if r == nil || r.service == nil {
		return func(Usage, error) {}
	}
	shape := shapeOf(payload)
	change := r.service.traces.observe(r.conversation, shape)
	r.requestNumber++
	seq := r.requestNumber
	system := fingerprint([]byte(m.SystemPrompt))
	memory := fingerprint([]byte(opt.personalMemory))
	kind := opt.kind
	return func(u Usage, err error) {
		slog.Info("ai.provider.request", "conversation", r.conversation, "turn", r.turn.ID, "request", seq, "kind", kind,
			"system", fmt.Sprintf("%x", system), "memory", fmt.Sprintf("%x", memory),
			"settings", fmt.Sprintf("%x", shape.settings), "tools", fmt.Sprintf("%x", shape.tools), "items", shape.count,
			"breakpoints", shape.marks, "messages", fmt.Sprintf("%x", shape.messages), "first_change", change, "failed", err != nil, "reported", u.Reported,
			"input", u.InputTokens, "includes_cache", u.InputIncludesCache, "read", u.CacheReadTokens, "write", u.CacheWriteTokens,
			"read_reported", u.CacheReadReported, "write_reported", u.CacheWriteReported, "output", u.OutputTokens, "estimated_usd", standardCost(m, u))
	}
}
