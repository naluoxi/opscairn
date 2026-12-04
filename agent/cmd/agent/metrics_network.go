package main

import (
	"math"
	"sort"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

const (
	networkTopologyInterval = time.Minute
	networkDetailLimit      = 128

	uplinkRole   = agentv1.NetworkRole_NETWORK_ROLE_UPLINK
	logicalRole  = agentv1.NetworkRole_NETWORK_ROLE_LOGICAL
	internalRole = agentv1.NetworkRole_NETWORK_ROLE_INTERNAL
	unknownRole  = agentv1.NetworkRole_NETWORK_ROLE_UNKNOWN
)

type networkTotals struct {
	uplinks, counters, rates int
	recvRate, sentRate       float64
	stats                    agentv1.NetworkUplinkStats
}

func (n *networkTotals) add(item *agentv1.NetworkStats, available bool) {
	if item.Role != uplinkRole {
		return
	}
	n.uplinks++
	if !available || math.MaxUint64-n.stats.BytesSent < item.BytesSent || math.MaxUint64-n.stats.BytesRecv < item.BytesRecv {
		return
	}
	n.counters++
	n.stats.BytesSent += item.BytesSent
	n.stats.BytesRecv += item.BytesRecv
	if item.SendRate != nil && item.RecvRate != nil {
		n.rates++
		n.sentRate += *item.SendRate
		n.recvRate += *item.RecvRate
	}
}

func (n *networkTotals) publish(details *agentv1.HostDetails) {
	if n.uplinks > 0 && n.counters == n.uplinks {
		if n.rates == n.uplinks {
			n.stats.SendRate, n.stats.RecvRate = &n.sentRate, &n.recvRate
		}
		details.NetworkUplinks = &n.stats
	}
	sort.SliceStable(details.Networks, func(i, j int) bool {
		return details.Networks[i].Role < details.Networks[j].Role
	})
	if len(details.Networks) > networkDetailLimit {
		details.Networks = details.Networks[:networkDetailLimit]
	}
}
