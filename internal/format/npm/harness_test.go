package npm

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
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

// seen is one request the fake registry received, with what npm spec §4.6
// is about: the Authorization header it carried.
type seen struct {
	method, path, rawPath, query string
	accept, auth, contentType    string
	contentEncoding, ifNoneMatch string
	body                         string
}

// fakeRegistry is a scriptable npm registry: full and abbreviated documents
// that honour If-None-Match, tarballs, and a log of every request.
type fakeRegistry struct {
	*httptest.Server
	mu       sync.Mutex
	docs     map[string]string // decoded path -> full document
	abbrevs  map[string]string // decoded path -> abbreviated document
	files    map[string][]byte // decoded path -> tarball
	handlers map[string]http.HandlerFunc
	log      []seen
}

func newRegistry(t *testing.T) *fakeRegistry {
	u := &fakeRegistry{
		docs: map[string]string{}, abbrevs: map[string]string{}, files: map[string][]byte{},
		handlers: map[string]http.HandlerFunc{},
	}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.log = append(u.log, seen{
			method: r.Method, path: r.URL.Path, rawPath: r.URL.RawPath, query: r.URL.RawQuery,
			accept: r.Header.Get("Accept"), auth: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"), contentEncoding: r.Header.Get("Content-Encoding"),
			ifNoneMatch: r.Header.Get("If-None-Match"), body: string(body),
		})
		h := u.handlers[r.URL.Path]
		full, hasDoc := u.docs[r.URL.Path]
		abbrev, hasAbbrev := u.abbrevs[r.URL.Path]
		file, hasFile := u.files[r.URL.Path]
		u.mu.Unlock()
		switch {
		case h != nil:
			h(w, r)
		case hasDoc:
			doc, ctype := full, "application/json"
			if hasAbbrev && strings.Contains(r.Header.Get("Accept"), installAccept) {
				doc, ctype = abbrev, installAccept
			}
			etag := `"` + sum256([]byte(doc))[:16] + `"`
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Type", ctype)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, doc)
		case hasFile:
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(file)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeRegistry) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

// requests returns the requests received for a decoded path, "" for all.
func (u *fakeRegistry) requests(path string) []seen {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []seen
	for _, s := range u.log {
		if path == "" || s.path == path {
			out = append(out, s)
		}
	}
	return out
}

func (u *fakeRegistry) count(path string) int { return len(u.requests(path)) }

// hashes says which of dist.integrity and dist.shasum a published version
// carries (npm spec §4.4).
type hashes int

const (
	withBoth hashes = iota
	withSHA512
	withSHA1
	withNeither
	withWrongSHA512
	withWrongSHA1
)

// published is one version the fake serves.
type published struct {
	version string
	hashes  hashes
}

// publish puts a package on the registry: a full document with fields this
// version does not know at every level, an abbreviated one, and one tarball
// per version whose bytes name the version. Tarball URLs are absolute, on
// the registry's own host, in the public registry's shape.
func (u *fakeRegistry) publish(name string, versions ...published) {
	full := map[string]any{
		"_id": name, "name": name, "_rev": "3-abc",
		"a-future-field": map[string]any{"kept": true},
		"time":           map[string]any{"created": "2026-01-01T00:00:00.000Z"},
	}
	abbrev := map[string]any{"name": name, "modified": "2026-01-01T00:00:00.000Z"}
	fv, av := map[string]any{}, map[string]any{}
	tags := map[string]any{}
	for _, p := range versions {
		file := unscoped(name) + "-" + p.version + ".tgz"
		bytes := []byte("tarball of " + name + "@" + p.version)
		u.mu.Lock()
		u.files["/"+name+"/-/"+file] = bytes
		u.mu.Unlock()
		dist := map[string]any{"tarball": u.URL + "/" + name + "/-/" + file, "fileCount": 1, "future-dist-field": "kept"}
		switch p.hashes {
		case withBoth:
			dist["integrity"], dist["shasum"] = sri512(bytes), sum1(bytes)
		case withSHA512:
			dist["integrity"] = sri512(bytes)
		case withSHA1:
			dist["shasum"] = sum1(bytes)
		case withWrongSHA512:
			dist["integrity"] = sri512([]byte("something else"))
		case withWrongSHA1:
			dist["shasum"] = sum1([]byte("something else"))
		}
		fv[p.version] = map[string]any{"name": name, "version": p.version, "description": "v" + p.version, "dist": dist, "future-version-field": 1}
		av[p.version] = map[string]any{"name": name, "version": p.version, "dist": dist}
		tags["latest"] = p.version
	}
	full["versions"], abbrev["versions"] = fv, av
	full["dist-tags"], abbrev["dist-tags"] = tags, tags
	fb, _ := json.Marshal(full)
	ab, _ := json.Marshal(abbrev)
	u.mu.Lock()
	u.docs["/"+name] = string(fb)
	u.abbrevs["/"+name] = string(ab)
	u.mu.Unlock()
}

// alter replaces the bytes of a tarball, as a compromised or broken
// upstream would.
func (u *fakeRegistry) alter(path string, b []byte) {
	u.mu.Lock()
	u.files[path] = b
	u.mu.Unlock()
}

// setDoc serves a full document as written, for the tests that need one
// the publish helper would not make.
func (u *fakeRegistry) setDoc(name, doc string) {
	u.mu.Lock()
	u.docs["/"+name] = doc
	u.mu.Unlock()
}

func sri512(b []byte) string {
	s := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

func sum1(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func sum256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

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

// noIndexer is the engine's index; what it writes is not what these tests
// are about.
type noIndexer struct{}

func (noIndexer) Upsert(index.Row) error      { return nil }
func (noIndexer) Delete(_, _, _ string) error { return nil }

// answer is one call of cache.Options.OnRequest: every request is recorded
// exactly once, by the engine or by the format.
type answer struct {
	path, method string
	out          cache.Outcome
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name     string
	names    []string // pinned names
	services bool
	auth     *config.Auth
	ttl      time.Duration
}

// aliasPrefix is the Nexus-shaped alias the rig's front answers under as
// well as /npm (OCI spec §4.4).
const aliasPrefix = "/repository/npm-group"

// rig is the format over a real engine, a real store and fake registries,
// behind a front server that strips the repo prefix the way the server does
// and passes an alias's prefix the way it does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	fmt     *Format
	ups     map[string]*fakeRegistry
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	trust   bool // whether the front's peers are trusted proxies
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeRegistry{}, events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "npm", Format: config.FormatNPM},
	}
	for _, s := range specs {
		u := newRegistry(t)
		g.ups[s.name] = u
		ttl := s.ttl
		if ttl == 0 {
			ttl = time.Hour
		}
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			// The url of an npm upstream is the registry's root, as npm's own
			// `registry` setting is, and it always ends in "/".
			Name: s.name, URL: u.URL + "/", Names: s.names, Auth: s.auth, Services: s.services,
			TTL: config.TTL{D: ttl}, NotFoundTTL: config.Duration(10 * time.Minute), MaxDownloads: 8,
		})
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: noIndexer{}, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, o cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, method: r.Method, out: o})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.fmt = New(format.Deps{
		Engine: g.eng, Events: g.events, Now: g.clock.now,
		Trusted: func(string) bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.trust
		},
	})
	h := g.fmt.Handler(g.repo)
	repo := http.StripPrefix("/npm", h)
	alias := http.StripPrefix(aliasPrefix, h)
	g.front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, aliasPrefix+"/") {
			alias.ServeHTTP(w, format.WithPrefix(r, aliasPrefix))
			return
		}
		repo.ServeHTTP(w, r)
	}))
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
// header is pairs of name and value; a "Host" pair sets the request's host.
func (g *rig) do(method, path, body string, header ...string) (*http.Response, string) {
	g.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, g.front.URL+path, rd)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
			continue
		}
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp, string(b)
}

// try is a request whose transfer may be cut: it reports the status and
// the error of reading the body, where do fails the test.
func (g *rig) try(method, path string) (int, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return resp.StatusCode, err
}

func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path, "", header...)
}

// abbrevHeader is what an installer sends for a document.
var abbrevHeader = []string{"Accept", "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*"}

// settle waits until the engine has no download in progress.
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

// committed waits for an object to be in the store and returns its sidecar.
func (g *rig) committed(upstream, key string) *store.Meta {
	g.t.Helper()
	id := store.ID{Repo: "npm", Upstream: upstream, Key: key}
	var m *store.Meta
	eventually(g.t, "the commit of "+id.String(), func() bool {
		var err error
		m, err = g.st.Stat(ctx, id)
		return err == nil
	})
	g.settle()
	return m
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, store.ID{Repo: "npm", Upstream: upstream, Key: key})
	return err == nil
}

func (g *rig) heldKeys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Upstream+"/"+m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// recorded returns the answers recorded for a path as the client wrote it.
func (g *rig) recorded(path string) []answer {
	path = strings.TrimPrefix(path, "/npm")
	path = strings.TrimPrefix(path, aliasPrefix)
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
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

// recordedOnce asserts that a path was answered exactly once, and returns it.
func (g *rig) recordedOnce(path string) answer {
	g.t.Helper()
	eventually(g.t, "the answer for "+path+" to be recorded", func() bool { return len(g.recorded(path)) >= 1 })
	got := g.recorded(path)
	if len(got) != 1 {
		g.t.Fatalf("%s: recorded %d times, want once: %+v", path, len(got), got)
	}
	return got[0]
}

// eventsSaying returns the events whose message contains s.
func (g *rig) eventsSaying(s string) []metrics.Event {
	var out []metrics.Event
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, s) {
			out = append(out, e)
		}
	}
	return out
}

// eventually waits for a condition another goroutine brings about. Nothing
// in these tests sleeps to synchronise.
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

// tokenAuth builds a resolved bearer credential through the configuration
// loader, the only way to set its secret.
func tokenAuth(t *testing.T, token string) *config.Auth {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.yaml")
	text := "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x.example/\", auth: { token_env: TOK } } ] } }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(k string) (string, bool) { return token, k == "TOK" }})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Repo("tools").Upstreams[0].Auth
}
