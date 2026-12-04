package main

import (
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

type linkIdentity struct {
	name, kind, encap, hardware string
	master, parent              int
	loopback                    bool
}

type networkLink struct {
	role      agentv1.NetworkRole
	master    string
	addresses []string
}

type networkWatch struct {
	change atomic.Uint64
	lost   atomic.Bool
	stop   context.CancelFunc
}

type topologyRequest struct {
	watch      *networkWatch
	version    uint64
	identities map[int]linkIdentity
}

type topologyResult struct {
	topologyRequest
	topology map[int]networkLink
}

type linuxNetworkSampler struct {
	links     func() ([]netlink.Link, error)
	subscribe func() *networkWatch
	queue     chan<- topologyRequest
	results   <-chan topologyResult

	watch       *networkWatch
	active      *networkWatch
	version     uint64
	retryAt     time.Time
	refreshedAt time.Time
	refreshing  bool
	identities  map[int]linkIdentity
	topology    map[int]networkLink
	previous    map[int]networkSample
}

func newNetworkSampler(ctx context.Context) (func(*agentv1.HostDetails), func()) {
	handle, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return nil, func() {}
	}
	if err := handle.SetSocketTimeout(500 * time.Millisecond); err != nil {
		handle.Close()
		return nil, func() {}
	}
	watchCtx, cancel := context.WithCancel(ctx)
	requests := make(chan topologyRequest, 1)
	results := make(chan topologyResult, 1)
	go runNetworkTopology(watchCtx, requests, results, readNetworkAddresses, physicalEthernetLink)
	sampler := linuxNetworkSampler{
		links:     handle.LinkList,
		subscribe: func() *networkWatch { return watchNetworkLinks(watchCtx) },
		queue:     requests,
		results:   results,
	}
	return func(details *agentv1.HostDetails) { sampler.sample(time.Now(), details) }, func() {
		cancel()
		handle.Close()
	}
}

func readNetworkAddresses() []netlink.Addr {
	handle, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return nil
	}
	defer handle.Close()
	if handle.SetSocketTimeout(500*time.Millisecond) != nil {
		return nil
	}
	addresses, err := handle.AddrList(nil, netlink.FAMILY_ALL)
	if err != nil {
		return nil
	}
	return addresses
}

func runNetworkTopology(ctx context.Context, requests <-chan topologyRequest, results chan<- topologyResult, addresses func() []netlink.Addr, physical func(int, linkIdentity) bool) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			topology := networkTopology(request.identities, addresses(), physical)
			select {
			case results <- topologyResult{topologyRequest: request, topology: topology}:
			case <-ctx.Done():
				return
			}
		}
	}
}

func watchNetworkLinks(ctx context.Context) *networkWatch {
	watchCtx, cancel := context.WithCancel(ctx)
	watch := &networkWatch{stop: cancel}
	updates := make(chan netlink.LinkUpdate, 32)
	fail := func() {
		watch.lost.Store(true)
		cancel()
	}
	if err := netlink.LinkSubscribeWithOptions(updates, watchCtx.Done(), netlink.LinkSubscribeOptions{
		ErrorCallback: func(error) { fail() },
	}); err != nil {
		cancel()
		return nil
	}
	go func() {
		for range updates {
			watch.change.Add(1)
		}
		fail()
	}()
	return watch
}

func (s *linuxNetworkSampler) invalidate() {
	s.topology = nil
	s.identities = nil
	s.previous = nil
}

func (s *linuxNetworkSampler) sample(now time.Time, details *agentv1.HostDetails) {
	// An overrun or disconnect immediately removes attribution. Restart the
	// subscription and rebuild from a complete dump plus topology refresh.
	if s.watch != nil && s.watch.lost.Load() {
		s.watch.stop()
		s.watch = nil
		s.invalidate()
	}
	if s.watch == nil && !now.Before(s.retryAt) {
		s.watch = s.subscribe()
		s.retryAt = time.Time{}
		if s.watch == nil {
			s.retryAt = now.Add(networkTopologyInterval)
		}
	}
	var version uint64
	if s.watch != nil {
		version = s.watch.change.Load()
	}
	links, err := s.links()
	if err != nil {
		s.invalidate()
		details.Unavailable = append(details.Unavailable, "networks")
		return
	}
	current := linkIdentities(links)
	valid := s.watch != nil && !s.watch.lost.Load() && s.watch.change.Load() == version
	changed := s.active != s.watch || s.version != version || !maps.Equal(current, s.identities)
	if !valid || changed {
		s.invalidate()
	}
	select {
	case result := <-s.results:
		s.refreshing = false
		if valid && result.watch == s.watch && result.version == version && maps.Equal(result.identities, current) {
			if !sameNetworkRoles(s.topology, result.topology) {
				s.previous = nil
			}
			s.topology = result.topology
			s.active, s.version, s.identities, s.refreshedAt = s.watch, version, current, now
		}
	default:
	}
	if valid && !s.refreshing && (s.topology == nil || now.Sub(s.refreshedAt) >= networkTopologyInterval) {
		s.queue <- topologyRequest{watch: s.watch, version: version, identities: current}
		s.refreshing = true
	}
	var stats agentv1.HostDetails
	s.previous = collectLinkMetrics(links, s.topology, s.previous, now, &stats)
	// A notification arriving while the data is assembled makes this frame
	// unsafe to attribute to the old ifindex topology.
	if s.watch != nil && (s.watch.lost.Load() || s.watch.change.Load() != version) {
		s.invalidate()
		unknown := &agentv1.HostDetails{}
		collectLinkMetrics(links, nil, nil, now, unknown)
		stats.Networks, stats.NetworkUplinks = unknown.Networks, nil
	}
	details.Networks, details.NetworkUplinks = stats.Networks, stats.NetworkUplinks
}

func sameNetworkRoles(before, after map[int]networkLink) bool {
	if len(before) != len(after) {
		return false
	}
	for index, item := range after {
		if before[index].role != item.role {
			return false
		}
	}
	return true
}

func linkIdentities(links []netlink.Link) map[int]linkIdentity {
	identities := make(map[int]linkIdentity, len(links))
	for _, link := range links {
		a := link.Attrs()
		identities[a.Index] = linkIdentity{
			name: a.Name, kind: link.Type(), encap: a.EncapType, hardware: a.HardwareAddr.String(),
			master: a.MasterIndex, parent: a.ParentIndex, loopback: a.Flags&net.FlagLoopback != 0,
		}
	}
	return identities
}

// Confirm a kernel-backed Ethernet device, excluding switch ports and virtual
// functions whose host boundary cannot be derived here.
func physicalEthernetLink(index int, link linkIdentity) bool {
	if link.kind != "device" || link.encap != "ether" || (link.parent != 0 && link.parent != index) {
		return false
	}
	dir := filepath.Join("/sys/class/net", link.name)
	current, err := os.ReadFile(filepath.Join(dir, "ifindex"))
	if err != nil || strings.TrimSpace(string(current)) != strconv.Itoa(index) {
		return false
	}
	device, err := filepath.EvalSymlinks(filepath.Join(dir, "device"))
	if err != nil || !strings.HasPrefix(device, "/sys/devices/") || strings.HasPrefix(device, "/sys/devices/virtual/") {
		return false
	}
	if _, err := os.Lstat(filepath.Join(device, "physfn")); !os.IsNotExist(err) {
		return false
	}
	switchID, err := os.ReadFile(filepath.Join(dir, "phys_switch_id"))
	if err == nil {
		return strings.TrimSpace(string(switchID)) == ""
	}
	return os.IsNotExist(err) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL)
}

func networkTopology(links map[int]linkIdentity, addresses []netlink.Addr, physical func(int, linkIdentity) bool) map[int]networkLink {
	topology := make(map[int]networkLink, len(links))
	for index, link := range links {
		item := networkLink{role: unknownRole, master: links[link.master].name}
		switch {
		case link.loopback:
			item.role = internalRole
		case link.kind == "device" && physical(index, link):
			item.role = uplinkRole
		case virtualNetworkLink(link.kind):
			item.role = internalRole
		}
		topology[index] = item
	}
	for _, address := range addresses {
		if item, ok := topology[address.LinkIndex]; ok && address.IPNet != nil {
			item.addresses = append(item.addresses, address.IPNet.String())
			topology[address.LinkIndex] = item
		}
	}
	for index, link := range links {
		if topology[index].role != uplinkRole {
			continue
		}
		// Bridge and bond layers show their members and management addresses,
		// but all accounting stays on the confirmed physical legs.
		for master, depth := link.master, 0; master != 0 && depth < len(links); depth++ {
			parent := links[master]
			if parent.kind != "bridge" && parent.kind != "bond" && parent.kind != "team" {
				break
			}
			item := topology[master]
			item.role = logicalRole
			topology[master] = item
			master = parent.master
		}
	}
	return topology
}

func virtualNetworkLink(kind string) bool {
	switch kind {
	case "bridge", "bond", "team", "veth", "tuntap", "tun", "tap", "macvlan", "macvtap", "ipvlan",
		"vlan", "vxlan", "geneve", "dummy", "ifb", "sit", "ipip", "ip6tnl", "gre", "gretap", "wireguard", "vrf":
		return true
	default:
		return false
	}
}

func collectLinkMetrics(links []netlink.Link, topology map[int]networkLink, previous map[int]networkSample, now time.Time, details *agentv1.HostDetails) map[int]networkSample {
	next := make(map[int]networkSample, len(links))
	var totals networkTotals
	for _, link := range links {
		a := link.Attrs()
		class, known := topology[a.Index]
		item := &agentv1.NetworkStats{Name: a.Name, Loopback: a.Flags&net.FlagLoopback != 0, Role: unknownRole}
		if known {
			item.Role, item.Master, item.Addresses = class.role, class.master, class.addresses
		}
		if item.Loopback {
			item.Role = internalRole
		}
		details.Networks = append(details.Networks, item)
		if a.Statistics == nil {
			totals.add(item, false)
			continue
		}
		item.BytesSent, item.BytesRecv = a.Statistics.TxBytes, a.Statistics.RxBytes
		item.PacketsSent, item.PacketsRecv = a.Statistics.TxPackets, a.Statistics.RxPackets
		sample := networkSample{item.BytesSent, item.BytesRecv, now}
		if before, ok := previous[a.Index]; ok && known {
			if send, recv, valid := networkRates(before, sample); valid {
				item.SendRate, item.RecvRate = &send, &recv
			}
		}
		next[a.Index] = sample
		totals.add(item, true)
	}
	totals.publish(details)
	return next
}
