// Package alertnotify stores the administrator's encrypted Webhook configuration
// and delivers persisted monitoring events independently of their evaluation.
package alertnotify

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrInvalid     = errors.New("Webhook 配置无效")
	ErrConflict    = errors.New("Webhook 配置已变更，请刷新后重试")
	ErrUnavailable = errors.New("Webhook 暂不可用")
)

type Auditor interface {
	AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error
}

type Config struct {
	Enabled   bool       `json:"enabled"`
	URL       string     `json:"url"`
	HasSecret bool       `json:"has_secret"`
	Version   idgen.Long `json:"version"`
	UpdatedAt *time.Time `json:"updated_at"`
}

func (Config) String() string     { return "Webhook configuration [endpoint redacted]" }
func (c Config) GoString() string { return c.String() }

type ConfigInput struct {
	Enabled bool       `json:"enabled"`
	URL     string     `json:"url"`
	Secret  *string    `json:"secret,omitempty"`
	Version idgen.Long `json:"version"`
}

func (ConfigInput) String() string     { return "Webhook input [endpoint and secret redacted]" }
func (c ConfigInput) GoString() string { return c.String() }

type TestResult struct {
	Status     string `json:"status"`
	Code       string `json:"code"`
	HTTPStatus *int   `json:"http_status,omitempty"`
}

type Delivery struct {
	EventID       idgen.ID   `json:"event_id"`
	ConfigVersion idgen.Long `json:"config_version"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	Code          string     `json:"code"`
	HTTPStatus    *int       `json:"http_status,omitempty"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeliveredAt   *time.Time `json:"delivered_at,omitempty"`
}
