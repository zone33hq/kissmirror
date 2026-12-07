package tunnel_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/zone33hq/kissmirror/test/e2e/fixture/tunnel"
)

// The resolver is what tunnel.resolver names in the e2e instances (tunnel
// spec §4.2, ruling 12): it must answer Go's own resolver over UDP and over
// TCP, which is the client KissMirror resolves tunnel hosts with.
func TestDNSAnswersGoResolver(t *testing.T) {
	origin := netip.MustParseAddr("192.0.2.10")
	d := tunnel.StartDNS(t, map[string][]netip.Addr{
		"origin.tunnel.test":   {origin},
		"loopback.tunnel.test": {netip.MustParseAddr("127.0.0.1")},
		"v6.tunnel.test":       {netip.MustParseAddr("2001:db8::1")},
	})
	for _, network := range []string{"udp", "tcp"} {
		res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, network, d.Addr())
		}}
		for name, want := range map[string][]netip.Addr{
			"origin.tunnel.test":   {origin},
			"loopback.tunnel.test": {netip.MustParseAddr("127.0.0.1")},
			"v6.tunnel.test":       {netip.MustParseAddr("2001:db8::1")},
		} {
			got, err := res.LookupNetIP(context.Background(), "ip", name)
			if err != nil {
				t.Fatalf("%s %s: %v", network, name, err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s %s: %v, want %v", network, name, got, want)
			}
		}
		_, err := res.LookupNetIP(context.Background(), "ip", "unknown.tunnel.test")
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			t.Errorf("%s: an unknown name answered %v, want not found", network, err)
		}
	}
}
