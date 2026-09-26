package apk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

var ctx = context.Background()

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ and counts the requests
// of each path, the way dl-cdn.alpinelinux.org or packages.wolfi.dev does:
// an ETag, conditional requests, and, for Wolfi, Cache-Control: no-store.
type fakeUpstream struct {
	*httptest.Server
	mu      sync.Mutex
	files   map[string]string // path below the base → body
	hits    map[string]int    // full request path → count
	down    bool              // every request fails with 500
	noStore bool              // answers carry Cache-Control: no-store, as Wolfi's
	// stalls holds a GET of a path after the first half of its body, until
	// the channel is closed.
	stalls map[string]chan struct{}
	// holds keeps any request for a path, before it is answered, until the
	// channel is closed.
	holds map[string]chan struct{}
	base  string // "/alpine/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		body, ok := u.files[strings.TrimPrefix(r.URL.Path, u.base)]
		down, noStore := u.down, u.noStore
		stall := u.stalls[strings.TrimPrefix(r.URL.Path, u.base)]
		hold := u.holds[strings.TrimPrefix(r.URL.Path, u.base)]
		u.mu.Unlock()
		if hold != nil {
			<-hold
			u.mu.Lock()
			body, ok = u.files[strings.TrimPrefix(r.URL.Path, u.base)]
			u.mu.Unlock()
		}
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header()["Content-Type"] = nil
		if stall != nil && r.Method == http.MethodGet {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			io.WriteString(w, body[:len(body)/2])
			w.(http.Flusher).Flush()
			<-stall
			io.WriteString(w, body[len(body)/2:])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) put(p, body string) {
	u.mu.Lock()
	u.files[p] = body
	u.mu.Unlock()
}

// stall makes the GETs of a path stop after the first half of the body
// until the returned func is called.
func (u *fakeUpstream) stall(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.stalls == nil {
		u.stalls = map[string]chan struct{}{}
	}
	u.stalls[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// hold keeps the requests of a path, before they are answered, until the
// returned func is called: they are then answered with what the upstream
// holds at that moment.
func (u *fakeUpstream) hold(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.holds == nil {
		u.holds = map[string]chan struct{}{}
	}
	u.holds[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

func (u *fakeUpstream) setDown(down bool) {
	u.mu.Lock()
	u.down = down
	u.mu.Unlock()
}

// hitsOf counts the requests for a path below the base.
func (u *fakeUpstream) hitsOf(p string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[u.base+p]
}

// ---- A repository, as an upstream publishes it ----

// repoDir is one directory of a repository: its packages and the index
// that lists them.
type repoDir struct {
	dir  string // "v3.24/main/x86_64", "x86_64"
	sig  string // the index's signature: "RSA", "RSA256", ""
	pkgs []pkg
	// unlisted are published without an entry in the index.
	unlisted []pkg
}

// publish puts a directory on an upstream: every package file and the
// index. A package file already there is kept, as an upstream keeps the
// files of the generation before.
func (u *fakeUpstream) publish(t *testing.T, d repoDir) string {
	t.Helper()
	for _, p := range append(slices.Clone(d.pkgs), d.unlisted...) {
		u.put(d.dir+"/"+p.file(), string(p.build(t).bytes))
	}
	idx := string(apkindex(t, indexOpts{sig: d.sig}, d.pkgs...))
	u.put(indexPath(d.dir), idx)
	return idx
}

// ---- The rig ----

// clock is a time source the tests move by hand.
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

// hookStore is the rig's store as the engine sees it, with a hook run after
// an Open that found nothing, for a context that carries hookKey: a test
// runs something between a lookup's look at the store and what follows it.
// The objects of the keys in failing fail to read past their first bytes,
// as a disk that returns EIO.
type hookStore struct {
	store.Store
	mu      sync.Mutex
	onMiss  func(store.ID)
	failing map[string]bool
}

// errEIO is the read failure of a failing object.
var errEIO = errors.New("input/output error")

// failingObject reads its first n bytes, then fails.
type failingObject struct {
	store.Object
	n int
}

func (o *failingObject) Read(p []byte) (int, error) {
	if o.n <= 0 {
		return 0, errEIO
	}
	if len(p) > o.n {
		p = p[:o.n]
	}
	n, err := o.Object.Read(p)
	o.n -= n
	return n, err
}

// fail makes the objects of a key fail to read past their first bytes, or
// read whole again.
func (s *hookStore) fail(key string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing == nil {
		s.failing = map[string]bool{}
	}
	s.failing[key] = fail
}

type hookKey struct{}

func (s *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := s.Store.Open(ctx, id)
	s.mu.Lock()
	failing := s.failing[id.Key]
	s.mu.Unlock()
	if err == nil && failing {
		obj = &failingObject{Object: obj, n: 64}
	}
	if errors.Is(err, store.ErrNotFound) && ctx.Value(hookKey{}) != nil {
		s.mu.Lock()
		hook := s.onMiss
		s.onMiss = nil
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
	}
	return obj, m, err
}

// nopIndex is the engine's index: the format never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error      { return nil }
func (nopIndex) Delete(_, _, _ string) error { return nil }

type answer struct {
	path string
	out  cache.Outcome
}

// rigOptions shape a rig.
type rigOptions struct {
	upstreams  []string // names, in order; default one, "up"
	names      map[string][]string
	ttl        time.Duration
	indexCache config.Size
	deny       []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /alpine the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	hooks   *hookStore
	repo    *config.Repo
	cfg     *config.Config
	fmt     *Format
	ups     map[string]*fakeUpstream
	reg     *metrics.Registry
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, o rigOptions) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if o.upstreams == nil {
		o.upstreams = []string{"up"}
	}
	if o.ttl == 0 {
		o.ttl = 5 * time.Minute
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "alpine", Format: config.FormatAPK, Deny: o.deny},
		hooks: &hookStore{Store: st},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t, "/"+name+"/")
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl}, Names: o.names[name],
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, APK: config.APK{IndexCache: o.indexCache}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.hooks, Index: nopIndex{}, Registry: g.reg,
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, out cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, out: out})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.restart()
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

// restart builds a new format over the same engine and store: what a
// restart of the process leaves, an empty registry and an empty LRU.
func (g *rig) restart() {
	if g.front != nil {
		g.front.Close()
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Config: g.cfg})
	g.front = httptest.NewServer(http.StripPrefix("/alpine", g.fmt.Handler(g.repo)))
}

// up is the upstream of that name; "up" by default.
func (g *rig) up(name ...string) *fakeUpstream {
	if len(name) == 0 {
		return g.ups["up"]
	}
	return g.ups[name[0]]
}

func (g *rig) do(method, p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+"/alpine/"+p, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	return resp, string(b)
}

// get asks for a path below the repo and waits for the engine to settle, so
// that the next request never joins a fill that is finishing.
func (g *rig) get(p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.do(http.MethodGet, p, header...)
	g.settle()
	return resp, body
}

// want asks for a path and checks the status, the body and the cache header.
func (g *rig) want(p string, status int, body string, res cache.Result) *http.Response {
	g.t.Helper()
	resp, got := g.get(p)
	if resp.StatusCode != status {
		g.t.Fatalf("GET %s: status %d, want %d (%q)", p, resp.StatusCode, status, got)
	}
	if body != "" && got != body {
		g.t.Fatalf("GET %s: body %.60q, want %.60q", p, got, body)
	}
	if res != "" {
		if h := resp.Header.Get(cache.CacheHeader); h != string(res) {
			g.t.Fatalf("GET %s: %s %q, want %q", p, cache.CacheHeader, h, res)
		}
	}
	return resp
}

// refused asks for a path whose fill must fail its verifier, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the verifier passed), so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/alpine/" + p)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err != nil || resp.StatusCode == http.StatusBadGateway
}

func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the downloads in progress to end", func() bool {
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

func (g *rig) id(upstream, key string) store.ID {
	return store.ID{Repo: "alpine", Upstream: upstream, Key: key}
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, g.id(upstream, key))
	return err == nil
}

func (g *rig) meta(upstream, key string) *store.Meta {
	g.t.Helper()
	m, err := g.st.Stat(ctx, g.id(upstream, key))
	if err != nil {
		g.t.Fatalf("%s:%s: %v", upstream, key, err)
	}
	return m
}

// keys lists the keys the store holds, sorted.
func (g *rig) keys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Upstream+":"+m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// recorded returns the outcomes recorded for a path below the repo.
func (g *rig) recorded(p string) []cache.Outcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []cache.Outcome
	for _, a := range g.answers {
		if a.path == "/"+p {
			out = append(out, a.out)
		}
	}
	return out
}

// eventsWith returns the messages of the events that contain s.
func (g *rig) eventsWith(s string) []string {
	var out []string
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, s) {
			out = append(out, ev.Message)
		}
	}
	return out
}

// metric returns the exposition lines that start with name.
func (g *rig) metric(name string) []string {
	g.t.Helper()
	var text strings.Builder
	if err := g.reg.WriteText(&text); err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(text.String(), "\n") {
		if strings.HasPrefix(l, name) {
			out = append(out, l)
		}
	}
	return out
}

// eventually waits for a condition another goroutine brings about.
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

// ---- The repository most tests use ----

const mainDir = "v3.24/main/x86_64"

var (
	helloR0 = pkg{name: "km-hello", version: "1.0-r0", arch: "x86_64", body: "KM-APK-OK g1"}
	helloR1 = pkg{name: "km-hello", version: "1.0-r1", arch: "x86_64", body: "KM-APK-OK g2"}
	dataPkg = pkg{name: "km-data", version: "2.1-r0", arch: "x86_64", body: "KM data"}
)

// g1 is the first generation of the main directory; g2 the one after a
// push, which adds -r1 of km-hello and drops its -r0 (apk spec §8.1).
func g1() repoDir { return repoDir{dir: mainDir, sig: "RSA", pkgs: []pkg{helloR0, dataPkg}} }
func g2() repoDir { return repoDir{dir: mainDir, sig: "RSA", pkgs: []pkg{helloR1, dataPkg}} }

// update does what apk update does against the rig: the index of the
// directory, served and noted.
func (g *rig) update(d repoDir) {
	g.t.Helper()
	g.want(indexPath(d.dir), http.StatusOK, "", "")
}

// file is the path of a package of a directory.
func file(d repoDir, p pkg) string { return d.dir + "/" + p.file() }

// generations returns the generations of a directory's index noted for an
// upstream, newest first, as a package lookup of the directory sees them:
// the lookup notes the stored copy, which a fill may have committed after
// its client was answered.
func (g *rig) generations(upstream, dir string) []string {
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(dir+"/km-none-0-r0.apk"))
	return g.fmt.gens.of(genKey{repo: g.repo.Name, upstream: upstream, dir: dir})
}
