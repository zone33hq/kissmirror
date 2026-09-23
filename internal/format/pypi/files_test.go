package pypi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

const wheel = "requests-2.32.3-py3-none-any.whl"

// oneFilePage sets an upstream up with a project page and the file it lists.
func oneFilePage(g *rig, upstream, project, filename, body string) {
	u := g.ups[upstream]
	u.page(project, mediaJSON, jsonPageBody(u, project, filename, sum(body)))
	u.file("/packages/"+filename, body)
	u.file("/packages/"+filename+".metadata", "metadata of "+filename)
}

func TestFileIsDownloadedThenServedFromTheStore(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	oneFilePage(g, "main", "requests", wheel, "body of "+wheel)
	path := "/pypi/files/main/requests/" + wheel

	resp, body := g.prime(path, id("main", "files/requests/"+wheel))
	if resp.StatusCode != http.StatusOK || body != "body of "+wheel {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("cache header = %q", got)
	}

	// A hit reads no page: the count of page requests does not move (§8.4.2).
	pages := g.ups["main"].hitsOf("/simple/requests/")
	g.forget()
	resp, body = g.get(path)
	if resp.StatusCode != http.StatusOK || body != "body of "+wheel {
		t.Fatalf("second request: status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("cache header = %q, want hit", got)
	}
	if now := g.ups["main"].hitsOf("/simple/requests/"); now != pages {
		t.Errorf("a hit read the page: %d then %d", pages, now)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Hit {
		t.Errorf("recorded %+v", out)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("Cache-Control = %q: a distribution file never changes", got)
	}
}

func TestFileResolvesThroughThePageOfItsOwnUpstreamOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	oneFilePage(g, "second", "requests", wheel, "from second")
	// The first upstream has the project too, with another file.
	u1 := g.ups["first"]
	u1.page("requests", mediaJSON, jsonPageBody(u1, "requests", "other-1.whl", "aa"))

	resp, body := g.get("/pypi/files/second/requests/" + wheel)
	if resp.StatusCode != http.StatusOK || body != "from second" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if n := u1.hitsOf("/simple/requests/"); n != 0 {
		t.Errorf("the page of another upstream was read %d times", n)
	}
}

func TestFileAbsentFromAFreshPageRevalidatesOnceAndNotAgainWithinTenSeconds(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	oneFilePage(g, "main", "requests", wheel, "body")
	u := g.ups["main"]
	path := "/pypi/simple/requests/"

	// Warm the page up, so that the copy is fresh, and step past the floor:
	// a page checked a moment ago is not asked about at all.
	g.get(path)
	g.settle()
	g.clock.advance(11 * time.Second)
	after := u.hitsOf("/simple/requests/")

	// A name that is not on the fresh page: one revalidation, then 404.
	resp, _ := g.get("/pypi/files/main/requests/absent-1.whl")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 1 {
		t.Fatalf("%d revalidations, want exactly one", got)
	}
	after = u.hitsOf("/simple/requests/")

	// Again, within ten seconds: the upstream is left alone (§8.4 step 3).
	for range 3 {
		resp, _ = g.get("/pypi/files/main/requests/absent-1.whl")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status %d, want 404", resp.StatusCode)
		}
	}
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 0 {
		t.Errorf("%d more upstream requests within the ten-second floor", got)
	}

	// Past the floor, one more revalidation is allowed.
	g.clock.advance(11 * time.Second)
	g.get("/pypi/files/main/requests/absent-1.whl")
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 1 {
		t.Errorf("%d revalidations past the floor, want one", got)
	}
}

func TestFileFromAPinnedNameOnTheWrongUpstreamIsRefused(t *testing.T) {
	g := newRig(t,
		upstreamSpec{name: "public"},
		upstreamSpec{name: "internal", names: []string{"acme-*"}},
	)
	oneFilePage(g, "internal", "acme-tools", "acme-tools-1.0.whl", "internal body")
	// The public upstream serves a file of the same name: a hand-made URL
	// must not be able to pull it (spec §8.4 step 1).
	pu := g.ups["public"]
	pu.page("acme-tools", mediaJSON, jsonPageBody(pu, "acme-tools", "acme-tools-1.0.whl", "aa"))
	pu.file("/packages/acme-tools-1.0.whl", "public body")

	path := "/pypi/files/public/acme-tools/acme-tools-1.0.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if n := pu.hitsOf("/simple/acme-tools/"); n != 0 {
		t.Errorf("the wrong upstream was asked %d times", n)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
	// The right upstream serves it.
	resp, body := g.get("/pypi/files/internal/acme-tools/acme-tools-1.0.whl")
	if resp.StatusCode != http.StatusOK || body != "internal body" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestFileOfAnUnknownUpstreamIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/files/nowhere/requests/" + wheel
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestFileOnTheDenyListIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked*"}
	oneFilePage(g, "main", "blocked-tool", "blocked-tool-1.whl", "body")
	path := "/pypi/files/main/blocked-tool/blocked-tool-1.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestMetadataURLAndHashComeFromCoreMetadata(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	oneFilePage(g, "main", "requests", wheel, "body of "+wheel)
	path := "/pypi/files/main/requests/" + wheel + ".metadata"

	resp, body := g.prime(path, id("main", "files/requests/"+wheel+".metadata"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if body != "metadata of "+wheel {
		t.Errorf("body = %q", body)
	}
	// The hash of the page's core-metadata attribute was checked: a body that
	// did not match would never have been stored.
	if !g.held(id("main", "files/requests/"+wheel+".metadata")) {
		t.Error("the metadata document was not cached")
	}
}

func TestMetadataThatTheUpstreamDoesNotAdvertiseIs404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, `{"meta":{"api-version":"1.0"},"name":"requests","files":[
      {"filename":"`+wheel+`","url":"`+u.URL+`/packages/`+wheel+`","hashes":{}}]}`)
	u.file("/packages/"+wheel+".metadata", "should never be fetched")

	resp, _ := g.get("/pypi/files/main/requests/" + wheel + ".metadata")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	if n := u.hitsOf("/packages/" + wheel + ".metadata"); n != 0 {
		t.Errorf("an unadvertised metadata document was fetched %d times", n)
	}
}

func TestAHashMismatchNeverCaches(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	// The page promises one hash and the upstream serves other bytes.
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", wheel, sum("what the page promises")))
	u.file("/packages/"+wheel, "something else entirely")

	// The transfer is cut rather than finished with bytes nobody vouched for.
	_, _, _ = g.do(http.MethodGet, "/pypi/files/main/requests/"+wheel)
	g.settle()
	if g.held(id("main", "files/requests/"+wheel)) {
		t.Fatal("a body whose hash did not match entered the cache")
	}
	if g.heldCount() > 1 {
		t.Errorf("%d objects held: only the page should be", g.heldCount())
	}
	var warned bool
	for _, ev := range g.events.Recent() {
		warned = warned || strings.Contains(ev.Message, "hash mismatch")
	}
	if !warned {
		t.Error("no event announced the hash mismatch")
	}
}

func TestFileOfANameTheUpstreamDoesNotHaveIs404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/files/main/absent/absent-1.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.NotFound {
		t.Errorf("recorded %+v", out)
	}
}

// A filename the store could never hold is a malformed request (spec §4.3):
// 400, with no result, and no upstream is asked. A 404 would say that the
// upstream was asked and had nothing.
func TestFileWithAnUnusableKeyIs400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	long := strings.Repeat("n", 300) + ".whl"
	path := "/pypi/files/main/requests/" + long
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != "" {
		t.Errorf("recorded %+v, want no result", out)
	}
	if n := g.ups["main"].hitsOf("/simple/requests/"); n != 0 {
		t.Errorf("a key that cannot be stored reached the upstream %d times", n)
	}
}

// The same rule on the page path: a project name that cannot be a key segment
// is a 400 and never reaches an upstream.
func TestPageWithAnUnusableKeyIs400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/simple/" + strings.Repeat("n", 300) + "/"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != "" {
		t.Errorf("recorded %+v, want no result", out)
	}
}

// The .metadata URL is the file URL with the suffix on its path (PEP 658, what
// uv asks for); a query string stays after it.
func TestMetadataURLIsBuiltOnThePath(t *testing.T) {
	for in, want := range map[string]string{
		"https://files.example/p/a-1.0.whl":         "https://files.example/p/a-1.0.whl.metadata",
		"https://files.example/p/a-1.0.whl?sig=abc": "https://files.example/p/a-1.0.whl.metadata?sig=abc",
		"https://files.example/p/a%201.0.whl?x=1":   "https://files.example/p/a%201.0.whl.metadata?x=1",
	} {
		if got := metadataURL(in); got != want {
			t.Errorf("metadataURL(%q) = %q, want %q", in, got, want)
		}
	}
}
