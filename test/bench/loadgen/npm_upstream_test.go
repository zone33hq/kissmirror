package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npmTinyUpstream generates the tiny profile's warm set and serves it
// through the counting upstream, as the phases do.
func npmTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writePkgSet(tree, npmFormat{}, mustNPMProfile(t, npmTinyProfile(t, dir)), "npm-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(npmFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

func npmAsk(t *testing.T, method, url, accept string) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{status: resp.StatusCode, header: resp.Header, body: body}
}

// npmClientAccept is what npm itself sends for a packument.
const npmClientAccept = "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*"

// TestTheNPMUpstreamServesPackuments: the abbreviated document to npm's
// Accept, the full one to anything else, each with the address the upstream
// was asked at in every dist.tarball, for the three spellings of a scoped
// name.
func TestTheNPMUpstreamServesPackuments(t *testing.T) {
	tr, _, srv, tree := npmTinyUpstream(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	scoped := tr.Packages[1]
	if scoped.Name != "@bench1-scope/core" {
		t.Fatalf("the second package is %s", scoped.Name)
	}
	want := func(o pkgObject) []byte {
		b, err := os.ReadFile(filepath.Join(tree, o.File))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.ReplaceAll(b, []byte(npmPlaceholder), []byte("http://"+host))
	}
	for _, path := range []string{"/@bench1-scope/core", "/@bench1-scope%2fcore", "/@bench1-scope%2Fcore"} {
		a := npmAsk(t, http.MethodGet, srv.URL+path, npmClientAccept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, want(scoped.Metadata[0])) ||
			a.header.Get("Content-Type") != npmInstallAccept || a.header.Get("Vary") != "Accept" {
			t.Errorf("GET %s with npm's Accept: %d %s, %d bytes", path, a.status, a.header.Get("Content-Type"), len(a.body))
		}
	}
	for _, accept := range []string{"", "application/json", "*/*"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/@bench1-scope%2fcore", accept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, want(scoped.Metadata[1])) || a.header.Get("Content-Type") != "application/json" {
			t.Errorf("GET with Accept %q: %d, %d bytes", accept, a.status, len(a.body))
		}
	}
	a := npmAsk(t, http.MethodGet, srv.URL+"/bench1-left-pad", npmClientAccept)
	var d npmDoc
	if err := json.Unmarshal(a.body, &d); err != nil {
		t.Fatal(err)
	}
	if tb := d.Versions[npmVersion(2)].Dist.Tarball; tb != srv.URL+"/bench1-left-pad/-/bench1-left-pad-1.0.2.tgz" {
		t.Errorf("dist.tarball = %s", tb)
	}
	a = npmAsk(t, http.MethodHead, srv.URL+"/bench1-left-pad", "")
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, %d bytes, length %q", a.status, len(a.body), a.header.Get("Content-Length"))
	}
}

func TestTheNPMUpstreamServesTarballs(t *testing.T) {
	tr, up, srv, tree := npmTinyUpstream(t)
	tb := tr.Packages[1].Files[0]
	body, err := os.ReadFile(filepath.Join(tree, tb.File))
	if err != nil {
		t.Fatal(err)
	}
	a := npmAsk(t, http.MethodGet, srv.URL+"/"+tb.Path, "")
	if a.status != http.StatusOK || !bytes.Equal(a.body, body) {
		t.Errorf("GET %s: %d, %d bytes of %d", tb.Path, a.status, len(a.body), len(body))
	}
	// The mirror asks for a scoped package's tarball as its document names
	// it, with the slash; %2f works too.
	a = npmAsk(t, http.MethodGet, srv.URL+"/"+strings.Replace(tb.Path, "/", "%2f", 1), "")
	if a.status != http.StatusOK || !bytes.Equal(a.body, body) {
		t.Errorf("GET with %%2f: %d", a.status)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/"+tb.Path, nil)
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
	for path, status := range map[string]int{
		"/bench1-left-pad/-/bench1-left-pad-1.0.0.tgz": http.StatusNotFound, // listed, never a file
		"/nothing":                     http.StatusNotFound,
		"/bench1-left-pad/-/other.tgz": http.StatusNotFound,
	} {
		if a := npmAsk(t, http.MethodGet, srv.URL+path, ""); a.status != status || !strings.Contains(string(a.body), `"error"`) {
			t.Errorf("GET %s: %d %s", path, a.status, a.body)
		}
	}
	if a := npmAsk(t, http.MethodPut, srv.URL+"/bench1-left-pad", ""); a.status != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", a.status)
	}
	// Every request is counted under its decoded path, which is how the
	// manifest names an object's Upstream; the counts are not counted.
	counts := up.snapshot()
	if counts["GET /"+tb.Path] != 3 || counts["GET /nothing"] != 1 || counts["PUT /bench1-left-pad"] != 1 {
		t.Errorf("counts = %v", counts)
	}
	a = npmAsk(t, http.MethodGet, srv.URL+countsPath, "")
	var published map[string]int
	if err := json.Unmarshal(a.body, &published); err != nil || published["GET /"+tb.Path] != 3 || published["GET "+countsPath] != 0 {
		t.Errorf("/_seed/counts = %s, %v", a.body, err)
	}
	// Two whole tarballs and ten bytes of a third, and the error documents.
	if up.bytesSent() < int64(2*len(body)+10) {
		t.Errorf("%d bytes sent", up.bytesSent())
	}
}
