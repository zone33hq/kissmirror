package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// cachingProxy is a pull-through registry cache in a few dozen lines: it
// fetches what it does not hold from the upstream once, one fill per path at
// a time, keeps the answer in memory and labels every answer the way
// KissMirror does. It is what the oci phases' own checks are tested against;
// the real mirror is the integration test's.
type cachingProxy struct {
	upstream   string // http://host:port of the seed registry
	prefix     string // stripped from /v2/<prefix>/ before the upstream is asked
	alwaysMiss bool

	mu    sync.Mutex
	held  map[string]*heldAnswer
	fills map[string]*sync.Mutex
}

type heldAnswer struct {
	header http.Header
	body   []byte
}

func newCachingProxy(t *testing.T, upstream, prefix string, alwaysMiss bool) *httptest.Server {
	t.Helper()
	p := &cachingProxy{upstream: upstream, prefix: prefix, alwaysMiss: alwaysMiss,
		held: map[string]*heldAnswer{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func (p *cachingProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if p.prefix != "" {
		rest, ok := strings.CutPrefix(path, "/v2/"+p.prefix+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		path = "/v2/" + rest
	}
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
	a := p.held[path]
	p.mu.Unlock()
	state := "hit"
	if a == nil {
		state = "miss"
		resp, err := http.Get(p.upstream + path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		a = &heldAnswer{header: resp.Header, body: body}
		if !p.alwaysMiss {
			p.mu.Lock()
			p.held[path] = a
			p.mu.Unlock()
		}
	}
	for _, k := range []string{"Content-Type", "Docker-Content-Digest"} {
		w.Header().Set(k, a.header.Get(k))
	}
	w.Header().Set(cacheHeader, state)
	w.Write(a.body)
}

// freeAddr is a loopback address nothing listens on, for a phase that
// starts its own registry where the proxy already points.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// ociFixture is a tiny profile, a tree directory, and a caching proxy whose
// upstream is the address the phases will serve the registry on.
type ociFixture struct {
	dir, tree, profile, listen string
	mirror                     *httptest.Server
}

func newOCIFixture(t *testing.T, prefix string, alwaysMiss bool) *ociFixture {
	t.Helper()
	dir := t.TempDir()
	f := &ociFixture{dir: dir, tree: filepath.Join(dir, "tree"), profile: tinyProfile(t, dir), listen: freeAddr(t)}
	f.mirror = newCachingProxy(t, "http://"+f.listen, prefix, alwaysMiss)
	return f
}

func (f *ociFixture) seed(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	out := filepath.Join(f.dir, "seed.json")
	args := append([]string{"--format", "oci", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--concurrency", "2", "--verify-sample", "2", "--out", out}, extra...)
	if err := seedCmd(args, testLog{t}, testLog{t}); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var rep map[string]any
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	return rep, nil
}

// TestSeedOCIFillsTheCache: `seed --format oci` generates the warm set,
// pulls every platform of every image through the mirror (blobs miss the
// first time and are hits for a second seed, which writes nothing) and
// proves on a sample that the mirror holds them.
func TestSeedOCIFillsTheCache(t *testing.T) {
	f := newOCIFixture(t, "", false)
	rep, err := f.seed(t, "--copies", "2")
	if err != nil {
		t.Fatal(err)
	}
	fill := rep["fill"].(map[string]any)
	// Two copies of solo (one platform) and duo (two): six pulls, whose blobs
	// are 4 + 3 + 4 per copy.
	if fill["pulls"] != 6.0 || fill["blobs"] != 22.0 || fill["misses"] != 22.0 || fill["hits"] != 0.0 {
		t.Errorf("fill = %v, want 6 pulls of 22 blobs, all misses", fill)
	}
	if fill["verified"] != 2.0 {
		t.Errorf("verified %v pulls, want the sample of 2", fill["verified"])
	}
	if rep["format"] != "oci" || rep["profile"] != "tiny" || rep["images"] != 4.0 {
		t.Errorf("seed report %v", rep)
	}

	again, err := f.seed(t, "--copies", "2")
	if err != nil {
		t.Fatal(err)
	}
	fill = again["fill"].(map[string]any)
	if fill["misses"] != 0.0 || fill["hits"] != 22.0 {
		t.Errorf("a second seed: %v, want every blob already cached", fill)
	}
}

// A mirror that never caches fails the sample: without the check the bench
// would measure the seed registry through a proxy.
func TestSeedOCIRefusesAMirrorThatDoesNotCache(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newOCIFixture(t, "", true)
	if _, err := f.seed(t); err == nil || !strings.Contains(err.Error(), "not hit") {
		t.Errorf("a mirror that answered every blob with a miss: %v", err)
	}
}

// A seed through the wrong prefix names the routing and the upstream, not
// an unseeded cache: seeding is what it is doing.
func TestSeedOCIThroughTheWrongPrefix(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	_, err := f.seed(t)
	if !errors.Is(err, errRouting) || !strings.Contains(err.Error(), "seed registry") || strings.Contains(err.Error(), "seed the cache first") {
		t.Errorf("a seed without the mirror's prefix: %v", err)
	}
}

func TestSeedFormatIsChecked(t *testing.T) {
	if err := seedCmd([]string{"--format", "deb"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "raw or oci") {
		t.Errorf("--format deb: %v", err)
	}
	if err := seedCmd([]string{"--format", "oci", "--mirror", "http://host:8080/bench/"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "has a path") {
		t.Errorf("a repo URL as the oci mirror: %v", err)
	}
}

func TestSpreadSample(t *testing.T) {
	items := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	if got := spreadSample(items, 3); len(got) != 3 || got[0] != 0 || got[1] != 3 {
		t.Errorf("spreadSample(10, 3) = %v", got)
	}
	if got := spreadSample(items[:2], 5); len(got) != 2 {
		t.Errorf("spreadSample(2, 5) = %v", got)
	}
	if spreadSample(items, 0) != nil {
		t.Error("an empty sample must be nil")
	}
}
