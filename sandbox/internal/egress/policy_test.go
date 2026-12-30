package egress

import (
	"reflect"
	"strings"
	"testing"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestPlan(t *testing.T) {
	base := &osb.NetworkPolicy{DefaultAction: "allow", Egress: []osb.NetworkRule{
		{Action: "deny", Target: "10.0.0.0/8"}, {Action: "deny", Target: "2001:db8::/32"}, {Action: "deny", Target: "192.0.2.1/32"},
	}}
	n := &workspace.Network{Mode: "open", Rules: []workspace.Rule{
		{IP: "10.1.1.2", Protocol: "tcp", Ports: "7890,8000-8100", Note: "private"},
		{IP: "2001:db8::1", Protocol: "udp", Ports: "123"},
	}, Variables: []workspace.Variable{{Name: "DATA", Value: "private"}}}
	wire := Request(base, n)
	n.Rules[0].Note = ""
	n.Variables = nil
	if !reflect.DeepEqual(wire, Request(base, n)) {
		t.Fatal("non-network settings sent to sidecar")
	}
	p, script, err := Compile(wire)
	if err != nil || p.DefaultAction != "allow" || len(p.Egress) != 2 || p.Egress[0].Target != "192.0.2.1/32" || !strings.HasSuffix(p.Egress[1].Target, ".applied.invalid") {
		t.Fatalf("unexpected policy: %v %v", p, err)
	}
	for _, line := range []string{"ip daddr 10.1.1.2 tcp dport { 7890,8000-8100 } accept", "ip6 daddr 2001:db8::1 udp dport { 123 } accept", "ip daddr 10.0.0.0/8 drop", "ip6 daddr 2001:db8::/32 drop"} {
		if !strings.Contains(script, line) {
			t.Error("missing rule", line)
		}
	}
	if strings.Index(script, "123 } accept") > strings.Index(script, "10.0.0.0/8 drop") {
		t.Fatal("exception masked by network deny")
	}
	n.Mode = "restricted"
	restricted, rules, err := Compile(Request(base, n))
	if err != nil || restricted.DefaultAction != "deny" || !strings.Contains(rules, "udp dport 53 drop") || !strings.Contains(rules, "\n  drop\n") || restricted.Egress[len(restricted.Egress)-1].Target == p.Egress[1].Target {
		t.Fatal("restricted policy")
	}
	wire.Egress = wire.Egress[:len(wire.Egress)-1]
	for _, bad := range []*osb.NetworkPolicy{nil, base, wire, Request(base, &workspace.Network{Mode: "unknown"})} {
		if _, _, err := Compile(bad); err == nil {
			t.Error("accepted incomplete policy")
		}
	}
}
