package authapi

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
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

// POST /tunnel/check answers tunnel.Explain against the instance's grants
// (tunnel spec §9.4); a target or an --as it cannot answer is a 400, which
// the CLI turns into exit 2.
func TestTunnelCheckEndpoint(t *testing.T) {
	g := newRig(t, func(o *Options) {
		r := &config.Repo{Name: "payments", Format: config.FormatTunnel}
		if err := r.SetTunnel([]string{"api.stripe.com"}, nil); err != nil {
			t.Fatal(err)
		}
		o.Config.Repos = append(o.Config.Repos, r)
	})
	root := authz.Caller{Principal: auth.Root}
	g.must(g.az.CreateGroup(ctx, root, "pay", ""))
	g.must(g.az.Grant(ctx, root, "pay", "payments", auth.Read))
	g.must(g.az.CreateServiceAccount(ctx, root, "billing", "", "", []string{"pay"}))

	var e tunnel.Explanation
	g.must(g.post(PathTunnelCheck, TunnelCheckRequest{Host: "api.stripe.com", As: "billing", From: "192.0.2.1"}, &e))
	if e.Verdict != "allowed" || e.Repo != "payments" || !e.GrantsConsulted || len(e.Candidates) != 1 || e.Candidates[0].Grant != "pay" {
		t.Fatalf("%+v", e)
	}
	for _, bad := range []TunnelCheckRequest{
		{Host: "api.stripe.com", As: "nobody"},
		{Host: "*.stripe.com"},
		{Host: "api.stripe.com", From: "not-an-address"},
	} {
		err := g.post(PathTunnelCheck, bad, nil)
		if httpStatus(err) != http.StatusBadRequest {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	err := g.post(PathTunnelCheck, TunnelCheckRequest{Host: "api.stripe.com", As: "nobody"}, nil)
	if err == nil || !strings.Contains(err.Error(), `no user or service account named "nobody"`) {
		t.Errorf("%v", err)
	}
	if err := g.get(PathTunnelCheck, nil, nil); httpStatus(err) != http.StatusMethodNotAllowed {
		t.Errorf("GET: %v", err)
	}
}
