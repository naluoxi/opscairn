// Package systemsettings stores registered, non-secret platform settings.
package systemsettings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const ApprovalReviewModelID = "ai.approval_review_model_id"

var (
	ErrInvalid  = errors.New("系统设置无效")
	ErrConflict = errors.New("系统设置已变更，请刷新后重试")
)

type Setting struct {
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	Version   idgen.Long      `json:"version"`
	UpdatedBy *idgen.ID       `json:"updated_by"`
	UpdatedAt *time.Time      `json:"updated_at"`
}

type ApprovalReviewConfig struct {
	ModelID idgen.ID
	Version idgen.Long
}

type Auditor interface {
	AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error
}

type Service struct {
	vault                     *credential.Vault
	db                        *sql.DB
	audit                     Auditor
	personalSpaceDefaultBytes int64
	embeddingChanged          chan struct{}
}

func New(db *sql.DB, audit Auditor) *Service {
	return &Service{db: db, audit: audit, personalSpaceDefaultBytes: 10 << 30, embeddingChanged: make(chan struct{}, 1)}
}

func (s *Service) CheckAdmin(ctx context.Context, actor *auth.User) error {
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	var admin bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&admin)
	if err != nil {
		return err
	}
	if !admin {
		return authz.ErrDenied
	}
	return nil
}

// List includes registered defaults; arbitrary database keys are never exposed.
func (s *Service) List(ctx context.Context, actor *auth.User) ([]Setting, error) {
	if err := s.CheckAdmin(ctx, actor); err != nil {
		return nil, err
	}
	settings := make([]Setting, 0, 3)
	for _, key := range []string{ApprovalReviewModelID, PersonalSpaceDefaultCapacityBytes, Watermark} {
		setting, err := s.read(ctx, key)
		if err != nil {
			return nil, err
		}
		settings = append(settings, setting)
	}
	return settings, nil
}

// Put uses the version returned by List. Version zero creates a missing key.
// The actor, referenced model, configuration update and audit share a transaction.
func (s *Service) Put(ctx context.Context, actor *auth.User, key string, value json.RawMessage, expectedVersion idgen.Long) (Setting, error) {
	if actor == nil || actor.ID <= 0 {
		return Setting{}, authz.ErrDenied
	}
	value, modelID, err := normalizeValue(key, value)
	if err != nil || expectedVersion < 0 {
		return Setting{}, ErrInvalid
	}
	return s.putValidated(ctx, actor, key, value, expectedVersion, modelID)
}

// putValidated commits an already validated setting with a live admin check,
// optimistic concurrency control and an audit record in the same transaction.
func (s *Service) putValidated(ctx context.Context, actor *auth.User, key string, value json.RawMessage, expectedVersion idgen.Long, modelID idgen.ID) (Setting, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Setting{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Setting{}, authz.ErrDenied
		}
		return Setting{}, err
	}
	if modelID != 0 {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT enabled FROM ai_models WHERE id=$1 FOR SHARE", modelID).Scan(&enabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Setting{}, ErrInvalid
			}
			return Setting{}, err
		}
		if !enabled {
			return Setting{}, ErrInvalid
		}
	}
	var row *sql.Row
	if expectedVersion == 0 {
		row = tx.QueryRowContext(ctx, `
INSERT INTO system_settings (key,value,version,updated_by) VALUES ($1,$2::jsonb,1,$3)
ON CONFLICT (key) DO NOTHING
RETURNING key,value,version,updated_by,updated_at`, key, string(value), actor.ID)
	} else {
		row = tx.QueryRowContext(ctx, `
UPDATE system_settings SET value=$2::jsonb,version=version+1,updated_by=$3,updated_at=now()
WHERE key=$1 AND version=$4
RETURNING key,value,version,updated_by,updated_at`, key, string(value), actor.ID, expectedVersion)
	}
	setting, err := scanSetting(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Setting{}, ErrConflict
		}
		return Setting{}, err
	}
	name := "审批审查模型"
	if key == SQLFormatShortcut {
		name = "SQL 格式化快捷键"
	} else if key == PersonalSpaceDefaultCapacityBytes {
		name = "个人空间默认额度"
	} else if key == Watermark {
		name = "全局水印"
	} else if key == cimdProxyKey {
		name = "MCP CIMD 代理"
	}
	detail := auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded",
		ResourceType: "system_setting", ResourceName: name, Revision: setting.Version,
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", key, detail); err != nil {
		return Setting{}, err
	}
	if err := tx.Commit(); err != nil {
		return Setting{}, err
	}
	return setting, nil
}

// ApprovalReview is an internal configuration snapshot, not an authorization.
// An unconfigured model is returned as zero; callers must require human approval.
func (s *Service) ApprovalReview(ctx context.Context) (ApprovalReviewConfig, error) {
	setting, err := s.read(ctx, ApprovalReviewModelID)
	if err != nil {
		return ApprovalReviewConfig{}, err
	}
	_, modelID, err := normalizeValue(setting.Key, setting.Value)
	if err != nil {
		return ApprovalReviewConfig{}, err
	}
	return ApprovalReviewConfig{ModelID: modelID, Version: setting.Version}, nil
}

// CheckApprovalReview pins this setting until the caller commits its execution
// decision. It does not validate or grant the referenced model's capabilities.
func (s *Service) CheckApprovalReview(ctx context.Context, tx *sql.Tx, expected ApprovalReviewConfig) error {
	var value []byte
	var version idgen.Long
	if err := tx.QueryRowContext(ctx, "SELECT value,version FROM system_settings WHERE key=$1 FOR SHARE", ApprovalReviewModelID).Scan(&value, &version); err != nil {
		return ErrConflict
	}
	_, modelID, err := normalizeValue(ApprovalReviewModelID, value)
	if err != nil || version != expected.Version || modelID != expected.ModelID || modelID <= 0 {
		return ErrConflict
	}
	return nil
}

func (s *Service) read(ctx context.Context, key string) (Setting, error) {
	setting, err := scanSetting(s.db.QueryRowContext(ctx, "SELECT key,value,version,updated_by,updated_at FROM system_settings WHERE key=$1", key))
	if errors.Is(err, sql.ErrNoRows) {
		if key == Watermark {
			value, _ := json.Marshal(defaultWatermark())
			return Setting{Key: key, Value: value}, nil
		}
		if key == PersonalSpaceDefaultCapacityBytes {
			value, _ := json.Marshal(strconv.FormatInt(s.personalSpaceDefaultBytes, 10))
			return Setting{Key: key, Value: value}, nil
		}
		return Setting{Key: key, Value: json.RawMessage("null")}, nil
	}
	return setting, err
}

type scanner interface {
	Scan(...any) error
}

func scanSetting(row scanner) (Setting, error) {
	var setting Setting
	var updatedBy idgen.ID
	var updatedAt time.Time
	err := row.Scan(&setting.Key, &setting.Value, &setting.Version, &updatedBy, &updatedAt)
	if err != nil {
		return Setting{}, err
	}
	setting.UpdatedBy = &updatedBy
	setting.UpdatedAt = &updatedAt
	return setting, nil
}

func normalizeValue(key string, value json.RawMessage) (json.RawMessage, idgen.ID, error) {
	if key == Watermark {
		normalized, err := normalizeWatermark(value)
		return normalized, 0, err
	}
	if key == PersonalSpaceDefaultCapacityBytes {
		normalized, _, err := normalizePersonalSpaceCapacity(value)
		return normalized, 0, err
	}
	if key == SQLFormatShortcut {
		normalized, err := normalizeSQLShortcuts(value)
		return normalized, 0, err
	}
	if key != ApprovalReviewModelID {
		return nil, 0, ErrInvalid
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return json.RawMessage("null"), 0, nil
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return nil, 0, ErrInvalid
	}
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != text {
		return nil, 0, ErrInvalid
	}
	normalized, err := json.Marshal(text)
	if err != nil {
		return nil, 0, err
	}
	return normalized, idgen.ID(number), nil
}
