package pypi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

// htmlPageBody is the kind of page a Nexus-like upstream serves: HTML only,
// with relative links.
const htmlPageBody = `<!DOCTYPE html>
<html><head><meta name="pypi:repository-version" content="1.0"></head><body>
<a href="../../packages/requests-2.32.3-py3-none-any.whl#sha256=aa" data-requires-python="&gt;=3.8" data-dist-info-metadata="sha256=bb">requests-2.32.3-py3-none-any.whl</a><br/>
<a href="../../packages/requests-2.31.0.tar.gz#sha256=cc" data-yanked="broken">requests-2.31.0.tar.gz</a><br/>
</body></html>`

func TestPageFromAJSONUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "requests-2.32.3-py3-none-any.whl", "aa"))

	resp, body := g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != mediaJSON {
		t.Errorf("content type = %q", got)
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("Vary = %q", got)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("cache header = %q", got)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	// Unknown fields pass through, only the URL is rewritten (spec §8.3).
	f := doc["files"].([]any)[0].(map[string]any)
	if f["url"] != "../../files/main/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %v", f["url"])
	}
	if f["a-future-field"] == nil || f["provenance"] == nil || f["size"] == nil {
		t.Errorf("a field was dropped: %v", f)
	}
	if doc["versions"] == nil || doc["meta"].(map[string]any)["api-version"] != "1.1" {
		t.Errorf("PEP 700 fields lost: %v", doc)
	}
	// PEP 708 keys are removed: they point away from this mirror.
	if doc["tracks"] != nil || doc["alternate-locations"] != nil {
		t.Errorf("PEP 708 keys survived: %v", doc)
	}
	if out := g.recordedOnce("/pypi/simple/requests/").out; out.Result != cache.Miss || out.Status != 200 {
		t.Errorf("recorded %+v", out)
	}
}

func TestPageFromAnHTMLUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "nexus"})
	g.ups["nexus"].page("requests", "text/html; charset=utf-8", htmlPageBody)

	resp, body := g.get("/pypi/simple/requests/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != htmlCharset {
		t.Errorf("content type = %q", got)
	}
	// Links are relative and point back at this instance.
	if !strings.Contains(body, `href="../../files/nexus/requests/requests-2.32.3-py3-none-any.whl#sha256=aa"`) {
		t.Errorf("link not rewritten:\n%s", body)
	}
	if !strings.Contains(body, `data-requires-python="&gt;=3.8"`) || !strings.Contains(body, `data-yanked="broken"`) {
		t.Errorf("attributes lost:\n%s", body)
	}
	// The old spelling is read and both spellings are written.
	if !strings.Contains(body, `data-core-metadata="sha256=bb"`) || !strings.Contains(body, `data-dist-info-metadata="sha256=bb"`) {
		t.Errorf("core metadata:\n%s", body)
	}

	// The same page as JSON declares api-version 1.0.
	resp, body = g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var doc jsonPage
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" || doc.Name != "requests" || len(doc.Files) != 2 {
		t.Fatalf("json from an HTML upstream: %+v", doc)
	}
	if doc.Files[0].URL != "../../files/nexus/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %q", doc.Files[0].URL)
	}
}

func TestPageDropsFilesOfAForeignHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, `{"meta":{"api-version":"1.0"},"name":"requests","files":[
      {"filename":"good-1.whl","url":"`+u.URL+`/p/good-1.whl","hashes":{}},
      {"filename":"evil-1.whl","url":"https://evil.example/p/evil-1.whl","hashes":{}},
      {"filename":"evil-2.whl","url":"https://evil.example/p/evil-2.whl","hashes":{}},
      {"filename":"a/b.whl","url":"`+u.URL+`/p/ab.whl","hashes":{}},
      {"filename":"blocked-1.whl","url":"`+u.URL+`/p/blocked-1.whl","hashes":{}}]}`)
	g.repo.Deny = []string{"blocked-*"}

	_, body := g.get("/pypi/simple/requests/")
	for _, gone := range []string{"evil-1.whl", "evil-2.whl", "a/b.whl", "blocked-1.whl"} {
		if strings.Contains(body, gone) {
			t.Errorf("%s was served:\n%s", gone, body)
		}
	}
	if !strings.Contains(body, "good-1.whl") {
		t.Errorf("the good file was dropped too:\n%s", body)
	}
	// One event per upstream and host, not one per file.
	var events []string
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "evil.example") {
			events = append(events, ev.Message)
		}
	}
	if len(events) != 1 {
		t.Fatalf("%d events for one foreign host: %v", len(events), events)
	}
	// And not one per request either.
	g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	n := 0
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "evil.example") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the same misconfiguration was announced %d times", n)
	}
}

func TestPageNegotiation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	cases := []struct {
		accept, contentType string
	}{
		{"", htmlCharset},
		{"*/*", htmlCharset},
		{"text/html", htmlCharset},
		{mediaHTMLv1, mediaHTMLv1},
		{mediaJSON, mediaJSON},
		{mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, text/html;q=0.01", mediaJSON},
	}
	for _, c := range cases {
		resp, body := g.get("/pypi/simple/requests/", "Accept", c.accept)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Accept %q: status %d: %s", c.accept, resp.StatusCode, body)
		}
		if got := resp.Header.Get("Content-Type"); got != c.contentType {
			t.Errorf("Accept %q: content type %q, want %q", c.accept, got, c.contentType)
		}
		if got := resp.Header.Get("Vary"); got != "Accept" {
			t.Errorf("Accept %q: Vary = %q", c.accept, got)
		}
	}

	// Nothing acceptable is a 406, which still says that the answer varies.
	resp, _ := g.get("/pypi/simple/requests/", "Accept", "application/xml")
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("status %d, want 406", resp.StatusCode)
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("406 Vary = %q", got)
	}
}

func TestPageETagAndConditionalRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	resp, body := g.get("/pypi/simple/requests/")
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=600" {
		t.Errorf("Cache-Control = %q, want the 600 s cap", got)
	}
	resp2, body2 := g.get("/pypi/simple/requests/", "If-None-Match", etag)
	if resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("status %d, want 304", resp2.StatusCode)
	}
	if body2 != "" {
		t.Errorf("a 304 carried a body: %q", body2)
	}
	if resp2.Header.Get("ETag") != etag {
		t.Errorf("the 304 lost the ETag")
	}
	// The JSON representation has its own validator.
	resp3, _ := g.get("/pypi/simple/requests/", "Accept", mediaJSON, "If-None-Match", etag)
	if resp3.StatusCode != http.StatusOK {
		t.Errorf("the JSON page was answered 304 with the HTML validator")
	}
	if len(body) == 0 {
		t.Error("empty page")
	}
}

func TestPageCacheControlFollowsAShortTTL(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: 90 * time.Second}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))
	resp, _ := g.get("/pypi/simple/requests/")
	if got := resp.Header.Get("Cache-Control"); got != "max-age=90" {
		t.Errorf("Cache-Control = %q", got)
	}
}

func TestPageIsRenderedOncePerStoredBody(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	g.get("/pypi/simple/requests/")
	g.settle()
	if n := g.fmt.pages.len(); n != 1 {
		t.Fatalf("%d rendered pages after one request", n)
	}
	// The same body in the other representation is a second entry.
	g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if n := g.fmt.pages.len(); n != 2 {
		t.Fatalf("%d rendered pages for two representations", n)
	}
	// The same request again renders nothing new.
	g.get("/pypi/simple/requests/")
	if n := g.fmt.pages.len(); n != 2 {
		t.Fatalf("%d rendered pages: a hit re-rendered the page", n)
	}

	// A new body upstream is a new key: fetched_at moved.
	g.clock.advance(2 * time.Hour)
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-2.whl", "bb"))
	_, body := g.get("/pypi/simple/requests/")
	if !strings.Contains(body, "r-2.whl") {
		t.Fatalf("the old rendering was served:\n%s", body)
	}
	if n := g.fmt.pages.len(); n != 3 {
		t.Fatalf("%d rendered pages after the body changed", n)
	}
}

func TestPageIsServedFromTheStoreWithoutAskingTheUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	g.get("/pypi/simple/requests/")
	g.settle()
	before := u.hitsOf("/simple/requests/")
	resp, _ := g.get("/pypi/simple/requests/")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("cache header = %q, want hit", got)
	}
	if after := u.hitsOf("/simple/requests/"); after != before {
		t.Errorf("a fresh page was fetched again: %d then %d", before, after)
	}
}

func TestPageErrorsAreAnsweredAndCountedOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked"}

	// 404: the upstream does not have it.
	resp, _ := g.get("/pypi/simple/absent/")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/absent/").out; out.Result != cache.NotFound {
		t.Errorf("recorded %+v", out)
	}
	// 403: the deny list.
	resp, _ = g.get("/pypi/simple/blocked/")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/blocked/").out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestHEADOnAPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	resp, body, err := g.do(http.MethodHead, "/pypi/simple/requests/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") == "" || resp.Header.Get("Content-Length") == "0" {
		t.Errorf("a HEAD must describe the body it does not send: %v", resp.Header)
	}
	if a := g.recordedOnce("/pypi/simple/requests/"); a.method != http.MethodHead || a.out.Result != cache.Miss {
		t.Errorf("recorded %+v", a)
	}
}

// A pypi upstream's url is the root of the simple index, exactly what one
// would give pip as --index-url (spec §5.3): the shipped preset is
// https://pypi.org/simple/, so the page of a project is that URL plus the
// project. Nothing here asks the network: the URL the engine would fetch is
// the one LookupRequest.URL builds.
func TestPageURLIsTheUpstreamURLPlusTheProject(t *testing.T) {
	for _, c := range []struct{ upstream, project, want string }{
		{"https://pypi.org/simple/", "requests", "https://pypi.org/simple/requests/"},
		{"https://nexus.corp/repository/pypi-hosted/simple/", "zope-interface", "https://nexus.corp/repository/pypi-hosted/simple/zope-interface/"},
	} {
		up := &config.Upstream{Name: "u", URL: c.upstream}
		h := &repoHandler{repo: &config.Repo{Name: "pypi", Upstreams: []*config.Upstream{up}}}
		if got := h.pageRequest(c.project, pageKeyFor(c.project)).URL(up); got != c.want {
			t.Errorf("page URL for %s of %s = %s, want %s", c.project, c.upstream, got, c.want)
		}
	}
}

// The store key keeps the "simple/" prefix of spec §4.2 even though the URL
// does not: the two are unrelated spellings.
func TestPageKeyKeepsTheSimplePrefix(t *testing.T) {
	if got := pageKeyFor("requests"); got != "simple/requests/page" {
		t.Errorf("page key = %s", got)
	}
}
