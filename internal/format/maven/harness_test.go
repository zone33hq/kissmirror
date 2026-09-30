package maven

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

func sha256Of(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

func sha1Of(body string) string {
	s := sha1.Sum([]byte(body))
	return hex.EncodeToString(s[:])
}

// computeSum is the digest a metadata checksum file holds (§4.2) of b.
func computeSum(algo string, b []byte) string {
	sum, err := digest(algo, bytes.NewReader(b))
	if err != nil {
		panic(err)
	}
	return sum
}

// testDeps are the deps of a format that serves nothing: PackageName and
// the guides need no engine.
func testDeps() format.Deps { return format.Deps{} }

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ the way Maven Central
// does: an ETag, conditional requests, 404 for what it does not have. A
// path in redirects answers 303 to another URL, as the Gradle Plugin
// Portal does. It counts the requests of each path.
type fakeUpstream struct {
	*httptest.Server
	mu        sync.Mutex
	files     map[string]string // path below the base → body
	redirects map[string]string // path below the base → absolute URL
	hits      map[string]int    // path below the base → count
	down      bool              // every request fails with 500
	base      string            // "/up/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, redirects: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, u.base)
		u.mu.Lock()
		u.hits[p]++
		body, ok := u.files[p]
		to, redirected := u.redirects[p]
		down := u.down
		u.mu.Unlock()
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case redirected:
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		etag := `"` + sha256Of(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header()["Content-Type"] = nil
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

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

func (u *fakeUpstream) redirect(p, to string) {
	u.mu.Lock()
	u.redirects[p] = to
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
	return u.hits[p]
}

// asked lists the paths below the base the upstream was asked for, sorted.
func (u *fakeUpstream) asked() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for p := range u.hits {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// publish puts an artifact on an upstream with the checksum files named in
// sums ("sha1", "sha256", "md5"), each computed from the body.
func (u *fakeUpstream) publish(p, body string, sums ...string) {
	u.put(p, body)
	for _, a := range sums {
		u.put(p+"."+a, computeSum(a, []byte(body)))
	}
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
	upstreams []string // names, in order; default one, "up"
	names     map[string][]string
	fileHosts map[string][]string
	ttl       time.Duration // default 10m; -1 for 0
	deny      []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /maven the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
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
	switch o.ttl {
	case 0:
		o.ttl = 10 * time.Minute
	case -1:
		o.ttl = 0
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "maven", Format: config.FormatMaven, Deny: o.deny},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t, "/"+name+"/")
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl}, Names: o.names[name],
			FileHosts: o.fileHosts[name], NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: st, Index: nopIndex{}, Registry: g.reg,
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

// restart builds a new format over the same engine and store, as a restart
// of the process leaves it: the events raised are forgotten.
func (g *rig) restart() {
	if g.front != nil {
		g.front.Close()
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Config: g.cfg})
	g.front = httptest.NewServer(http.StripPrefix("/maven", g.fmt.Handler(g.repo)))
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
	req, err := http.NewRequest(method, g.front.URL+"/maven/"+p, nil)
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

// refused asks for a path whose fill must fail its check, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the check passed).
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/maven/" + p)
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
	return store.ID{Repo: "maven", Upstream: upstream, Key: key}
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

// keys lists the keys the store holds, sorted, as upstream:key.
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

const (
	lang3Dir  = "org/apache/commons/commons-lang3/3.17.0/"
	lang3Jar  = lang3Dir + "commons-lang3-3.17.0.jar"
	lang3Pom  = lang3Dir + "commons-lang3-3.17.0.pom"
	lang3Meta = "org/apache/commons/commons-lang3/maven-metadata.xml"
	jarBody   = "PK\x03\x04 KM-MAVEN-OK commons-lang3"
	pomBody   = "<project><artifactId>commons-lang3</artifactId></project>"
	metaG1    = "<metadata><versioning><latest>3.17.0</latest><versions><version>3.17.0</version></versions></versioning></metadata>"
	metaG2    = "<metadata><versioning><latest>3.18.0</latest><versions><version>3.17.0</version><version>3.18.0</version></versions></versioning></metadata>"
)
