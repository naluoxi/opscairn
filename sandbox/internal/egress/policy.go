// Package egress compiles the same effective policy on the Connector and
// the network sidecar. No settings come from workload environment variables.
package egress

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

// The pinned API forwards networkPolicy to both runtimes but has no extension
// field. Carry the versioned plan in deny-only reserved .invalid names. Stock
// images see default deny and cannot produce the applied policy receipt.
const suffix = ".oc1.invalid"

var encoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
var invalid = errors.New("invalid Workspace egress policy")

func Request(base *osb.NetworkPolicy, n *workspace.Network) *osb.NetworkPolicy {
	plan := workspace.Network{Mode: "open"}
	if n != nil {
		plan.Mode = n.Mode
		for _, r := range n.Rules {
			r.Note = ""
			plan.Rules = append(plan.Rules, r)
		}
	}
	data, _ := json.Marshal(plan)
	wire := &osb.NetworkPolicy{DefaultAction: "deny", Egress: append([]osb.NetworkRule(nil), base.Egress...)}
	for s := encoding.EncodeToString(data); len(s) > 0; {
		size := min(len(s), 56)
		wire.Egress = append(wire.Egress, osb.NetworkRule{Action: "deny", Target: s[:size] + suffix})
		s = s[size:]
	}
	return wire
}

func Compile(wire *osb.NetworkPolicy) (*osb.NetworkPolicy, string, error) {
	if wire == nil || wire.DefaultAction != "deny" || len(wire.Egress) > 1500 {
		return nil, "", invalid
	}
	var encoded strings.Builder
	var protected []netip.Prefix
	for _, rule := range wire.Egress {
		if rule.Action != "deny" || len(rule.Ports) > 0 {
			return nil, "", invalid
		}
		if chunk, ok := strings.CutSuffix(rule.Target, suffix); ok {
			if len(chunk) > 56 {
				return nil, "", invalid
			}
			encoded.WriteString(chunk)
			continue
		}
		p, err := netip.ParsePrefix(rule.Target)
		if err != nil || p != p.Masked() || p.Bits() == 0 || p.Addr().Is4In6() {
			return nil, "", invalid
		}
		protected = append(protected, p)
	}
	data, err := encoding.DecodeString(encoded.String())
	var n workspace.Network
	if err != nil || len(protected) == 0 || json.Unmarshal(data, &n) != nil || !n.Valid() || len(n.Variables) > 0 {
		return nil, "", invalid
	}
	policy := &osb.NetworkPolicy{DefaultAction: "allow"}
	// Install before DNS redirection. Replies to inbound connections (including
	// health checks and execd) remain possible. New outbound traffic never gets
	// an implicit exemption for the DNS resolver's other ports.
	var b strings.Builder
	b.WriteString(`add table inet opscairn
flush table inet opscairn
table inet opscairn {
 chain output {
  type filter hook output priority -110; policy accept;
  ct direction reply accept
  icmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert } accept
`)
	if n.Mode != "open" {
		policy.DefaultAction = "deny"
		b.WriteString("  udp dport 53 drop\n  tcp dport 53 drop\n")
	}
	b.WriteString("  oifname lo accept\n")
	for _, r := range n.Rules {
		addr := netip.MustParseAddr(r.IP)
		fmt.Fprintf(&b, "  %s daddr %s %s dport { %s } accept\n", family(addr), addr, r.Protocol, r.Ports)
	}
	for _, p := range protected {
		// Transfer the whole overlapping prefix to our table: the stock egress
		// checks its address deny set before any port-specific allow rule.
		overlap := false
		for _, r := range n.Rules {
			if p.Contains(netip.MustParseAddr(r.IP)) {
				overlap = true
				break
			}
		}
		if overlap {
			fmt.Fprintf(&b, "  %s daddr %s drop\n", family(p.Addr()), p)
		} else {
			policy.Egress = append(policy.Egress, osb.NetworkRule{Action: "deny", Target: p.String()})
		}
	}
	if n.Mode != "open" {
		b.WriteString("  drop\n")
		// The first chain already enforces default drop, including UDP. Allow
		// only the selected addresses through the second (stock) filter.
		seen := map[string]bool{}
		for _, r := range n.Rules {
			ip := netip.MustParseAddr(r.IP).String()
			if !seen[ip] {
				policy.Egress = append(policy.Egress, osb.NetworkRule{Action: "allow", Target: ip})
				seen[ip] = true
			}
		}
	}
	b.WriteString(" }\n}\n")
	sum := sha256.Sum256([]byte(b.String()))
	policy.Egress = append(policy.Egress, osb.NetworkRule{Action: "deny", Target: encoding.EncodeToString(sum[:]) + ".applied.invalid"})
	return policy, b.String(), nil
}
func family(ip netip.Addr) string {
	if ip.Is4() {
		return "ip"
	}
	return "ip6"
}
