package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pypiTinyUpstream generates the tiny profile's warm set and serves it
// through the counting upstream, as the phases do.
func pypiTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writePkgSet(tree, pypiFormat{}, mustPyPIProfile(t, pypiTinyProfile(t, dir)), "pypi-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(pypiFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

// The Accept headers the index sees: pip's own, the mirror's
// (internal/format/pypi, UpstreamAccept), and others.
const (
	pypiPipAccept    = "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html; q=0.1, text/html; q=0.01"
	pypiMirrorAccept = "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.1"
)

// TestThePyPIUpstreamServesPages: the JSON page as it was generated to a
// client that asks for JSON, the HTML form to one that does not, a 301 to
// the slash, a 404 for anything else.
func TestThePyPIUpstreamServesPages(t *testing.T) {
	tr, _, srv, tree := pypiTinyUpstream(t)
	pk := tr.Packages[0]
	page := mustReadFile(t, filepath.Join(tree, pk.Metadata[pypiUpstreamPage].File))
	for _, accept := range []string{pypiPipAccept, pypiMirrorAccept, pypiJSONType, pypiJSONType + ", */*;q=0.5"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", accept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, page) || a.header.Get("Content-Type") != pypiJSONType || a.header.Get("Vary") != "Accept" {
			t.Errorf("Accept %q: %d %s, %d bytes", accept, a.status, a.header.Get("Content-Type"), len(a.body))
		}
	}
	a := npmAsk(t, http.MethodHead, srv.URL+"/simple/"+pk.Name+"/", pypiPipAccept)
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") != "6000" {
		t.Errorf("HEAD: %d, %d bytes, length %q", a.status, len(a.body), a.header.Get("Content-Length"))
	}

	var doc pypiDoc
	if err := json.Unmarshal(page, &doc); err != nil {
		t.Fatal(err)
	}
	anchor := regexp.MustCompile(`<a href="([^"]+)"([^>]*)>([^<]+)</a>`)
	for _, accept := range []string{"", "*/*", "text/html", pypiHTMLv1Type, pypiJSONType + ";q=0.1, text/html"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", accept)
		links := anchor.FindAllStringSubmatch(string(a.body), -1)
		if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/html") || len(links) != len(doc.Files) {
			t.Fatalf("Accept %q: %d %s, %d anchors for %d files", accept, a.status, a.header.Get("Content-Type"), len(links), len(doc.Files))
		}
		for i, l := range links {
			f := doc.Files[i]
			if l[1] != f.URL+"#sha256="+f.Hashes["sha256"] || l[3] != f.Filename ||
				strings.Contains(l[2], "data-core-metadata") != (string(f.CoreMetadata) != "false") {
				t.Errorf("anchor %q for %+v", l[0], f)
			}
		}
	}
	// The chosen wheel's anchor resolves, against the page, to the wheel.
	wheel := pk.Files[0]
	html := string(npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", "").body)
	name := wheel.Path[strings.LastIndex(wheel.Path, "/")+1:]
	m := regexp.MustCompile(`<a href="([^"#]+)#sha256=([0-9a-f]+)" data-requires-python="&gt;=3.9" data-core-metadata="sha256=[0-9a-f]{64}" data-dist-info-metadata="sha256=[0-9a-f]{64}">` +
		regexp.QuoteMeta(name) + `</a>`).FindStringSubmatch(html)
	base, _ := url.Parse(srv.URL + "/simple/" + pk.Name + "/")
	if m == nil {
		t.Fatalf("no anchor for %s in\n%s", name, html)
	}
	if ref, _ := url.Parse(m[1]); base.ResolveReference(ref).Path != wheel.Upstream || "sha256:"+m[2] != wheel.Digest {
		t.Errorf("the wheel's anchor is %s", m[0])
	}

	for path, status := range map[string]int{
		"/simple/" + pk.Name:          http.StatusMovedPermanently,
		"/simple/nothing/":            http.StatusNotFound,
		"/simple/":                    http.StatusNotFound,
		"/simple/" + pk.Name + "/x/":  http.StatusNotFound,
		"/pypi/" + pk.Name + "/json":  http.StatusNotFound,
		"/packages/aa/bb/cc/x.tar.gz": http.StatusNotFound,
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, status)
		}
		if status == http.StatusMovedPermanently && resp.Header.Get("Location") != "/simple/"+pk.Name+"/" {
			t.Errorf("GET %s: Location %q", path, resp.Header.Get("Location"))
		}
	}
}

// TestThePyPIUpstreamServesFiles: the chosen wheel and its .metadata at the
// paths the page gives, with Range and HEAD; a listed file that was never
// generated is a 404; every request counted under its path.
func TestThePyPIUpstreamServesFiles(t *testing.T) {
	tr, up, srv, tree := pypiTinyUpstream(t)
	pk := tr.Packages[1]
	wheel, meta := pk.Files[0], pk.Metadata[pypiCoreMetadata]
	for _, o := range []pkgObject{wheel, meta} {
		body := mustReadFile(t, filepath.Join(tree, o.File))
		if a := npmAsk(t, http.MethodGet, srv.URL+o.Upstream, ""); a.status != http.StatusOK || !bytes.Equal(a.body, body) {
			t.Errorf("GET %s: %d, %d bytes of %d", o.Upstream, a.status, len(a.body), len(body))
		}
	}
	body := mustReadFile(t, filepath.Join(tree, wheel.File))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+wheel.Upstream, nil)
	req.Header.Set("Range", "bytes=10-19")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(part, body[10:20]) {
		t.Errorf("Range: %d, %q", resp.StatusCode, part)
	}
	var doc pypiDoc
	if err := json.Unmarshal(mustReadFile(t, filepath.Join(tree, pk.Metadata[pypiUpstreamPage].File)), &doc); err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(srv.URL + "/simple/" + pk.Name + "/")
	listed, _ := url.Parse(doc.Files[len(doc.Files)-1].URL)
	if a := npmAsk(t, http.MethodGet, base.ResolveReference(listed).String(), ""); a.status != http.StatusNotFound {
		t.Errorf("a file listed and never generated: %d", a.status)
	}
	if a := npmAsk(t, http.MethodPut, srv.URL+wheel.Upstream, ""); a.status != http.StatusMethodNotAllowed || a.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT: %d", a.status)
	}
	counts := up.snapshot()
	if counts["GET "+wheel.Upstream] != 2 || counts["GET "+meta.Upstream] != 1 || counts["PUT "+wheel.Upstream] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

func TestPyPIPrefersJSON(t *testing.T) {
	for accept, want := range map[string]bool{
		"":                                       false,
		"*/*":                                    false,
		"text/html":                              false,
		pypiPipAccept:                            true,
		pypiMirrorAccept:                         true,
		pypiJSONType:                             true,
		pypiJSONType + ";q=0":                    false,
		pypiJSONType + ";q=0.5, text/html;q=0.6": false,
		pypiJSONType + ";q=0.5, text/html;q=0.5": true,
		"application/json":                       false,
	} {
		if got := pypiPrefersJSON(accept); got != want {
			t.Errorf("pypiPrefersJSON(%q) = %v", accept, got)
		}
	}
}
