package agentapi

import (
	"slices"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/proto"
)

// Never reuse system information across Connect calls, even for the same ID.
type systemInfoCache struct {
	enabled  bool
	sequence int64
	info     *agentv1.SystemInfo
}

func (c *systemInfoCache) validReference(m *agentv1.HostMetrics, seq int64) bool {
	ref := m.SystemInfoRef
	return ref == 0 || c.enabled && ref > 0 && ref < seq && m.Details != nil && m.Details.System == nil
}

// Restore before inventory projects the snapshot for its different readers.
// On a cache miss keep the dynamic sample and ask for a full next report.
func (c *systemInfoCache) restore(m *agentv1.HostMetrics) (needFull bool) {
	if m.SystemInfoRef == 0 {
		return false
	}
	if m.SystemInfoRef == c.sequence && c.info != nil {
		m.Details.System = c.info
		return false
	}
	if !slices.Contains(m.Details.Unavailable, "system") {
		m.Details.Unavailable = append(m.Details.Unavailable, "system")
	}
	return true
}

func (c *systemInfoCache) remember(seq int64, info *agentv1.SystemInfo) (needFull bool) {
	// Bound per-connection retention without rejecting larger legacy payloads.
	if proto.Size(info) > 16<<10 {
		c.info = nil
		return true
	}
	c.info, c.sequence = info, seq
	return false
}
