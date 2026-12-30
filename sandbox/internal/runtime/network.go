package runtime

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/naluoxi/opscairn/sandbox/internal/egress"
)

// A workload may contact addresses permitted by the administrator's network.
// Protect the whole allocation pool, including peers that do not yet exist.
// Exclude link-local and multicast destinations shared with the node or peers.
var sharedLinks = []string{"169.254.0.0/16", "224.0.0.0/4", "255.255.255.255/32", "fe80::/10", "ff00::/8"}

// Only compare settings that reach the running container. Legacy nodes
// omitted the network block, which has the same effect as an empty open policy.
func sameRuntimeNetwork(a, b *workspace.Network) bool {
	if a == nil {
		a = &workspace.Network{Mode: "open"}
	}
	if b == nil {
		b = &workspace.Network{Mode: "open"}
	}
	return a.Mode == b.Mode && slices.Equal(a.Variables, b.Variables) &&
		slices.EqualFunc(a.Rules, b.Rules, func(x, y workspace.Rule) bool {
			x.Note, y.Note = "", ""
			return x == y
		})
}

func validCIDRs(cidrs []string) bool {
	for _, raw := range cidrs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p.Bits() == 0 || p != p.Masked() || p.Addr().Is4In6() || p.String() != raw {
			return false
		}
	}
	return true
}

func (c Config) validNetwork(docker bool) bool {
	if docker {
		return len(c.WorkspaceCIDRs) == 0
	}
	return len(c.WorkspaceCIDRs) != 0 && len(c.ControlCIDRs) != 0
}

func (m *Manager) networkPolicy(ctx context.Context, pool []string) (*osb.NetworkPolicy, error) {
	if len(pool) == 0 || !validCIDRs(pool) {
		return nil, errPolicy
	}
	// Snapshot local addresses, not their subnets. This includes non-bridge
	// node interfaces, even when the Connector and Server use loopback.
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, errPolicy
	}
	var ips []netip.Addr
	for _, addr := range addrs {
		p, err := netip.ParsePrefix(addr.String())
		if err != nil {
			return nil, errPolicy
		}
		ips = append(ips, p.Addr())
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, host := range m.config.ControlHosts {
		resolved, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(resolved) == 0 {
			return nil, errPolicy
		}
		ips = append(ips, resolved...)
	}
	return scopedPolicy(slices.Concat(sharedLinks, pool, m.config.ControlCIDRs), ips), nil
}

// nftables interval sets reject overlapping elements. Keep the largest
// covering prefix and never infer a wider subnet from adjacent host IPs.
func scopedPolicy(cidrs []string, ips []netip.Addr) *osb.NetworkPolicy {
	prefixes := make([]netip.Prefix, 0, len(cidrs)+len(ips))
	for _, cidr := range cidrs {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsLoopback() && !ip.IsUnspecified() {
			prefixes = append(prefixes, netip.PrefixFrom(ip, ip.BitLen()))
		}
	}
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		if order := a.Addr().Compare(b.Addr()); order != 0 {
			return order
		}
		return a.Bits() - b.Bits()
	})
	policy := &osb.NetworkPolicy{DefaultAction: "allow"}
	var previous netip.Prefix
	for _, p := range prefixes {
		if !previous.Contains(p.Addr()) {
			policy.Egress = append(policy.Egress, osb.NetworkRule{Action: "deny", Target: p.String()})
			previous = p
		}
	}
	return policy
}

func coversEndpoint(ctx context.Context, policy *osb.NetworkPolicy, endpoint string) bool {
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil {
		return false
	}
	// A direct Pod endpoint or a gateway must already be covered by the
	// policy delivered at creation. Reject incomplete address inventories.
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsLoopback() && !slices.ContainsFunc(policy.Egress, func(rule osb.NetworkRule) bool {
			prefix, err := netip.ParsePrefix(rule.Target)
			return err == nil && prefix.Contains(ip)
		}) {
			return false
		}
	}
	return true
}

func matchesPolicy(got, want *osb.NetworkPolicy) bool {
	if got == nil || want == nil || got.DefaultAction != want.DefaultAction ||
		len(got.Egress) != len(want.Egress) || len(got.Egress) == 0 {
		return false
	}
	needed := make(map[string]string, len(want.Egress))
	for _, rule := range want.Egress {
		needed[rule.Target] = rule.Action
	}
	for _, rule := range got.Egress {
		if len(rule.Ports) != 0 || rule.Action == "" || rule.Action != needed[rule.Target] {
			return false
		}
		delete(needed, rule.Target)
	}
	return len(needed) == 0
}

func (m *Manager) verifyPolicy(ctx context.Context, b *box) error {
	want, err := m.networkPolicy(ctx, b.pool)
	if err != nil {
		return errPolicy
	}
	want, _, err = egress.Compile(egress.Request(want, b.network))
	if err != nil {
		return errPolicy
	}
	// DNS filtering alone does not protect direct IP connections.
	status, err := b.GetEgressPolicy(ctx)
	if err != nil || status == nil || status.Status != "ok" || status.EnforcementMode != "dns+nft" ||
		!matchesPolicy(status.Policy, want) {
		return errPolicy
	}
	return nil
}
