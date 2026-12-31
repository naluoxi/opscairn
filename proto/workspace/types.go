// Package workspace defines the JSON payloads inside the versioned Sandbox
// channel. User IDs, login tokens and storage credentials never cross it.
package workspace

import (
	"context"
	"encoding/json"
	"time"
)

const (
	// Protocol 5 adds volume management and generation-bound file access.
	Protocol         = 5
	MaxTransferBytes = 1 << 30
	TransferChunk    = 2 << 20
	MaxFileBytes     = 2 << 20
	ServerName       = "sandbox.opscairn.internal"
	IdentityPrefix   = "sandbox:"
)

type Config struct {
	Sparse             bool     `json:"sparse,omitempty"`
	Network            *Network `json:"network,omitempty"`
	CPU                int      `json:"cpu"`
	MemoryMiB          int      `json:"memory_mib"`
	DiskGiB            int      `json:"disk_gib"`
	TaskTimeoutSeconds int      `json:"task_timeout_seconds"`
	MaxConcurrent      int      `json:"max_concurrent"`
	TotalDiskGiB       int      `json:"total_disk_gib"`
	IdleMinutes        int      `json:"idle_minutes"`
	RetentionDays      int      `json:"retention_days"`
}

func DefaultConfig() Config {
	return Config{CPU: 1, MemoryMiB: 2048, DiskGiB: 5, TaskTimeoutSeconds: 1800, MaxConcurrent: 4, TotalDiskGiB: 50, IdleMinutes: 15}
}

func (c Config) Valid() bool {
	return c.Network.Valid() && c.CPU >= 1 && c.CPU <= 64 && c.MemoryMiB >= 256 && c.MemoryMiB <= 131072 &&
		c.DiskGiB >= 1 && c.DiskGiB <= 1024 && c.TotalDiskGiB >= c.DiskGiB && c.TotalDiskGiB <= 65536 &&
		c.TaskTimeoutSeconds >= 10 && c.TaskTimeoutSeconds <= 86400 && c.MaxConcurrent >= 1 && c.MaxConcurrent <= 128 &&
		c.IdleMinutes >= 1 && c.IdleMinutes <= 1440 && c.RetentionDays >= 0 && c.RetentionDays <= 3650
}

type Resources struct {
	Backend        string  `json:"backend,omitempty"`
	Ready          bool    `json:"ready"`
	ConfigPending  bool    `json:"config_pending,omitempty"`
	CPUPercent     float64 `json:"cpu_percent"`
	MemoryUsedMiB  int     `json:"memory_used_mib"`
	MemoryTotalMiB int     `json:"memory_total_mib"`
	DiskUsedMiB    int     `json:"disk_used_mib"`
	DiskTotalMiB   int     `json:"disk_total_mib"`
	Running        int     `json:"running"`
	Volumes        int     `json:"volumes"`
	ReservedGiB    int     `json:"reserved_gib"`
	ActiveTasks    int     `json:"active_tasks"`
}

// Instance identifies a single incarnation, never the storage name.
// Revision changes when activity or management invalidates a preview.
type Volume struct {
	WorkspaceID string     `json:"workspace_id,omitempty"`
	Instance    string     `json:"instance"`
	Revision    string     `json:"revision"`
	GiB         int        `json:"gib"`
	Allocated   *int64     `json:"allocated,omitempty"`
	Sparse      bool       `json:"sparse"`
	Pinned      bool       `json:"pinned"`
	Running     bool       `json:"running"`
	Active      int        `json:"active"`
	Deleting    bool       `json:"deleting"`
	LastUsed    time.Time  `json:"last_used"`
	Expires     *time.Time `json:"expires,omitempty"`
}

type Request struct {
	IDs      []string `json:"ids,omitempty"`
	Instance string   `json:"instance,omitempty"`
	Revision string   `json:"revision,omitempty"`
	After    string   `json:"after,omitempty"`

	WorkspaceID string `json:"workspace_id"`
	Tool        string `json:"tool"`
	Command     string `json:"command,omitempty"`
	Path        string `json:"path,omitempty"`
	Content     string `json:"content,omitempty"`
	OldText     string `json:"old_text,omitempty"`
	NewText     string `json:"new_text,omitempty"`
	Query       string `json:"query,omitempty"`
	StartLine   int    `json:"start_line,omitempty"`
	EndLine     int    `json:"end_line,omitempty"`
	Size        int64  `json:"size,omitempty"`
	Limit       int64  `json:"limit,omitempty"`
	// Endpoints install these callbacks locally. An empty file still uses one
	// chunk, so the receiver can verify EOF before committing an empty file.
	Import func(context.Context) ([]byte, error)      `json:"-"`
	Export func(context.Context, int64, []byte) error `json:"-"`
}

type Result struct {
	ExitCode int             `json:"exit_code"`
	Value    json.RawMessage `json:"value,omitempty"`
	Code     string          `json:"code,omitempty"`
	Message  string          `json:"message,omitempty"`
}

type Output struct{ Stream, Text string }

type Enrollment struct {
	Token     string `json:"token"`
	PublicKey []byte `json:"public_key"`
}
type Identity struct {
	Certificate string `json:"certificate"`
	TrustBundle string `json:"trust_bundle"`
}

func (r Request) ValidTransfer() bool {
	switch r.Tool {
	case "workspace_import":
		return r.Import != nil && r.Export == nil && r.Limit == 0 && r.Size >= 0 && r.Size <= MaxTransferBytes
	case "workspace_export":
		return r.Export != nil && r.Import == nil && r.Size == 0 && r.Limit > 0 && r.Limit <= MaxTransferBytes
	default:
		return r.Import == nil && r.Export == nil && r.Limit == 0 && r.Size == 0
	}
}
