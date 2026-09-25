package apt

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

func sum512(body string) string {
	s := sha512.Sum512([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- A small archive, built in Go ----
//
// The format never verifies a signature (spec §2), so the archives below
// carry a fake armored signature block: what is under test is the framing,
// the hash chain and the layouts, which a real signature would not change.

// deb is one binary package of a test archive.
type deb struct {
	name, version, arch, component string
	body                           string
	// filename overrides the Filename field, relative to the archive root:
	// Docker's dists/<suite>/pool/... layout. The default is
	// pool/<component>/<first letter>/<name>/<name>_<version>_<arch>.deb.
	filename string
}

func (d deb) path() string {
	if d.filename != "" {
		return d.filename
	}
	return fmt.Sprintf("pool/%s/%s/%s/%s_%s_%s.deb", d.component, d.name[:1], d.name, d.name, d.version, d.arch)
}

// dsc is one source package: its files, in pool/<component>/<p>/<name>/.
type dsc struct {
	name, component string
	files           map[string]string // file name → bytes
}

func (s dsc) dir() string { return fmt.Sprintf("pool/%s/%s/%s", s.component, s.name[:1], s.name) }

// suite describes one suite of a test archive, as an upstream publishes it.
type suite struct {
	root, name string // "" or "ubuntu/"; "kmtest"
	archs      []string
	components []string
	debs       []deb
	srcs       []dsc
	byHash     bool
	sha512     bool   // the release file lists SHA512 too, as apt-ftparchive writes it
	noSHA256   bool   // MD5Sum only, as some old third-party archives
	validUntil string // the Valid-Until field, "" for none
	crlf       bool   // the InRelease is written with CRLF line ends
	// broken is an InRelease that is not a clearsigned message at all.
	broken bool
	// only is the index compressions published: "" plain, ".gz", ".xz".
	only []string
}

// files builds the suite: the package files, every index in every
// compression with its by-hash copies, and the three release files. Paths are
// relative to the upstream's URL.
func (s suite) files() map[string]string {
	out := map[string]string{}
	for _, d := range s.debs {
		out[s.root+d.path()] = d.body
	}
	for _, src := range s.srcs {
		for n, b := range src.files {
			out[s.root+src.dir()+"/"+n] = b
		}
	}
	indexes := map[string]string{} // relative to dists/<suite>/
	for _, comp := range s.components {
		for _, arch := range s.archs {
			// A .udeb goes to the installer's index, as Debian publishes it:
			// <component>/debian-installer/binary-<arch>/Packages, which
			// exists only when the component has one.
			var b, udebs strings.Builder
			for _, d := range s.debs {
				if d.component != comp || (d.arch != arch && d.arch != "all") {
					continue
				}
				to := &b
				if strings.HasSuffix(d.path(), ".udeb") {
					to = &udebs
				}
				fmt.Fprintf(to, "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n"+
					"Description: the %s test package\n a continuation line\n .\n Filename: not/a/field.deb\n\n",
					d.name, d.version, d.arch, d.path(), len(d.body), sum(d.body), d.name)
			}
			indexes[comp+"/binary-"+arch+"/Packages"] = b.String()
			if udebs.Len() > 0 {
				indexes[comp+"/debian-installer/binary-"+arch+"/Packages"] = udebs.String()
			}
		}
		var b strings.Builder
		for _, src := range s.srcs {
			if src.component != comp {
				continue
			}
			fmt.Fprintf(&b, "Package: %s\nBinary: %s\nDirectory: %s\nChecksums-Sha256:\n", src.name, src.name, src.dir())
			names := make([]string, 0, len(src.files))
			for n := range src.files {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintf(&b, " %s %d %s\n", sum(src.files[n]), len(src.files[n]), n)
			}
			b.WriteString("\n")
		}
		indexes[comp+"/source/Sources"] = b.String()
	}
	listed := map[string]string{}
	for p, text := range indexes {
		for _, ext := range s.compressions() {
			listed[p+ext] = compress(text, ext)
		}
	}
	dists := s.root + "dists/" + s.name + "/"
	var paths []string
	for p, b := range listed {
		paths = append(paths, p)
		out[dists+p] = b
		if s.byHash {
			out[dists+dirOf(p)+"/by-hash/SHA256/"+sum(b)] = b
			if s.sha512 {
				out[dists+dirOf(p)+"/by-hash/SHA512/"+sum512(b)] = b
			}
		}
	}
	sort.Strings(paths)

	var rel strings.Builder
	fmt.Fprintf(&rel, "Origin: KissMirror test\nSuite: %s\nCodename: %s\nDate: Thu, 25 Sep 2026 10:00:00 UTC\n", s.name, s.name)
	if s.validUntil != "" {
		fmt.Fprintf(&rel, "Valid-Until: %s\n", s.validUntil)
	}
	if s.byHash {
		rel.WriteString("Acquire-By-Hash: yes\n")
	}
	fmt.Fprintf(&rel, "Architectures: %s\nComponents: %s\nDescription: a line\n", strings.Join(s.archs, " "), strings.Join(s.components, " "))
	rel.WriteString("MD5Sum:\n")
	for _, p := range paths {
		fmt.Fprintf(&rel, " %032x %d %s\n", len(p), len(listed[p]), p)
	}
	if !s.noSHA256 {
		rel.WriteString("SHA256:\n")
		for _, p := range paths {
			fmt.Fprintf(&rel, " %s %d %s\n", sum(listed[p]), len(listed[p]), p)
		}
	}
	if s.sha512 {
		rel.WriteString("SHA512:\n")
		for _, p := range paths {
			fmt.Fprintf(&rel, " %s %d %s\n", sum512(listed[p]), len(listed[p]), p)
		}
	}
	out[dists+"Release"] = rel.String()
	out[dists+"Release.gpg"] = "-----BEGIN PGP SIGNATURE-----\n\nZmFrZQ==\n-----END PGP SIGNATURE-----\n"
	out[dists+"InRelease"] = clearsign(rel.String(), s.crlf)
	if s.broken {
		out[dists+"InRelease"] = "this is not an InRelease\n"
	}
	return out
}

func (s suite) compressions() []string {
	if s.only != nil {
		return s.only
	}
	return []string{"", ".gz", ".xz"}
}

// ---- The fake upstream ----

// fakeUpstream serves an archive under /<base>/ and counts the requests of
// each path. publish adds a generation over the files already there, the way
// an archive push leaves the by-hash objects of the previous one.
type fakeUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	files  map[string]string // path below the base → body
	hits   map[string]int    // full request path → count
	down   bool              // every request fails with 500
	base   string            // "/debian/"
	served map[string]string // override: path → body served instead of files, for a mismatch
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, served: map[string]string{}, base: "/debian/"}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		p := strings.TrimPrefix(r.URL.Path, u.base)
		body, ok := u.files[p]
		if alt, bad := u.served[p]; bad {
			body, ok = alt, true
		}
		down := u.down
		u.mu.Unlock()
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
		// No Content-Type, not even a sniffed one: what the format labels a
		// file with when the upstream says nothing is under test.
		w.Header()["Content-Type"] = nil
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) publish(files map[string]string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for p, b := range files {
		u.files[p] = b
	}
}

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

// corrupt makes the upstream serve other bytes under a path.
func (u *fakeUpstream) corrupt(p, body string) {
	u.mu.Lock()
	u.served[p] = body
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

func (u *fakeUpstream) totalHits() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, c := range u.hits {
		n += c
	}
	return n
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

// replacingStore is the store as the engine sees it. Once replace names a
// key, every Open of it finds the copy replaced since it was looked up — its
// sidecar a revalidation ahead of the one the lookup read, which is what a
// concurrent 200 or 304 leaves — so that a page's Body is cache.ErrReplaced
// every time.
type replacingStore struct {
	*store.FS
	mu  sync.Mutex
	key string
}

func (s *replacingStore) replace(key string) {
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
}

func (s *replacingStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := s.FS.Open(ctx, id)
	s.mu.Lock()
	k := s.key
	s.mu.Unlock()
	if err == nil && k != "" && id.Key == k {
		ahead := *m
		ahead.CheckedAt = ahead.CheckedAt.Add(time.Second)
		m = &ahead
	}
	return obj, m, err
}

// rigOptions shape a rig.
type rigOptions struct {
	upstreams  []string // names, in order; default one, "up"
	ttl        time.Duration
	indexCache config.Size
	deny       []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /debian the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	opens   *replacingStore // st as the engine sees it
	repo    *config.Repo
	cfg     *config.Config
	fmt     *Format
	ups     map[string]*fakeUpstream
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
		t: t, st: st, opens: &replacingStore{FS: st}, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "debian", Format: config.FormatAPT, Deny: o.deny},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t)
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl},
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, APT: config.APT{IndexCache: o.indexCache}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.opens, Index: nopIndex{}, Registry: metrics.NewRegistry(),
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
	g.front = httptest.NewServer(http.StripPrefix("/debian", g.fmt.Handler(g.repo)))
}

func (g *rig) do(method, p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+"/debian/"+p, nil)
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
// before anything was sent, a broken transfer when the body was streaming —
// the engine withholds the last byte until the check passed, so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/debian/" + p)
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
	return store.ID{Repo: "debian", Upstream: upstream, Key: key}
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, g.id(upstream, key))
	return err == nil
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

// ---- The archive most tests use ----

const kmSuite = "kmtest"

// helloAmd64 and the others are the packages of the default archive: an
// arch-specific binary for two architectures, an arch-independent one, and a
// source package.
var (
	helloAmd64 = deb{name: "km-hello", version: "1.0", arch: "amd64", component: "main", body: "KM-APT-OK g1 amd64"}
	helloArm64 = deb{name: "km-hello", version: "1.0", arch: "arm64", component: "main", body: "KM-APT-OK g1 arm64"}
	dataAll    = deb{name: "km-data", version: "1.0", arch: "all", component: "main", body: "KM data g1"}
	helloSrc   = dsc{name: "km-hello", component: "main", files: map[string]string{
		"km-hello_1.0.dsc":    "Format: 3.0 (native)\nSource: km-hello\n",
		"km-hello_1.0.tar.xz": "the source tarball g1",
	}}
)

// g1 is the first generation of the default archive, with by-hash.
func g1() suite {
	return suite{
		name: kmSuite, archs: []string{"amd64", "arm64"}, components: []string{"main"},
		debs: []deb{helloAmd64, helloArm64, dataAll}, srcs: []dsc{helloSrc}, byHash: true,
	}
}

// g2 is the archive after a push: new versions, new indexes, a new InRelease.
func g2() suite {
	s := g1()
	s.debs = []deb{
		{name: "km-hello", version: "1.1", arch: "amd64", component: "main", body: "KM-APT-OK g2 amd64"},
		{name: "km-hello", version: "1.1", arch: "arm64", component: "main", body: "KM-APT-OK g2 arm64"},
		{name: "km-data", version: "1.1", arch: "all", component: "main", body: "KM data g2"},
	}
	return s
}

// indexPath is the path of an index file of the default suite.
func indexPath(rel string) string { return "dists/" + kmSuite + "/" + rel }

// update does what apt-get update does against the rig: the InRelease, then
// the xz Packages of each architecture and the xz Sources, by hash when
// the suite says so.
func (g *rig) update(s suite) {
	g.t.Helper()
	files := s.files()
	g.want(s.root+"dists/"+s.name+"/InRelease", http.StatusOK, files[s.root+"dists/"+s.name+"/InRelease"], "")
	for _, comp := range s.components {
		rels := []string{comp + "/source/Sources.xz"}
		for _, a := range s.archs {
			rels = append(rels, comp+"/binary-"+a+"/Packages.xz")
		}
		for _, rel := range rels {
			body := files[s.root+"dists/"+s.name+"/"+rel]
			p := s.root + "dists/" + s.name + "/" + rel
			if s.byHash {
				p = s.root + "dists/" + s.name + "/" + dirOf(rel) + "/by-hash/SHA256/" + sum(body)
			}
			g.want(p, http.StatusOK, body, "")
		}
	}
}
