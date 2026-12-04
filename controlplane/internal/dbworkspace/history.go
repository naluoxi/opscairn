package dbworkspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type HistoryEntry struct {
	ID            idgen.ID   `json:"id"`
	Preview       string     `json:"preview"`
	Status        string     `json:"status"`
	DatabaseError bool       `json:"database_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	ElapsedMS     *int64     `json:"elapsed_ms,omitempty"`
}

type HistoryPage struct {
	Entries []HistoryEntry `json:"entries"`
	More    bool           `json:"more"`
}

// Prepared and expired requests can include cancelled confirmations or failed
// admission. A batch can also stop before a later statement after running its prefix.
const historyScope = `user_id=$1 AND connection_id=$2 AND ($3 OR guarded_query) AND status <> 'prepared'
    AND (status <> 'expired' OR (result_summary->>'statement_count')::integer > 0)`

func (s *Service) historySQL(id idgen.ID, sealed []byte) (string, error) {
	raw, err := s.vault.Open("database-sql:"+fmt.Sprint(id), sealed)
	if err != nil {
		return "", err
	}
	defer clear(raw)
	var payload preparedSQL
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	return payload.SQL, nil
}

func (s *Service) ExecutionHistory(ctx context.Context, actor *auth.User, connection, before idgen.ID) (HistoryPage, error) {
	page := HistoryPage{Entries: []HistoryEntry{}}
	c, err := s.connection(ctx, actor, connection, false)
	if err != nil {
		return page, err
	}
	const size = 20
	query := `SELECT id,sql_ciphertext,status,created_at,dispatched_at,
	    result_summary->>'started_at', (result_summary->>'elapsed_ms')::bigint,
	    COALESCE(result_summary->>'error_code','') <> ''
	    FROM database_executions WHERE ` + historyScope
	args := []any{actor.ID, connection, c.Access == authz.DatabaseReadWrite}
	if before != 0 {
		query += ` AND (COALESCE(dispatched_at,created_at),id) < (
		    SELECT COALESCE(dispatched_at,created_at),id FROM database_executions
		    WHERE ` + historyScope + ` AND id=$4)`
		args = append(args, before)
	}
	rows, err := s.db.QueryContext(ctx, query+fmt.Sprintf(" ORDER BY COALESCE(dispatched_at,created_at) DESC,id DESC LIMIT %d", size+1), args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Entries) == size {
			page.More = true
			break
		}
		var item HistoryEntry
		var sealed []byte
		var started *string
		if err := rows.Scan(&item.ID, &sealed, &item.Status, &item.CreatedAt, &item.StartedAt,
			&started, &item.ElapsedMS, &item.DatabaseError); err != nil {
			return HistoryPage{}, err
		}
		if started != nil {
			if t, err := time.Parse(time.RFC3339Nano, *started); err == nil {
				item.StartedAt = &t
			}
		}
		if item.Status == "expired" {
			item.Status = "partial"
		}
		if item.Status == "running" {
			s.mu.Lock()
			_, active := s.active[item.ID]
			s.mu.Unlock()
			if !active {
				item.Status = "unknown"
			}
		}
		statement, err := s.historySQL(item.ID, sealed)
		if err != nil {
			return HistoryPage{}, err
		}
		preview := []rune(strings.Join(strings.Fields(statement), " "))
		if len(preview) > 140 {
			preview = append(preview[:140], '…')
		}
		item.Preview = string(preview)
		page.Entries = append(page.Entries, item)
	}
	return page, rows.Err()
}

func (s *Service) ExecutionHistorySQL(ctx context.Context, actor *auth.User, connection, execution idgen.ID) (string, error) {
	c, err := s.connection(ctx, actor, connection, false)
	if err != nil {
		return "", err
	}
	var sealed []byte
	err = s.db.QueryRowContext(ctx, "SELECT sql_ciphertext FROM database_executions WHERE "+historyScope+" AND id=$4",
		actor.ID, connection, c.Access == authz.DatabaseReadWrite, execution).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", authz.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return s.historySQL(execution, sealed)
}
