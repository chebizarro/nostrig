// Package netpolicy holds the outbound-address admission rule shared by every
// path in this repository that fetches a URL supplied by a third party.
//
// It exists because the rule was previously written twice -- once for SAML/OIDC
// metadata fetches and once for webhook delivery -- and the two copies drifted.
// The weaker copy omitted Teredo (2001::/23) and 6to4 (2002::/16), which sit
// *inside* the 2000::/3 global-unicast allocation and so were not caught by the
// allocation check either. One rule, one place.
package netpolicy

import "net/netip"

// publicIPv6Allocation is the range IANA currently allocates global IPv6
// unicast from. Go's IsGlobalUnicast also accepts reserved space outside it.
var publicIPv6Allocation = netip.MustParsePrefix("2000::/3")

// blockedPrefixes are ranges that are routable-looking but must never be the
// target of an outbound fetch: private and shared address space, loopback,
// link-local, benchmarking, documentation, translation and transition
// mechanisms, multicast and reserved space.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// PublicUnicast reports whether address is a globally routable unicast address
// that an outbound fetch may target. It fails closed: anything it cannot place
// in public space is rejected.
func PublicUnicast(address netip.Addr) bool {
	address = address.Unmap()
	if address.Is6() && !publicIPv6Allocation.Contains(address) {
		return false
	}
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() ||
		address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() ||
		address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}
