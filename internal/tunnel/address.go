// Package tunnel is KissMirror's tunnel listener: an HTTP CONNECT endpoint
// that gives an isolated network one way out, to the hosts a tunnel repo
// allows (tunnel spec §5 to §9). This file and dial.go hold the address
// rules and the dialler; the listener, the authorisation and the relay are
// added beside them.
package tunnel

import (
	"fmt"
	"net/netip"
)

var (
	sharedSpace = netip.MustParsePrefix("100.64.0.0/10")
	// The IPv6 prefixes that carry an IPv4 address (spec §18.6): NAT64's
	// well-known and local-use prefixes, the IPv4 address in the last 32
	// bits, and 6to4, in bits 16 to 47. On a host behind NAT64 a name whose
	// AAAA record embeds a private or metadata address would reach it.
	nat64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour      = netip.MustParsePrefix("2002::/16")
	// IPv4-compatible addresses are deprecated and no network routes them
	// as public: refused rather than guessed at. :: and ::1 are in the
	// prefix and keep their own classes.
	ipv4Compatible = netip.MustParsePrefix("::/96")
	// Site-local is deprecated unique local: private, like fc00::/7.
	siteLocal = netip.MustParsePrefix("fec0::/10")
)

// Classify names the class of an address for the rules of spec §7.2: ""
// for a public address, otherwise the class, and whether `allow_private`
// may let it through (private, shared, unique local, site-local). An
// IPv4-mapped IPv6 address is judged as the IPv4 address it carries, so
// ::ffff:127.0.0.1 cannot slip past the loopback rule, and so is a NAT64 or
// 6to4 address (spec §18.6). Multicast is tested before link-local because
// ff02::/16 is both and the stricter, plainer name is multicast.
func Classify(a netip.Addr) (class string, private bool) {
	a = a.Unmap()
	switch {
	case !a.IsValid():
		// A zero Addr matches no other rule; it must not read as public.
		return "invalid", false
	case a.Is6() && !a.IsLoopback() && !a.IsUnspecified():
		if class, private, ok := classify6(a.WithZone("")); ok {
			return class, private
		}
	}
	switch {
	case a.IsLoopback():
		return "loopback", false
	case a.IsUnspecified():
		return "unspecified", false
	case a.IsMulticast():
		return "multicast", false
	case a.IsLinkLocalUnicast(), a.IsLinkLocalMulticast():
		return "link-local", false
	case a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return "broadcast", false
	case sharedSpace.Contains(a):
		return "shared", true
	case a.IsPrivate():
		if a.Is6() {
			return "unique local", true
		}
		return "private", true
	}
	return "", false
}

// classify6 applies the IPv6 rules of spec §18.6 to an address other than
// :: and ::1; ok is false when none applies.
func classify6(a netip.Addr) (class string, private, ok bool) {
	b := a.As16()
	switch {
	case nat64WellKnown.Contains(a), nat64Local.Contains(a):
		class, private = Classify(netip.AddrFrom4([4]byte(b[12:16])))
	case sixToFour.Contains(a):
		class, private = Classify(netip.AddrFrom4([4]byte(b[2:6])))
	case ipv4Compatible.Contains(a):
		class, private = "ipv4-compatible", false
	case siteLocal.Contains(a):
		class, private = "site-local", true
	default:
		return "", false, false
	}
	return class, private, true
}

// AddressError is the refusal of spec §7.3: every address the name
// resolves to is in a refused class. Addr is the first one in the
// resolver's order.
type AddressError struct {
	Host  string
	Addr  netip.Addr
	Class string
}

func (e *AddressError) Error() string {
	return fmt.Sprintf("%s resolves to %s, a %s address", e.Host, e.Addr, e.Class)
}
