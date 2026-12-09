package inventory

import (
	"math"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

type networkCounter struct {
	Sent, Received uint64
	Master         string
}

type networkBaseline struct {
	Host   idgen.ID
	Boot   int64
	Uptime int64
	At     time.Time
	Links  map[string]networkCounter
}

type networkDelta struct {
	From           time.Time
	Sent, Received uint64
}

// The old Agent reports whole seconds and samples uptime before sending.
// Keep a fixed boot estimate for the baseline so successive tolerances
// cannot gradually move it across a reboot.
const bootEstimateTolerance = 5

func updateNetworkBaseline(previous *networkBaseline, host idgen.ID, sample Metric, at time.Time) (*networkBaseline, *networkDelta) {
	bootKnown := sample.UptimeSecs > 0 && sample.ReportUnix > sample.UptimeSecs
	boot := sample.ReportUnix - sample.UptimeSecs
	if previous != nil && (previous.Host != host || (bootKnown &&
		(sample.UptimeSecs < previous.Uptime || boot < previous.Boot-bootEstimateTolerance || boot > previous.Boot+bootEstimateTolerance))) {
		previous = nil
	}
	links := trustedUplinkCounters(sample.Details)
	if links == nil || !bootKnown {
		if previous != nil && contradictsUplinkSet(previous.Links, sample.Details) {
			return nil, nil
		}
		return previous, nil
	}
	next := &networkBaseline{Host: host, Boot: boot, Uptime: sample.UptimeSecs, At: at, Links: links}
	if previous == nil || len(previous.Links) != len(links) || !at.After(previous.At) {
		return next, nil
	}
	delta := &networkDelta{From: previous.At}
	for name, current := range links {
		old, ok := previous.Links[name]
		if !ok || old.Master != current.Master || current.Sent < old.Sent || current.Received < old.Received {
			return next, nil
		}
		delta.Sent += current.Sent - old.Sent
		delta.Received += current.Received - old.Received
	}
	next.Boot = previous.Boot
	return next, delta
}

func trustedUplinkCounters(details *agentv1.HostDetails) map[string]networkCounter {
	total, items := details.GetNetworkUplinks(), details.GetNetworks()
	// Released Agents cap the diagnostics at 128 after computing totals.
	// Include neither a possibly truncated set nor an aggregate alone.
	if total == nil || len(items) >= 128 {
		return nil
	}
	links := make(map[string]networkCounter)
	var sent, received uint64
	for _, item := range items {
		if item.GetRole() != agentv1.NetworkRole_NETWORK_ROLE_UPLINK {
			continue
		}
		name := item.GetName()
		if _, exists := links[name]; exists || name == "" || item.GetLoopback() ||
			math.MaxUint64-sent < item.GetBytesSent() || math.MaxUint64-received < item.GetBytesRecv() {
			return nil
		}
		links[name] = networkCounter{item.GetBytesSent(), item.GetBytesRecv(), item.GetMaster()}
		sent += item.GetBytesSent()
		received += item.GetBytesRecv()
	}
	if len(links) == 0 || sent != total.GetBytesSent() || received != total.GetBytesRecv() {
		return nil
	}
	return links
}

// Unclassified or missing interfaces during discovery are not evidence of a
// set change. An explicitly different role, master, or uplink is evidence.
func contradictsUplinkSet(previous map[string]networkCounter, details *agentv1.HostDetails) bool {
	for _, item := range details.GetNetworks() {
		old, known := previous[item.GetName()]
		switch item.GetRole() {
		case agentv1.NetworkRole_NETWORK_ROLE_UPLINK:
			if item.GetName() != "" && (!known || old.Master != item.GetMaster()) {
				return true
			}
		case agentv1.NetworkRole_NETWORK_ROLE_INTERNAL, agentv1.NetworkRole_NETWORK_ROLE_LOGICAL:
			if known {
				return true
			}
		}
	}
	return false
}
