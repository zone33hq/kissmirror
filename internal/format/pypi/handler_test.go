package pypi

import (
	"net/http"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
)

func TestFormatIsAFormat(t *testing.T) {
	var _ format.Format = New(format.Deps{})
	if got := New(format.Deps{}).Name(); got != config.FormatPyPI {
		t.Errorf("Name = %q", got)
	}
}

func TestPackageName(t *testing.T) {
	f := New(format.Deps{})
	cases := map[string]string{
		"simple/requests/page":                           "requests",
		"files/requests/requests-2.32.3.whl":             "requests",
		"files/requests/requests-2.32.3.whl.metadata":    "requests",
		"files/zope-interface/zope.interface-5.0.tar.gz": "zope-interface",
		"files/requests":                                 "",
		"simple/requests":                                "",
		"":                                               "",
		"whatever":                                       "",
	}
	for key, want := range cases {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestMethodOtherThanGETOrHEADIs405(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, _, err := g.do(method, "/pypi/simple/requests/")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", method, resp.StatusCode)
		}
		if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s: Allow = %q", method, got)
		}
	}
	// A refused method is counted as a request with no result (spec §6.8).
	for _, a := range g.recorded("/pypi/simple/requests/") {
		if a.out.Result != "" {
			t.Errorf("a 405 was recorded with result %q", a.out.Result)
		}
	}
	if n := len(g.recorded("/pypi/simple/requests/")); n != 3 {
		t.Errorf("%d answers recorded for 3 requests", n)
	}
}

func TestRedirectsToTheCanonicalURL(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	cases := map[string]string{
		"/pypi/simple/requests":       "requests/",    // the trailing slash
		"/pypi/simple/Requests/":      "../requests/", // the normalised name
		"/pypi/simple/zope.interface": "zope-interface/",
		"/pypi/simple/A_b/":           "../a-b/",
		"/pypi/simple":                "simple/",
	}
	for path, want := range cases {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Errorf("%s: status %d, want 301", path, resp.StatusCode)
			continue
		}
		if got := resp.Header.Get("Location"); got != want {
			t.Errorf("%s: Location = %q, want %q", path, got, want)
		}
		// Relative, so that the page works behind any reverse proxy.
		if len(want) > 0 && want[0] == '/' {
			t.Errorf("%s: an absolute redirect leaks the instance's own prefix", path)
		}
		if out := g.recordedOnce(path).out; out.Status != http.StatusMovedPermanently || out.Result != "" {
			t.Errorf("%s: recorded %+v", path, out)
		}
		g.forget()
	}
}

func TestRedirectResolvesToTheCanonicalPath(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("zope-interface", mediaJSON, jsonPageBody(u, "zope-interface", "z-1.whl", "aa"))

	// The client follows the redirect, as a real one does.
	client := &http.Client{}
	resp, err := client.Get(g.front.URL + "/pypi/simple/Zope.Interface")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Request.URL.Path; got != "/pypi/simple/zope-interface/" {
		t.Errorf("the redirect landed on %q", got)
	}
}

func TestUnknownPathsAre404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	for _, path := range []string{
		"/pypi/", "/pypi/other", "/pypi/simple/a/b/", "/pypi/files/", "/pypi/files/main/",
		"/pypi/files/main/requests/", "/pypi/files/main/requests/a/b", "/pypi/files/main/Requests/x.whl",
	} {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestEtagMatches(t *testing.T) {
	cases := []struct {
		header, etag string
		want         bool
	}{
		{`"a"`, `"a"`, true},
		{`"b", "a"`, `"a"`, true},
		{`W/"a"`, `"a"`, true},
		{"*", `"a"`, true},
		{`"b"`, `"a"`, false},
		{"", `"a"`, false},
		// A hosted page's ETag is weak (Plan Q ruling Q21): a client sends
		// it back as it was given, or strong.
		{`W/"g1-html"`, `W/"g1-html"`, true},
		{`"g1-html"`, `W/"g1-html"`, true},
		{`W/"g2-html"`, `W/"g1-html"`, false},
	}
	for _, c := range cases {
		if got := etagMatches(c.header, c.etag); got != c.want {
			t.Errorf("etagMatches(%q, %q) = %v", c.header, c.etag, got)
		}
	}
}

func TestEveryAnswerIsRecordedExactlyOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", wheel, sum("body")))
	u.file("/packages/"+wheel, "body")
	g.lister.set([]string{"requests"}, true)

	paths := []string{
		"/pypi/simple/",
		"/pypi/simple/requests/",
		"/pypi/simple/Requests/",
		"/pypi/simple/absent/",
		"/pypi/files/main/requests/" + wheel,
		"/pypi/files/nowhere/requests/" + wheel,
		"/pypi/nothing-here",
	}
	for _, path := range paths {
		g.forget()
		g.get(path)
		if a := g.recordedOnce(path); a.out.Status == 0 {
			t.Errorf("%s: recorded with no status: %+v", path, a.out)
		}
	}
	// A 406 is counted too, with no result.
	g.forget()
	g.get("/pypi/simple/requests/", "Accept", "application/xml")
	if out := g.recordedOnce("/pypi/simple/requests/").out; out.Status != http.StatusNotAcceptable || out.Result != "" {
		t.Errorf("406 recorded as %+v", out)
	}
}

func TestFailuresCarryTheCacheHeader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	resp, _ := g.get("/pypi/simple/absent/")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.NotFound) {
		t.Errorf("cache header on a 404 = %q", got)
	}
}
