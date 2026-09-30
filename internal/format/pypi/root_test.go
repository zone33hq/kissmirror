package pypi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
)

func TestRootListingFromTheIndex(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests", "Zope.Interface", "requests", "flask"}, true)

	resp, body := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != htmlCharset {
		t.Errorf("content type = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=30" {
		t.Errorf("Cache-Control = %q", got)
	}
	// The listing has no result, so it carries no cache header at all: the
	// guides tell users the header reads hit, miss, stale or passthrough, and
	// an empty value says none of those.
	if _, ok := resp.Header[http.CanonicalHeaderKey(cache.CacheHeader)]; ok {
		t.Errorf("%s = %q on an answer with no result", cache.CacheHeader, resp.Header.Get(cache.CacheHeader))
	}
	// Normalised, sorted and without duplicates.
	for _, want := range []string{`<a href="flask/">flask</a>`, `<a href="requests/">requests</a>`, `<a href="zope-interface/">zope-interface</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("listing does not carry %s:\n%s", want, body)
		}
	}
	if strings.Count(body, "requests/") != 1 {
		t.Errorf("a duplicate name was listed twice:\n%s", body)
	}
	if strings.Index(body, "flask") > strings.Index(body, "requests") {
		t.Errorf("the listing is not sorted:\n%s", body)
	}
	// A listing is neither served from the cache nor missed in it: it is
	// recorded with no result, so that it never moves the hit ratio.
	if out := g.recordedOnce("/pypi/simple/").out; out.Result != "" || out.Status != 200 {
		t.Errorf("recorded %+v", out)
	}

	// The same listing as JSON.
	resp, body = g.get("/pypi/simple/", "Accept", mediaJSON)
	if got := resp.Header.Get("Content-Type"); got != mediaJSON {
		t.Errorf("content type = %q", got)
	}
	var doc rootDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" || len(doc.Projects) != 3 || doc.Projects[0].Name != "flask" {
		t.Errorf("listing: %+v", doc)
	}
}

func TestRootListingIsCachedForThirtySeconds(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)

	g.get("/pypi/simple/")
	if n := g.lister.count(); n != 1 {
		t.Fatalf("%d reads of the index for the first listing", n)
	}
	for range 5 {
		g.get("/pypi/simple/")
		g.get("/pypi/simple/", "Accept", mediaJSON)
	}
	if n := g.lister.count(); n != 1 {
		t.Errorf("%d reads of the index within thirty seconds", n)
	}

	g.clock.advance(31 * time.Second)
	g.lister.set([]string{"requests", "flask"}, true)
	_, body := g.get("/pypi/simple/")
	if !strings.Contains(body, "flask") {
		t.Errorf("the listing was not read again after thirty seconds:\n%s", body)
	}
	if n := g.lister.count(); n != 2 {
		t.Errorf("%d reads of the index", n)
	}
}

func TestRootListingWithoutAnIndex(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set(nil, false) // the index is not ready yet

	resp, body := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store while there is no index", got)
	}
	if strings.Contains(body, "<a href") {
		t.Errorf("the listing is not empty:\n%s", body)
	}
	if n := g.lister.count(); n != 0 {
		t.Errorf("an index that is not ready was read %d times", n)
	}
	// And the same for a format built with no index at all.
	g.fmt.deps.Index = nil
	resp, _ = g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d with no index at all", resp.StatusCode)
	}
}

func TestRootListingIsNegotiatedAndConditional(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)

	resp, _ := g.get("/pypi/simple/")
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("the listing has no ETag")
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("Vary = %q", got)
	}
	resp, _ = g.get("/pypi/simple/", "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("status %d, want 304", resp.StatusCode)
	}
	resp, _ = g.get("/pypi/simple/", "Accept", "application/xml")
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Errorf("status %d, want 406", resp.StatusCode)
	}
}

func TestRootListingFailureIsA500(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)
	g.lister.err = errListing

	resp, _ := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/").out; out.Result != cache.Failed {
		t.Errorf("recorded %+v", out)
	}
}

func TestHEADOnTheRootListing(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)
	resp, body, err := g.do(http.MethodHead, "/pypi/simple/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Length") == "" {
		t.Error("a HEAD must describe the body it does not send")
	}
}

// A denied project may still be in the index — cached before the rule was
// added — and listing it would advertise a name whose page answers 403.
func TestListingDropsDeniedNames(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked", "acme-*"}
	g.lister.set([]string{"requests", "blocked", "acme-tools", "urllib3"}, true)

	_, body := g.get("/pypi/simple/")
	for _, name := range []string{"blocked", "acme-tools"} {
		if strings.Contains(body, name) {
			t.Errorf("the listing advertises the denied project %q:\n%s", name, body)
		}
	}
	for _, name := range []string{"requests", "urllib3"} {
		if !strings.Contains(body, name) {
			t.Errorf("the listing lost %q:\n%s", name, body)
		}
	}
	// And in JSON, which is rendered from the same list.
	_, jsonBody := g.get("/pypi/simple/", "Accept", mediaJSON)
	if strings.Contains(jsonBody, "blocked") || strings.Contains(jsonBody, "acme-tools") {
		t.Errorf("the JSON listing advertises a denied project:\n%s", jsonBody)
	}
}
