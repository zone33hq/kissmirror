package server

import (
	"net/http"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
)

// What a repo serves is the upstream's bytes under the instance's origin,
// the admin UI's: an HTML or SVG file fetched through a proxy repo must not
// run there (step-1 spec §17). Every answer of every repo carries the hosted
// files' CSP and nosniff: a miss, a hit, a pass-through, a 404, an oci repo
// and a repo listener alike.
func TestRepoAnswersAreContained(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) {
		c.Repos[len(c.Repos)-1].Listen = "127.0.0.1:0"
	}))
	g.serveFile("/page.html", "<script>alert(1)</script>")
	check := func(what string, resp *http.Response) {
		t.Helper()
		if got := resp.Header.Get("Content-Security-Policy"); got != repoCSP {
			t.Errorf("%s: Content-Security-Policy %q, want %q", what, got, repoCSP)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q, want nosniff", what, got)
		}
	}
	resp, _ := g.get("/tools/page.html", "Range", "bytes=0-3")
	check("pass-through", resp)
	resp, _ = g.get("/tools/page.html")
	check("miss", resp)
	g.prime("/tools/page.html", "page.html")
	resp, _ = g.get("/tools/page.html")
	if resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Fatalf("second GET: %s %q, want hit", cache.CacheHeader, resp.Header.Get(cache.CacheHeader))
	}
	check("hit", resp)
	resp, _ = g.get("/tools/missing.html")
	check("404", resp)
	resp, _ = g.get("/stubs/x")
	check("format's own answer", resp)
	resp, _ = g.get("/v2/ghcr/owner/app/manifests/v1")
	check("oci repo", resp)
	r, err := http.Get("http://" + g.srv.RepoAddr("ghcr") + "/v2/owner/app/manifests/v1")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	check("repo listener", r)
}
