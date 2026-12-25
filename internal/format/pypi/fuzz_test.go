package pypi

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// fuzzBase is the page URL the two parsers resolve relative links against.
var fuzzBase = &url.URL{Scheme: "https", Host: "pypi.example", Path: "/simple/requests/"}

// fuzzUpstream is what the fuzzed pages are filtered against: a file is kept
// only if its host is one of these two.
var fuzzUpstream = &config.Upstream{Name: "up", URL: "https://pypi.example/simple/", FileHosts: []string{"files.example"}}

var fuzzRepo = &config.Repo{Name: "pypi", Deny: []string{"denied-*"}}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"", "requests", "Zope.Interface", "a__b", "---", "A-.-B", "ä", "\x00", strings.Repeat("-", 100)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got := Normalize(name)
		if again := Normalize(got); again != got {
			t.Fatalf("Normalize(%q) = %q, then %q: not idempotent", name, got, again)
		}
		if !IsNormalized(got) {
			t.Fatalf("Normalize(%q) = %q, which IsNormalized rejects", name, got)
		}
		if IsNormalized(name) != (got == name) {
			t.Fatalf("IsNormalized(%q) = %v but Normalize gives %q", name, IsNormalized(name), got)
		}
		if strings.ContainsAny(got, "._") || strings.Contains(got, "--") {
			t.Fatalf("Normalize(%q) = %q, which is not a PEP 503 name", name, got)
		}
		if len(got) > len(name) {
			t.Fatalf("Normalize(%q) grew to %q", name, got)
		}
	})
}

func FuzzParseJSON(f *testing.F) {
	f.Add(`{"meta":{"api-version":"1.1"},"name":"requests","versions":["1"],"tracks":["x"],` +
		`"files":[{"filename":"a-1.whl","url":"https://pypi.example/a-1.whl","hashes":{"sha256":"aa"},"yanked":"why","core-metadata":true,"unknown":{"deep":[1,2]}}]}`)
	f.Add(`{"files":[{"filename":"a","url":"//files.example/a"}]}`)
	// Regression: an entry with no url, or one whose url is only a fragment,
	// resolves to the page itself and must be dropped, never rendered as a
	// link that would download the page as a wheel.
	f.Add(`{"files":[{"filename":"a-1.whl"},{"filename":"b-1.whl","url":""},{"filename":"c-1.whl","url":"#sha256=aa"},{"filename":"d-1.whl","url":"?x=1"}]}`)
	f.Add(`{"files":[]}`)
	f.Add(`{}`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, body string) {
		p, err := ParseJSON([]byte(body), fuzzBase)
		if err != nil {
			return
		}
		checkParsed(t, p)
		Filter(p, fuzzUpstream, fuzzRepo, nil)
		checkFiltered(t, p)
		p.Name = "requests"
		out, err := RenderJSON(p, "up")
		if err != nil {
			t.Fatalf("a page that parsed did not render: %v (%q)", err, body)
		}
		if !json.Valid(out) {
			t.Fatalf("the rendered page is not JSON: %q from %q", out, body)
		}
		// Two renderings of one page must be byte for byte the same, or the
		// ETag of a page would move without its body moving.
		again, err := RenderJSON(p, "up")
		if err != nil || string(again) != string(out) {
			t.Fatalf("rendering is not stable: %v", err)
		}
		checkLinks(t, out)
		checkHTML(t, p)
	})
}

func FuzzParseHTML(f *testing.F) {
	f.Add(`<a href="a-1.whl#sha256=aa" data-requires-python="&gt;=3.8" data-yanked>a-1.whl</a>`)
	f.Add(`<html><head><base href="https://files.example/"></head><body><A HREF='x'>x</A>`)
	f.Add(`<!-- <a href=x>y</a> --><a href=z>z</a>`)
	f.Add(`<a href="&#65;&#x42;&amp;">&quot;</a>`)
	// Regression: an href that names no file of its own — only a fragment,
	// only a query, or the page's own URL — resolves to the page itself.
	f.Add(`<a href="#sha256=aa">a-1.whl</a><a href="?x=1">b-1.whl</a><a href="./">c-1.whl</a>`)
	// Regression: a <base href> moves relative links, not the page, so an
	// anchor can still lead back to the page through it.
	f.Add(`<base href="https://pypi.example/other/"><a href="../simple/requests/">a-1.whl</a><a href="https://PYPI.example/simple/requests/">b-1.whl</a>`)
	f.Add(`<a`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, body string) {
		p, err := ParseHTML([]byte(body), fuzzBase)
		if err != nil {
			return
		}
		checkParsed(t, p)
		Filter(p, fuzzUpstream, fuzzRepo, nil)
		checkFiltered(t, p)
		p.Name = "requests"
		checkHTML(t, p)
		// A page parsed from HTML renders as JSON too, and that JSON is valid.
		out, err := RenderJSON(p, "up")
		if err != nil {
			t.Fatalf("a page that parsed did not render as JSON: %v", err)
		}
		if !json.Valid(out) {
			t.Fatalf("the rendered page is not JSON: %q", out)
		}
	})
}

func FuzzNegotiate(f *testing.F) {
	for _, s := range []string{"", "*/*", "text/html", mediaJSON, mediaHTMLv1,
		mediaJSON + ";q=0.9, text/html;q=0.1", "application/*;q=x", ";;;", ",,,", "a/b;q=0.5;c=d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, accept string) {
		got, ok := Negotiate(accept)
		if again, okAgain := Negotiate(accept); again != got || okAgain != ok {
			t.Fatalf("Negotiate(%q) is not deterministic", accept)
		}
		if !ok {
			// A refusal is a 406: the output is not used, but it must still be
			// a value the rest of the package understands.
			if got != OutputHTML {
				t.Fatalf("Negotiate(%q) refused with output %v", accept, got)
			}
			return
		}
		if ct := got.ContentType(); ct == "" {
			t.Fatalf("Negotiate(%q) = %v, whose content type is empty", accept, got)
		}
		if got != OutputHTML && got != OutputHTMLv1 && got != OutputJSON {
			t.Fatalf("Negotiate(%q) = %v, which is not an output", accept, got)
		}
		// An empty header, or one that only says */*, always gives HTML: that
		// is what every installer written before PEP 691 expects.
		if strings.TrimSpace(accept) == "" && got != OutputHTML {
			t.Fatalf("an empty Accept gave %v", got)
		}
	})
}

// checkParsed holds for every page either parser returns.
func checkParsed(t *testing.T, p *Page) {
	t.Helper()
	if p == nil {
		t.Fatal("a parser returned no page and no error")
	}
	for _, f := range p.Files {
		if f.Filename == "" {
			t.Fatalf("a file with no name: %+v", f)
		}
		u, err := url.Parse(f.URL)
		if err != nil {
			t.Fatalf("a file URL that does not parse: %q", f.URL)
		}
		if !u.IsAbs() {
			t.Fatalf("a file URL that was not resolved against the page: %q", f.URL)
		}
		// An entry that resolves to the page itself would be downloaded as a
		// distribution file on the first miss.
		if strings.EqualFold(u.Host, fuzzBase.Host) && u.Path == fuzzBase.Path {
			t.Fatalf("a file entry points at the page itself: %q", f.URL)
		}
	}
}

// checkFiltered holds for every page that went through Filter: nothing is
// left that KissMirror would refuse to fetch or could not store.
func checkFiltered(t *testing.T, p *Page) {
	t.Helper()
	for _, f := range p.Files {
		if store.ValidateKey(f.Filename) != nil || strings.Contains(f.Filename, "/") {
			t.Fatalf("a file whose name cannot be a key segment survived: %q", f.Filename)
		}
		u, err := url.Parse(f.URL)
		if err != nil {
			t.Fatalf("a URL that does not parse survived: %q", f.URL)
		}
		host := strings.ToLower(u.Host)
		if host != "pypi.example" && host != "files.example" {
			t.Fatalf("a file on %q survived the filter", u.Host)
		}
		if strings.HasPrefix(f.Filename, "denied-") {
			t.Fatalf("a denied file survived: %q", f.Filename)
		}
	}
}

// checkHTML renders the page as HTML and checks that what comes out can be
// read back: the links of a rendered page are what every installer follows.
func checkHTML(t *testing.T, p *Page) {
	t.Helper()
	out := RenderHTML(p, "up")
	if string(out) != string(RenderHTML(p, "up")) {
		t.Fatal("rendering HTML is not stable")
	}
	back, err := ParseHTML(out, fuzzBase)
	if err != nil {
		t.Fatalf("a rendered page does not parse: %v", err)
	}
	if len(back.Files) != len(p.Files) {
		t.Fatalf("a rendered page has %d links for %d files", len(back.Files), len(p.Files))
	}
}

// checkLinks makes sure every url in a rendered JSON page is the relative
// link of spec §8.3 and not something an upstream slipped in.
func checkLinks(t *testing.T, out []byte) {
	t.Helper()
	var doc struct {
		Files []struct {
			URL string `json:"url"`
		} `json:"files"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("the rendered page does not read back: %v", err)
	}
	for _, f := range doc.Files {
		if !strings.HasPrefix(f.URL, "../../files/up/requests/") {
			t.Fatalf("a rendered link points elsewhere: %q", f.URL)
		}
	}
}
