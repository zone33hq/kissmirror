package raw

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/format"
)

// The raw format must satisfy the interface the server builds on.
var _ format.Format = (*Format)(nil)

func TestFormatIdentity(t *testing.T) {
	f := New(format.Deps{})
	if f.Name() != "raw" {
		t.Errorf("name %q", f.Name())
	}
	// A raw repo has no packages: nothing it stores has a name.
	for _, key := range []string{"", "a", "a/b/c.tar.gz"} {
		if got := f.PackageName(key); got != "" {
			t.Errorf("PackageName(%q) = %q, want empty", key, got)
		}
	}
	if len(f.Guides()) == 0 {
		t.Error("the raw format ships guides")
	}
}

func TestDownloadIsCachedOnce(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/v1/tool.tar.gz", "the bytes")

	resp, body := g.get("/tools/dist/v1/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("first answer %q, want miss", got)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-test" {
		t.Errorf("the upstream's content type must be served back, got %q", ct)
	}
	g.counts(1)
	g.awaitCommit("dist/v1/tool.tar.gz")

	resp, body = g.get("/tools/dist/v1/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("second answer %q, want hit", got)
	}
	if n := g.hitsOf("/dist/v1/tool.tar.gz"); n != 1 {
		t.Errorf("the upstream was asked %d times, want 1", n)
	}
}

// The query string is neither part of the key nor forwarded (spec §8.5): two
// URLs that differ only by it name the same object.
func TestQueryStringIsNeitherKeyedNorForwarded(t *testing.T) {
	g := newRig(t)
	g.serveFile("/tool.txt", "x")

	if resp, _ := g.get("/tools/tool.txt?token=secret"); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	g.counts(1)
	g.awaitCommit("tool.txt")
	resp, _ := g.get("/tools/tool.txt?token=other")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("the second answer is %q, want hit: the query is not part of the key", got)
	}
	for _, q := range g.rawQueries() {
		if q != "" {
			t.Errorf("the upstream was sent a query string %q", q)
		}
	}
}

// A path that ends in "/" is a directory listing: proxied every time, never
// cached (spec §8.5).
func TestDirectoryListingIsPassedThrough(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/", "<html>a listing</html>")

	for i := range 2 {
		resp, body := g.get("/tools/dist/")
		if resp.StatusCode != http.StatusOK || body != "<html>a listing</html>" {
			t.Fatalf("round %d: status %d, body %q", i, resp.StatusCode, body)
		}
		if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Passthrough) {
			t.Errorf("round %d: %q, want passthrough", i, got)
		}
	}
	if n := g.hitsOf("/dist/"); n != 2 {
		t.Errorf("a listing must be fetched every time, upstream asked %d times", n)
	}
	// The root of the repo is a listing too.
	g.serveFile("/", "<html>the root</html>")
	if resp, body := g.get("/tools/"); resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) || body != "<html>the root</html>" {
		t.Errorf("the repo root must be passed through: %q, body %q", resp.Header.Get(cache.CacheHeader), body)
	}
}

func TestNotFound(t *testing.T) {
	g := newRig(t)
	resp, _ := g.get("/tools/nowhere.txt")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if c := g.counts(1); c.NotFound != 1 {
		t.Errorf("counts %+v, want one notfound", c)
	}
}

func TestDenyList(t *testing.T) {
	g := newRig(t)
	g.repo.Deny = []string{"secret/*"}
	g.serveFile("/secret/key.txt", "shh")

	resp, _ := g.get("/tools/secret/key.txt")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if n := g.hitsOf("/secret/key.txt"); n != 0 {
		t.Errorf("a denied path must never reach the upstream, asked %d times", n)
	}
	if c := g.counts(1); c.Denied != 1 {
		t.Errorf("counts %+v, want one denied", c)
	}
}

// A path that cannot be a key names nothing this repo can hold, and could
// name something outside the upstream's base URL. Spec §4.3: the request is
// malformed, so it is a 400 with no result — not a 404, which would claim the
// upstream was asked and had nothing. "//" is refused before the pass-through
// branch as well: it is an empty segment, not the upstream's own root.
func TestMalformedPathsAreRefused(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a/b.txt", "x")
	paths := []string{"/tools//b.txt", "/tools/a/../../etc/passwd", "/tools/a/./b.txt", "/tools//", "/tools//a/"}
	for _, path := range paths {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: status %d, want 400", path, resp.StatusCode)
		}
	}
	if n := len(g.rawQueries()); n != 0 {
		t.Errorf("a malformed path must never reach the upstream, %d requests", n)
	}
	// A malformed request is about the request, not about the cache: it moves
	// neither the hit ratio nor the error rate (spec §6.8).
	c := g.counts(int64(len(paths)))
	if c.Hits+c.Misses+c.NotFound+c.Denied+c.Errors+c.Passthrough != 0 {
		t.Errorf("counts %+v, want no result", c)
	}
}

// The upstream URL is derived from the key, so a key with a space in it still
// names one URL.
func TestEscapedPath(t *testing.T) {
	g := newRig(t)
	g.serveFile("/two words.txt", "spaced")
	resp, body := g.get("/tools/two%20words.txt")
	if resp.StatusCode != http.StatusOK || body != "spaced" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// Two client URLs that decode to one key must name one upstream object. The
// URL is therefore derived from the key and never from the request's own
// spelling: otherwise GET /tools/a%2Fb would fill the key "a/b" from the
// upstream's /a%2Fb, and whoever asked first would decide what every later
// client gets for /tools/a/b.
func TestEncodedSlashNamesTheSameObjectAsTheKey(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a/b", "the real a/b")

	if resp, body := g.get("/tools/a%2Fb"); resp.StatusCode != http.StatusOK || body != "the real a/b" {
		t.Fatalf("GET /tools/a%%2Fb: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := g.get("/tools/a/b"); resp.StatusCode != http.StatusOK || body != "the real a/b" {
		t.Fatalf("GET /tools/a/b: status %d, body %q", resp.StatusCode, body)
	}
	// The upstream is asked for /a/b both times: the object whose own name
	// carries an encoded slash is unreachable, which is a documented limit —
	// it could not be a cache key either.
	for _, uri := range g.requestURIs() {
		if uri != "/a/b" {
			t.Errorf("the upstream was asked for %q, want /a/b every time", uri)
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	g := newRig(t)
	resp, _ := g.do(http.MethodPost, "/tools/a.txt")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); allow != "GET, HEAD" {
		t.Errorf("Allow %q", allow)
	}
	// A refused method is a client request with no result (spec §6.8).
	c := g.counts(1)
	if c.ClientRequests != 1 || c.Hits+c.Misses+c.NotFound+c.Denied+c.Errors+c.Passthrough != 0 {
		t.Errorf("counts %+v, want one request and no result", c)
	}
}

// HEAD for an object that is not cached is proxied and caches nothing; the
// first plain GET is what fills the cache (a documented pitfall).
func TestHeadIsPassedThrough(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "body")
	resp, body := g.do(http.MethodHead, "/tools/a.txt")
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Passthrough) {
		t.Errorf("%q, want passthrough", got)
	}
	g.counts(1)
	if _, body := g.get("/tools/a.txt"); body != "body" {
		t.Fatalf("body %q", body)
	}
	g.counts(2)
	g.awaitCommit("a.txt")
	resp, _ = g.do(http.MethodHead, "/tools/a.txt")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("a HEAD for a cached object is a hit, got %q", got)
	}
}

// A repo whose paths are pinned never asks an upstream that pins nothing for
// a pinned path, and never asks a pinning upstream for anything else.
func TestPinsRoutePaths(t *testing.T) {
	g := newRig(t)
	g.repo.Upstreams[0].Names = []string{"internal/*"}
	g.serveFile("/internal/a.txt", "inside")
	if resp, body := g.get("/tools/internal/a.txt"); resp.StatusCode != http.StatusOK || body != "inside" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	g.counts(1)
	g.serveFile("/public/a.txt", "outside")
	if resp, _ := g.get("/tools/public/a.txt"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a path that matches no pin has no candidate: status %d, want 404", resp.StatusCode)
	}
	if n := g.hitsOf("/public/a.txt"); n != 0 {
		t.Errorf("the pinned upstream was asked for an unpinned path %d times", n)
	}
}

func TestExamplePathIsAValidKey(t *testing.T) {
	// The guides tell users to fetch this path, and the client matrix runs
	// them: it must be a path this format can serve.
	if strings.HasPrefix(ExamplePath, "/") || strings.HasSuffix(ExamplePath, "/") {
		t.Fatalf("the example path %q must be a plain key", ExamplePath)
	}
	g := newRig(t)
	g.serveFile("/"+ExamplePath, "archive")
	if resp, body := g.get("/tools/" + ExamplePath); resp.StatusCode != http.StatusOK || body != "archive" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}
