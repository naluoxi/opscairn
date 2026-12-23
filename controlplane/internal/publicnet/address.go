// Package publicnet classifies network addresses used for public web access.
package publicnet

import "net/netip"

var (
	excludedWebPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
	}
	publicIPv6 = netip.MustParsePrefix("2000::/3")
)

// AllowedIP reports whether an address is a candidate for a public connection.
// Callers must also validate the destination and the address actually dialed.
func AllowedIP(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || address.Is6() && !publicIPv6.Contains(address) {
		return false
	}
	for _, rangePrefix := range excludedWebPrefixes {
		if rangePrefix.Contains(address) {
			return false
		}
	}
	return true
}
