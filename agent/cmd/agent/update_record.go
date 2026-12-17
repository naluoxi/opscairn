//go:build linux || darwin || windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// No remote paths or shell arguments are used during recovery. Recover only
// a transaction bound to this host's enrolled identity and the actual files.
type updateRecord struct {
	Revision  int                    `json:"revision"`
	AgentID   string                 `json:"agent_id"`
	Method    string                 `json:"method"`
	OldDigest string                 `json:"old_sha256"`
	Target    *agentv1.UpdateCommand `json:"target"`
	Phase     string                 `json:"phase"`
	Reason    string                 `json:"reason,omitempty"`
}

type serviceUpdater struct {
	platform                           platformUpdate
	cleanupAt                          time.Time
	options                            *updateOptions
	live, candidate, previous, journal string
	agentID, digest                    string
	record                             *updateRecord
	invalid                            bool
	lock, guard                        *os.File
	guardPID                           int
	seq                                uint64
	received                           int64
	downloadCancel                     context.CancelFunc
	downloadDone                       chan struct{}
	renewalHeld                        bool
}

func (u *serviceUpdater) persist() error {
	content, err := json.Marshal(u.record)
	if err != nil {
		return err
	}
	return atomicIdentityFile(u.journal, content)
}

func (u *serviceUpdater) holdRenewal() {
	u.options.renewal.Lock()
	u.renewalHeld = true
}

func (u *serviceUpdater) release() {
	if u.downloadCancel != nil {
		u.downloadCancel()
		<-u.downloadDone
		u.downloadCancel = nil
	}
	if u.lock != nil {
		u.removeTrialMarker()
		os.Remove(u.candidate)
		u.lock.Close()
		u.lock = nil
	}
	if u.renewalHeld {
		u.options.renewal.Unlock()
		u.renewalHeld = false
	}
}
