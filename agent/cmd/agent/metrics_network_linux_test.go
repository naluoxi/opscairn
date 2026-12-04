package main

import (
	"fmt"
	"net"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/vishvananda/netlink"
)

func fixtureLink(index int, name, kind string, master int, bytes uint64) netlink.Link {
	return &netlink.GenericLink{LinkType: kind, LinkAttrs: netlink.LinkAttrs{
		Index: index, Name: name, MasterIndex: master, EncapType: "ether",
		Statistics: &netlink.LinkStatistics{RxBytes: bytes, TxBytes: bytes / 2},
	}}
}

func TestUplinkAccountingUsesOneLayer(t *testing.T) {
	dsm := []netlink.Link{
		fixtureLink(1, "lo", "device", 0, 90_000_000),
		fixtureLink(2, "sit0", "sit", 0, 90_000_000),
		fixtureLink(3, "docker-custom", "bridge", 0, 90_000_000),
		fixtureLink(4, "safeline-ce", "device", 0, 90_000_000),
		fixtureLink(5, "eth0", "device", 0, 2_000_000),
	}
	dsm[0].Attrs().Flags = net.FlagLoopback
	pve := []netlink.Link{
		fixtureLink(1, "veth152i0", "veth", 6, 90_000_000),
		fixtureLink(2, "unrelated-name", "tuntap", 6, 90_000_000),
		fixtureLink(3, "nic1", "device", 7, 2_000_000),
		fixtureLink(4, "nic2", "device", 7, 4_000_000),
		fixtureLink(5, "independent", "device", 0, 6_000_000),
		fixtureLink(6, "vmbr0", "bridge", 0, 90_000_000),
		fixtureLink(7, "bond0", "bond", 6, 90_000_000),
	}
	_, subnet, _ := net.ParseCIDR("192.0.2.33/24")
	addr := netlink.Addr{IPNet: subnet, LinkIndex: 6}
	for _, tc := range []struct {
		name     string
		links    []netlink.Link
		physical map[int]bool
		wantRecv uint64
		want     map[string]agentv1.NetworkRole
	}{
		{"DSM", dsm, map[int]bool{5: true}, 2_000_000, map[string]agentv1.NetworkRole{
			"eth0": uplinkRole, "lo": internalRole, "sit0": internalRole,
			"docker-custom": internalRole, "safeline-ce": unknownRole,
		}},
		{"PVE bridge and bond", pve, map[int]bool{3: true, 4: true, 5: true}, 12_000_000, map[string]agentv1.NetworkRole{
			"nic1": uplinkRole, "nic2": uplinkRole, "independent": uplinkRole,
			"veth152i0": internalRole, "unrelated-name": internalRole, "vmbr0": logicalRole, "bond0": logicalRole,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			topology := networkTopology(linkIdentities(tc.links), []netlink.Addr{addr}, func(i int, _ linkIdentity) bool { return tc.physical[i] })
			baseline := make(map[int]networkSample)
			for _, link := range tc.links {
				baseline[link.Attrs().Index] = networkSample{at: now.Add(-time.Second)}
			}
			var result agentv1.HostDetails
			collectLinkMetrics(tc.links, topology, baseline, now, &result)
			for _, row := range result.Networks {
				if row.Role != tc.want[row.Name] {
					t.Fatalf("%s role = %s", row.Name, row.Role)
				}
				if row.Name == "nic1" && (row.Master != "bond0" || len(row.Addresses) != 0) {
					t.Fatal("addressless bridge/bond member was not displayed")
				}
			}
			total := result.NetworkUplinks
			if total == nil || total.BytesRecv != tc.wantRecv || total.BytesSent != tc.wantRecv/2 ||
				total.GetRecvRate() != float64(tc.wantRecv) || total.GetSendRate() != float64(tc.wantRecv/2) {
				t.Fatalf("incorrect aggregate: %v", total)
			}
		})
	}
}

func TestUplinkTotalsIndependentOfDiagnosticsCap(t *testing.T) {
	for _, role := range []agentv1.NetworkRole{internalRole, uplinkRole} {
		var links []netlink.Link
		topology := map[int]networkLink{}
		previous := map[int]networkSample{}
		now := time.Now()
		for index := 1; index <= 145; index++ {
			links = append(links, fixtureLink(index, fmt.Sprintf("fixture%d", index), "device", 0, 1000))
			topology[index] = networkLink{role: role}
			previous[index] = networkSample{at: now.Add(-time.Second)}
		}
		links = append(links, fixtureLink(146, "confirmed-last", "device", 0, 2_000_000))
		topology[146], previous[146] = networkLink{role: uplinkRole}, networkSample{at: now.Add(-time.Second)}
		var result agentv1.HostDetails
		collectLinkMetrics(links, topology, previous, now, &result)
		want := uint64(2_000_000)
		if role == uplinkRole {
			want += 145 * 1000
		}
		if len(result.Networks) != networkDetailLimit || result.NetworkUplinks.GetBytesRecv() != want ||
			result.NetworkUplinks.GetRecvRate() != float64(want) {
			t.Fatalf("row cap changed aggregate: %v", result.NetworkUplinks)
		}
	}
}

func TestNetworkWatchLossAndBackgroundReconciliation(t *testing.T) {
	watch := &networkWatch{stop: func() {}}
	ch := make(chan topologyRequest, 1)
	out := make(chan topologyResult, 1)
	links := []netlink.Link{fixtureLink(7, "eth0", "device", 0, 1000)}
	sampler := linuxNetworkSampler{
		links:     func() ([]netlink.Link, error) { return links, nil },
		subscribe: func() *networkWatch { return watch },
		queue:     ch,
		results:   out,
	}
	now := time.Now()
	sample := func(seconds int, count uint64) *agentv1.HostDetails {
		links[0].Attrs().Statistics.RxBytes = count
		details := &agentv1.HostDetails{}
		sampler.sample(now.Add(time.Duration(seconds)*time.Second), details)
		return details
	}
	complete := func(req topologyRequest) {
		out <- topologyResult{topologyRequest: req, topology: map[int]networkLink{7: {role: uplinkRole}}}
	}
	if first := sample(0, 1000); first.NetworkUplinks != nil || len(ch) != 1 {
		t.Fatal("cold start attributed a link before topology was confirmed")
	}
	complete(<-ch)
	if first := sample(1, 2000); first.NetworkUplinks == nil || first.NetworkUplinks.RecvRate != nil {
		t.Fatal("first confirmed observation did not establish a clean baseline")
	}
	if rate := sample(2, 3000).NetworkUplinks.GetRecvRate(); rate != 1000 {
		t.Fatalf("regular rate = %v", rate)
	}

	// Hold the background response across multiple ordinary samples. The
	// sampler must keep reporting on its still-valid snapshot and queue once.
	if rate := sample(61, 62000).NetworkUplinks.GetRecvRate(); rate != 1000 {
		t.Fatalf("periodic reconciliation interrupted reporting: %v", rate)
	}
	pending := <-ch
	if rate := sample(62, 63000).NetworkUplinks.GetRecvRate(); rate != 1000 || len(ch) != 0 {
		t.Fatalf("in-flight reconciliation blocked or duplicated sampling: %v", rate)
	}

	// Match the watchdog state set by ENOBUFS or any subscription failure.
	watch.lost.Store(true)
	watch = &networkWatch{stop: func() {}}
	if lost := sample(63, 9_000_000); lost.NetworkUplinks != nil || lost.Networks[0].Role != unknownRole {
		t.Fatal("old attribution was retained after a subscription loss")
	}
	complete(pending)
	if stale := sample(64, 9_001_000); stale.NetworkUplinks != nil || len(ch) != 1 {
		t.Fatal("a delayed reconciliation from the old watcher was accepted")
	}
	complete(<-ch)
	if rebuilt := sample(65, 9_002_000).NetworkUplinks; rebuilt == nil || rebuilt.RecvRate != nil {
		t.Fatal("reused ifindex created a rate after watcher recovery")
	}
	if reset := sample(66, 1).NetworkUplinks; reset == nil || reset.RecvRate != nil {
		t.Fatal("counter reset generated a rate")
	}
	if recovered := sample(67, 1001).NetworkUplinks.GetRecvRate(); recovered != 1000 {
		t.Fatalf("fresh baseline = %v", recovered)
	}
}
