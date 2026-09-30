package apk

import (
	"net/http"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/store"
)

// An index is a revalidated object (apk spec §4.2): fresh for the ttl,
// revalidated with the upstream's validators when stale, with a max-age of
// the ttl; and each generation served is noted for the lookups.
func TestIndexRevalidation(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	idx1 := u.publish(t, g1())
	p := indexPath(mainDir)

	resp := g.want(p, http.StatusOK, idx1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	if m := g.meta("up", p); m.Kind != store.KindPage || m.SHA256 != sum(idx1) {
		t.Errorf("stored as %s, %s", m.Kind, m.SHA256)
	}
	g.want(p, http.StatusOK, idx1, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times within the ttl", n)
	}

	// Stale, unchanged: a 304 from the upstream, the copy kept.
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, idx1, cache.Hit)
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the upstream was asked %d times, want a revalidation", n)
	}

	// A lookup reads the generation served: its table is held.
	if got := g.generations("up", mainDir); len(got) != 1 || got[0] != sum(idx1) {
		t.Errorf("generations %v", got)
	}
	// Stale, changed: the new generation is served, and both are
	// candidates: the older one through its table.
	idx2 := u.publish(t, g2())
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, idx2, cache.Miss)
	if got := g.generations("up", mainDir); len(got) != 2 || got[0] != sum(idx2) || got[1] != sum(idx1) {
		t.Errorf("generations %v", got)
	}

	// A client's own copy: a 304, which notes the generation too.
	g.restart()
	resp, _ = g.get(p, "If-None-Match", `"`+sum(idx2)+`"`)
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != "max-age=300" {
		t.Errorf("a conditional request: %d, %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if got := g.generations("up", mainDir); len(got) != 1 || got[0] != sum(idx2) {
		t.Errorf("generations after a 304: %v", got)
	}
}

// Wolfi answers Cache-Control: no-store; the ttl rules all the same (apk
// spec §4.2): the index is stored and served from the store.
func TestIndexNoStoreIgnored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.noStore = true
	d := repoDir{dir: "x86_64", sig: "RSA256", pkgs: []pkg{{name: "wolfi-baselayout", version: "20230201-r18", arch: "x86_64", body: "w", unsigned: true}}}
	idx := u.publish(t, d)
	g.want("x86_64/APKINDEX.tar.gz", http.StatusOK, idx, cache.Miss)
	resp := g.want("x86_64/APKINDEX.tar.gz", http.StatusOK, idx, cache.Hit)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if u.hitsOf("x86_64/APKINDEX.tar.gz") != 1 || !g.held("up", "x86_64/APKINDEX.tar.gz") {
		t.Error("the index was not kept")
	}
}

// While the upstream is down, the held index is served stale, and so are
// the package files the store holds (apk spec §4.2, §4.4).
func TestUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	idx := u.publish(t, g1())
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	g.want(indexPath(mainDir), http.StatusOK, idx, cache.Stale)
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Hit)

	// Nothing held: a 502, which carries no max-age for a cache in front.
	resp, _ := g.get("v3.24/community/x86_64/APKINDEX.tar.gz")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("an index never held, upstream down: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	u.setDown(false)
	resp, _ = g.get("v3.24/community/x86_64/APKINDEX.tar.gz")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("an index the upstream does not have: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

// The max-age of an index is the shortest ttl of the upstreams that may
// answer for it, capped at an hour.
func TestIndexMaxAge(t *testing.T) {
	for _, c := range []struct {
		ttl  time.Duration
		want string
	}{{time.Minute, "max-age=60"}, {24 * time.Hour, "max-age=3600"}} {
		g := newRig(t, rigOptions{ttl: c.ttl})
		g.up().publish(t, g1())
		if cc := g.want(indexPath(mainDir), http.StatusOK, "", cache.Miss).Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("ttl %v: %q, want %q", c.ttl, cc, c.want)
		}
	}
}
