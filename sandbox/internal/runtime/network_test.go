package runtime

import (
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestProtectedNetworks(t *testing.T) {
	for _, cidr := range []string{"", "0.0.0.0/0", "::/0", "::ffff:c000:201/128", "10.0.0.12/24", "10.0.0.0", "2001:0db8::/64"} {
		if validCIDRs([]string{cidr}) {
			t.Fatalf("invalid range accepted: %s", cidr)
		}
	}
	c := Config{ControlCIDRs: []string{"10.43.0.1/32"}}
	if !c.validNetwork(true) || c.validNetwork(false) {
		t.Fatal("missing Pod ranges")
	}
	c.WorkspaceCIDRs = []string{"10.42.0.0/24"}
	if c.validNetwork(true) || !c.validNetwork(false) {
		t.Fatal("expected explicit Pod ranges only for Kubernetes")
	}
	c.ControlCIDRs = nil
	if c.validNetwork(false) {
		t.Fatal("missing cluster control addresses")
	}
	c.ControlHosts = []string{"192.0.2.10", "2001:db8::10", "192.0.2.10"}
	m := &Manager{config: c}
	if _, err := m.networkPolicy(t.Context(), nil); err == nil {
		t.Fatal("missing Docker bridge")
	}
	p, err := m.networkPolicy(t.Context(), c.WorkspaceCIDRs)
	if err != nil || !coversEndpoint(t.Context(), p, "192.0.2.10:9091") ||
		!coversEndpoint(t.Context(), p, "https://[2001:db8::10]/") {
		t.Fatal("control address resolution failed")
	}
}

func TestPolicyDoesNotOpenOrBlanketBlockPrivateNetworks(t *testing.T) {
	p := scopedPolicy([]string{"10.42.0.0/24", "10.42.0.16/28", "fd00::/64", "10.43.0.1/32"},
		[]netip.Addr{netip.MustParseAddr("10.42.0.1"), netip.MustParseAddr("192.168.1.1")})
	if p.DefaultAction != "allow" || len(p.Egress) != 4 {
		t.Fatal("unexpected overlapping or implicit ranges")
	}
	for _, rule := range p.Egress {
		if rule.Action != "deny" || len(rule.Ports) != 0 {
			t.Fatal("rule would bypass administrator policy")
		}
	}
	for _, endpoint := range []string{"10.42.0.200:44772", "[fd00::12]:18080", "192.168.1.1:22", "10.43.0.1:443"} {
		if !coversEndpoint(t.Context(), p, endpoint) {
			t.Fatalf("unprotected endpoint %s", endpoint)
		}
	}
	for _, endpoint := range []string{"10.43.0.220:80", "[fd00:1::12]:80", "192.168.1.2:443", "172.17.0.1:8080", "203.0.113.1:443"} {
		if coversEndpoint(t.Context(), p, endpoint) {
			t.Fatalf("unexpected restriction %s", endpoint)
		}
	}
	copy := osb.NetworkPolicy{DefaultAction: "allow", Egress: slices.Clone(p.Egress)}
	slices.Reverse(copy.Egress)
	if !matchesPolicy(&copy, p) {
		t.Fatal("reordered deny rules rejected")
	}
	copy.Egress[0].Ports = []int{22}
	if matchesPolicy(&copy, p) {
		t.Fatal("port-only restriction accepted")
	}
	copy.Egress[0] = copy.Egress[1]
	if matchesPolicy(&copy, p) {
		t.Fatal("missing rule hidden by duplicate")
	}
}

func TestPolicyChangePreventsExecution(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	r := workspace.Request{WorkspaceID: randomID(), Tool: "workspace_execute_shell", Command: "test"}
	if res, err := m.Execute(t.Context(), r, nil); err != nil || res.Code != "" {
		t.Fatalf("initial command %v %v", res.Code, err)
	}
	f.mu.Lock()
	commands := f.commands
	f.req.NetworkPolicy.Egress[0].Action = "allow"
	f.mu.Unlock()
	res, err := m.Execute(t.Context(), r, nil)
	if err != nil || res.Code != "workspace_network_policy" || f.commands != commands {
		t.Fatal("executed a task after a policy change")
	}
}

func TestNetworkChangeRetiresOnlyIdleRuntime(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t.TempDir())
	r := workspace.Request{WorkspaceID: randomID(), Tool: "workspace_execute_shell", Command: "test"}
	run := func(want string) {
		t.Helper()
		if res, err := m.Execute(t.Context(), r, nil); err != nil || res.Code != want {
			t.Fatalf("execution returned %s, %v", res.Code, err)
		}
	}
	run("")
	l := m.state.Workspaces[r.WorkspaceID]
	volume := l.Volume
	l.active = 1
	c := workspace.DefaultConfig()
	c.MemoryMiB = 256
	c.Network = &workspace.Network{Mode: "offline", Variables: []workspace.Variable{{Name: "PRESET", Value: "next"}}}
	if err := m.Configure(c); err != nil {
		t.Fatal(err)
	}
	run("workspace_unavailable")
	if f.kills != 0 || f.creates != 1 {
		t.Fatal("interrupted active task")
	}
	l.active = 0
	run("")
	run("")
	if f.creates != 2 || f.kills != 1 || l.Volume != volume || f.req.Env["PRESET"] != "next" {
		t.Fatal("failed to replace container on the retained volume")
	}
}

func TestEquivalentNetworkKeepsContainer(t *testing.T) {
	withNote := func(note string) *workspace.Network {
		return &workspace.Network{Mode: "open", Rules: []workspace.Rule{
			{IP: "192.0.2.5", Protocol: "tcp", Ports: "7890", Note: note},
		}}
	}
	for _, tc := range []struct {
		name          string
		before, after *workspace.Network
	}{
		{"legacy limits edit", nil, &workspace.Network{Mode: "open", Rules: []workspace.Rule{}, Variables: []workspace.Variable{}}},
		{"note edit", withNote("proxy"), withNote("package proxy")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			m := f.manager(t.TempDir())
			c := workspace.DefaultConfig()
			c.MemoryMiB = 256
			c.Network = tc.before
			r := workspace.Request{WorkspaceID: randomID(), Tool: "workspace_execute_shell", Command: "test"}
			run := func() {
				t.Helper()
				if res, err := m.Execute(t.Context(), r, nil); err != nil || res.Code != "" {
					t.Fatalf("execution returned %s, %v", res.Code, err)
				}
			}
			if err := m.Configure(c); err != nil {
				t.Fatal(err)
			}
			run()
			l := m.state.Workspaces[r.WorkspaceID]
			if tc.before == nil {
				c.TotalDiskGiB++
			}
			c.Network = tc.after
			if err := m.Configure(c); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(m.state.Config, c) {
				t.Fatal("settings not updated")
			}
			if err := m.maintain(t.Context(), r.WorkspaceID, l, time.Now()); err != nil {
				t.Fatal(err)
			}
			run()
			if f.kills != 0 || f.creates != 1 {
				t.Fatal("recreated container for unchanged network")
			}
		})
	}
}
