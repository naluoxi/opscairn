package workspace

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// These values are visible to every workload on the node. Never inherit the
// Connector process environment or let a preset reconfigure execd or its loader.
func ValidEnvironment(env map[string]string) bool {
	if len(env) > 64 {
		return false
	}
	total := 0
	for key, value := range env {
		total += len(key) + len(value)
		if total > 16<<10 || !envName.MatchString(key) || len(value) > 4096 ||
			!utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
		upper := strings.ToUpper(key)
		switch upper {
		case "HOME", "TMPDIR", "PATH", "PWD", "SHELL", "ENV", "BASH_ENV", "BASHOPTS", "SHELLOPTS", "IFS", "GODEBUG", "GOTRACEBACK":
			return false
		}
		for _, prefix := range []string{"EXECD_", "OPENSANDBOX_", "OPSCAIRN_", "LD_", "JUPYTER_"} {
			if strings.HasPrefix(upper, prefix) {
				return false
			}
		}
	}
	return true
}

type Network struct {
	Mode      string     `json:"mode"`
	Rules     []Rule     `json:"rules"`
	Variables []Variable `json:"variables"`
}
type Rule struct {
	IP       string `json:"ip"`
	Protocol string `json:"protocol"`
	Ports    string `json:"ports"`
	Note     string `json:"note,omitempty"`
}
type Variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (n *Network) Valid() bool {
	if n == nil {
		return true
	}
	if n.Mode != "open" && n.Mode != "restricted" && n.Mode != "offline" || len(n.Rules) > 64 || n.Mode == "offline" && len(n.Rules) > 0 || len(n.Variables) > 64 {
		return false
	}
	for _, r := range n.Rules {
		addr, err := netip.ParseAddr(r.IP)
		if err != nil || !addr.IsGlobalUnicast() || addr.Is4() && addr.As4()[0] >= 224 || addr.Is4In6() || addr.Zone() != "" || r.Protocol != "tcp" && r.Protocol != "udp" || len(r.Note) > 256 || strings.ContainsRune(r.Note, 0) || len(r.Ports) > 128 {
			return false
		}
		previous := 0
		for _, item := range strings.Split(r.Ports, ",") {
			a, b, ok := strings.Cut(item, "-")
			if !ok {
				b = a
			}
			lo, e := strconv.Atoi(a)
			hi, f := strconv.Atoi(b)
			if e != nil || f != nil || strconv.Itoa(lo) != a || strconv.Itoa(hi) != b || lo <= previous || hi > 65535 || lo > hi || lo <= 53 && hi >= 53 || lo <= 853 && hi >= 853 {
				return false
			}
			previous = hi
		}
	}
	env := map[string]string{}
	for _, v := range n.Variables {
		env[v.Name] = v.Value
	}
	return len(env) == len(n.Variables) && ValidEnvironment(env)
}
