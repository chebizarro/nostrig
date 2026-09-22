package netpolicy

import (
	"net/netip"
	"testing"
)

// TestPublicUnicastRejectsTransitionMechanisms pins the cases that the two
// drifted copies of this rule disagreed about. Teredo (2001::/23) and 6to4
// (2002::/16) sit inside the 2000::/3 global-unicast allocation, so an
// allocation check alone admits them -- and both wrap an embedded IPv4 address
// that can point back at private space.
func TestPublicUnicastRejectsTransitionMechanisms(t *testing.T) {
	for _, raw := range []string{
		"2001::1",             // Teredo
		"2001:0:4136:e378::1", // Teredo, embedded address
		"2002::1",             // 6to4
		"2002:c0a8:0101::1",   // 6to4 wrapping 192.168.1.1
		"3fff::1",             // reserved for documentation
		"64:ff9b:1::1",        // local-use NAT64
		"::",                  // unspecified
		"192.168.1.1",         // private
		"169.254.169.254",     // link-local metadata endpoint
		"100.64.0.1",          // shared address space
		"192.88.99.1",         // deprecated 6to4 relay anycast
	} {
		if PublicUnicast(netip.MustParseAddr(raw)) {
			t.Errorf("PublicUnicast(%s) = true, want false", raw)
		}
	}
}

func TestPublicUnicastAdmitsRoutableAddresses(t *testing.T) {
	for _, raw := range []string{
		"1.1.1.1",
		"93.184.216.34",
		"2606:4700:4700::1111",
	} {
		if !PublicUnicast(netip.MustParseAddr(raw)) {
			t.Errorf("PublicUnicast(%s) = false, want true", raw)
		}
	}
}
