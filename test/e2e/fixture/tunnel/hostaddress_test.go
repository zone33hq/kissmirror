//go:build e2e

package tunnel_test

import (
	"net"
	"testing"

	"github.com/zone33hq/kissmirror/test/e2e/fixture/tunnel"
)

// The origin's address must be one KissMirror may reach with allow_private
// (tunnel spec §7.2: never loopback nor link-local) and one this host can
// listen on. It binds an address of the LAN, so it runs with the e2e tag
// only, where the suite binds one anyway: plain `make test` opens no port
// a firewall prompt or a sandbox would stop.
func TestHostAddress(t *testing.T) {
	a, err := tunnel.HostAddress()
	if err != nil {
		t.Skipf("no address to test: %v", err)
	}
	if !a.Is4() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		t.Fatalf("HostAddress %s is not a routable IPv4 address", a)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(a.String(), "0"))
	if err != nil {
		t.Fatalf("cannot listen on %s: %v", a, err)
	}
	ln.Close()
}
