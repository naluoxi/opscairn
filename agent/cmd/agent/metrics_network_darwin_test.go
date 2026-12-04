package main

import (
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestDarwinNetworkRolesRequirePhysicalClassification(t *testing.T) {
	for _, item := range []struct {
		name, kind string
		layered    bool
		hardware   darwinLink
		want       agentv1.NetworkRole
	}{
		{"en0", "IEEE80211", false, darwinLinkPhysical, uplinkRole},
		{"en6", "Ethernet", false, darwinLinkPhysical, uplinkRole},
		{"en7", "Ethernet", true, darwinLinkPhysical, unknownRole},
		{"en8", "", false, darwinLinkUnknown, unknownRole},
		{"en9", "Ethernet", false, darwinLinkPeer, internalRole},
		{"bridge0", "Bridge", true, darwinLinkUnknown, logicalRole},
		{"vlan0", "VLAN", true, darwinLinkUnknown, logicalRole},
		{"utun2", "VPN", true, darwinLinkUnknown, internalRole},
		{"veth0", "Ethernet", false, darwinLinkUnknown, unknownRole},
	} {
		if got := darwinNetworkRole(item.name, item.kind, item.layered, item.hardware); got != item.want {
			t.Errorf("%s/%s: got %v, want %v", item.name, item.kind, got, item.want)
		}
	}
}

func TestDarwinTopologyReaderUsesSystemConfiguration(t *testing.T) {
	read, closeFrameworks := darwinTopologyReader()
	defer closeFrameworks()
	if roles, err := read(); err != nil || roles == nil {
		t.Fatalf("SystemConfiguration interface inventory unavailable: %v", err)
	}
}
