package cache

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// fakeUpstream is a scriptable upstream: a handler per path, a count of the
// requests each path received, a switch that makes everything fail, and a
// network that can be cut.
type fakeUpstream struct {
	*httptest.Server
	net      *cuttable
	conns    atomic.Int32 // TCP connections accepted
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	hits     map[string]int
	seen     []*http.Request
	down     bool
}

func newUpstream(t *testing.T) *fakeUpstream { return newFakeUpstream(t, upstreamSpec{}) }

// newFakeUpstream is newUpstream, over TLS when s.tls is set, and speaking
// HTTP/2 when s.h2 is also set: the certificate is the one every httptest TLS
// server shares, which the rig's egress trusts.
func newFakeUpstream(t *testing.T, s upstreamSpec) *fakeUpstream {
	u := &fakeUpstream{handlers: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		u.seen = append(u.seen, r.Clone(context.Background()))
		h, down := u.handlers[r.URL.Path], u.down
		u.mu.Unlock()
		switch {
		case down:
			w.WriteHeader(http.StatusInternalServerError)
		case h == nil:
			http.NotFound(w, r)
		default:
			h(w, r)
		}
	}))
	u.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			u.conns.Add(1)
		}
	}
	u.net = newCuttable(u.Listener)
	u.Listener = u.net
	if s.tls {
		u.EnableHTTP2 = s.h2
		u.StartTLS()
	} else {
		u.Start()
	}
	t.Cleanup(u.Close)
	// Registered after u.Close, so run before it: what the cut holds is let
	// go first.
	t.Cleanup(u.net.release)
	return u
}

// cut cuts the upstream's network (see cuttable).
func (u *fakeUpstream) cut() { u.net.cut() }

// cuttable is a listener whose network can be cut the way a partition or a
// `docker network disconnect` cuts it: the connections already open stay
// open but carry nothing more in either direction — a read gets no byte, a
// write never leaves — and a new connection fails at once. Nothing is closed,
// so no FIN or RST tells the client: exactly what a pooled connection sees
// when the route to its peer disappears.
type cuttable struct {
	net.Listener
	cutOnce, releaseOnce sync.Once
	cutC                 chan struct{} // closed by cut
	released             chan struct{} // closed at the end of the test, to let everything go
}

func newCuttable(l net.Listener) *cuttable {
	return &cuttable{Listener: l, cutC: make(chan struct{}), released: make(chan struct{})}
}

func (l *cuttable) cut()     { l.cutOnce.Do(func() { close(l.cutC) }) }
func (l *cuttable) release() { l.releaseOnce.Do(func() { close(l.released) }) }

func (l *cuttable) isCut() bool {
	select {
	case <-l.cutC:
		return true
	default:
		return false
	}
}

func (l *cuttable) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.isCut() {
			// A dial after the cut fails at once, as ENETUNREACH does: the
			// connection is dropped before a byte is exchanged.
			c.Close()
			continue
		}
		return &cuttableConn{Conn: c, l: l}, nil
	}
}

type cuttableConn struct {
	net.Conn
	l *cuttable
}

// Read blocks for good once the network is cut. A read already waiting when
// the cut comes returns what the kernel had, and that is thrown away: a byte
// the client sent after the cut never reached the server.
func (c *cuttableConn) Read(p []byte) (int, error) {
	if !c.l.isCut() {
		n, err := c.Conn.Read(p)
		if !c.l.isCut() {
			return n, err
		}
	}
	<-c.l.released
	return 0, net.ErrClosed
}

func (c *cuttableConn) Write(p []byte) (int, error) {
	if c.l.isCut() {
		<-c.l.released
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

// notFoundWithAPage answers a path with the kind of 5 KiB error page a
// repository manager sends, which nothing reads.
func (u *fakeUpstream) notFoundWithAPage(path string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("not here ", 600), http.StatusNotFound)
	})
}

func (u *fakeUpstream) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

// serve answers path with body, an ETag and a Last-Modified, and honours
// conditional requests.
func (u *fakeUpstream) serve(path, body string) {
	etag := `"` + sum(body)[:16] + `"`
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", "Wed, 29 May 2024 15:37:47 GMT")
		w.Header().Set("Content-Type", "application/x-test")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

func (u *fakeUpstream) remove(path string) { u.handle(path, nil) }

func (u *fakeUpstream) setDown(down bool) {
	u.mu.Lock()
	u.down = down
	u.mu.Unlock()
}

func (u *fakeUpstream) hitsOf(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

// totalHits is the number of requests the upstream received, all paths
// together.
func (u *fakeUpstream) totalHits() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.seen)
}

func (u *fakeUpstream) lastRequest() *http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.seen[len(u.seen)-1]
}

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// clock is a time source that tests move by hand.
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

// rig is an engine over a real store and a real index, behind a front
// server, with its fake upstreams.
type rig struct {
	t       *testing.T
	eng     *Engine
	st      *store.FS
	ix      *index.Index
	reg     *metrics.Registry
	tallies *metrics.Tallies
	events  *metrics.Events
	clock   *clock
	repo    *config.Repo   // the first repo, which most tests have alone
	repos   []*config.Repo // every repo, in order
	ups     map[string]*fakeUpstream
	front   *httptest.Server
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name  string
	names []string
	tls   bool         // served over https, with a certificate the rig trusts
	h2    bool         // and over HTTP/2, which needs tls
	auth  *config.Auth // the upstream's own credentials; nil for none
}

// repoSpec declares one repo of a rig and its upstreams. Upstream names are
// unique across the rig, so that g.ups and g.upstream need no repo.
type repoSpec struct {
	name string
	ups  []upstreamSpec
}

// testRoutes maps a path prefix of the front server to the engine entry
// point that a test file exercises. Each test file registers its own.
var testRoutes = map[string]func(g *rig, w http.ResponseWriter, r *http.Request, rest string){}

// newRig builds a raw repo "tools" with the given upstreams, in order, and a
// front server that dispatches over testRoutes.
func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	return newRigOf(t, repoSpec{name: "tools", ups: specs})
}

// newRigOf builds a rig of several repos: what a blob held by one repo and
// asked through another needs (OCI spec §6.1).
func newRigOf(t *testing.T, repos ...repoSpec) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ix: ix, reg: metrics.NewRegistry(), tallies: metrics.NewTallies(), events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}, ups: map[string]*fakeUpstream{},
	}
	var egress config.Egress
	for _, rs := range repos {
		repo := &config.Repo{Name: rs.name, Format: config.FormatRaw}
		for _, s := range rs.ups {
			u := newFakeUpstream(t, s)
			if s.tls && egress.CAFile == "" {
				egress.CAFile = filepath.Join(dir, "ca.pem")
				pemCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: u.Certificate().Raw})
				if err := os.WriteFile(egress.CAFile, pemCert, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g.ups[s.name] = u
			repo.Upstreams = append(repo.Upstreams, &config.Upstream{
				Name: s.name, URL: u.URL + "/", Names: s.names, Auth: s.auth,
				TTL: config.TTL{D: time.Hour}, NotFoundTTL: config.Duration(10 * time.Minute), MaxDownloads: 8,
			})
		}
		g.repos = append(g.repos, repo)
	}
	g.repo = g.repos[0]
	g.eng, err = New(Options{
		Config: &config.Config{Repos: g.repos, Egress: egress}, Store: st, Index: ix,
		Registry: g.reg, Tallies: g.tallies, Events: g.events, Now: g.clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.front = httptest.NewServer(http.HandlerFunc(g.route))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		ix.Close()
		st.Close()
	})
	return g
}

func (g *rig) route(w http.ResponseWriter, r *http.Request) {
	for prefix, serve := range testRoutes {
		if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
			serve(g, w, r, rest)
			return
		}
	}
	http.NotFound(w, r)
}

func (g *rig) upstream(name string) *config.Upstream {
	for _, repo := range g.repos {
		for _, up := range repo.Upstreams {
			if up.Name == name {
				return up
			}
		}
	}
	g.t.Fatalf("no upstream %q", name)
	return nil
}

// get performs a GET on the front server and returns the response and its
// body. A body that breaks halfway gives err.
func (g *rig) get(path string, header ...string) (resp *http.Response, body string, err error) {
	g.t.Helper()
	return g.do(http.MethodGet, path, header...)
}

func (g *rig) do(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.front.URL+path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// getHTTP10 speaks HTTP/1.0 to the front server by hand, the way an old
// client does: no chunking, and a body that ends with the connection.
func (g *rig) getHTTP10(path string) (*http.Response, string, error) {
	g.t.Helper()
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		g.t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s HTTP/1.0\r\nHost: %s\r\n\r\n", path, u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// fullStore is a store whose disk has no room left.
type fullStore struct{ store.Store }

func (fullStore) TempFile() (*os.File, error) {
	return nil, &os.PathError{Op: "open", Path: "tmp/dl", Err: syscall.ENOSPC}
}

// noReuse never reuses a connection. Go retries an idempotent request whose
// reused connection the server dropped before answering — which is exactly
// what an aborted transfer looks like — and that retry would reach the
// upstream a second time. A test that counts upstream requests around an
// abort asks through this client instead.
var noReuse = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// getOnce performs a GET that is never retried.
func (g *rig) getOnce(path string) (*http.Response, string, error) {
	g.t.Helper()
	resp, err := noReuse.Get(g.front.URL + path)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// mustGet is get for the cases where nothing may go wrong.
func (g *rig) mustGet(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.get(path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

// counts returns the tallies of the repo once n client requests have been
// counted. A request is counted when its handler returns, which can be a
// moment after the client received the last byte.
func (g *rig) counts(n int64) metrics.Counts {
	g.t.Helper()
	eventually(g.t, "the requests to be counted", func() bool { return g.tallies.Snapshot()["tools"].ClientRequests >= n })
	return g.tallies.Snapshot()["tools"]
}

// prime fetches path and waits until the object is committed: the last byte
// reaches the client a moment before the commit, and a request that comes in
// between joins the download instead of hitting the store.
func (g *rig) prime(path string, id store.ID) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.mustGet(path)
	eventually(g.t, "the commit of "+id.String(), func() bool { return g.held(id) })
	g.settle() // the fill is still in the table for a moment after its commit
	return resp, body
}

func (g *rig) held(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

// settle waits until the engine's tables of work in progress are empty. A
// fill outlives the client it answered — it leaves the table after the
// answer, not before — and a request that arrives in between joins it
// instead of asking the upstream, which would hide what a test is counting.
func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the work in progress to leave the tables", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return len(g.eng.fills) == 0 && len(g.eng.flights) == 0 && len(g.eng.confirms) == 0
	})
}

// advance moves the test clock forward, once nothing is in flight. A fill
// answers under the clock it started with: a request that joined it after the
// jump would be answered as if no time had passed, which no client can ever
// see with a clock that moves by itself.
func (g *rig) advance(d time.Duration) {
	g.t.Helper()
	g.settle()
	g.clock.advance(d)
}

// tmpIsEmpty reports whether no download left a temporary file behind.
func (g *rig) tmpIsEmpty() bool {
	left, _ := os.ReadDir(filepath.Join(g.st.Root(), "tmp"))
	return len(left) == 0
}

func rawID(upstream, key string) store.ID {
	return store.ID{Repo: "tools", Upstream: upstream, Key: key}
}

// eventually waits for a condition that another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
