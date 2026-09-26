package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// pypiProxy is a pypi pull-through cache in a few dozen lines, the way
// KissMirror's pypi format behaves where the bench looks: a project page is
// asked of the upstream once, with the mirror's Accept, and served as the
// mirror renders it (pypiRenderAsMirror); a file or its .metadata is asked
// once, at the URL the held page gives, and a file asked for before its page
// makes the proxy fetch the page first (pypi spec §8.4). With rewrite false
// it serves the upstream's page as it came, the mistake the install must
// catch.
type pypiProxy struct {
	upstream string // http://host:port; the index is at /simple/
	rewrite  bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newPyPIProxy(t *testing.T, upstream string, rewrite bool) *httptest.Server {
	t.Helper()
	p := &pypiProxy{upstream: upstream, rewrite: rewrite, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

// fetch returns what the proxy holds for key, asking the upstream at target
// with accept the first time; state is miss or hit.
func (p *pypiProxy) fetch(key, target, accept string) ([]byte, string, bool) {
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
	req, _ := http.NewRequest(http.MethodGet, target, nil)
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

func (p *pypiProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/pypi/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body []byte
	var state string
	answered := false
	if project, isPage := strings.CutPrefix(path, "simple/"); isPage {
		project = strings.TrimSuffix(project, "/")
		pageURL := p.upstream + "/simple/" + project + "/"
		body, state, answered = p.fetch("page/"+project, pageURL, pypiMirrorAccept)
		if answered && p.rewrite {
			var err error
			body, err = pypiRenderAsMirror(body, pageURL, "seed", project)
			answered = err == nil
		}
		w.Header().Set("Content-Type", pypiJSONType)
	} else if rest, isFile := strings.CutPrefix(path, "files/seed/"); isFile {
		body, state, answered = p.file(rest)
	}
	if !answered {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

// file serves <project>/<file> or <project>/<file>.metadata from the URL
// the project's page gives the file.
func (p *pypiProxy) file(rest string) ([]byte, string, bool) {
	project, name, _ := strings.Cut(rest, "/")
	pageURL := p.upstream + "/simple/" + project + "/"
	page, _, ok := p.fetch("page/"+project, pageURL, pypiMirrorAccept)
	if !ok {
		return nil, "", false
	}
	var doc pypiDoc
	if json.Unmarshal(page, &doc) != nil {
		return nil, "", false
	}
	dist := strings.TrimSuffix(name, metadataExt)
	for _, f := range doc.Files {
		if f.Filename != dist {
			continue
		}
		base, _ := url.Parse(pageURL)
		ref, err := url.Parse(f.URL)
		if err != nil {
			return nil, "", false
		}
		return p.fetch("file/"+rest, base.ResolveReference(ref).String()+strings.TrimPrefix(name, dist), "")
	}
	return nil, "", false
}

func TestPyPIIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("pypi"); !ok || f.name() != "pypi" {
		t.Fatal("pypi is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "pypi", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  pypi:\n    format: pypi\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/simple/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
	if pypiAccept.Get("Accept") != pypiPipAccept {
		t.Errorf("pip's Accept is %q", pypiAccept.Get("Accept"))
	}
}

// TestAPyPIInstallAsPipDoesIt: through a proxy that renders pages as the
// mirror does, an install is the page with pip's Accept, then the chosen
// wheel's .metadata, then the wheel, both at the link the page gave, each
// checked; the proxy fetched each of the three once.
func TestAPyPIInstallAsPipDoesIt(t *testing.T) {
	tr, up, srv, tree := pypiTinyUpstream(t)
	rec := &recorder{h: newPyPIProxy(t, srv.URL, true).Config.Handler}
	mirror := httptest.NewServer(rec)
	defer mirror.Close()
	c := newPkgClient(pkgClientOptions{Mirror: mirror.URL, Prefix: "pypi", Timeout: time.Minute, VerifyFiles: true})
	defer c.close()
	for _, p := range tr.Packages {
		fs := pypiFormat{}.install(context.Background(), c, &p)
		if err := fetchesErr(fs); err != nil || len(fs) != 3 {
			t.Fatalf("%s: %d fetches, %v", p.Name, len(fs), err)
		}
		served, meta, wheel := p.Metadata[pypiServed], p.Metadata[pypiCoreMetadata], p.Files[0]
		if fs[0].Class != classMetadata || fs[0].Path != served.Path || fs[0].N != served.Size || fs[0].Cache != "miss" ||
			fs[1].Class != classMetadata || fs[1].Path != meta.Path || fs[1].N != meta.Size ||
			fs[2].Class != classFile || fs[2].Path != wheel.Path || fs[2].N != wheel.Size {
			t.Errorf("%s: fetches %+v", p.Name, fs)
		}
		if served.Size == int64(len(mustReadFile(t, filepath.Join(tree, p.Metadata[pypiUpstreamPage].File)))) {
			t.Errorf("%s: the served page is the upstream's size: nothing was rewritten", p.Name)
		}
	}
	p := tr.Packages[0]
	want := []string{
		"GET /pypi/simple/" + p.Name + "/ " + pypiPipAccept,
		"GET /pypi/" + p.Metadata[pypiCoreMetadata].Path + " ",
		"GET /pypi/" + p.Files[0].Path + " ",
	}
	if len(rec.seen) != 9 || strings.Join(rec.seen[:3], "\n") != strings.Join(want, "\n") {
		t.Errorf("requests\n%s\nwant first\n%s", strings.Join(rec.seen, "\n"), strings.Join(want, "\n"))
	}
	for path, n := range up.snapshot() {
		if n != 1 {
			t.Errorf("the upstream saw %s %d times", path, n)
		}
	}
	if fs := (pypiFormat{}).install(context.Background(), c, &p); fetchesErr(fs) != nil || fs[0].Cache != "hit" || fs[2].Cache != "hit" {
		t.Errorf("a second install: %+v", fs)
	}
}

// TestAPyPIInstallChecksWhatItIsServed: a mirror that served the upstream's
// page as it came, a page one byte off, a .metadata one byte off and a
// short wheel each fail the install, and say why.
func TestAPyPIInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := pypiTinyUpstream(t)
	p := &tr.Packages[0]
	ask := func(mirror string) error {
		c := newPkgClient(pkgClientOptions{Mirror: mirror, Prefix: "pypi", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(pypiFormat{}.install(context.Background(), c, p))
	}
	good := newPyPIProxy(t, up.URL, true)
	if err := ask(good.URL); err != nil {
		t.Fatalf("through a rendering proxy: %v", err)
	}
	if err := ask(newPyPIProxy(t, up.URL, false).URL); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a proxy that did not rewrite: %v", err)
	}
	tamper := func(change func(path string, b []byte) []byte) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequest(http.MethodGet, good.URL+r.URL.Path, nil)
			req.Header.Set("Accept", r.Header.Get("Accept"))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for what, c := range map[string]struct {
		change func(path string, b []byte) []byte
		want   string
	}{
		"a page one byte off": {func(path string, b []byte) []byte {
			if strings.Contains(path, "/simple/") {
				return bytes.Replace(b, []byte(`"name"`), []byte(`"Name"`), 1)
			}
			return b
		}, "digest is not"},
		"a .metadata one byte off": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, metadataExt) {
				return bytes.Replace(b, []byte("Name:"), []byte("name:"), 1)
			}
			return b
		}, "digest is not"},
		"a short wheel": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".whl") {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
	} {
		if err := ask(tamper(c.change)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestPyPIFileURL(t *testing.T) {
	page := "http://m/pypi/simple/a/"
	body := []byte(`{"files":[{"filename":"a-1.0.tar.gz","hashes":{"sha256":"00"},"url":"../../files/seed/a/a-1.0.tar.gz#sha256=00"},` +
		`{"filename":"a-1.0-py3-none-any.whl","hashes":{"sha256":"11"},"url":"../../files/seed/a/a-1.0-py3-none-any.whl#sha256=11"},` +
		`{"filename":"a-1.1-py3-none-any.whl","url":"https://elsewhere/a-1.1-py3-none-any.whl"}]}`)
	for name, want := range map[string]string{
		"a-1.0-py3-none-any.whl": "http://m/pypi/files/seed/a/a-1.0-py3-none-any.whl",
		"a-1.0.tar.gz":           "http://m/pypi/files/seed/a/a-1.0.tar.gz",
		"a-1.1-py3-none-any.whl": "https://elsewhere/a-1.1-py3-none-any.whl",
		"a-1.0":                  "",
	} {
		if got, ok := pypiFileURL(body, page, name); got != want || ok != (want != "") {
			t.Errorf("pypiFileURL(%s) = %q, %v", name, got, ok)
		}
	}
	c := newPkgClient(pkgClientOptions{Mirror: "http://m", Prefix: "pypi"})
	if u, _ := pypiFileURL(body, page, "a-1.1-py3-none-any.whl"); func() bool { _, under := c.pathOf(u); return under }() {
		t.Error("a link off the mirror reads as the mirror's")
	}
}

// TestPyPIPhasesThroughAProxy: seed, a cold storm and a warm run of the
// tiny profile through the pypi proxy, which behaves as the mirror's pypi
// format does where the phases look: the integration test runs the same
// against the real binary. --lockfile does not apply.
func TestPyPIPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := pypiTinyProfile(t, dir)
	mirror := newPyPIProxy(t, "http://"+listen, true)
	common := []string{"--format", "pypi", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2"}, common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	out := filepath.Join(dir, "cold.json")
	if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out, "--lockfile"}, common...),
		io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--lockfile does not apply") {
		t.Errorf("cold --lockfile: %v", err)
	}
	var log strings.Builder
	if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out}, common...), &log, testLog{t}); err != nil {
		t.Fatalf("cold: %v\n%s", err, log.String())
	}
	var r pkgColdResults
	readJSON(t, out, &r)
	// Three projects: each a page, a .metadata and a wheel the mirror
	// fetched once.
	if r.Installs != 12 || r.Failed != 0 || r.Paths != 9 || r.FetchesPerPath["1"] != 9 {
		t.Errorf("cold = %+v", r)
	}
	out = filepath.Join(dir, "run.json")
	log.Reset()
	if err := runCmd([]string{"--format", "pypi", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	res := readResults(t, out)
	if res.Pkg == nil || res.Pkg.Profile != "pypi-tiny" || res.Pkg.Packages != 6 || res.Total.Errors != 0 || res.Pkg.Installs == 0 ||
		res.Pkg.RenderCache.Documents != 6 || !res.Pkg.RenderCache.Inside || !strings.Contains(res.Pkg.RenderCache.Text, "6 projects") {
		t.Errorf("run = %+v, %+v, errors %v", res, res.Pkg, res.ErrorSamples)
	}
	// Two metadata requests per wheel, and up to two more per client for
	// the installs the end of the window cut short.
	if meta, files := res.Classes[classMetadata].Requests, res.Classes[classFile].Requests; meta < 2*files || meta > 2*files+2*3 {
		t.Errorf("%d metadata and %d file requests: an install is a page, a .metadata and a wheel",
			res.Classes[classMetadata].Requests, res.Classes[classFile].Requests)
	}
}
