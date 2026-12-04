package systemsettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const webSearchKey = "ai.web_search"

type WebSearchView struct {
	Configured bool       `json:"configured"`
	MaxResults int        `json:"max_results"`
	Version    idgen.Long `json:"version"`
}

type WebSearchInput struct {
	MaxResults int         `json:"max_results"`
	APIKey     *string     `json:"api_key"`
	Version    *idgen.Long `json:"version"`
}

type webSearchStored struct {
	MaxResults int    `json:"max_results"`
	Encrypted  []byte `json:"encrypted,omitempty"`
}

func webSearchRow(row scanner) (webSearchStored, idgen.Long, error) {
	value := webSearchStored{MaxResults: 10}
	var raw []byte
	var version idgen.Long
	err := row.Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return value, 0, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &value)
	}
	return value, version, err
}

func (s *Service) webSearch(ctx context.Context) (webSearchStored, idgen.Long, error) {
	return webSearchRow(s.db.QueryRowContext(ctx, "SELECT value,version FROM system_settings WHERE key=$1", webSearchKey))
}

func (s *Service) WebSearch(ctx context.Context, actor *auth.User) (WebSearchView, error) {
	if actor == nil {
		return WebSearchView{}, authz.ErrDenied
	}
	var admin bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&admin); err != nil {
		return WebSearchView{}, err
	}
	if !admin {
		return WebSearchView{}, authz.ErrDenied
	}
	entry, version, err := s.webSearch(ctx)
	return WebSearchView{len(entry.Encrypted) != 0, entry.MaxResults, version}, err
}

// WebSearchConfig is restricted to the internal provider adapter.
func (s *Service) WebSearchConfig(ctx context.Context) ([]byte, int, error) {
	entry, _, err := s.webSearch(ctx)
	if err != nil || len(entry.Encrypted) == 0 {
		return nil, entry.MaxResults, err
	}
	if s.vault == nil {
		return nil, 0, credential.ErrUnavailable
	}
	key, err := s.vault.Open(webSearchKey, entry.Encrypted)
	return key, entry.MaxResults, err
}

func (s *Service) SaveWebSearch(ctx context.Context, actor *auth.User, input WebSearchInput) (WebSearchView, error) {
	if actor == nil {
		return WebSearchView{}, authz.ErrDenied
	}
	if input.Version == nil || *input.Version < 0 || input.MaxResults < 1 || input.MaxResults > 20 {
		return WebSearchView{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WebSearchView{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = authz.ErrDenied
		}
		return WebSearchView{}, err
	}
	entry, revision, err := webSearchRow(tx.QueryRowContext(ctx, "SELECT value,version FROM system_settings WHERE key=$1 FOR UPDATE", webSearchKey))
	if err != nil {
		return WebSearchView{}, err
	}
	if revision != *input.Version {
		return WebSearchView{}, ErrConflict
	}
	entry.MaxResults = input.MaxResults
	if input.APIKey != nil {
		key := strings.TrimSpace(*input.APIKey)
		if len(key) > 512 || strings.ContainsAny(key, " \t\r\n") {
			return WebSearchView{}, ErrInvalid
		}
		entry.Encrypted = nil
		if key != "" {
			if s.vault == nil {
				return WebSearchView{}, credential.ErrUnavailable
			}
			entry.Encrypted = s.vault.Seal(webSearchKey, []byte(key))
		}
	}
	raw, _ := json.Marshal(entry)
	err = tx.QueryRowContext(ctx, `INSERT INTO system_settings(key,value,version,updated_by) VALUES($1,$2::jsonb,1,$3)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,version=system_settings.version+1,updated_by=excluded.updated_by,updated_at=now()
WHERE system_settings.version=$4 RETURNING version`, webSearchKey, string(raw), actor.ID, revision).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrConflict
	}
	if err != nil {
		return WebSearchView{}, err
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting", ResourceName: "AI 网页搜索", Revision: revision}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", webSearchKey, detail); err != nil {
		return WebSearchView{}, err
	}
	return WebSearchView{len(entry.Encrypted) != 0, entry.MaxResults, revision}, tx.Commit()
}
