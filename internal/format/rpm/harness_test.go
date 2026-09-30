package rpm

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
	"sync/atomic"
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

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ and counts the requests
// of each path, the way the presets' hosts do: an ETag and conditional
// requests.
type fakeUpstream struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string]string // path below the base → body
	hits  map[string]int    // full request path → count
	down  bool              // every request fails with 500
	// stalls holds a GET of a path after the first half of its body, until
	// the channel is closed.
	stalls map[string]chan struct{}
	// holds keeps any request for a path but a range, before it is
	// answered, until the channel is closed.
	holds map[string]chan struct{}
	base  string // "/up/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		body, ok := u.files[strings.TrimPrefix(r.URL.Path, u.base)]
		down := u.down
		stall := u.stalls[strings.TrimPrefix(r.URL.Path, u.base)]
		hold := u.holds[strings.TrimPrefix(r.URL.Path, u.base)]
		u.mu.Unlock()
		if hold != nil && r.Header.Get("Range") == "" {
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
// holds at that moment. A range is answered at once: what a zchunk fill's
// test holds is the fill, not the client's range.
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
	// slow holds the first read of the objects of its keys until it is
	// closed, counting the readers held at once: what a parse's
	// concurrency is observed by.
	slow            map[string]bool
	slowGate        chan struct{}
	reading, peakRd atomic.Int64
	// counted are the keys whose objects are counted: live is how many are
	// open, closed how many were closed.
	counted      map[string]bool
	live, closed atomic.Int64
}

// countedObject counts its Close in its store.
type countedObject struct {
	store.Object
	s    *hookStore
	once sync.Once
}

func (o *countedObject) Close() error {
	o.once.Do(func() {
		o.s.live.Add(-1)
		o.s.closed.Add(1)
	})
	return o.Object.Close()
}

// count makes the objects of the keys counted as they are opened and
// closed.
func (s *hookStore) count(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counted = map[string]bool{}
	for _, k := range keys {
		s.counted[k] = true
	}
}

// slowObject holds its first read until the store's gate is closed.
type slowObject struct {
	store.Object
	s    *hookStore
	once bool
}

func (o *slowObject) Read(p []byte) (int, error) {
	if !o.once {
		o.once = true
		n := o.s.reading.Add(1)
		for peak := o.s.peakRd.Load(); n > peak && !o.s.peakRd.CompareAndSwap(peak, n); peak = o.s.peakRd.Load() {
		}
		<-o.s.slowGate
		o.s.reading.Add(-1)
	}
	return o.Object.Read(p)
}

// slowReads makes the first read of the objects of the keys wait for
// release.
func (s *hookStore) slowReads(keys ...string) (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slow, s.slowGate = map[string]bool{}, make(chan struct{})
	for _, k := range keys {
		s.slow[k] = true
	}
	var once sync.Once
	gate := s.slowGate
	return func() { once.Do(func() { close(gate) }) }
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
	failing, slow, counted := s.failing[id.Key], s.slow[id.Key], s.counted[id.Key]
	s.mu.Unlock()
	if err == nil && failing {
		obj = &failingObject{Object: obj, n: 64}
	}
	if err == nil && slow {
		obj = &slowObject{Object: obj, s: s}
	}
	if err == nil && counted {
		s.live.Add(1)
		obj = &countedObject{Object: obj, s: s}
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
// behind a front server that strips the repo prefix /rocky the way the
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
	active  atomic.Int64 // requests the handler has not returned from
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
		repo:  &config.Repo{Name: "rocky", Format: config.FormatRPM, Deny: o.deny},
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
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, RPM: config.RPM{IndexCache: o.indexCache}}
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
	h := http.StripPrefix("/rocky", g.fmt.Handler(g.repo))
	// The handler goes on after its answer (noteServed): settle waits for it.
	g.front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.active.Add(1)
		defer g.active.Add(-1)
		h.ServeHTTP(w, r)
	}))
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
	req, err := http.NewRequest(method, g.front.URL+"/rocky/"+p, nil)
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

// refused asks for a path whose fill must fail its hash check, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the hash matched), so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/rocky/" + p)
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
		if g.active.Load() != 0 {
			return false
		}
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

func (g *rig) id(upstream, key string) store.ID {
	return store.ID{Repo: "rocky", Upstream: upstream, Key: key}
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

// takeParseSlots takes every parse slot; free gives them back, once, and
// may be deferred so that a failing test does not leave a lookup waiting.
func (g *rig) takeParseSlots() (free func()) {
	for range maxParses {
		g.fmt.lookups.parses <- struct{}{}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for range maxParses {
				<-g.fmt.lookups.parses
			}
		})
	}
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

// baseOS is Rocky Linux's BaseOS root, the layout of §5.1.
const baseOS = "9/BaseOS/x86_64/os/"

var (
	helloR1 = rpmPkg{name: "km-hello", version: "1.0", release: "1.el9", arch: "x86_64", body: "KM-RPM-OK g1"}
	helloR2 = rpmPkg{name: "km-hello", version: "1.0", release: "2.el9", arch: "x86_64", body: "KM-RPM-OK g2"}
	dataPkg = rpmPkg{name: "km-data", version: "2.1", release: "1.el9", arch: "noarch", body: "KM data"}
)

// g1 is the first generation of the BaseOS root; g2 the one after a push,
// which adds release 2 of km-hello and drops release 1 (rpm spec §8.1).
func g1() repoTree { return repoTree{root: baseOS, pkgs: []rpmPkg{helloR1, dataPkg}} }
func g2() repoTree { return repoTree{root: baseOS, pkgs: []rpmPkg{helloR2, dataPkg}} }

// makecache does what dnf makecache does against the rig: the root's
// repomd.xml and its primary index, served and noted.
func (g *rig) makecache(d repoTree, b built) {
	g.t.Helper()
	g.want(d.root+repomdRel, http.StatusOK, "", "")
	g.want(b.primary, http.StatusOK, b.primaryBody, "")
}

// pkgPath is the path of a package of a root, in the default layout.
func pkgPath(d repoTree, p rpmPkg) string { return d.root + defaultHref(p) }

// generations returns the generations of a root's repomd.xml noted for an
// upstream, newest first, as a lookup sees them.
func (g *rig) generations(upstream, root string) []string {
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.generations(ctx, h.upstream(upstream), root)
	return g.fmt.gens.of(genKey{repo: g.repo.Name, upstream: upstream, root: root})
}
