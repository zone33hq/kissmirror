package adminui

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// openTunnels is the registry's answer in the page tests: one tunnel with a
// token, and one by anonymous that has moved no byte.
func openTunnels() []tunnel.Open {
	busy := &tunnel.Counters{}
	busy.In.Store(1 << 20)
	busy.Out.Store(3 << 19)
	return []tunnel.Open{
		{ID: 3, Repo: "egress", Host: "github.com", Port: 443, Addr: netip.MustParseAddrPort("140.82.121.3:443"),
			Actor: "ci", Token: "t_abc", Client: netip.MustParseAddr("10.0.0.2"), Since: testTime.Add(-time.Hour - 2*time.Minute), Counters: busy},
		{ID: 8, Repo: "egress", Host: "acme.test", Port: 443, Addr: netip.MustParseAddrPort("192.0.2.9:443"),
			Actor: "anonymous", Client: netip.MustParseAddr("10.0.0.7"), Since: testTime.Add(-5 * time.Second), Counters: &tunnel.Counters{}},
	}
}

func withTunnels(d *Deps) { d.Tunnels = openTunnels }

// An admin sees every open tunnel, an anonymous one included, with its
// repo, host, actor, client, age and bytes; a user who is not an admin gets
// the page's usual 403, and without a tunnel listener the page does not exist
// and is not linked (tunnel spec §9.4).
func TestAdminUITunnelsPage(t *testing.T) {
	g := newRig(t, withTunnels)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	reader := g.user("rita", "readers")
	s, _ := g.signIn()
	body := wantPage(t, g.get(pathTunnels, s), http.StatusOK)
	for _, want := range []string{"github.com:443", "ci", "t_abc", "10.0.0.2", "1h2m", "1.0 MiB", "1.5 MiB",
		"acme.test:443", "anonymous", "10.0.0.7", "5s", "0 B", `href="` + pathTunnels + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page has no %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "github.com") > strings.Index(body, "acme.test") {
		t.Error("the tunnels are not oldest first")
	}

	rs, _ := g.signInAs("rita", reader)
	nav := wantPage(t, g.get(pathAccount, rs), http.StatusOK)
	if strings.Contains(nav, `href="`+pathTunnels+`"`) {
		t.Error("a non-admin sees the link")
	}
	wantPage(t, g.get(pathTunnels, rs), http.StatusForbidden)

	g = newRig(t)
	s, _ = g.signIn()
	if nav := wantPage(t, g.get(pathAccount, s), http.StatusOK); strings.Contains(nav, `href="`+pathTunnels+`"`) {
		t.Error("the link shows with no tunnel listener")
	}
	wantPage(t, g.get(pathTunnels, s), http.StatusNotFound)
}

func TestAdminUITunnelsPageEmpty(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Tunnels = func() []tunnel.Open { return nil } })
	s, _ := g.signIn()
	if body := wantPage(t, g.get(pathTunnels, s), http.StatusOK); !strings.Contains(body, "No tunnel is open") {
		t.Errorf("empty page:\n%s", body)
	}
}
