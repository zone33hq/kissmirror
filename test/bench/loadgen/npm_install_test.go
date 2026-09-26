package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// npmProxy is an npm pull-through cache in a few dozen lines, the way
// KissMirror's npm format behaves where the bench looks: a packument is
// asked of the upstream once per variant (abbreviated or full, by Accept)
// and served with every upstream URL rewritten to the proxy's own base; a
// tarball is asked once; and a tarball asked for before its packument
// makes the proxy fetch the abbreviated packument first (npm spec §4.3, the
// lockfile install). With rewrite false it serves the upstream's documents
// as they came, the mistake the install must catch.
type npmProxy struct {
	upstream string // http://host:port
	rewrite  bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newNPMProxy(t *testing.T, upstream string, rewrite bool) *httptest.Server {
	t.Helper()
	p := &npmProxy{upstream: upstream, rewrite: rewrite, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

// fetch returns what the proxy holds for key, asking the upstream at path
// with accept the first time; state is miss or hit.
func (p *npmProxy) fetch(key, path, accept string) ([]byte, string, bool) {
	p.mu.Lock()
	fill := p.fills[key]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[key] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, ok := p.held[key]
	p.mu.Unlock()
	if ok {
		return body, "hit", true
	}
	req, _ := http.NewRequest(http.MethodGet, p.upstream+path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", false
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	p.mu.Lock()
	p.held[key] = body
	p.mu.Unlock()
	return body, "miss", true
}

func (p *npmProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/npm/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	escaped := strings.Replace(path, "/", "%2f", 1)
	var body []byte
	var state string
	if name, _, isTarball := strings.Cut(path, "/-/"); isTarball {
		if _, _, ok := p.fetch(name+"/-/abbrev", "/"+strings.Replace(name, "/", "%2f", 1), npmInstallAccept); !ok {
			http.Error(w, "no document", http.StatusBadGateway)
			return
		}
		body, state, ok = p.fetch(path, "/"+path, "")
	} else {
		variant := "full"
		if strings.Contains(r.Header.Get("Accept"), npmInstallAccept) {
			variant = "abbrev"
		}
		body, state, ok = p.fetch(path+"/-/"+variant, "/"+escaped, r.Header.Get("Accept"))
		if ok && p.rewrite {
			body = bytes.ReplaceAll(body, []byte(p.upstream), []byte("http://"+r.Host+"/npm"))
		}
	}
	if !ok {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

func TestNPMIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("npm"); !ok || f.name() != "npm" {
		t.Fatal("npm is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "npm", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  npm:\n    format: npm\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
}

// recorder notes every request a handler answers: the request line's path
// as sent, and the Accept.
type recorder struct {
	h    http.Handler
	mu   sync.Mutex
	seen []string
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec.mu.Lock()
	rec.seen = append(rec.seen, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Accept"))
	rec.mu.Unlock()
	rec.h.ServeHTTP(w, r)
}

// TestAnNPMInstallAsNPMDoesIt: against the upstream itself, whose documents
// point at itself as a mirror's point at the mirror, an install is the
// packument by the escaped name with npm's Accept, then the latest tarball
// at the URL the document gave, each checked.
func TestAnNPMInstallAsNPMDoesIt(t *testing.T) {
	tr, _, _, tree := npmTinyUpstream(t)
	rec := &recorder{h: npmFormat{}.handler(tree, tr)}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true})
	defer c.close()
	for _, p := range tr.Packages {
		fs := npmFormat{}.install(context.Background(), c, &p)
		if err := fetchesErr(fs); err != nil || len(fs) != 2 {
			t.Fatalf("%s: %d fetches, %v", p.Name, len(fs), err)
		}
		if fs[0].Class != classMetadata || fs[0].Path != p.Name || fs[0].N != p.Metadata[0].Size+int64(strings.Count(
			string(mustReadFile(t, filepath.Join(tree, p.Metadata[0].File))), npmPlaceholder))*int64(len(srv.URL)-len(npmPlaceholder)) ||
			fs[1].Class != classFile || fs[1].Path != p.Files[0].Path || fs[1].N != p.Files[0].Size {
			t.Errorf("%s: fetches %+v", p.Name, fs)
		}
	}
	want := "GET /@bench1-scope%2fcore " + npmAccept.Get("Accept")
	if len(rec.seen) != 6 || rec.seen[2] != want || !strings.HasPrefix(rec.seen[3], "GET /@bench1-scope/core/-/core-") {
		t.Errorf("requests %q, want the third %q", rec.seen, want)
	}

	// With a lockfile, the tarball only.
	lc := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true, FilesOnly: true})
	defer lc.close()
	fs := npmFormat{}.install(context.Background(), lc, &tr.Packages[1])
	if fetchesErr(fs) != nil || len(fs) != 1 || fs[0].Class != classFile {
		t.Errorf("lockfile install: %+v", fs)
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAnNPMInstallChecksWhatItIsServed: a mirror that left the upstream's
// tarball URLs in the document, a document that differs by one byte, and a
// tarball of the wrong length each fail the install, and say why.
func TestAnNPMInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := npmTinyUpstream(t)
	p := &tr.Packages[0]
	ask := func(mirror string) error {
		c := newPkgClient(pkgClientOptions{Mirror: mirror, Prefix: "npm", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(npmFormat{}.install(context.Background(), c, p))
	}
	if err := ask(newNPMProxy(t, up.URL, true).URL); err != nil {
		t.Fatalf("through a rewriting proxy: %v", err)
	}
	if err := ask(newNPMProxy(t, up.URL, false).URL); err == nil || !strings.Contains(err.Error(), "put back as the upstream's") {
		t.Errorf("a proxy that did not rewrite: %v", err)
	}
	tamper := func(change func(path string, b []byte) []byte) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequest(http.MethodGet, up.URL+strings.TrimPrefix(r.URL.EscapedPath(), "/npm"), nil)
			req.Header.Set("Accept", r.Header.Get("Accept"))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			b = bytes.ReplaceAll(b, []byte(up.URL), []byte("http://"+r.Host+"/npm"))
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	oneByte := tamper(func(path string, b []byte) []byte {
		if !strings.Contains(path, "/-/") {
			return bytes.Replace(b, []byte(`"name"`), []byte(`"Name"`), 1)
		}
		return b
	})
	if err := ask(oneByte); err == nil || !strings.Contains(err.Error(), "not the tree's") {
		t.Errorf("a document one byte off: %v", err)
	}
	short := tamper(func(path string, b []byte) []byte {
		if strings.Contains(path, "/-/") {
			return b[:len(b)-1]
		}
		return b
	})
	if err := ask(short); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a short tarball: %v", err)
	}
	elsewhere := tamper(func(path string, b []byte) []byte {
		if !strings.Contains(path, "/-/") {
			// The tarballs under another prefix than the client's.
			return bytes.ReplaceAll(b, []byte("/npm/bench1-left-pad/-/"), []byte("/npmx/bench1-left-pad/-/"))
		}
		return b
	})
	if err := ask(elsewhere); err == nil {
		t.Error("a document that points elsewhere was accepted")
	}
}

func TestNPMTarballURL(t *testing.T) {
	body := []byte(`{"versions":{"1.0.0":{"dist":{"tarball":"http://m/npm/a/-/a-1.0.0.tgz"}},` +
		`"1.0.1":{"dist":{"shasum":"x","tarball":"http://m/npm/a/-/a-1.0.1.tgz"}}}}`)
	for file, want := range map[string]string{"a-1.0.1.tgz": "http://m/npm/a/-/a-1.0.1.tgz", "a-1.0.0.tgz": "http://m/npm/a/-/a-1.0.0.tgz", "a-2.tgz": ""} {
		if got, ok := npmTarballURL(body, file); got != want || ok != (want != "") {
			t.Errorf("npmTarballURL(%s) = %q, %v", file, got, ok)
		}
	}
}

// TestNPMPhasesThroughAProxy: seed, a cold storm, a cold storm from a
// lockfile and a warm run of the tiny profile through the npm proxy, which
// behaves as the mirror's npm format does where the phases look: the
// integration test runs the same against the real binary.
func TestNPMPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := npmTinyProfile(t, dir)
	mirror := newNPMProxy(t, "http://"+listen, true)
	common := []string{"--format", "npm", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2"}, common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, extra := range [][]string{nil, {"--lockfile"}} {
		out := filepath.Join(dir, "cold.json")
		var log strings.Builder
		args := append(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out}, common...), extra...)
		if err := coldCmd(args, &log, testLog{t}); err != nil {
			t.Fatalf("cold %v: %v\n%s", extra, err, log.String())
		}
		var r pkgColdResults
		readJSON(t, out, &r)
		// Three packages: each a packument and a tarball the mirror fetched
		// once, whether the clients asked for the packument or not.
		if r.Installs != 12 || r.Failed != 0 || r.Paths != 6 || r.FetchesPerPath["1"] != 6 {
			t.Errorf("cold %v = %+v", extra, r)
		}
	}
	out := filepath.Join(dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "npm", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	if r.Pkg == nil || r.Pkg.Profile != "npm-tiny" || r.Pkg.Packages != 6 || r.Total.Errors != 0 || r.Pkg.Installs == 0 ||
		r.Pkg.RenderCache.Documents != 6 || !r.Pkg.RenderCache.Inside {
		t.Errorf("run = %+v, %+v, errors %v", r, r.Pkg, r.ErrorSamples)
	}
	if u, _ := url.Parse(mirror.URL); !strings.Contains(log.String(), u.Host) {
		t.Errorf("the report does not name the mirror:\n%s", log.String())
	}
}
