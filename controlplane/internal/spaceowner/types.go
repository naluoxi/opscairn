// Package spaceowner manages Panel’s Linux personal-space directories and leases.
package spaceowner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	MinCapacity = int64(1 << 20)
	MaxCapacity = int64(1 << 50)
	MaxLeaseTTL = 24 * time.Hour
	MaxEntries  = 10000
)

type ownerError struct {
	code string
}

func (e *ownerError) Error() string { return "space owner: " + e.code }

var (
	ErrInvalid            = &ownerError{code: "invalid"}
	ErrNotFound           = &ownerError{code: "not_found"}
	ErrConflict           = &ownerError{code: "conflict"}
	ErrExists             = &ownerError{code: "exists"}
	ErrUnavailable        = &ownerError{code: "unavailable"}
	ErrNoSpace            = &ownerError{code: "no_space"}
	ErrStorageUnavailable = fmt.Errorf("%w: storage_unavailable", ErrUnavailable)
)

func Code(err error) string {
	var target *ownerError
	if errors.As(err, &target) {
		return target.code
	}
	return "unavailable"
}

// CapacityBytes is a soft allowance. Native SMB writes are not hard-quota
// controlled. Usage is sampled; filesystem free space is reported separately.
type Space struct {
	UserKey                  string    `json:"user_key"`
	CapacityBytes            int64     `json:"capacity_bytes"`
	TotalBytes               int64     `json:"total_bytes"`
	AvailableBytes           int64     `json:"available_bytes"`
	UsedBytes                int64     `json:"used_bytes"`
	FilesystemAvailableBytes int64     `json:"filesystem_available_bytes"`
	StagingBytes             int64     `json:"staging_bytes"`
	ReservedBytes            int64     `json:"reserved_bytes"`
	QuotaEnforced            bool      `json:"quota_enforced"`
	OverCapacity             bool      `json:"over_capacity"`
	UsageUpdatedAt           time.Time `json:"usage_updated_at"`
}

// Lease is an internal credential handoff, never a browser response or log value.
type Lease struct {
	LeaseID   string    `json:"lease_id"`
	UserKey   string    `json:"user_key"`
	ExpiresAt time.Time `json:"expires_at"`
	Address   string    `json:"address"`
	Share     string    `json:"share"`
	Username  string    `json:"username"`
	Password  string    `json:"password"`
	Internal  bool      `json:"-"`
}

func (l Lease) String() string {
	return fmt.Sprintf("space lease %s (credentials redacted)", l.LeaseID)
}

type Entry struct {
	Version    string    `json:"version,omitempty"`
	OriginHost int64     `json:"origin_host,omitempty"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	Directory  bool      `json:"directory"`
	Modified   time.Time `json:"modified"`
}

type Backend interface {
	EnsureSpace(context.Context, string, int64) (Space, error)
	Stats(context.Context, string) (Space, error)
	CreateLease(context.Context, Lease) error
	RemoveLease(context.Context, Lease) error
}

type FileOperations interface {
	List(context.Context, string, string) ([]Entry, error)
	Upload(context.Context, string, string, bool, int64, io.Reader) (Entry, error)
	Download(context.Context, string, string) (io.ReadCloser, Entry, error)
	Mkdir(context.Context, string, string) error
	Remove(context.Context, string, string) error
}
