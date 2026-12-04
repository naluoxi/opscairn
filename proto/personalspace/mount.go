// Package personalspace contains the bounded temporary mount wire contract.
package personalspace

import (
	"errors"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const Capability = "personal-space-mount-v1"
const NamespaceCapability = "personal-space-namespace-v1"
const DarwinCapability = "personal-space-darwin-v1"
const DarwinMountDir = "personal-space-mounts"

// ValidDarwinPath accepts only a canonical local path ending in the Agent's
// managed directory and this lease ID. The path is for display, not access.
func ValidDarwinPath(value, id string) bool {
	return ValidID(id) && len(value) <= 1023 && path.IsAbs(value) && path.Clean(value) == value &&
		path.Base(value) == id && path.Base(path.Dir(value)) == DarwinMountDir &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

const MaxLease = 10 * time.Minute

var opaqueID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{15,63}$`)
var shareName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type Mount struct {
	TerminalSessionID string `json:"-"`
	ID                string `json:"id"`
	Share             string `json:"-"`
	Username          string `json:"-"`
	Password          string `json:"-"`
	ExpiresAtUnix     int64  `json:"expires_at_unix"`
}

type Status struct {
	ID            string `json:"id"`
	State         string `json:"state"`
	Path          string `json:"path,omitempty"`
	Code          string `json:"code,omitempty"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

func ValidID(id string) bool { return opaqueID.MatchString(id) }

func (m Mount) Validate(now time.Time) error {
	if !ValidID(m.ID) || !shareName.MatchString(m.Share) || (m.TerminalSessionID != "" && !ValidID(m.TerminalSessionID)) {
		return errors.New("invalid_mount")
	}
	if len(m.Username) == 0 || len(m.Username) > 128 || len(m.Password) == 0 || len(m.Password) > 1024 ||
		strings.ContainsAny(m.Username+m.Password, "\x00\r\n") {
		return errors.New("invalid_credentials")
	}
	remaining := time.Unix(m.ExpiresAtUnix, 0).Sub(now)
	if remaining <= 0 || remaining > MaxLease {
		return errors.New("invalid_expiry")
	}
	return nil
}

func ValidState(state string) bool {
	switch state {
	case "mounting", "mounted", "unmounting", "unmounted", "busy", "failed":
		return true
	default:
		return false
	}
}
