package aichat

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// CacheStats counts only provider reports with a fully known numerator and
// denominator. A turn may still have requests for which these are absent.
type CacheStats struct {
	InputTokens      idgen.Long `json:"input_tokens"`
	ReadTokens       idgen.Long `json:"read_tokens"`
	ReportedRequests int        `json:"reported_requests"`
	Requests         int        `json:"requests"`
	LegacyUnknown    bool       `json:"legacy_unknown,omitempty"`
}

type CacheUpdate struct {
	Reading       *ContextReading `json:"context_reading,omitempty"`
	Turn          CacheStats      `json:"turn"`
	Conversation  CacheStats      `json:"conversation"`
	ContextReport *ContextReport  `json:"context_report,omitempty"`
}

func (u Usage) reportedContext() (int, bool) {
	if !u.contextFinal || !u.contextInputKnown || !u.contextOutputKnown {
		return 0, false
	}
	// ContextTokens is an integer on the JSON wire. Reject sums that cannot
	// round-trip exactly through a browser, including overflowing counters.
	const maxExact = min(int64(math.MaxInt), 1<<53-1)
	total := int64(u.InputTokens)
	if !u.InputIncludesCache {
		for _, tokens := range []int{u.CacheReadTokens, u.CacheWriteTokens} {
			if int64(tokens) > maxExact-total {
				return 0, false
			}
			total += int64(tokens)
		}
	}
	if int64(u.OutputTokens) > maxExact-total {
		return 0, false
	}
	total += int64(u.OutputTokens)
	return int(total), total > 0
}

func (stats *CacheStats) add(next CacheStats) {
	stats.InputTokens += next.InputTokens
	stats.ReadTokens += next.ReadTokens
	stats.ReportedRequests += next.ReportedRequests
	stats.Requests += next.Requests
	stats.LegacyUnknown = stats.LegacyUnknown || next.LegacyUnknown
}

func cacheSample(usage Usage) CacheStats {
	stats := CacheStats{Requests: 1}
	if !usage.cacheFinal || !usage.cacheInputKnown {
		return stats
	}
	input, read := idgen.Long(usage.InputTokens), idgen.Long(usage.CacheReadTokens)
	if !usage.InputIncludesCache {
		input += read + idgen.Long(usage.CacheWriteTokens)
	}
	if input > 0 && read >= 0 && read <= input {
		stats.InputTokens, stats.ReadTokens, stats.ReportedRequests = input, read, 1
	}
	return stats
}

func (s *Service) conversationCache(ctx context.Context, conversation idgen.ID) (CacheStats, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status,usage FROM ai_turns WHERE conversation_id=$1
UNION ALL SELECT 'manual',compaction_usage FROM ai_conversations WHERE id=$1 AND (compaction_usage - 'operation') <> '{}'::jsonb`, conversation)
	var result CacheStats
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var raw []byte
		var usage Usage
		if err := rows.Scan(&status, &raw); err != nil {
			return result, err
		}
		if err := json.Unmarshal(raw, &usage); err != nil {
			return result, err
		}
		if usage.CacheStats != nil {
			result.add(*usage.CacheStats)
		} else if status != "running" {
			result.LegacyUnknown = true
		}
	}
	return result, rows.Err()
}

func accumulateProviderUsage(total *Usage, next Usage) {
	addUsage(total, next)
	var stats CacheStats
	if total.CacheStats != nil {
		stats = *total.CacheStats
	}
	stats.add(cacheSample(next))
	total.CacheStats = &stats
}

// Persist each charge independently of checkpoint publication, including an
// unsuccessful summary or a format repair. No historical turn owns it.
func (r *Run) recordCompactionUsage(ctx context.Context, next Usage) error {
	tx, err := r.service.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT compaction_usage FROM ai_conversations WHERE id=$1 FOR UPDATE", r.conversation).Scan(&raw); err != nil {
		return err
	}
	var total Usage
	if err := json.Unmarshal(raw, &total); err != nil {
		return err
	}
	accumulateProviderUsage(&total, next)
	raw, err = json.Marshal(total)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET compaction_usage=compaction_usage || $2::jsonb WHERE id=$1", r.conversation, string(raw)); err != nil {
		return err
	}
	return tx.Commit()
}

// Save an absolute per-turn total before publishing it, so every observer can
// replace its projection without counting a replayed event or a paginated turn twice.
func (r *Run) recordProviderUsage(total *Usage, next Usage, emit func(Event) error) error {
	accumulateProviderUsage(total, next)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 3*time.Second)
	defer cancel()
	if r.manualCompact {
		return r.recordCompactionUsage(ctx, next)
	}
	raw, err := json.Marshal(total)
	if err != nil {
		return err
	}
	if _, err := r.service.db.ExecContext(ctx, `UPDATE ai_turns SET usage=$2 WHERE id=$1 AND status='running'`, r.turn.ID, string(raw)); err != nil {
		return err
	}
	conversation, err := r.service.conversationCache(ctx, r.conversation)
	if err != nil {
		return err
	}
	return emit(Event{Type: "cache_usage", CacheUsage: &CacheUpdate{Reading: total.Reading, Turn: *total.CacheStats, Conversation: conversation, ContextReport: total.ContextReport}})
}
