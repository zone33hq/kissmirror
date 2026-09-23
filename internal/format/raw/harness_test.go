package raw

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// nopIndex is the engine's index in these tests: the format never reads it,
// and a real SQLite file would only slow them down.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error         { return nil }
func (nopIndex) Delete(_, _, _ string) error    { return nil }
func (nopIndex) Names(string) ([]string, error) { return nil, nil }
func (nopIndex) Ready() bool                    { return true }

// rig is the raw format over a real engine, a real store and a fake
// upstream, behind a front server that mounts it the way the server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	tallies *metrics.Tallies
	front   *httptest.Server

	mu      sync.Mutex
	files   map[string]string // upstream path (with a leading "/") -> body
	hits    map[string]int
	queries []string // the raw query of every request the upstream received
	uris    []string // the request-URI of every request, before decoding
}

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, files: map[string]string{}, hits: map[string]int{}, tallies: metrics.NewTallies()}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		g.queries = append(g.queries, r.URL.RawQuery)
		g.uris = append(g.uris, r.RequestURI)
		body, ok := g.files[r.URL.Path]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-test")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(up.Close)

	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g.st = st
	g.repo = &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
		Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
		NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
	}}}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: nopIndex{}, Registry: metrics.NewRegistry(),
		Tallies: g.tallies, Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := New(format.Deps{Engine: g.eng, Index: nopIndex{}})
	g.front = httptest.NewServer(http.StripPrefix("/tools", f.Handler(g.repo)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

// serveFile makes the upstream answer path with body.
func (g *rig) serveFile(path, body string) {
	g.mu.Lock()
	g.files[path] = body
	g.mu.Unlock()
}

func (g *rig) hitsOf(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits[path]
}

// requestURIs is what the upstream was asked for, as it was sent on the wire:
// the tests of the key/URL identity care about the escaping, which r.URL.Path
// has already undone.
func (g *rig) requestURIs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.uris...)
}

func (g *rig) rawQueries() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.queries...)
}

// do performs one request on the front server and reads the whole body.
func (g *rig) do(method, path string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: body: %v", method, path, err)
	}
	return resp, string(b)
}

func (g *rig) get(path string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path)
}

// awaitCommit waits until the object is in the store. A fill commits a moment
// after its last byte reached the client — the reader is finished as soon as
// every declared byte is out, and the hash check and the commit outlive the
// response — so a test whose next request must be a hit waits for the copy,
// not for the answer.
func (g *rig) awaitCommit(key string) {
	g.t.Helper()
	id := store.ID{Repo: "tools", Upstream: "up", Key: key}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := g.st.Stat(context.Background(), id); err == nil {
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for the commit of %s", id.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// counts waits until n client requests have been recorded and returns the
// repo's tallies: a request is counted when its handler returns, which can be
// a moment after the client saw the last byte.
func (g *rig) counts(n int64) metrics.Counts {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.tallies.Snapshot()["tools"].ClientRequests < n {
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for %d counted requests, have %d", n, g.tallies.Snapshot()["tools"].ClientRequests)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return g.tallies.Snapshot()["tools"]
}
