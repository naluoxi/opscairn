package dbworkspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type QueryDraft struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	SQL    string `json:"sql"`
	Closed bool   `json:"closed,omitempty"`
}

type QueryWorkspace struct {
	Revision int64        `json:"revision"`
	Active   string       `json:"active"`
	Tabs     []QueryDraft `json:"tabs"`
}

var draftID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (w QueryWorkspace) valid() bool {
	if w.Revision < 0 || len(w.Tabs) > 32 {
		return false
	}
	seen := make(map[string]bool, len(w.Tabs))
	total := 0
	open := 0
	active := false
	for _, t := range w.Tabs {
		if !draftID.MatchString(t.ID) || seen[t.ID] || len(t.Title) == 0 || len(t.Title) > 128 || len(t.SQL) > 256*1024 {
			return false
		}
		seen[t.ID] = true
		if !t.Closed {
			open++
			if t.ID == w.Active {
				active = true
			}
		}
		total += len(t.SQL)
	}
	return (active || (open == 0 && w.Active == "")) && total <= 1024*1024
}

func draftKey(user, connection idgen.ID) string {
	return fmt.Sprintf("sql-drafts:%d:%d", user, connection)
}

func (s *Service) QueryWorkspace(ctx context.Context, user *auth.User, connection idgen.ID) (QueryWorkspace, error) {
	var w QueryWorkspace
	if err := s.authorize(ctx, user, connection, false); err != nil {
		return w, err
	}
	var data []byte
	var rev int64
	err := s.db.QueryRowContext(ctx, "SELECT revision,ciphertext FROM database_query_workspaces WHERE user_id=$1 AND connection_id=$2", user.ID, connection).Scan(&rev, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return QueryWorkspace{Tabs: []QueryDraft{}}, nil
	}
	if err != nil {
		return w, err
	}
	raw, err := s.vault.Open(draftKey(user.ID, connection), data)
	if err != nil {
		return w, err
	}
	if err = json.Unmarshal(raw, &w); err != nil {
		return w, err
	}
	w.Revision = rev
	return w, nil
}

func (s *Service) SaveQueryWorkspace(ctx context.Context, user *auth.User, connection idgen.ID, w QueryWorkspace) (int64, error) {
	if err := s.authorize(ctx, user, connection, false); err != nil {
		return 0, err
	}
	if !w.valid() {
		return 0, ErrInvalid
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return 0, err
	}
	data := s.vault.Seal(draftKey(user.ID, connection), raw)
	var revision int64
	if w.Revision == 0 {
		err = s.db.QueryRowContext(ctx, `INSERT INTO database_query_workspaces(user_id,connection_id,revision,ciphertext) VALUES($1,$2,1,$3)
            ON CONFLICT DO NOTHING RETURNING revision`, user.ID, connection, data).Scan(&revision)
	} else {
		err = s.db.QueryRowContext(ctx, `UPDATE database_query_workspaces SET ciphertext=$3, revision=revision+1 WHERE user_id=$1 AND connection_id=$2 AND revision=$4 RETURNING revision`, user.ID, connection, data, w.Revision).Scan(&revision)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	return revision, err
}
