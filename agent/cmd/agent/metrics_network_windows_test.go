package main

import (
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"golang.org/x/sys/windows"
)

func TestWindowsNetworkSamplingUsesPhysicalUplinks(t *testing.T) {
	rows := []windows.MibIfRow2{
		{InterfaceLuid: 1, Type: windows.IF_TYPE_ETHERNET_CSMACD, InterfaceAndOperStatusFlags: ifHardware | ifConnector, OutOctets: 100, InOctets: 120},
		{InterfaceLuid: 2, Type: windows.IF_TYPE_ETHERNET_CSMACD, OutOctets: 3000, InOctets: 5000},
		{InterfaceLuid: 3, Type: windows.IF_TYPE_SOFTWARE_LOOPBACK, OutOctets: 3000, InOctets: 5000},
		{InterfaceLuid: 4, Type: windows.IF_TYPE_IEEE80211, InterfaceAndOperStatusFlags: ifHardware | ifConnector, OutOctets: 200, InOctets: 250},
		{InterfaceLuid: 5, Type: windows.IF_TYPE_ETHERNET_CSMACD, InterfaceAndOperStatusFlags: ifHardware | ifConnector | ifFilter, OutOctets: 3000},
		{InterfaceLuid: 6, Type: windows.IF_TYPE_ETHERNET_CSMACD, InterfaceAndOperStatusFlags: ifHardware, OutOctets: 3000},
		{InterfaceLuid: 7, Type: windows.IF_TYPE_ETHERNET_CSMACD, InterfaceAndOperStatusFlags: ifHardware | ifConnector | ifEndpoint, InOctets: 3000},
	}
	var addressQueries int
	sampler := windowsNetworkSampler{
		rows: func() ([]windows.MibIfRow2, error) { return append(rows, rows[0]), nil },
		readAddresses: func() (map[uint64][]string, error) {
			addressQueries++
			return map[uint64][]string{1: {"192.0.2.1/24"}}, nil
		},
	}
	start := time.Unix(100, 0)
	var first agentv1.HostDetails
	sampler.sample(start, &first)
	if first.NetworkUplinks == nil || first.NetworkUplinks.BytesSent != 300 || first.NetworkUplinks.BytesRecv != 370 ||
		first.NetworkUplinks.SendRate != nil || len(first.Networks) != len(rows) ||
		len(first.Networks[0].Addresses) != 1 {
		t.Fatalf("unexpected first sample: %v", &first)
	}
	rows[0].OutOctets += 20
	rows[2].OutOctets += 20000
	rows[3].OutOctets += 30
	var next agentv1.HostDetails
	sampler.sample(start.Add(time.Second), &next)
	if next.NetworkUplinks.GetBytesSent() != 350 || next.NetworkUplinks.GetSendRate() != 50 || addressQueries != 1 {
		t.Fatalf("wrong delta or unnecessary address probe: %v, queries=%d", &next, addressQueries)
	}
	rows[3].InterfaceGuid = windows.GUID{Data1: 42}
	var replaced agentv1.HostDetails
	sampler.sample(start.Add(2*time.Second), &replaced)
	if replaced.NetworkUplinks == nil || replaced.NetworkUplinks.SendRate != nil || addressQueries != 2 {
		t.Fatalf("topology change reused a rate baseline: %v, queries=%d", &replaced, addressQueries)
	}
	rows[0].OutOctets = 1
	var reset agentv1.HostDetails
	sampler.sample(start.Add(63*time.Second), &reset)
	if reset.NetworkUplinks == nil || reset.NetworkUplinks.SendRate != nil || addressQueries != 3 {
		t.Fatalf("counter rollback or scheduled address refresh failed: %v, queries=%d", &reset, addressQueries)
	}
}
