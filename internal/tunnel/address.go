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

var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// Classify names the class of an address for the rules of spec §7.2: ""
// for a public address, otherwise the class, and whether `allow_private`
// may let it through (private, shared, unique local). An IPv4-mapped IPv6
// address is judged as the IPv4 address it carries, so ::ffff:127.0.0.1
// cannot slip past the loopback rule. Multicast is tested before link-local
// because ff02::/16 is both and the stricter, plainer name is multicast.
func Classify(a netip.Addr) (class string, private bool) {
	a = a.Unmap()
	switch {
	case !a.IsValid():
		// A zero Addr matches no other rule; it must not read as public.
		return "invalid", false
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
