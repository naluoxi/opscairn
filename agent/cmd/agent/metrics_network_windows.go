package main

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"time"
	"unsafe"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"golang.org/x/sys/windows"
)

const (
	ifHardware  = 1 << 0
	ifFilter    = 1 << 1
	ifConnector = 1 << 2
	ifEndpoint  = 1 << 7
	ifRoleFlags = ifHardware | ifFilter | ifConnector | ifEndpoint
)

type windowsLinkIdentity struct {
	guid   windows.GUID
	kind   uint32
	tunnel uint32
	flags  uint8
}

type windowsNetworkSampler struct {
	rows             func() ([]windows.MibIfRow2, error)
	readAddresses    func() (map[uint64][]string, error)
	identities       map[uint64]windowsLinkIdentity
	roles            map[uint64]agentv1.NetworkRole
	addresses        map[uint64][]string
	refreshAddresses time.Time
	previous         map[uint64]networkSample
}

func newNetworkSampler(context.Context) (func(*agentv1.HostDetails), func()) {
	sampler := windowsNetworkSampler{rows: windowsInterfaceRows, readAddresses: windowsInterfaceAddresses}
	return func(details *agentv1.HostDetails) {
		sampler.sample(time.Now(), details)
	}, func() {}
}

func windowsInterfaceRows() ([]windows.MibIfRow2, error) {
	var table *windows.MibIfTable2
	// Use the supported per-interface counters. Some WLAN drivers do not
	// populate the raw table. Filter and virtual rows are excluded below.
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &table); err != nil {
		return nil, err
	}
	if table == nil {
		return nil, errors.New("GetIfTable2Ex returned no interface table")
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	return slices.Clone(unsafe.Slice(&table.Table[0], int(table.NumEntries))), nil
}

func windowsInterfaceAddresses() (map[uint64][]string, error) {
	size := uint32(15 * 1024) // Microsoft-recommended initial buffer.
	flags := uint32(windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST |
		windows.GAA_FLAG_SKIP_DNS_SERVER | windows.GAA_FLAG_INCLUDE_ALL_INTERFACES)
	for attempt := 0; attempt < 3 && size <= 1024*1024; attempt++ {
		buffer := make([]byte, size)
		adapters := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, adapters, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		addresses := make(map[uint64][]string)
		for adapter := adapters; adapter != nil; adapter = adapter.Next {
			for item := adapter.FirstUnicastAddress; item != nil; item = item.Next {
				addr, ok := netip.AddrFromSlice(item.Address.IP())
				if ok {
					prefix := netip.PrefixFrom(addr.Unmap(), int(item.OnLinkPrefixLength))
					if prefix.IsValid() {
						addresses[adapter.Luid] = append(addresses[adapter.Luid], prefix.String())
					}
				}
			}
		}
		return addresses, nil
	}
	return nil, windows.ERROR_BUFFER_OVERFLOW
}

func windowsNetworkRole(link windowsLinkIdentity) agentv1.NetworkRole {
	if link.kind == windows.IF_TYPE_SOFTWARE_LOOPBACK || link.kind == windows.IF_TYPE_TUNNEL ||
		link.kind == windows.IF_TYPE_PPP || link.tunnel != 0 || link.flags&(ifFilter|ifEndpoint) != 0 {
		return internalRole
	}
	if link.kind == windows.IF_TYPE_ETHERNET_CSMACD || link.kind == windows.IF_TYPE_IEEE80211 {
		if link.flags&(ifHardware|ifConnector) == ifHardware|ifConnector {
			return uplinkRole
		}
		if link.flags&(ifHardware|ifConnector) == 0 {
			return internalRole
		}
	}
	return unknownRole
}

func (s *windowsNetworkSampler) sample(now time.Time, details *agentv1.HostDetails) {
	rows, err := s.rows()
	if err != nil {
		s.identities, s.previous = nil, nil
		details.Unavailable = append(details.Unavailable, "networks")
		return
	}
	identities := make(map[uint64]windowsLinkIdentity, len(rows))
	for _, row := range rows {
		identities[row.InterfaceLuid] = windowsLinkIdentity{
			guid: row.InterfaceGuid, kind: row.Type, tunnel: row.TunnelType, flags: row.InterfaceAndOperStatusFlags & ifRoleFlags,
		}
	}
	if !maps.Equal(identities, s.identities) {
		s.previous = nil
		s.identities = identities
		s.roles = make(map[uint64]agentv1.NetworkRole, len(rows))
		for id, link := range identities {
			s.roles[id] = windowsNetworkRole(link)
		}
		s.refreshAddresses = time.Time{}
	}
	if !now.Before(s.refreshAddresses) {
		s.addresses, err = s.readAddresses()
		s.refreshAddresses = now.Add(networkTopologyInterval)
		if err != nil {
			details.Unavailable = append(details.Unavailable, "network_addresses")
		}
	}
	next := make(map[uint64]networkSample, len(rows))
	var totals networkTotals
	for _, row := range rows {
		id := row.InterfaceLuid
		if _, seen := next[id]; seen {
			continue
		}
		item := &agentv1.NetworkStats{
			Name: windows.UTF16ToString(row.Alias[:]), Role: s.roles[id], Addresses: s.addresses[id],
			Loopback:  row.Type == windows.IF_TYPE_SOFTWARE_LOOPBACK,
			BytesSent: row.OutOctets, BytesRecv: row.InOctets, PacketsSent: row.OutUcastPkts, PacketsRecv: row.InUcastPkts,
		}
		today := networkSample{item.BytesSent, item.BytesRecv, now}
		if previous, ok := s.previous[id]; ok {
			if send, recv, valid := networkRates(previous, today); valid {
				item.SendRate, item.RecvRate = &send, &recv
			}
		}
		next[id] = today
		details.Networks = append(details.Networks, item)
		totals.add(item, true)
	}
	s.previous = next
	totals.publish(details)
}
