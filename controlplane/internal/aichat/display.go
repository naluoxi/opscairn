package aichat

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func newDisplaySegment(event Event, now time.Time) Segment {
	segment := Segment{Type: event.Type, Text: event.Text, SummaryState: event.SummaryState}
	if event.Type == "reasoning" && event.SummaryState != "done" {
		segment.StartedAtMS = idgen.Long(now.UnixMilli())
	}
	return segment
}

func (d *liveDisplay) appendText(event Event, now time.Time) bool {
	last := len(d.segments) - 1
	if last >= 0 {
		segment := &d.segments[last]
		if segment.Type == event.Type && segment.DurationMS == 0 && segment.SummaryState != "done" {
			segment.Text += event.Text
			segment.SummaryState = event.SummaryState
			return false
		}
	}
	d.segments = append(d.segments, newDisplaySegment(event, now))
	return true
}

// Observed reasoning time begins at the first visible delta, not before it.
func finishReasoning(segments []Segment, now time.Time) {
	if len(segments) == 0 {
		return
	}
	segment := &segments[len(segments)-1]
	if segment.Type == "reasoning" && segment.StartedAtMS > 0 && segment.DurationMS == 0 {
		segment.DurationMS = idgen.Long(max(1, now.UnixMilli()-int64(segment.StartedAtMS)))
	}
}

// The active display contains only presentation data. Each history read replaces
// the browser's turn from one snapshot; it never appends replayed deltas.
type liveDisplay struct {
	reading    *ContextReading
	cache      *CacheUpdate
	runDone    <-chan struct{}
	compacting bool
	journal    turnJournal
	mu         sync.Mutex
	phase      string
	segments   []Segment
	thinking   strings.Builder
}

// The active original text and its reconnect deltas expire together. The
// persistent segment list only contains summaries, messages and tool activity.
func (d *liveDisplay) clearThinking() {
	if d.thinking.Len() == 0 {
		return
	}
	d.thinking.Reset()
	for i := range d.journal.entries {
		delta := &d.journal.entries[i]
		if delta.Type == "thinking" {
			delta.Type, delta.Text = "sync", ""
		}
	}
}

func terminalPhase(status string) string {
	switch status {
	case "running":
		return "waiting"
	case "cancelled":
		return "stopped"
	case "interrupted":
		return "failed"
	default:
		return status
	}
}

func (d *liveDisplay) cancelled() bool {
	select {
	case <-d.runDone:
		return true
	default:
		return false
	}
}

func (d *liveDisplay) snapshot(turn *Turn) {
	d.mu.Lock()
	if d.reading != nil && (turn.Usage.Reading == nil || d.reading.Revision > turn.Usage.Reading.Revision) {
		turn.Usage.Reading = d.reading
	}
	if d.cache != nil {
		turn.Usage.CacheStats = &d.cache.Turn
		turn.ConversationCache = &d.cache.Conversation
		report := d.cache.ContextReport
		if report != nil && (turn.Usage.ContextReport == nil || report.RequestIndex > turn.Usage.ContextReport.RequestIndex) {
			turn.Usage.ContextReport = report
		}
	}
	if d.cancelled() || d.journal.finished {
		// A GET may have read a running database row just before the final update.
		// The stored tool and text history is still usable, but live thinking has ended.
		turn.Phase = "stopped"
		if d.journal.finished {
			turn.Phase = d.phase
		}
		turn.PublicThinking, turn.Sequence = "", nil
		d.mu.Unlock()
		return
	}
	sequence := d.journal.sequence
	turn.Sequence = &sequence
	turn.Phase = d.phase
	turn.PublicThinking = d.thinking.String()
	turn.Compacting = d.compacting
	turn.Segments = slices.Clone(d.segments)
	d.mu.Unlock()
	turn.Output, turn.ReasoningSummary = displayText(turn.Segments)
	turn.restoreSummaryState()
}

func displayText(segments []Segment) (string, string) {
	var output, summary strings.Builder
	for _, segment := range segments {
		switch segment.Type {
		case "text":
			output.WriteString(segment.Text)
		case "reasoning":
			summary.WriteString(segment.Text)
		}
	}
	return output.String(), summary.String()
}

// Older rows also stored provider-private thinking in the display fields.
// Only marked reasoning segments identify provider-published summaries.
func (t *Turn) restoreDisplay() {
	t.Segments = slices.DeleteFunc(t.Segments, func(s Segment) bool {
		return s.Type == "thinking" || (s.Type == "reasoning" && !isPublicSummaryState(s.SummaryState))
	})
	output, summary := displayText(t.Segments)
	t.ReasoningSummary = summary
	if (t.Status == "running" || t.Status == "interrupted") && t.Output == "" {
		t.Output = output
	}
}

func isPublicSummaryState(state string) bool {
	return state == "streaming" || state == "done" || state == "partial"
}

func latestPublicSummary(segments []Segment) *Segment {
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i].Type == "reasoning" && segments[i].SummaryState != "" {
			return &segments[i]
		}
	}
	return nil
}

func (t *Turn) restoreSummaryState() {
	t.SummaryState = ""
	for i := range t.Segments {
		segment := &t.Segments[i]
		if segment.Type != "reasoning" || !isPublicSummaryState(segment.SummaryState) {
			continue
		}
		if segment.SummaryState == "streaming" && t.Status != "running" {
			if t.Status == "completed" {
				segment.SummaryState = "done"
			} else {
				segment.SummaryState = "partial"
			}
		}
		t.SummaryState = segment.SummaryState
	}
}
