package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// aptProxy is an apt pull-through cache in a few dozen lines, the way
// KissMirror's apt format behaves where the bench looks: an InRelease and
// an index by hash are fetched once and served from then on; a .deb is
// fetched once and stored only when an index that lists it was served since
// the proxy started — its suite's InRelease, then its index — and is
// otherwise proxied, uncached, every time (internal/format/apt/lookup.go,
// readable). A suite's .debs are the ones whose package starts with the
// suite's name, as the generator names them. restart forgets what was
// served and keeps what is stored, as a new process on the same data does;
// with store false, the proxy never stores a .deb, as a mirror would that
// no update ever reached.
type aptProxy struct {
	upstream string
	store    bool

	mu       sync.Mutex
	held     map[string][]byte
	fills    map[string]*sync.Mutex
	released map[string]bool // suites whose InRelease was served
	updated  map[string]bool // and then their index
}

func newAPTProxy(t *testing.T, upstream string, store bool) (*aptProxy, *httptest.Server) {
	t.Helper()
	p := &aptProxy{upstream: upstream, store: store, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	p.restart()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return p, srv
}

func (p *aptProxy) restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released, p.updated = map[string]bool{}, map[string]bool{}
}

// get asks the upstream for a path.
func (p *aptProxy) get(path string) ([]byte, bool) {
	resp, err := http.Get(p.upstream + "/" + path)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return body, err == nil && resp.StatusCode == http.StatusOK
}

// fetch returns what the proxy holds for path, asking the upstream once.
func (p *aptProxy) fetch(path string) ([]byte, string, bool) {
	p.mu.Lock()
	fill := p.fills[path]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[path] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, ok := p.held[path]
	p.mu.Unlock()
	if ok {
		return body, "hit", true
	}
	if body, ok = p.get(path); !ok {
		return nil, "", false
	}
	p.mu.Lock()
	p.held[path] = body
	p.mu.Unlock()
	return body, "miss", true
}

func (p *aptProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/apt/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	segs := strings.Split(path, "/")
	var body []byte
	state := ""
	switch {
	case segs[0] == "dists" && len(segs) > 2:
		suite := segs[1]
		body, state, ok = p.fetch(path)
		p.mu.Lock()
		if ok && segs[len(segs)-1] == "InRelease" {
			p.released[suite] = true
		} else if ok && p.released[suite] && strings.Contains(path, "/by-hash/") {
			p.updated[suite] = true
		}
		p.mu.Unlock()
	case segs[0] == "pool" && len(segs) == 5:
		p.mu.Lock()
		_, held := p.held[path]
		listed := false
		for suite := range p.updated {
			listed = listed || strings.HasPrefix(segs[3], suite+"-")
		}
		p.mu.Unlock()
		if held || (listed && p.store) {
			body, state, ok = p.fetch(path)
		} else {
			body, ok = p.get(path)
			state = "passthrough"
		}
	default:
		ok = false
	}
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

func TestAPTIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("apt"); !ok || f.name() != "apt" {
		t.Fatal("apt is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "apt", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  apt:\n    format: apt\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
}

// TestAnAPTInstallAsAptGetDoesIt: against the upstream itself, prepare is
// the update of every suite of the set — InRelease, then the index by hash
// — and an install is its suite's update again, then its three .debs by
// their Filename, each request classed and of the tree's size.
func TestAnAPTInstallAsAptGetDoesIt(t *testing.T) {
	tr, _, _, tree := aptTinyUpstream(t)
	rec := &recorder{h: aptFormat{}.handler(tree, tr)}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true})
	defer c.close()

	shared := append(append([]pkgObject{}, tr.Sets[warmSet].Shared...), tr.Sets[coldSet(1)].Shared...)
	fs := aptFormat{}.prepare(context.Background(), c, shared)
	if err := fetchesErr(fs); err != nil || len(fs) != 4 {
		t.Fatalf("prepare: %d fetches, %v", len(fs), err)
	}
	for i, want := range []pkgObject{shared[0], shared[1], shared[4], shared[5]} {
		if fs[i].Class != classMetadata || fs[i].Path != want.Path || fs[i].N != want.Size {
			t.Errorf("prepare's fetch %d = %+v, want %s", i, fs[i], want.Path)
		}
	}
	if !strings.HasSuffix(fs[0].Path, "bench1/InRelease") || !strings.Contains(fs[1].Path, "bench1/main/binary-amd64/by-hash/SHA256/") {
		t.Errorf("prepare asked %s then %s", fs[0].Path, fs[1].Path)
	}

	rec.seen = nil
	p := &tr.Packages[0]
	fs = aptFormat{}.install(context.Background(), c, p)
	if err := fetchesErr(fs); err != nil || len(fs) != 5 {
		t.Fatalf("install: %d fetches, %v", len(fs), err)
	}
	for i, o := range append(append([]pkgObject{}, p.Metadata...), p.Files...) {
		class := classFile
		if i < 2 {
			class = classMetadata
		}
		if fs[i].Class != class || fs[i].Path != o.Path || fs[i].N != o.Size || !strings.HasPrefix(rec.seen[i], "GET /"+o.Path+" ") {
			t.Errorf("install's fetch %d = %+v, asked %q; want %s %s", i, fs[i], rec.seen[i], class, o.Path)
		}
	}
}

// TestAnAPTInstallChecksWhatItIsServed: an InRelease one byte off, a short
// index and a short .deb each fail the install, and say why.
func TestAnAPTInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := aptTinyUpstream(t)
	p := &tr.Packages[0]
	tamper := func(change func(path string, b []byte) []byte) error {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resp, err := http.Get(up.URL + strings.TrimPrefix(r.URL.Path, "/apt"))
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		defer srv.Close()
		c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Prefix: "apt", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(aptFormat{}.install(context.Background(), c, p))
	}
	if err := tamper(func(_ string, b []byte) []byte { return b }); err != nil {
		t.Fatalf("an honest proxy: %v", err)
	}
	for name, c := range map[string]struct {
		change func(path string, b []byte) []byte
		want   string
	}{
		"InRelease one byte off": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, "/InRelease") {
				return []byte(strings.Replace(string(b), "Suite:", "suite:", 1))
			}
			return b
		}, "digest"},
		"a short index": {func(path string, b []byte) []byte {
			if strings.Contains(path, "/by-hash/") {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
		"a short .deb": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".deb") && len(b) > 1 {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
	} {
		if err := tamper(c.change); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAPTPhasesThroughAProxy: seed, a cold storm and a cold spread, the
// proxy restarted, and a warm run of the tiny profile through the apt
// proxy, which behaves as the mirror's apt format does where the phases
// look: the integration test runs the same against the real binary. The
// update comes first in every phase, so the restarted proxy stores what it
// is asked for, and a warm run is all hits.
func TestAPTPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := aptTinyProfile(t, dir)
	proxy, mirror := newAPTProxy(t, "http://"+listen, true)
	common := []string{"--format", "apt", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	seedOut := filepath.Join(dir, "seed.json")
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2", "--verify-sample", "2", "--out", seedOut},
		common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var seed struct {
		Packages int           `json:"packages"`
		Fill     pkgFillReport `json:"fill"`
	}
	readJSON(t, seedOut, &seed)
	if seed.Packages != 4 || seed.Fill.Installs != 4 || seed.Fill.Files != 12 || seed.Fill.Misses != 12 || seed.Fill.Verified != 2 {
		t.Errorf("seed = %+v", seed)
	}
	for _, shape := range []string{shapeStorm, shapeSpread} {
		proxy.restart()
		out := filepath.Join(dir, "cold.json")
		var log strings.Builder
		if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--shape", shape, "--out", out}, common...),
			&log, testLog{t}); err != nil {
			t.Fatalf("cold %s: %v\n%s", shape, err, log.String())
		}
		var r pkgColdResults
		readJSON(t, out, &r)
		// Two installs of one suite: its InRelease, its index and six .debs,
		// each fetched once however many clients asked.
		installs := 8
		if shape == shapeSpread {
			installs = 2
		}
		if r.Installs != installs || r.Failed != 0 || r.Paths != 8 || r.FetchesPerPath["1"] != 8 {
			t.Errorf("cold %s = %+v", shape, r)
		}
	}
	if err := coldCmd(append([]string{"--listen", listen, "--lockfile", "--no-metrics"}, common...), io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "--lockfile does not apply") {
		t.Errorf("cold --lockfile: %v", err)
	}
	proxy.restart()
	out := filepath.Join(dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "apt", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	if r.Pkg == nil || r.Pkg.Profile != "apt-tiny" || r.Pkg.Packages != 4 || r.Total.Errors != 0 || r.Pkg.Installs == 0 ||
		r.Classes[classMetadata].Requests < 2*r.Pkg.Installs || r.Classes[classFile].Requests < 3*r.Pkg.Installs ||
		r.Pkg.RenderCache.Documents != 0 || !strings.Contains(r.Pkg.RenderCache.Text, "no render cache") {
		t.Errorf("run = %+v, %+v, errors %v", r, r.Pkg, r.ErrorSamples)
	}
	// Two copies: the table folds them by profile entry (review 1 M8).
	if !strings.Contains(log.String(), "`g++, bash, libc6` × 2") {
		t.Errorf("the report names no package:\n%s", log.String())
	}
}

// TestAnAPTFillMustBeStored: a mirror that proxies the .debs without
// storing them — as one does that no update reached — fails the seed
// instead of passing for a fill: a proxied answer is neither a miss nor a
// hit.
func TestAnAPTFillMustBeStored(t *testing.T) {
	dir := t.TempDir()
	listen := freeAddr(t)
	_, mirror := newAPTProxy(t, "http://"+listen, false)
	err := seedCmd([]string{"--format", "apt", "--profile", aptTinyProfile(t, dir), "--tree", filepath.Join(dir, "tree"),
		"--listen", listen, "--mirror", mirror.URL}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), `answered "passthrough", not a cached copy`) {
		t.Errorf("seed through a proxy that stores no .deb: %v", err)
	}
}
