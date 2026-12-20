// Package diskhealth is the bounded, read-only SMART wire model.
package diskhealth

import (
	"regexp"
	"time"
)

const Capability = "smart-read-v1"
const PolicyCapability = "smart-policy-v1"
const LeaseCapability = "smart-lease-v2"
const ObservationSequenceCapability = "smart-observation-sequence-v1"
const SnapshotSyncCapability = "smart-snapshot-sync-v1"
const LeaseInterval = 3 * time.Second
const LeaseDuration = 12 * time.Second
const MaxDevices = 64
const MaxBytes = 1 << 20

var identifier = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ValidID(id string) bool { return identifier.MatchString(id) }

type Value struct {
	Value  *string `json:"value"`
	Unit   string  `json:"unit,omitempty"`
	Status string  `json:"status"`
	Source string  `json:"source,omitempty"`
}
type SelfTest struct {
	Outcome string  `json:"outcome,omitempty"`
	Status  string  `json:"status"`
	Result  string  `json:"result,omitempty"`
	Hours   *string `json:"hours,omitempty"`
}
type Disk struct {
	FullSequence        int64 `json:"full_sequence,string,omitempty"`
	TemperatureSequence int64 `json:"temperature_sequence,string,omitempty"`

	// Panel receipt anchors for the current snapshot.
	FullReceivedAt        *time.Time `json:"full_received_at,omitempty"`
	TemperatureReceivedAt *time.Time `json:"temperature_received_at,omitempty"`

	TemperatureStatus    string           `json:"temperature_status,omitempty"`
	FullMetrics          map[string]Value `json:"full_metrics,omitempty"`
	FullHealth           string           `json:"full_health,omitempty"`
	Media                string           `json:"media"`
	SampledAt            *time.Time       `json:"sampled_at,omitempty"`
	TemperatureAt        *time.Time       `json:"temperature_at,omitempty"`
	ExpiresAt            *time.Time       `json:"expires_at,omitempty"`
	TemperatureExpiresAt *time.Time       `json:"temperature_expires_at,omitempty"`
	Stale                bool             `json:"stale"`
	ID                   string           `json:"id"`
	IdentityQuality      string           `json:"identity_quality"`
	Path                 string           `json:"path"`
	AccessType           string           `json:"access_type"`
	Protocol             string           `json:"protocol"`
	Model                string           `json:"model"`
	Serial               string           `json:"serial"`
	Capacity             Value            `json:"capacity"`
	Status               string           `json:"status"`
	Code                 string           `json:"code,omitempty"`
	Health               string           `json:"health"`
	ExitStatus           int              `json:"exit_status"`
	Metrics              map[string]Value `json:"metrics"`
	Sensors              []Value          `json:"sensors,omitempty"`
	SelfTest             SelfTest         `json:"self_test"`
}
type Snapshot struct {
	CollectionSequence int64 `json:"collection_sequence,string,omitempty"`

	SamplingVersion string    `json:"sampling_version,omitempty"`
	PolicyRevision  int64     `json:"policy_revision"`
	Status          string    `json:"status"`
	Code            string    `json:"code,omitempty"`
	Backend         string    `json:"backend"`
	Version         string    `json:"version,omitempty"`
	SampledAt       time.Time `json:"sampled_at"`
	Disks           []Disk    `json:"disks"`
	Truncated       bool      `json:"truncated"`
}
type RawRequest struct {
	DeviceID string `json:"device_id"`
}
type RawResponse struct {
	Code       string `json:"code,omitempty"`
	Text       string `json:"text"`
	ExitStatus int    `json:"exit_status"`
	Truncated  bool   `json:"truncated"`
}

var MetricKeys = []string{"reallocated_sectors", "pending_sectors", "uncorrectable_sectors", "temperature", "power_on_hours", "power_cycles", "controller_temperature", "bytes_written", "bytes_read", "media_errors", "error_log_entries", "remaining_life", "available_spare", "available_spare_threshold", "unsafe_shutdowns", "warning_temp_minutes", "critical_temp_minutes", "critical_warning", "udma_crc_errors"}
