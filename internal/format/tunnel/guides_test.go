package tunnel

import (
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

var wantSnippets = map[string][]string{
	"curl":   {"curl", "curl.token"},
	"wget":   {"wget.env"},
	"python": {"python.env"},
	"go":     {"go.env"},
	"git":    {"git.config"},
	"acme":   {"acme.env"},
}

func tunnelRepo(t *testing.T, hosts ...string) *config.Repo {
	t.Helper()
	r := &config.Repo{Name: "payments", Format: config.FormatTunnel}
	if err := r.SetTunnel(hosts, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

// dataFor is what the instance publishes: the main listener at km.example:8443
// and the tunnel listener on every interface, port 3128.
func dataFor(t *testing.T, tls bool, hosts ...string) guides.Data {
	t.Helper()
	cfg := &config.Config{Listen: ":8443", Tunnel: config.Tunnel{Listen: ":3128"}}
	if tls {
		cfg.TLS = config.TLS{Cert: "c", Key: "k"}
	}
	return guides.DataForConfig("https://km.example:8443", tunnelRepo(t, hosts...), cfg)
}

func render(t *testing.T, env string, d guides.Data) guides.Guide {
	t.Helper()
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			g, err := tpl.Render(d)
			if err != nil {
				t.Fatalf("%s: %v", env, err)
			}
			return g
		}
	}
	t.Fatalf("no guide %s", env)
	return guides.Guide{}
}

func snippets(g guides.Guide) map[string]string {
	m := map[string]string{}
	for _, s := range g.Snippets {
		m[s.ID] = s.Body
	}
	return m
}

func TestTunnelGuidesRender(t *testing.T) {
	if len(Templates()) != len(wantSnippets) {
		t.Fatalf("%d guides", len(Templates()))
	}
	for _, tls := range []bool{true, false} {
		d := dataFor(t, tls, "api.stripe.com")
		for env, ids := range wantSnippets {
			testGuideRender(t, env, ids, tls, render(t, env, d))
		}
	}
}

func testGuideRender(t *testing.T, env string, ids []string, tls bool, g guides.Guide) {
	t.Helper()
	got := snippets(g)
	// wget has no snippet on a tls instance (tunnel spec §19.1).
	if env == "wget" && tls {
		ids = nil
		if len(got) != 0 {
			t.Errorf("wget on tls: snippets %v", got)
		}
	}
	for _, id := range ids {
		body, ok := got[id]
		if !ok {
			t.Errorf("%s: no snippet %s", env, id)
			continue
		}
		// With the token in the URL the host follows the "@"; the scheme
		// is the listener's.
		want := "http://"
		if tls {
			want = "https://"
		}
		if !strings.Contains(body, want) || !strings.Contains(body, "km.example:3128") {
			t.Errorf("%s/%s: no %s in\n%s", env, id, want, body)
		}
	}
	if g.Purpose == "" || len(g.Pitfalls) == 0 {
		t.Errorf("%s: purpose %q, %d pitfalls", env, g.Purpose, len(g.Pitfalls))
	}
	if env == "wget" && tls {
		// Nothing for wget to run against a TLS-only listener (§19.1).
	} else if !strings.Contains(g.Check, "kissmirror tunnel ls") || !strings.Contains(g.Check, "is not in any tunnel repo of this instance") {
		t.Errorf("%s: the check does not prove the tunnel and the 403:\n%s", env, g.Check)
	}
	// §12: the five limits, each on its own line.
	for _, limit := range []string{"carry data out", "hide another destination", "not required to carry TLS", "does not close", "load balancer"} {
		if !anyContains(g.Pitfalls, limit) {
			t.Errorf("%s: no pitfall on %q", env, limit)
		}
	}
	for name, body := range got {
		if strings.Contains(body, "<no value>") || strings.Contains(body, "{{") {
			t.Errorf("%s/%s: a hole in\n%s", env, name, body)
		}
	}
}

func anyContains(l []string, s string) bool {
	for _, x := range l {
		if strings.Contains(x, s) {
			return true
		}
	}
	return false
}

// The snippets the matrix runs verbatim (Plan W task 5). wget's is the
// plain instance's: on a tls instance it has none (tunnel spec §19.1).
func TestTunnelSnippetsAreFixed(t *testing.T) {
	d := dataFor(t, true, "api.stripe.com")
	if body := snippets(render(t, "wget", dataFor(t, false, "api.stripe.com")))["wget.env"]; body != `export https_proxy=http://token:$KISSMIRROR_TOKEN@km.example:3128/` {
		t.Errorf("wget on a plain instance: %q", body)
	}
	for env, want := range map[string]string{
		"curl":   `curl --proxy https://km.example:3128 --proxy-user "token:$KISSMIRROR_TOKEN" https://api.stripe.com/`,
		"python": `export HTTPS_PROXY=https://token:$KISSMIRROR_TOKEN@km.example:3128/`,
		"go":     `export HTTPS_PROXY=https://token:$KISSMIRROR_TOKEN@km.example:3128/`,
		"git":    `git config --global http.https://api.stripe.com/.proxy https://token:$KISSMIRROR_TOKEN@km.example:3128/`,
		"acme":   `export HTTPS_PROXY=https://token:$KISSMIRROR_TOKEN@km.example:3128/`,
	} {
		g := render(t, env, d)
		if body := g.Snippets[0].Body; !strings.Contains(body, want) {
			t.Errorf("%s: %q not in\n%s", env, want, body)
		}
	}
}

// Review Focus 3: a tunnel.listen with no host is no URL; the one the client
// reached the instance by is used, and the port is the tunnel's.
func TestTunnelGuideAnyHostBind(t *testing.T) {
	d := dataFor(t, true, "api.stripe.com")
	for _, id := range []string{"curl", "curl.token"} {
		body := snippets(render(t, "curl", d))[id]
		if strings.Contains(body, "://:3128") || strings.Contains(body, "localhost") || !strings.Contains(body, "https://km.example:3128") {
			t.Errorf("%s: %s", id, body)
		}
	}
}

// Spec §19.1: with tls set the tunnel listener speaks TLS only, which wget
// cannot speak to its proxy: the guide says so, names the clients that can,
// and prints no proxy URL at all.
func TestTunnelWgetOnTLSInstance(t *testing.T) {
	g := render(t, "wget", dataFor(t, true, "api.stripe.com"))
	all := g.Purpose + g.Check + strings.Join(g.Pitfalls, "\n") + strings.Join(func() []string {
		var b []string
		for _, s := range g.Snippets {
			b = append(b, s.Body)
		}
		return b
	}(), "\n")
	if len(g.Snippets) != 0 || strings.Contains(all, "km.example:3128") || strings.Contains(all, "_proxy=") {
		t.Errorf("wget on tls prints a proxy URL:\n%s", all)
	}
	if !strings.Contains(g.Purpose, "cannot reach this instance's tunnel listener") ||
		!strings.Contains(g.Purpose, "curl") || !strings.Contains(g.Purpose, "wget2") {
		t.Errorf("purpose: %q", g.Purpose)
	}
	if strings.Contains(all, "even when this instance has tls set") {
		t.Errorf("the old pitfall is still there:\n%s", all)
	}
}

// On a plain instance the wget guide warns that the token is in clear and
// names the trusted network and clients.
func TestTunnelWgetPlainInstance(t *testing.T) {
	g := render(t, "wget", dataFor(t, false, "api.stripe.com"))
	if !anyContains(g.Pitfalls, "network you trust") || !anyContains(g.Pitfalls, "clients") {
		t.Errorf("the pitfalls do not name the trusted network or clients: %v", g.Pitfalls)
	}
	if anyContains(g.Pitfalls, "tls set") {
		t.Errorf("a plain instance's pitfalls talk of tls: %v", g.Pitfalls)
	}
}

// Guide text shown to users never cites spec sections: they are for the
// templates' comments.
func TestTunnelGuidesCiteNoSpec(t *testing.T) {
	for _, tls := range []bool{true, false} {
		d := dataFor(t, tls, "api.stripe.com")
		for env := range wantSnippets {
			g := render(t, env, d)
			text := g.Purpose + g.Check + strings.Join(g.Pitfalls, "\n")
			for _, s := range g.Snippets {
				text += s.Body
			}
			if strings.Contains(text, "§") || strings.Contains(text, "tunnel spec") {
				t.Errorf("%s (tls %v) cites the spec:\n%s", env, tls, text)
			}
		}
	}
}

// Plain listener: http:// everywhere, and the guides say the token is in clear.
func TestTunnelGuidesPlainListener(t *testing.T) {
	d := dataFor(t, false, "api.stripe.com")
	for env := range wantSnippets {
		g := render(t, env, d)
		if strings.Contains(strings.Join(g.Pitfalls, "\n"), "https://km") {
			t.Errorf("%s: https proxy named", env)
		}
		for id, body := range snippets(g) {
			if strings.Contains(body, "https://km.example") || strings.Contains(body, "https://token") {
				t.Errorf("%s/%s: %s", env, id, body)
			}
		}
		if !anyContains(g.Pitfalls, "plain HTTP") && env != "wget" {
			t.Errorf("%s: no plain-HTTP warning: %v", env, g.Pitfalls)
		}
	}
}

// A wildcard first entry is written with a label, a port other than 443 in
// the target and in git's per-URL key.
func TestTunnelGuidesFirstHost(t *testing.T) {
	d := dataFor(t, true, "*.s3.fr-par.scw.cloud:8443", "api.stripe.com")
	if body := snippets(render(t, "curl", d))["curl"]; !strings.Contains(body, "https://example.s3.fr-par.scw.cloud:8443/") || !strings.Contains(body, "wildcard") {
		t.Errorf("curl:\n%s", body)
	}
	if body := snippets(render(t, "git", d))["git.config"]; !strings.Contains(body, "http.https://example.s3.fr-par.scw.cloud:8443/.proxy ") {
		t.Errorf("git:\n%s", body)
	}
}

func TestTunnelGuideNoListener(t *testing.T) {
	cfg := &config.Config{Listen: ":8443"}
	d := guides.DataForConfig("https://km.example:8443", tunnelRepo(t, "api.stripe.com"), cfg)
	if d.TunnelURL != "" {
		t.Fatalf("TunnelURL %q", d.TunnelURL)
	}
	for _, tpl := range Templates() {
		_, err := tpl.Render(d)
		if err == nil || !strings.Contains(err.Error(), "tunnel.listen is not set: this repo cannot be reached") {
			t.Errorf("%s: %v", tpl.Env(), err)
		}
	}
}

// Review fixes: what real clients print, and the pitfalls that keep a
// working setup from breaking.
func TestTunnelGuidesClientSpecifics(t *testing.T) {
	d := dataFor(t, true, "api.stripe.com")
	w := render(t, "wget", dataFor(t, false, "api.stripe.com"))
	if !strings.Contains(w.Check, "grep -iE 'forbidden|403'") || !strings.Contains(w.Check, "Proxy tunneling failed: Forbidden") {
		t.Errorf("wget check:\n%s", w.Check)
	}
	if !anyContains(w.Pitfalls, `drop "token:$KISSMIRROR_TOKEN@"`) {
		t.Errorf("wget pitfalls: %v", w.Pitfalls)
	}
	p := render(t, "python", d)
	if !anyContains(p.Pitfalls, "urllib3 1.26 or later") || anyContains(p.Pitfalls, "urllib3 2") || !anyContains(p.Pitfalls, "lowercase https_proxy") {
		t.Errorf("python pitfalls: %v", p.Pitfalls)
	}
	if a := render(t, "acme", d); !anyContains(a.Pitfalls, "acme.sh") || !anyContains(a.Pitfalls, "wget") {
		t.Errorf("acme pitfalls: %v", a.Pitfalls)
	}
}
