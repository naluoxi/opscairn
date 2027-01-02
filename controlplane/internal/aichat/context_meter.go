package aichat

import (
	"encoding/json"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// ContextReading is the live occupancy, not a billable usage report. Revision
// orders estimates and measurements even when no model request has completed.
type ContextReading struct {
	Revision     int        `json:"revision"`
	ModelID      idgen.ID   `json:"model_id"`
	ModelVersion idgen.Long `json:"model_version"`
	Tokens       int        `json:"tokens"`
	Estimated    bool       `json:"estimated"`
}

func (r *Run) setReading(u *Usage, tokens int, estimated bool) {
	rev := 1
	if u.Reading != nil {
		rev += u.Reading.Revision
	}
	u.Reading = &ContextReading{rev, r.model.ID, r.model.Version, tokens, estimated}
}

func (r *Run) publishEstimate(u *Usage, tokens int, event string, emit func(Event) error) error {
	if r.manualCompact || tokens <= 0 {
		return nil
	}
	if prev := u.Reading; event == "context_usage" && prev != nil && prev.Estimated && prev.Tokens == tokens {
		return nil
	}
	r.setReading(u, tokens, true)
	raw, err := json.Marshal(u.Reading)
	if err != nil {
		return err
	}
	if _, err = r.service.db.ExecContext(r.ctx, `UPDATE ai_turns SET usage=usage || jsonb_build_object('context_reading',$2::jsonb) WHERE id=$1 AND status='running'`, r.turn.ID, string(raw)); err != nil {
		return err
	}
	return emit(Event{Type: event, Reading: u.Reading})
}

// A measurement covers the assistant's own output, never its local tool results.
// Only advance the boundary on a complete usage report.
type contextMeter struct {
	tokens, covered int
}

// Keep the last measurement across models. Compare like-for-like byte
// estimates to price only changes to the replay, instructions and tools.
// A newer checkpoint supersedes the measurement.
func (r *Run) previousMeter(o requestOptions) contextMeter {
	if !r.hasUncompactedHistory() {
		return contextMeter{}
	}
	last := r.history[len(r.history)-1]
	if last.Status != "completed" {
		return contextMeter{}
	}
	tokens := 0
	if report := last.Usage.ContextReport; report != nil && report.ModelID == last.ModelID && report.ModelVersion == last.ModelVersion && report.RequestIndex == last.Usage.ModelRequests && report.RequestIndex > 0 {
		tokens = report.ContextTokens
	} else if reading := last.Usage.Reading; last.replayCost > 0 && reading != nil && reading.Estimated && reading.ModelID == last.ModelID && reading.ModelVersion == last.ModelVersion {
		tokens = reading.Tokens
	}
	if tokens <= 0 {
		return contextMeter{}
	}
	// Execution notifications already in items are counted by occupancy.
	o.items = nil
	if last.replayCost > 0 {
		current := estimateContext(r.model, r.history, historyInput(r.turn), o)
		adjusted := tokens + current - last.replayCost
		// A real measurement can be smaller than the estimated system
		// prompt alone. Only discard an impossible residual.
		if adjusted <= 0 {
			return contextMeter{}
		}
		return contextMeter{tokens: adjusted}
	}
	// Pre-upgrade turns have a measurement but no comparable replay size.
	if last.Usage.Compacted {
		return contextMeter{}
	}
	return contextMeter{tokens: tokens + textCost(historyInput(r.turn)) + textCost(workspaceReferenceText(o.references)) + imageCost(r.model, o.images) + 8}
}

func (r *Run) occupancy(o requestOptions) int {
	if m := o.meter; m.tokens > 0 && m.covered <= len(o.items) {
		return m.tokens + itemCost(o.items[m.covered:])
	}
	return estimateContext(r.model, r.history, historyInput(r.turn), o)
}

// Report streaming occupancy on the same journal entry as its text, so a
// subscriber resuming at that cursor sees exactly the same public output.
func (r *Run) streamMeasured(options requestOptions, usage *Usage, before int, emit func(Event) error) (providerResult, bool, error) {
	visible := false
	// Stream a bounded number of provisional updates between measurements.
	// Live snapshots carry the latest one; only request boundaries hit storage.
	var updated time.Time
	bytesSeen := 0
	forward := func(e Event) error {
		visible = true
		if e.Text != "" && (e.Type == "text" || e.Type == "reasoning" || e.Type == "thinking") {
			bytesSeen += len(e.Text)
			if time.Since(updated) >= 500*time.Millisecond {
				updated = time.Now()
				r.setReading(usage, before+(bytesSeen+3)/4, true)
				e.Reading = usage.Reading
			}
		}
		return emit(e)
	}
	next, err := callProvider(r.ctx, r.service.client, r.model, r.history, historyInput(r.turn), forward, options)

	return next, visible, err
}
