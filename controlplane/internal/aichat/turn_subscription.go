package aichat

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Only presentation deltas enter the journal. Structured tool results, approval
// payloads and terminal turns are read through the authorized snapshot APIs.
type TurnDelta struct {
	Reading      *ContextReading `json:"context_reading,omitempty"`
	CacheUsage   *CacheUpdate    `json:"cache_usage,omitempty"`
	TurnID       idgen.ID        `json:"turn_id"`
	Sequence     uint64          `json:"sequence"`
	Type         string          `json:"type"`
	Phase        string          `json:"phase,omitempty"`
	Text         string          `json:"text,omitempty"`
	SummaryState string          `json:"summary_state,omitempty"`
}

const turnJournalSize = 128
const maxDeltaBytes = 8 << 10
const maxTurnObservers = 8

// Protected by liveDisplay.mu, including snapshot sequence capture. All
// readers share one wakeup channel and never block the producing goroutine.
type turnJournal struct {
	entries   [turnJournalSize]TurnDelta
	sequence  uint64
	observers int
	changed   chan struct{}
	finished  bool
}

func (j *turnJournal) publish(event *Event) {
	j.sequence++
	event.Sequence = j.sequence
	delta := TurnDelta{Reading: event.Reading, TurnID: event.TurnID, Sequence: j.sequence, Phase: event.Phase, Type: "sync"}
	switch event.Type {
	case "context_usage":
		delta.Type = event.Type
	case "cache_usage":
		delta.Type, delta.CacheUsage = event.Type, event.CacheUsage
	case "reasoning", "text", "phase", "summary_done", "thinking", "thinking_done", "compacting", "compacted":
		if len(event.Text) <= maxDeltaBytes {
			delta.Type, delta.Text, delta.SummaryState = event.Type, strings.Clone(event.Text), event.SummaryState
		}
	case "done":
		j.finished = true
	}
	j.entries[(j.sequence-1)%turnJournalSize] = delta
	if j.changed != nil {
		close(j.changed)
		j.changed = nil
	}
}

type TurnSubscription struct {
	turn      idgen.ID
	display   *liveDisplay
	compact   *compactCommand
	closeOnce sync.Once
}

func (s *Service) SubscribeTurn(ctx context.Context, actor *auth.User, conversation, turn idgen.ID) (*TurnSubscription, error) {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	s.mu.Lock()
	active := s.active[turn]
	compact := s.compactions[conversation]
	s.mu.Unlock()
	sub := &TurnSubscription{turn: turn}
	if compact != nil {
		// Admission freezes the last real turn of this owned conversation.
		// A command shares that boundary without changing the turn's status.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-compact.ready:
		}
		if compact.admissionErr == nil && compact.start.Status == "running" && compact.start.ThroughTurnID == turn {
			if compact.observers.Add(1) > maxTurnObservers {
				compact.observers.Add(-1)
				return nil, ErrBusy
			}
			sub.compact = compact
			return sub, nil
		}
	}
	if active.display == nil {
		var status string
		err := s.db.QueryRowContext(ctx, "SELECT status FROM ai_turns WHERE id=$1 AND conversation_id=$2 AND user_id=$3", turn, conversation, actor.ID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, authz.ErrNotFound
		}
		if err == nil && status == "running" {
			return nil, ErrBusy
		}
		return sub, err
	}
	if active.user != actor.ID || active.conversation != conversation {
		return nil, authz.ErrNotFound
	}
	d := active.display
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.journal.observers >= maxTurnObservers {
		return nil, ErrBusy
	}
	d.journal.observers++
	sub.display = d
	return sub, nil
}

func (sub *TurnSubscription) Close() {
	sub.closeOnce.Do(func() {
		if sub.compact != nil {
			sub.compact.observers.Add(-1)
		}
		if d := sub.display; d != nil {
			d.mu.Lock()
			d.journal.observers--
			d.mu.Unlock()
		}
	})
}

// Read atomically takes available public deltas or a wakeup for the next
// change. A sync marker instructs the client to replace its entire snapshot.
func (sub *TurnSubscription) Read(after uint64) ([]TurnDelta, <-chan struct{}) {
	if cmd := sub.compact; cmd != nil && after == 0 {
		select {
		case <-cmd.done:
			// Reload the committed conversation, including its checkpoint.
		default:
			return nil, cmd.done
		}
	}
	d := sub.display
	if d == nil {
		return []TurnDelta{{Type: "sync", TurnID: sub.turn}}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	j := &d.journal
	if d.cancelled() || j.finished || after > j.sequence || j.sequence-after > turnJournalSize {
		return []TurnDelta{{Type: "sync", TurnID: sub.turn, Sequence: j.sequence}}, nil
	}
	if after == j.sequence {
		if j.changed == nil {
			j.changed = make(chan struct{})
		}
		return nil, j.changed
	}
	batch := make([]TurnDelta, 0, j.sequence-after)
	for n := after + 1; n <= j.sequence; n++ {
		event := j.entries[(n-1)%turnJournalSize]
		if event.Type == "sync" {
			return []TurnDelta{event}, nil
		}
		batch = append(batch, event)
	}
	return batch, nil
}
