package alertnotify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const configAAD = "alert-webhook:global"

type Service struct {
	db     *sql.DB
	vault  *credential.Vault
	audit  Auditor
	ids    *idgen.Generator
	client *http.Client
	wake   chan struct{}
}

func New(db *sql.DB, vault *credential.Vault, audit Auditor, ids *idgen.Generator) *Service {
	return &Service{db: db, vault: vault, audit: audit, ids: ids, client: webhookClient(), wake: make(chan struct{}, deliveryWorkers)}
}

type destination struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

func (s *Service) adminTx(ctx context.Context, actor *auth.User) (*sql.Tx, string, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, "", authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", authz.ErrDenied
		}
		return nil, "", err
	}
	return tx, username, nil
}

func (s *Service) openDestination(encrypted []byte) (destination, error) {
	if s.vault == nil {
		return destination{}, credential.ErrUnavailable
	}
	plain, err := s.vault.Open(configAAD, encrypted)
	if err != nil {
		return destination{}, credential.ErrUnavailable
	}
	defer clear(plain)
	var result destination
	if json.Unmarshal(plain, &result) != nil {
		return destination{}, ErrUnavailable
	}
	return result, nil
}

func (s *Service) Get(ctx context.Context, actor *auth.User) (Config, error) {
	tx, _, err := s.adminTx(ctx, actor)
	if err != nil {
		return Config{}, err
	}
	defer tx.Rollback()
	var result Config
	var encrypted []byte
	err = tx.QueryRowContext(ctx, "SELECT enabled,version,encrypted_config,updated_at FROM alert_webhook_config WHERE singleton").Scan(&result.Enabled, &result.Version, &encrypted, &result.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Config{}, tx.Commit()
	}
	if err != nil {
		return Config{}, err
	}
	dest, err := s.openDestination(encrypted)
	if err != nil {
		return Config{}, err
	}
	result.URL, result.HasSecret = dest.URL, dest.Secret != ""
	return result, tx.Commit()
}

// Put never returns the saved secret. Omitting Secret preserves it; an explicit
// empty string is invalid rather than a second, implicit delete operation.
func (s *Service) Put(ctx context.Context, actor *auth.User, input ConfigInput) (Config, error) {
	tx, username, err := s.adminTx(ctx, actor)
	if err != nil {
		return Config{}, err
	}
	defer tx.Rollback()
	if s.vault == nil {
		return Config{}, credential.ErrUnavailable
	}
	if input.Version < 0 || (input.Secret != nil && (*input.Secret == "" || len(*input.Secret) > 16*1024 || strings.TrimSpace(*input.Secret) != *input.Secret || strings.ContainsFunc(*input.Secret, unicode.IsControl))) {
		return Config{}, ErrInvalid
	}
	endpoint := input.URL
	if endpoint != "" || input.Enabled {
		endpoint, err = normalizeEndpoint(endpoint)
		if err != nil {
			return Config{}, err
		}
	}
	var version idgen.Long
	var encrypted []byte
	err = tx.QueryRowContext(ctx, "SELECT version,encrypted_config FROM alert_webhook_config WHERE singleton FOR UPDATE").Scan(&version, &encrypted)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Config{}, err
	}
	if version != input.Version {
		return Config{}, ErrConflict
	}
	dest := destination{URL: endpoint}
	if len(encrypted) > 0 {
		saved, err := s.openDestination(encrypted)
		if err != nil {
			return Config{}, err
		}
		dest.Secret = saved.Secret
	}
	if input.Secret != nil {
		dest.Secret = *input.Secret
	}
	if input.Enabled && dest.Secret == "" {
		return Config{}, ErrInvalid
	}
	plain, err := json.Marshal(dest)
	if err != nil {
		return Config{}, ErrInvalid
	}
	defer clear(plain)
	encrypted = s.vault.Seal(configAAD, plain)
	result := Config{Enabled: input.Enabled, URL: endpoint, HasSecret: dest.Secret != ""}
	if version == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO alert_webhook_config(singleton,enabled,encrypted_config,version,updated_by)
VALUES(true,$1,$2,1,$3) ON CONFLICT(singleton) DO NOTHING RETURNING version,updated_at`, input.Enabled, encrypted, actor.ID).Scan(&result.Version, &result.UpdatedAt)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE alert_webhook_config SET enabled=$1,encrypted_config=$2,version=version+1,updated_by=$3,updated_at=now()
WHERE singleton AND version=$4 RETURNING version,updated_at`, input.Enabled, encrypted, actor.ID, input.Version).Scan(&result.Version, &result.UpdatedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Config{}, ErrConflict
	}
	if err != nil {
		return Config{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE alert_webhook_deliveries SET status='cancelled',code='config_changed',lease_token='',lease_until=NULL,updated_at=now()
WHERE status IN ('pending','sending') AND config_version<>$1`, result.Version); err != nil {
		return Config{}, err
	}
	if s.audit == nil {
		return Config{}, auth.ErrAuditUnavailable
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, ResourceType: "system_setting", ResourceName: "告警 Webhook", Revision: result.Version, Outcome: "succeeded"}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "alert.webhook.update", "alerts.webhook", detail); err != nil {
		return Config{}, err
	}
	if err := tx.Commit(); err != nil {
		return Config{}, err
	}
	return result, nil
}
