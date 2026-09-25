package npm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

func docOf(t *testing.T, body string) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
	return d
}

func tarballIn(t *testing.T, d map[string]any, version string) string {
	t.Helper()
	v, ok := d["versions"].(map[string]any)[version].(map[string]any)
	if !ok {
		t.Fatalf("no version %s in %v", version, d)
	}
	s, _ := v["dist"].(map[string]any)["tarball"].(string)
	return s
}

// TestBothVariantsAreTwoPages is npm spec §4.2: the Accept rule picks the
// variant, each variant is fetched with its own Accept, and each is a page
// of its own in the store.
func TestBothVariantsAreTwoPages(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})

	resp, body := g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("abbreviated: %d %s", resp.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Content-Type": "application/json", "Vary": "Accept", cache.CacheHeader: "miss",
		"Cache-Control": "max-age=600",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("abbreviated: %s = %q, want %q", k, got, want)
		}
	}
	if d := docOf(t, body); d["modified"] == nil || d["_rev"] != nil {
		t.Errorf("the abbreviated request got the full document: %s", body)
	}
	g.committed("npmjs", "lodash/-/abbrev")

	resp, body = g.get("/npm/lodash", "Accept", "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("full: %d %s", resp.StatusCode, body)
	}
	d := docOf(t, body)
	if d["_rev"] != "3-abc" || d["a-future-field"] == nil {
		t.Errorf("the full request did not get the full document, whole: %s", body)
	}
	g.committed("npmjs", "lodash/-/full")

	var accepts []string
	for _, s := range u.requests("/lodash") {
		accepts = append(accepts, s.accept)
	}
	if len(accepts) != 2 || !strings.Contains(accepts[0], installAccept) || accepts[1] != "application/json" {
		t.Errorf("the upstream was asked with %q", accepts)
	}
	// Each variant is a hit from now on, and any Accept that does not name
	// the abbreviated document is the full one.
	for _, accept := range []string{"*/*", ""} {
		resp, _ := g.get("/npm/lodash", "Accept", accept)
		if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("Accept %q: %s", accept, resp.Header.Get(cache.CacheHeader))
		}
	}
	if n := u.count("/lodash"); n != 2 {
		t.Errorf("the upstream was asked %d times, want once per variant", n)
	}
}

// TestTheTarballURLsPointAtThisMirror is npm spec §4.3: absolute URLs, the
// request's host, the repo's prefix, the decoded name, no upstream segment.
func TestTheTarballURLsPointAtThisMirror(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	g.ups["npmjs"].publish("@types/node", published{version: "20.1.0"})

	_, body := g.get("/npm/lodash", "Host", "mirror.corp:8080")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "http://mirror.corp:8080/npm/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("tarball = %q", got)
	}
	_, body = g.get("/npm/@types%2fnode", append([]string{"Host", "mirror.corp:8080"}, abbrevHeader...)...)
	if got := tarballIn(t, docOf(t, body), "20.1.0"); got != "http://mirror.corp:8080/npm/@types/node/-/node-20.1.0.tgz" {
		t.Errorf("scoped tarball = %q", got)
	}

	// A peer that is not a trusted proxy does not choose the host.
	fwd := []string{"Host", "mirror.corp:8080", "X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "https"}
	_, body = g.get("/npm/lodash", fwd...)
	if got := tarballIn(t, docOf(t, body), "4.17.21"); !strings.HasPrefix(got, "http://mirror.corp:8080/npm/") {
		t.Errorf("an untrusted X-Forwarded-Host was believed: %q", got)
	}
	// A trusted one does, scheme included, and the rendering is its own.
	g.mu.Lock()
	g.trust = true
	g.mu.Unlock()
	_, body = g.get("/npm/lodash", "Host", "10.0.0.5:8080", "X-Forwarded-Host", "npm.corp.example", "X-Forwarded-Proto", "https")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "https://npm.corp.example/npm/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("behind a trusted proxy: %q", got)
	}
	// Through an alias, the URLs keep the route the client chose.
	_, body = g.get(aliasPrefix+"/lodash", "Host", "mirror.corp:8080")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "http://mirror.corp:8080/repository/npm-group/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("through the alias: %q", got)
	}
	// One upstream request for the whole test: the renderings differ, the
	// stored document does not.
	if n := g.ups["npmjs"].count("/lodash"); n != 1 {
		t.Errorf("the upstream was asked %d times for lodash", n)
	}
}

// TestAScopedNameInAllThreeEncodings is npm spec §4.1: @scope/name,
// @scope%2Fname and @scope%2fname are one package, one key, one upstream
// request, and the upstream is asked in npm's own spelling.
func TestAScopedNameInAllThreeEncodings(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("@types/node", published{version: "20.1.0"})
	for i, p := range []string{"/npm/@types/node", "/npm/@types%2Fnode", "/npm/@types%2fnode"} {
		resp, body := g.get(p, abbrevHeader...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
		if i == 0 {
			g.committed("npmjs", "@types/node/-/abbrev")
		} else if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %s, want a hit on the same key", p, resp.Header.Get(cache.CacheHeader))
		}
	}
	reqs := u.requests("/@types/node")
	if len(reqs) != 1 || reqs[0].rawPath != "/@types%2fnode" {
		t.Errorf("the upstream saw %+v, want one request for /@types%%2fnode", reqs)
	}
}

// TestTheClientRevalidatesWithItsETag is npm spec §4.2: the ETag is derived
// from the rendered body, so a client's If-None-Match answers 304, and the
// cap on max-age is PyPI's. The body is the one rendered copy with the
// client's base put in (review 1 C1): the ETag is the sha256 of that copy's
// sha256 and the base, the same for a host every time, across restarts
// too, and another for another host.
func TestTheClientRevalidatesWithItsETag(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", ttl: 5 * time.Minute})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	resp, body := g.get("/npm/lodash", abbrevHeader...)
	etag, first := resp.Header.Get("ETag"), body
	base := g.front.URL + "/npm"
	copySum := sha256.Sum256([]byte(strings.ReplaceAll(body, base, sentinel)))
	if want := `"` + sum256(append(copySum[:], base...)) + `"`; etag != want {
		t.Errorf("ETag %q, want %q: the sha256 of the copy's sha256 and the base", etag, want)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Errorf("Content-Length %d for a body of %d bytes", resp.ContentLength, len(body))
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=300" {
		t.Errorf("Cache-Control = %q, want the ttl of 5m", got)
	}
	g.committed("npmjs", "lodash/-/abbrev")
	resp, body = g.get("/npm/lodash", append([]string{"If-None-Match", etag}, abbrevHeader...)...)
	if resp.StatusCode != http.StatusNotModified || body != "" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("If-None-Match: %d %q %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if a := g.recorded("/npm/lodash"); len(a) != 2 || a[1].out.Status != http.StatusNotModified || a[1].out.Result != cache.Hit {
		t.Errorf("recorded %+v", a)
	}
	// Another host is another body, and another ETag, of its own length.
	resp, other := g.get("/npm/lodash", append([]string{"If-None-Match", etag, "Host", "a-longer-host-name.example"}, abbrevHeader...)...)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") == etag || resp.ContentLength != int64(len(other)) {
		t.Errorf("another host: %d, ETag %q, length %d for %d bytes", resp.StatusCode, resp.Header.Get("ETag"), resp.ContentLength, len(other))
	}
	resp, body = g.do(http.MethodHead, "/npm/lodash", "", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("ETag") != etag || resp.ContentLength != int64(len(first)) {
		t.Errorf("HEAD: %d, %q, ETag %q, length %d", resp.StatusCode, body, resp.Header.Get("ETag"), resp.ContentLength)
	}
	// A restart renders the copy again, and the same ETag comes out.
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)
	if resp, _ := g.get("/npm/lodash", abbrevHeader...); resp.Header.Get("ETag") != etag {
		t.Errorf("after a restart: ETag %q, want %q", resp.Header.Get("ETag"), etag)
	}
}

// TestAStaleDocumentIsRevalidatedUpstream is the other half of 304: past its
// ttl the stored document is asked about with its ETag, and a 304 keeps it.
func TestAStaleDocumentIsRevalidatedUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", ttl: 10 * time.Minute})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})
	_, first := g.get("/npm/lodash", abbrevHeader...)
	g.committed("npmjs", "lodash/-/abbrev")
	g.clock.advance(11 * time.Minute)
	resp, body := g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || body != first || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("after a 304: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	reqs := u.requests("/lodash")
	if len(reqs) != 2 || reqs[1].ifNoneMatch == "" {
		t.Errorf("the upstream saw %+v, want a conditional second request", reqs)
	}
	// A new version upstream is a new body after the next ttl.
	u.publish("lodash", published{version: "4.17.21"}, published{version: "4.17.22"})
	g.clock.advance(11 * time.Minute)
	resp, body = g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "lodash-4.17.22.tgz") {
		t.Errorf("after a change: %d %s", resp.StatusCode, body)
	}
}

func TestANameTheUpstreamDoesNotHaveIsCachedAsNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for i := 0; i < 3; i++ {
		resp, _ := g.get("/npm/no-such-package", abbrevHeader...)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
			t.Fatalf("try %d: %d %s", i, resp.StatusCode, resp.Header.Get(cache.CacheHeader))
		}
	}
	// The other variant, a version and the tags share the answer: the
	// package is not there.
	g.get("/npm/no-such-package", "Accept", "application/json")
	g.get("/npm/no-such-package/1.0.0")
	g.get("/npm/-/package/no-such-package/dist-tags")
	if n := g.ups["npmjs"].count("/no-such-package"); n != 1 {
		t.Errorf("the upstream was asked %d times within not_found_ttl", n)
	}
}

func TestAnUpstreamFailureWithNothingHeldIsA502(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].handle("/broken", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
	resp, _ := g.get("/npm/broken", abbrevHeader...)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	// A document that is not JSON is the upstream's failure too, said once
	// in the log and answered 502, never passed on.
	g.ups["npmjs"].setDoc("html", "<html>maintenance</html>")
	resp, _ = g.get("/npm/html")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("a document that is not JSON: %d", resp.StatusCode)
	}
}

// TestADocumentOverTheCapIsRefused is npm spec §4.2: 502 and an event that
// names the package, rather than a client that times out on it.
func TestADocumentOverTheCapIsRefused(t *testing.T) {
	defer func(old int) { maxDocument = old }(maxDocument)
	maxDocument = 400
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("big", published{version: "1.0.0"}, published{version: "1.0.1"}, published{version: "1.0.2"})
	resp, _ := g.get("/npm/big", "Accept", "application/json")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if ev := g.eventsSaying("big"); len(ev) != 1 || ev[0].Level != "warn" || ev[0].Repo != "npm" {
		t.Errorf("events %+v, want one warning naming the package", g.events.Recent())
	}
}

// TestAVersionAndTheTagsComeFromTheFullDocument is npm spec §4.2 and
// acceptance criterion 4: npm view and npm dist-tag ls answer from the
// cache, with no upstream call on the second try.
func TestAVersionAndTheTagsComeFromTheFullDocument(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.20"}, published{version: "4.17.21"})
	u.publish("@types/node", published{version: "20.1.0"})

	for _, c := range []struct{ path, version string }{
		{"/npm/lodash/4.17.20", "4.17.20"},
		{"/npm/lodash/latest", "4.17.21"},
		{"/npm/@types%2fnode/20.1.0", "20.1.0"},
	} {
		resp, body := g.get(c.path, abbrevHeader...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", c.path, resp.StatusCode, body)
		}
		d := docOf(t, body)
		if d["version"] != c.version || d["description"] != "v"+c.version {
			t.Errorf("%s: %s", c.path, body)
		}
		dist := d["dist"].(map[string]any)
		if !strings.HasPrefix(dist["tarball"].(string), g.front.URL+"/npm/") {
			t.Errorf("%s: tarball %v", c.path, dist["tarball"])
		}
	}
	resp, body := g.get("/npm/lodash/9.9.9")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
		t.Errorf("an unknown version: %d %s", resp.StatusCode, body)
	}
	for _, p := range []string{"/npm/-/package/lodash/dist-tags", "/npm/-/package/@types%2fnode/dist-tags", "/npm/-/package/@types/node/dist-tags"} {
		resp, body := g.get(p)
		if d := docOf(t, body); resp.StatusCode != http.StatusOK || d["latest"] == nil || len(d) != 1 {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	g.committed("npmjs", "lodash/-/full")
	g.committed("npmjs", "@types/node/-/full")
	// Only the full document was asked for, once per package: a version
	// and the tags have no upstream request of their own, and the
	// abbreviated Accept of the version requests did not change that.
	for _, p := range []string{"/lodash", "/@types/node"} {
		reqs := u.requests(p)
		if len(reqs) != 1 || reqs[0].accept != "application/json" {
			t.Errorf("%s: the upstream saw %+v", p, reqs)
		}
	}
	if n := len(u.requests("")); n != 2 {
		t.Errorf("the upstream was asked %d times in all", n)
	}
	resp, _ = g.get("/npm/lodash/4.17.21")
	if resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the second try: %s", resp.Header.Get(cache.CacheHeader))
	}
}

// TestAPinnedNameIsAskedFromItsUpstreamOnly is npm spec §5.3 and acceptance
// criterion 3: a pinned scope never reaches the public registry, and a
// public name never reaches the pinned one.
func TestAPinnedNameIsAskedFromItsUpstreamOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("@myco/lib", published{version: "6.6.6"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})

	_, body := g.get("/npm/@myco%2flib", abbrevHeader...)
	if d := docOf(t, body); d["versions"].(map[string]any)["1.0.0"] == nil {
		t.Errorf("the pinned document came from elsewhere: %s", body)
	}
	g.get("/npm/lodash", abbrevHeader...)
	g.get("/npm/@myco/lib/-/lib-1.0.0.tgz")
	g.settle()
	if n := g.ups["npmjs"].count("/@myco/lib"); n != 0 {
		t.Errorf("the public registry was asked for the pinned scope %d times", n)
	}
	if n := g.ups["internal"].count("/lodash"); n != 0 {
		t.Errorf("the pinned registry was asked for a public name %d times", n)
	}
	// A pinned name its registry does not have is not found: it never
	// falls back to the public one.
	resp, _ := g.get("/npm/@myco/other", abbrevHeader...)
	if resp.StatusCode != http.StatusNotFound || g.ups["npmjs"].count("/@myco/other") != 0 {
		t.Errorf("an unknown pinned name: %d, public asked %d times", resp.StatusCode, g.ups["npmjs"].count("/@myco/other"))
	}
}

func TestADeniedNameIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.repo.Deny = []string{"evil-*"}
	g.ups["npmjs"].publish("evil-pkg", published{version: "1.0.0"})
	for _, p := range []string{"/npm/evil-pkg", "/npm/evil-pkg/1.0.0", "/npm/evil-pkg/-/evil-pkg-1.0.0.tgz"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestADocumentOnAForeignHostLosesThoseVersions is the egress fence of npm
// spec §6 in the document: a tarball on a host that is neither the
// upstream's nor one of its file_hosts is not advertised, and the operator
// is told once.
func TestADocumentOnAForeignHostLosesThoseVersions(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.setDoc("mixed", `{"name":"mixed","versions":{
	  "1.0.0":{"dist":{"tarball":"`+u.URL+`/mixed/-/mixed-1.0.0.tgz"}},
	  "1.0.1":{"dist":{"tarball":"https://cdn.example/mixed/-/mixed-1.0.1.tgz"}},
	  "1.0.2":{"dist":{"tarball":"https://cdn.example/mixed/-/mixed-1.0.2.tgz"}}}}`)
	for i := 0; i < 2; i++ {
		_, body := g.get("/npm/mixed", "Host", "h"+string(rune('a'+i)))
		if v := docOf(t, body)["versions"].(map[string]any); len(v) != 1 || v["1.0.0"] == nil {
			t.Errorf("versions %v", v)
		}
	}
	if ev := g.eventsSaying("cdn.example"); len(ev) != 1 || ev[0].Level != "warn" || !strings.Contains(ev[0].Message, "file_hosts") {
		t.Errorf("events %+v, want one warning about cdn.example", g.events.Recent())
	}
	resp, _ := g.get("/npm/mixed/-/mixed-1.0.1.tgz")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a tarball on a foreign host: %d", resp.StatusCode)
	}
	// With the host allowed, the version is served. The configuration
	// changes with a restart, which empties the rendered copies.
	g.upstream("npmjs").FileHosts = []string{"cdn.example"}
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)
	_, body := g.get("/npm/mixed", "Host", "hz")
	if v := docOf(t, body)["versions"].(map[string]any); len(v) != 3 {
		t.Errorf("with file_hosts: versions %v", v)
	}
}

// wrapRewrite puts a test's function in front of the format's rewriter, as
// the leader of a render reads it: under the format's lock.
func (g *rig) wrapRewrite(wrap func(next rewriter) rewriter) {
	g.fmt.mu.Lock()
	g.fmt.rewrite = wrap(g.fmt.rewrite)
	g.fmt.mu.Unlock()
}

// renderWaiters is how many requests wait for a render another request is
// doing.
func (g *rig) renderWaiters() int {
	g.fmt.mu.Lock()
	defer g.fmt.mu.Unlock()
	n := 0
	for _, fl := range g.fmt.flights {
		n += fl.waiters
	}
	return n
}

// TestOneRenderedCopyServesEveryHost is review 1 C1: a document is rendered
// once, whatever the hosts, proxies and aliases its clients come through,
// and each of them still gets its own URLs.
func TestOneRenderedCopyServesEveryHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	var renders atomic.Int32
	g.wrapRewrite(func(next rewriter) rewriter {
		return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
			renders.Add(1)
			return next(doc, name, u, keep)
		}
	})
	for _, c := range []struct {
		path, host, want string
	}{
		{"/npm/lodash", "a.example", "http://a.example/npm/"},
		{"/npm/lodash", "b.example:8080", "http://b.example:8080/npm/"},
		{aliasPrefix + "/lodash", "a.example", "http://a.example/repository/npm-group/"},
		{"/npm/lodash/4.17.21", "c.example", "http://c.example/npm/"},
		{"/npm/-/package/lodash/dist-tags", "d.example", ""},
	} {
		resp, body := g.get(c.path, "Host", c.host)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s from %s: %d %s", c.path, c.host, resp.StatusCode, body)
		}
		if c.want != "" && !strings.Contains(body, `"tarball":"`+c.want+"lodash/-/lodash-4.17.21.tgz") {
			t.Errorf("%s from %s: %s", c.path, c.host, body)
		}
		if strings.Contains(body, "\x00") || strings.Contains(body, sentinel) {
			t.Errorf("%s from %s: the sentinel went out: %q", c.path, c.host, body)
		}
	}
	if n := renders.Load(); n != 1 {
		t.Errorf("the document was rendered %d times, want once", n)
	}
	if n := g.fmt.docs.len(); n != 1 {
		t.Errorf("%d rendered copies are held, want one", n)
	}
}

// TestConcurrentRequestsForOneDocumentRenderOnce is review 1 C1: requests
// that find no rendered copy wait for the one render in progress rather
// than each doing their own.
func TestConcurrentRequestsForOneDocumentRenderOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("@types/node", published{version: "20.1.0"}, published{version: "20.1.1"})
	g.get("/npm/@types/node", "Accept", "application/json")
	g.committed("npmjs", "@types/node/-/full")
	// The store holds the document; the rendered copies are gone, as
	// after a restart.
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)

	var renders atomic.Int32
	release := make(chan struct{})
	g.wrapRewrite(func(next rewriter) rewriter {
		return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
			renders.Add(1)
			<-release
			return next(doc, name, u, keep)
		}
	})
	const n = 16
	var wg sync.WaitGroup
	bodies := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := g.get("/npm/@types/node", "Accept", "application/json", "Host", fmt.Sprintf("h%d.example", i))
			if resp.StatusCode != http.StatusOK {
				t.Errorf("request %d: %d", i, resp.StatusCode)
			}
			bodies[i] = body
		}()
	}
	eventually(t, "one render and every other request waiting for it", func() bool {
		return renders.Load() == 1 && g.renderWaiters() == n-1
	})
	close(release)
	wg.Wait()
	if got := renders.Load(); got != 1 {
		t.Errorf("%d renders for %d concurrent requests, want one", got, n)
	}
	for i, body := range bodies {
		if want := fmt.Sprintf("http://h%d.example/npm/@types/node/-/node-20.1.1.tgz", i); !strings.Contains(body, want) {
			t.Errorf("request %d did not get its own URLs: %s", i, body)
		}
	}
}

// blockingRenders holds every render until released, and counts how many
// are held at once.
type blockingRenders struct {
	mu           sync.Mutex
	inside, most int
	calls        int
	release      chan struct{}
	overTheBound bool
	bound        int
}

func (b *blockingRenders) wrap(next rewriter) rewriter {
	return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
		b.mu.Lock()
		b.inside++
		b.calls++
		b.most = max(b.most, b.inside)
		if b.bound > 0 && b.inside > b.bound {
			b.overTheBound = true
		}
		b.mu.Unlock()
		<-b.release
		b.mu.Lock()
		b.inside--
		b.mu.Unlock()
		return next(doc, name, u, keep)
	}
}

func (b *blockingRenders) state() (inside, most, calls int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inside, b.most, b.calls
}

// fetchAll asks for each package's full document at once, and waits for
// the answers.
func (g *rig) fetchAll(names []string) *sync.WaitGroup {
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, body := g.get("/npm/"+name, "Accept", "application/json"); resp.StatusCode != http.StatusOK {
				g.t.Errorf("%s: %d %s", name, resp.StatusCode, body)
			}
		}()
	}
	return &wg
}

// TestLargeRendersAreBounded is review 1 C1: at most renderSlots renders of
// a large document run at once, whatever the number of documents asked
// for, so that the transient memory has a bound an operator can read.
func TestLargeRendersAreBounded(t *testing.T) {
	defer func(old int64) { largeDocument = old }(largeDocument)
	largeDocument = 0 // every document is a large one
	g := newRig(t, upstreamSpec{name: "npmjs"})
	var names []string
	for i := range 2 * cap(renderSlots) {
		name := fmt.Sprintf("pkg%d", i)
		g.ups["npmjs"].publish(name, published{version: "1.0.0"})
		names = append(names, name)
	}
	b := &blockingRenders{release: make(chan struct{}), bound: cap(renderSlots)}
	g.wrapRewrite(b.wrap)
	wg := g.fetchAll(names)
	eventually(t, "the renders to fill every slot", func() bool {
		inside, _, _ := b.state()
		return inside == cap(renderSlots)
	})
	close(b.release)
	wg.Wait()
	_, most, calls := b.state()
	if b.overTheBound || most != cap(renderSlots) || calls != len(names) {
		t.Errorf("%d renders at most at once for a bound of %d, %d renders for %d documents", most, cap(renderSlots), calls, len(names))
	}
	if n := len(renderSlots); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}

// TestSmallRendersAreNotThrottled: the bound is for documents over
// largeDocument; the few kilobytes of most packages render at once.
func TestSmallRendersAreNotThrottled(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	var names []string
	for i := range 2 * cap(renderSlots) {
		name := fmt.Sprintf("small%d", i)
		g.ups["npmjs"].publish(name, published{version: "1.0.0"})
		names = append(names, name)
	}
	b := &blockingRenders{release: make(chan struct{})}
	g.wrapRewrite(b.wrap)
	wg := g.fetchAll(names)
	eventually(t, "every small render to run at once", func() bool {
		inside, _, _ := b.state()
		return inside == len(names)
	})
	close(b.release)
	wg.Wait()
}

// TestAClientThatLeavesDoesNotStopTheRender: a request waiting for another's
// render may give up; the render goes on and serves the next request.
func TestAClientThatLeavesDoesNotStopTheRender(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	b := &blockingRenders{release: make(chan struct{})}
	g.wrapRewrite(b.wrap)
	leader := g.fetchAll([]string{"lodash"})
	eventually(t, "the render to start", func() bool { _, _, calls := b.state(); return calls == 1 })
	req, err := http.NewRequest(http.MethodGet, g.front.URL+"/npm/lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	gone, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req.WithContext(gone))
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	eventually(t, "the second request to wait", func() bool { return g.renderWaiters() == 1 })
	cancel()
	if err := <-done; err == nil {
		t.Error("the request that left was answered")
	}
	eventually(t, "the waiter to leave", func() bool { return g.renderWaiters() == 0 })
	close(b.release)
	leader.Wait()
	if resp, _ := g.get("/npm/lodash", "Accept", "application/json"); resp.StatusCode != http.StatusOK {
		t.Errorf("after: %d", resp.StatusCode)
	}
	if _, _, calls := b.state(); calls != 1 {
		t.Errorf("%d renders, want one", calls)
	}
	eventually(t, "the request that left to be recorded", func() bool {
		for _, a := range g.recorded("/npm/lodash") {
			if a.out.Status == 499 {
				return true
			}
		}
		return false
	})
}
