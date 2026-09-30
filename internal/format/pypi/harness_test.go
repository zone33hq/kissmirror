package pypi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// fakeUpstream is a scriptable upstream: one handler per path, and a count of
// the requests each path received, which is how the tests of spec §8.4 show
// that a hit reads no page.
type fakeUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	hits     map[string]int
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{handlers: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		h := u.handlers[r.URL.Path]
		u.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

func (u *fakeUpstream) hitsOf(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

// page serves a project page of the given content type, honouring
// If-None-Match so that a revalidation can end in a 304.
func (u *fakeUpstream) page(project, contentType, body string) {
	u.handle("/simple/"+project+"/", func(w http.ResponseWriter, r *http.Request) {
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", contentType)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
}

// file serves a distribution file.
func (u *fakeUpstream) file(path, body string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// clock is a time source the tests move by hand: the ten-second floor of
// spec §8.4 and the thirty seconds of the listing are not worth waiting for.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// noIndexer is the engine's index. The format never reads it, and what it
// writes is not what these tests are about.
type noIndexer struct{}

func (noIndexer) Upsert(index.Row) error      { return nil }
func (noIndexer) Delete(_, _, _ string) error { return nil }

// fakeLister stands in for the index's listing (spec §8.2).
type fakeLister struct {
	mu    sync.Mutex
	names []string
	ready bool
	calls int
	err   error
}

func (l *fakeLister) Names(string) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return append([]string(nil), l.names...), l.err
}

func (l *fakeLister) Ready() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ready
}

func (l *fakeLister) set(names []string, ready bool) {
	l.mu.Lock()
	l.names, l.ready = names, ready
	l.mu.Unlock()
}

func (l *fakeLister) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// answer is one call of cache.Options.OnRequest: what the tests count to
// check that every request is recorded exactly once.
type answer struct {
	path   string
	out    cache.Outcome
	method string
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name     string
	names    []string // pinned names
	hosts    []string // file_hosts
	ttl      config.TTL
	notFound time.Duration
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix the way the server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	fmt     *Format
	ups     map[string]*fakeUpstream
	lister  *fakeLister
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, lister: &fakeLister{},
		events: metrics.NewEvents(), clock: &clock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)},
		repo: &config.Repo{Name: "pypi", Format: config.FormatPyPI},
	}
	for _, s := range specs {
		u := newUpstream(t)
		g.ups[s.name] = u
		ttl := s.ttl
		if ttl.D == 0 && !ttl.Forever {
			ttl.D = time.Hour
		}
		nf := s.notFound
		if nf == 0 {
			nf = 10 * time.Minute
		}
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			// The url of a pypi upstream is the root of the simple index
			// (spec §5.3), which is what the fake upstream serves under
			// /simple/<project>/ — the same shape as https://pypi.org/simple/.
			Name: s.name, URL: u.URL + "/simple/", Names: s.names, FileHosts: s.hosts,
			TTL: ttl, NotFoundTTL: config.Duration(nf), MaxDownloads: 8,
		})
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: noIndexer{}, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, o cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, out: o, method: r.Method})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.fmt = New(format.Deps{Engine: g.eng, Index: g.lister, Events: g.events, Now: g.clock.now})
	g.front = httptest.NewServer(http.StripPrefix("/pypi", g.fmt.Handler(g.repo)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

func (g *rig) upstream(name string) *config.Upstream {
	for _, up := range g.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	g.t.Fatalf("no upstream %q", name)
	return nil
}

// do performs a request on the front server and reads the whole body.
func (g *rig) do(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	// Redirects are the answers under test: they are never followed here.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.do(http.MethodGet, path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

// settle waits until the engine has no work in progress: a fill leaves the
// table a moment after the client was answered, and a request that arrives in
// between would join it instead of asking the upstream.
func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the work in progress to leave the engine", func() bool {
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

// prime fetches a path and waits for the object to be committed.
func (g *rig) prime(path string, id store.ID) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.get(path)
	eventually(g.t, "the commit of "+id.String(), func() bool {
		_, err := g.st.Stat(ctx, id)
		return err == nil
	})
	g.settle()
	return resp, body
}

func (g *rig) held(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

func (g *rig) heldCount() int {
	n := 0
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		n++
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	return n
}

// recorded returns the answers recorded for a path, in order. The path is
// the one a client asks for; what the handler saw has the repo prefix
// stripped, exactly as the server strips it.
func (g *rig) recorded(path string) []answer {
	path = strings.TrimPrefix(path, "/pypi")
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []answer
	for _, a := range g.answers {
		if a.path == path {
			out = append(out, a)
		}
	}
	return out
}

// recordedOnce asserts that a path was answered exactly once and returns it.
func (g *rig) recordedOnce(path string) answer {
	g.t.Helper()
	eventually(g.t, "the answer for "+path+" to be recorded", func() bool {
		return len(g.recorded(path)) >= 1
	})
	got := g.recorded(path)
	if len(got) != 1 {
		g.t.Fatalf("%s: recorded %d times, want once: %+v", path, len(got), got)
	}
	return got[0]
}

func (g *rig) forget() {
	g.mu.Lock()
	g.answers = nil
	g.mu.Unlock()
}

func id(upstream, key string) store.ID {
	return store.ID{Repo: "pypi", Upstream: upstream, Key: key}
}

// eventually waits for a condition another goroutine brings about. Nothing in
// these tests sleeps to synchronise.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// jsonPageBody is a PEP 691 page with one file, an unknown field and the two
// PEP 708 keys.
func jsonPageBody(u *fakeUpstream, project, filename, digest string) string {
	return `{
  "meta": {"api-version": "1.1"},
  "name": "` + project + `",
  "versions": ["1.0"],
  "tracks": ["https://pypi.org/simple/` + project + `/"],
  "alternate-locations": ["https://mirror.example/simple/` + project + `/"],
  "files": [
    {
      "filename": "` + filename + `",
      "url": "` + u.URL + `/packages/` + filename + `",
      "hashes": {"sha256": "` + digest + `"},
      "requires-python": ">=3.8",
      "core-metadata": {"sha256": "` + sum("metadata of "+filename) + `"},
      "size": ` + strconv.Itoa(len("body of "+filename)) + `,
      "upload-time": "2026-09-01T10:00:00.000000Z",
      "yanked": false,
      "provenance": "https://pypi.org/integrity/` + filename + `/provenance",
      "a-future-field": {"kept": true}
    }
  ]
}`
}

// errListing is the failure of a listing read.
var errListing = errors.New("pypi: the index is unhappy")
