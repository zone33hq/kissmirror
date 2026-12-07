package authapi

import (
	"net/netip"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// Two tunnels open, the younger listed first by the registry: the endpoint
// answers oldest first, and the one by anonymous, which has moved no byte, is
// in the list with no token (tunnel spec §8.4, §9.4).
func TestTunnelsEndpoint(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	busy := &tunnel.Counters{}
	busy.In.Store(1 << 20)
	busy.Out.Store(3 << 19)
	open := []tunnel.Open{
		{ID: 8, Repo: "egress", Host: "acme.test", Port: 443, Addr: netip.MustParseAddrPort("192.0.2.9:443"),
			Actor: "anonymous", Client: netip.MustParseAddr("10.0.0.7"), Since: now.Add(-5 * time.Second), Counters: &tunnel.Counters{}},
		{ID: 3, Repo: "egress", Host: "github.com", Port: 443, Addr: netip.MustParseAddrPort("140.82.121.3:443"),
			Actor: "ci", Token: "t_abc", Client: netip.MustParseAddr("10.0.0.2"), Since: now.Add(-time.Hour - 2*time.Minute), Counters: busy},
	}
	g := newRig(t, func(o *Options) {
		o.Tunnels = func() []tunnel.Open { return open }
		o.Now = func() time.Time { return now }
	})
	var res TunnelsResult
	g.must(g.get(PathTunnels, nil, &res))
	if !res.Listener || len(res.Tunnels) != 2 {
		t.Fatalf("result: %+v", res)
	}
	old, anon := res.Tunnels[0], res.Tunnels[1]
	if old.ID != 3 || old.Actor != "ci" || old.Token != "t_abc" || old.Host != "github.com" || old.Port != 443 ||
		old.Address != "140.82.121.3:443" || old.Client != "10.0.0.2" || old.AgeSeconds != 3720 ||
		old.BytesIn != 1<<20 || old.BytesOut != 3<<19 {
		t.Errorf("oldest: %+v", old)
	}
	if anon.ID != 8 || anon.Actor != "anonymous" || anon.Token != "" || anon.BytesIn != 0 || anon.BytesOut != 0 || anon.AgeSeconds != 5 {
		t.Errorf("anonymous: %+v", anon)
	}
}

// With no tunnel listener the endpoint says so, and lists nothing.
func TestTunnelsEndpointWithoutListener(t *testing.T) {
	g := newRig(t)
	var res TunnelsResult
	g.must(g.get(PathTunnels, nil, &res))
	if res.Listener || len(res.Tunnels) != 0 {
		t.Errorf("result: %+v", res)
	}
}
