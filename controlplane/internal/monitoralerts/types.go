// Package monitoralerts evaluates inherited or host-specific rules against accepted Agent
// metrics. Alert transitions and notification outbox writes share a transaction.
package monitoralerts

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

const (
	AgentDataTimeout = "agent_data_timeout"
	CPU              = "cpu"
	Memory           = "memory"
	RootDisk         = "root_disk"

	// SampleFreshness bounds both sample age and a continuous resource window.
	// Missing data never supplies a zero value or evidence of recovery.
	SampleFreshness = 30 * time.Second
)

var (
	ErrInvalid  = errors.New("告警参数无效")
	ErrConflict = errors.New("告警规则已变更，请刷新后重试")
	ErrDenied   = authz.ErrDenied
)

type Rule struct {
	Kind              string     `json:"kind"`
	Version           idgen.Long `json:"version"`
	Enabled           bool       `json:"enabled"`
	Threshold         float64    `json:"threshold"`
	RecoveryThreshold float64    `json:"recovery_threshold"`
	HoldSeconds       int        `json:"hold_seconds"`
	UpdatedBy         *idgen.ID  `json:"updated_by"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// RuleInput replaces one global rule using that rule's current version.
// Resource thresholds are percentages; data timeout thresholds are seconds.
type RuleInput struct {
	Kind              string     `json:"kind"`
	Version           idgen.Long `json:"version"`
	Enabled           bool       `json:"enabled"`
	Threshold         float64    `json:"threshold"`
	RecoveryThreshold float64    `json:"recovery_threshold"`
	HoldSeconds       int        `json:"hold_seconds"`
}

// Event contains immutable transition facts. IncidentState is the incident's
// current state when listed, and its state at this transition when enqueued.
// Closed means policy/source changed, and is deliberately distinct from recovery.
type Event struct {
	NotificationSuppressed bool       `json:"notification_suppressed"`
	MaintenanceVersion     idgen.Long `json:"maintenance_version,omitempty"`
	ID                     idgen.ID   `json:"id"`
	IncidentID             idgen.ID   `json:"incident_id"`
	HostID                 idgen.ID   `json:"host_id"`
	HostName               string     `json:"host_name"`
	AgentID                string     `json:"agent_id"`
	Kind                   string     `json:"kind"`
	Phase                  string     `json:"phase"`
	Reason                 string     `json:"reason"`
	IncidentState          string     `json:"incident_state"`
	DeviceID               string     `json:"device_id,omitempty"`
	ExactValue             *string    `json:"exact_value,omitempty"`
	Unit                   string     `json:"unit,omitempty"`
	Value                  *float64   `json:"value"`
	Threshold              float64    `json:"threshold"`
	RecoveryThreshold      float64    `json:"recovery_threshold"`
	HoldSeconds            int        `json:"hold_seconds"`
	RuleVersion            idgen.Long `json:"rule_version"`
	SampledAt              *time.Time `json:"sampled_at"`
	OccurredAt             time.Time  `json:"occurred_at"`
}

type EventQuery struct {
	Kind     string
	DeviceID string
	State    string
	HostID   idgen.ID
	BeforeID idgen.ID
	Limit    int
}

type EventPage struct {
	Items        []Event   `json:"items"`
	NextBeforeID *idgen.ID `json:"next_before_id"`
}

// NotificationSink must only persist work in tx. It must not send network
// requests, commit tx, or start work that could escape a rolled-back transition.
type NotificationSink interface {
	EnqueueTx(context.Context, *sql.Tx, Event) error
}

type Auditor interface {
	AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error
}

type MetricSource interface {
	PendingSamples(hosts []idgen.ID, start, end time.Time) []inventory.PendingSample
}

type Service struct {
	metrics MetricSource
	db      *sql.DB
	ids     *idgen.Generator
	manager *authz.Service
	audit   Auditor
	sink    NotificationSink
}

func NewService(db *sql.DB, ids *idgen.Generator, manager *authz.Service, audit Auditor, sink NotificationSink) *Service {
	return &Service{db: db, ids: ids, manager: manager, audit: audit, sink: sink}
}

func (s *Service) WithMetrics(source MetricSource) *Service {
	s.metrics = source
	return s
}
