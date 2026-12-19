package systemsettings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const MemoryEmbeddingKey = "ai.memory_embeddings"

// MemoryEmbeddingChanges wakes the local indexer to reload the committed
// configuration. Changes can coalesce and never carry credential data.
func (s *Service) MemoryEmbeddingChanges() <-chan struct{} {
	return s.embeddingChanged
}

const defaultMemoryEmbeddingBaseURL = "https://api.openai.com/v1"
const MaxMemoryEmbeddingDimensions = 16000

var embeddingModelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/@-]{0,199}$`)

type MemoryEmbeddingView struct {
	Enabled    bool                `json:"enabled"`
	BaseURL    string              `json:"base_url"`
	Model      string              `json:"model"`
	Dimensions *int                `json:"dimensions"`
	HasKey     bool                `json:"has_key"`
	PGVector   bool                `json:"pgvector"`
	Version    idgen.Long          `json:"version"`
	Proxy      *outboundproxy.View `json:"proxy,omitempty"`
}

type MemoryEmbeddingInput struct {
	Enabled    bool                 `json:"enabled"`
	BaseURL    *string              `json:"base_url"`
	Model      string               `json:"model"`
	Dimensions json.RawMessage      `json:"dimensions"`
	APIKey     *string              `json:"api_key"`
	Version    *idgen.Long          `json:"version"`
	Proxy      *outboundproxy.Input `json:"proxy"`
}

type MemoryEmbeddingConfig struct {
	BaseURL      string
	Model        string
	Dimensions   int
	APIKey       []byte
	Version      idgen.Long
	VectorSchema string
	Proxy        outboundproxy.Config
}

type memoryEmbeddingStored struct {
	Enabled    bool   `json:"enabled"`
	BaseURL    string `json:"base_url,omitempty"`
	Model      string `json:"model"`
	Dimensions int    `json:"dimensions,omitempty"`
	Encrypted  []byte `json:"encrypted,omitempty"`
	Proxy      []byte `json:"proxy,omitempty"`
}

const memoryEmbeddingProxyScope = MemoryEmbeddingKey + ":proxy"

func (entry memoryEmbeddingStored) endpoint() string {
	if entry.BaseURL == "" {
		return defaultMemoryEmbeddingBaseURL
	}
	return entry.BaseURL
}

func (entry memoryEmbeddingStored) keyScope() string {
	if entry.BaseURL == "" {
		// Rows predating custom providers can decrypt their key only for the default endpoint.
		return MemoryEmbeddingKey
	}
	return MemoryEmbeddingKey + ":" + entry.BaseURL
}

func normalizeMemoryEmbeddingBaseURL(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(base)
	if err != nil || len(base) > 2048 || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil || parsed.ForceQuery || parsed.RawQuery != "" || strings.Contains(base, "#") {
		return "", ErrInvalid
	}
	return base, nil
}

func (s *Service) embeddingView(entry memoryEmbeddingStored, version idgen.Long, vectorSchema string) (MemoryEmbeddingView, error) {
	proxy, err := outboundproxy.Open(s.vault, memoryEmbeddingProxyScope, entry.Proxy)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	view := MemoryEmbeddingView{Enabled: entry.Enabled, BaseURL: entry.endpoint(), Model: entry.Model,
		HasKey: len(entry.Encrypted) > 0, PGVector: vectorSchema != "", Version: version, Proxy: proxy.View()}
	if entry.Dimensions != 0 {
		view.Dimensions = &entry.Dimensions
	}
	return view, nil
}

func memoryEmbeddingRow(row scanner) (memoryEmbeddingStored, idgen.Long, error) {
	entry := memoryEmbeddingStored{Model: "text-embedding-3-small"}
	var raw []byte
	var version idgen.Long
	err := row.Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return entry, 0, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &entry)
	}
	return entry, version, err
}

func (s *Service) vectorSchema(ctx context.Context) (string, error) {
	var schema string
	err := s.db.QueryRowContext(ctx, `SELECT quote_ident(n.nspname) FROM pg_extension e
JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='vector'`).Scan(&schema)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return schema, err
}

func (s *Service) memoryEmbeddingForAdmin(ctx context.Context, actor *auth.User) (memoryEmbeddingStored, idgen.Long, error) {
	if actor == nil {
		return memoryEmbeddingStored{}, 0, authz.ErrDenied
	}
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')`, actor.ID).Scan(&admin)
	if err != nil {
		return memoryEmbeddingStored{}, 0, err
	}
	if !admin {
		return memoryEmbeddingStored{}, 0, authz.ErrDenied
	}
	return memoryEmbeddingRow(s.db.QueryRowContext(ctx, `SELECT value,version FROM system_settings WHERE key=$1`, MemoryEmbeddingKey))
}

func (s *Service) MemoryEmbedding(ctx context.Context, actor *auth.User) (MemoryEmbeddingView, error) {
	entry, version, err := s.memoryEmbeddingForAdmin(ctx, actor)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	schema, err := s.vectorSchema(ctx)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	return s.embeddingView(entry, version, schema)
}

// MemoryEmbeddingConfig is only used by the memory service. The key is write-only in the UI.
func (s *Service) MemoryEmbeddingConfig(ctx context.Context) (MemoryEmbeddingConfig, error) {
	entry, version, err := memoryEmbeddingRow(s.db.QueryRowContext(ctx, `SELECT value,version FROM system_settings WHERE key=$1`, MemoryEmbeddingKey))
	if err != nil || !entry.Enabled {
		return MemoryEmbeddingConfig{}, err
	}
	schema, err := s.vectorSchema(ctx)
	if err != nil || schema == "" {
		return MemoryEmbeddingConfig{}, err
	}
	return s.embeddingConfig(entry, version, schema)
}

func (s *Service) embeddingConfig(entry memoryEmbeddingStored, version idgen.Long, schema string) (MemoryEmbeddingConfig, error) {
	proxy, err := outboundproxy.Open(s.vault, memoryEmbeddingProxyScope, entry.Proxy)
	if err != nil {
		return MemoryEmbeddingConfig{}, err
	}
	cfg := MemoryEmbeddingConfig{BaseURL: entry.endpoint(), Model: entry.Model, Dimensions: entry.Dimensions,
		Version: version, VectorSchema: schema, Proxy: proxy}
	if len(entry.Encrypted) != 0 {
		if s.vault == nil {
			return MemoryEmbeddingConfig{}, credential.ErrUnavailable
		}
		cfg.APIKey, err = s.vault.Open(entry.keyScope(), entry.Encrypted)
	}
	return cfg, err
}

// MemoryEmbeddingProbe resolves the same draft as saving, without changing the setting.
func (s *Service) MemoryEmbeddingProbe(ctx context.Context, actor *auth.User, in MemoryEmbeddingInput) (MemoryEmbeddingConfig, error) {
	entry, version, err := s.memoryEmbeddingForAdmin(ctx, actor)
	if err != nil {
		return MemoryEmbeddingConfig{}, err
	}
	if in.Version == nil || *in.Version < 0 {
		return MemoryEmbeddingConfig{}, ErrInvalid
	}
	if *in.Version != version {
		return MemoryEmbeddingConfig{}, ErrConflict
	}
	in.Enabled = true
	entry, _, err = s.prepareMemoryEmbedding(entry, in)
	if err != nil {
		return MemoryEmbeddingConfig{}, err
	}
	return s.embeddingConfig(entry, version, "")
}

func (s *Service) SaveMemoryEmbedding(ctx context.Context, actor *auth.User, in MemoryEmbeddingInput) (MemoryEmbeddingView, error) {
	if actor == nil {
		return MemoryEmbeddingView{}, authz.ErrDenied
	}
	if in.Version == nil || *in.Version < 0 {
		return MemoryEmbeddingView{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE`, actor.ID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		err = authz.ErrDenied
	}
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	entry, version, err := memoryEmbeddingRow(tx.QueryRowContext(ctx, `SELECT value,version FROM system_settings WHERE key=$1 FOR UPDATE`, MemoryEmbeddingKey))
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	if version != *in.Version {
		return MemoryEmbeddingView{}, ErrConflict
	}
	entry, changed, err := s.prepareMemoryEmbedding(entry, in)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	if changed {
		raw, err := json.Marshal(entry)
		if err != nil {
			return MemoryEmbeddingView{}, err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO system_settings(key,value,version,updated_by) VALUES($1,$2::jsonb,1,$3)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,version=system_settings.version+1,updated_by=excluded.updated_by,updated_at=now()
WHERE system_settings.version=$4 RETURNING version`, MemoryEmbeddingKey, string(raw), actor.ID, version).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrConflict
		}
		if err != nil {
			return MemoryEmbeddingView{}, err
		}
		detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting", ResourceName: "记忆向量模型", Revision: version}
		if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", MemoryEmbeddingKey, detail); err != nil {
			return MemoryEmbeddingView{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return MemoryEmbeddingView{}, err
	}
	if changed {
		select {
		case s.embeddingChanged <- struct{}{}:
		default:
		}
	}
	schema, err := s.vectorSchema(ctx)
	if err != nil {
		return MemoryEmbeddingView{}, err
	}
	return s.embeddingView(entry, version, schema)
}

func (s *Service) prepareMemoryEmbedding(entry memoryEmbeddingStored, in MemoryEmbeddingInput) (memoryEmbeddingStored, bool, error) {
	in.Model = strings.TrimSpace(in.Model)
	if !embeddingModelName.MatchString(in.Model) {
		return memoryEmbeddingStored{}, false, ErrInvalid
	}
	if in.BaseURL != nil {
		base, err := normalizeMemoryEmbeddingBaseURL(*in.BaseURL)
		if err != nil {
			return memoryEmbeddingStored{}, false, err
		}
		in.BaseURL = &base
	}
	var dimensions *int
	if in.Dimensions != nil {
		if err := json.Unmarshal(in.Dimensions, &dimensions); err != nil ||
			(dimensions != nil && (*dimensions < 1 || *dimensions > MaxMemoryEmbeddingDimensions)) {
			return memoryEmbeddingStored{}, false, ErrInvalid
		}
	}
	endpointChanged := in.BaseURL != nil && *in.BaseURL != entry.endpoint()
	if endpointChanged {
		entry.BaseURL, entry.Encrypted = *in.BaseURL, nil
	}
	dimensionsChanged := false
	if in.Dimensions != nil {
		value := 0
		if dimensions != nil {
			value = *dimensions
		}
		dimensionsChanged = entry.Dimensions != value
		entry.Dimensions = value
	}
	keyChanged := false
	if in.APIKey != nil {
		key := strings.TrimSpace(*in.APIKey)
		if len(key) > 512 || strings.ContainsAny(key, " \t\r\n") {
			return memoryEmbeddingStored{}, false, ErrInvalid
		}
		if key == "" {
			keyChanged = len(entry.Encrypted) > 0
			entry.Encrypted = nil
		} else {
			if s.vault == nil {
				return memoryEmbeddingStored{}, false, credential.ErrUnavailable
			}
			current, _ := s.vault.Open(entry.keyScope(), entry.Encrypted)
			keyChanged = !bytes.Equal(current, []byte(key))
			clear(current)
			if keyChanged {
				entry.BaseURL = entry.endpoint()
				entry.Encrypted = s.vault.Seal(entry.keyScope(), []byte(key))
			}
		}
	}
	if in.Enabled && entry.endpoint() == defaultMemoryEmbeddingBaseURL && len(entry.Encrypted) == 0 {
		return memoryEmbeddingStored{}, false, ErrInvalid
	}

	proxyChanged := false
	if in.Proxy != nil {
		encrypted, err := outboundproxy.Update(s.vault, memoryEmbeddingProxyScope, entry.Proxy, in.Proxy)
		if err != nil {
			return memoryEmbeddingStored{}, false, err
		}
		proxy, err := outboundproxy.Open(s.vault, memoryEmbeddingProxyScope, encrypted)
		if err != nil {
			return memoryEmbeddingStored{}, false, err
		}
		previous, previousErr := outboundproxy.Open(s.vault, memoryEmbeddingProxyScope, entry.Proxy)
		proxyChanged = previousErr != nil || proxy != previous
		if proxyChanged {
			entry.Proxy = encrypted
		}
	}
	changed := entry.Enabled != in.Enabled || entry.Model != in.Model || endpointChanged || dimensionsChanged || keyChanged || proxyChanged
	entry.Enabled, entry.Model = in.Enabled, in.Model
	return entry, changed, nil
}
