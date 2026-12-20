package main

import (
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestSystemInfoReferencesRequireCurrentConfirmation(t *testing.T) {
	var s systemInfoSender
	info := &agentv1.SystemInfo{Hostname: "alpha"}
	start := time.Now()
	check := func(seq, ref int64, elapsed time.Duration) {
		t.Helper()
		m := &agentv1.HostMetrics{Details: &agentv1.HostDetails{
			System: info, Unavailable: []string{"system"}, CpuCoreUsage: []float64{12},
		}}
		s.prepare(m, seq, start.Add(elapsed))
		if m.SystemInfoRef != ref || ref == 0 && m.Details.System != info || ref != 0 && m.Details.System != nil {
			t.Fatalf("sample %d: unexpected reference %d or system info", seq, m.SystemInfoRef)
		}
		if m.Details.Unavailable[0] != "system" || m.Details.CpuCoreUsage[0] != 12 {
			t.Fatal("changed the dynamic sample")
		}
	}
	confirm := func(seq int64, ok, need bool) {
		s.confirm(&agentv1.ControlMessage{Sequence: seq, Payload: &agentv1.ControlMessage_Ack{
			Ack: &agentv1.Ack{Sequence: seq, Accepted: ok, NeedSystemInfo: need},
		}})
	}
	check(1, 0, 0)
	confirm(1, true, false)
	check(2, 0, 0) // legacy Panel
	s.enabled = true
	check(3, 0, 0)
	check(4, 0, 0) // lost ACK
	confirm(4, false, false)
	confirm(3, true, false)
	check(5, 0, 0)
	confirm(5, true, false)
	check(6, 5, 3*time.Second)
	check(7, 0, 5*time.Minute)
	confirm(7, true, false)
	confirm(6, true, true) // late miss for the previous baseline
	check(8, 7, 5*time.Minute)
	confirm(8, true, true)
	check(9, 0, 5*time.Minute)
	confirm(9, true, false)
	info = &agentv1.SystemInfo{Hostname: "beta"}
	check(10, 0, 5*time.Minute)
	confirm(10, true, false)
	check(11, 10, 5*time.Minute)
	s = systemInfoSender{enabled: true}
	check(12, 0, 5*time.Minute)
}
