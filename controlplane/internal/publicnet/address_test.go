package publicnet

import (
	"net/netip"
	"testing"
)

func TestAllowedIP(t *testing.T) {
	for _, addr := range []string{"10.0.0.2", "127.0.0.1", "::1", "::ffff:192.168.0.1", "100.64.1.1", "198.18.0.2", "2001:db8::4", "2001:2::d6", "fe80::1", "fd00::1", "192.0.2.3", "2002:c000:0203::1", "224.0.0.1"} {
		if AllowedIP(netip.MustParseAddr(addr)) {
			t.Errorf("private or reserved DNS address accepted: %s", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1", "::ffff:8.8.8.8", "2606:4700:4700::1111"} {
		if !AllowedIP(netip.MustParseAddr(addr)) {
			t.Errorf("public address rejected: %s", addr)
		}
	}
}
