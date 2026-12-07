package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/format/oci"
	"github.com/zone33hq/kissmirror/internal/format/raw"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// nopIndex is the engine's index here: the server never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error         { return nil }
func (nopIndex) Delete(_, _, _ string) error    { return nil }
func (nopIndex) Names(string) ([]string, error) { return nil, nil }
func (nopIndex) Ready() bool                    { return true }

// stubFormat stands for a format the server does not need to know about: the
// tests of the front door (panics, a stalled client) drive it directly.
type stubFormat struct {
	h *atomic.Pointer[http.HandlerFunc]
}

func (f stubFormat) Name() string              { return "stub" }
func (f stubFormat) PackageName(string) string { return "" }
func (f stubFormat) Guides() []guides.Template { return nil }
func (f stubFormat) Handler(*config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*f.h.Load())(w, r) })
}

// echoFormat stands for the oci format in the routing tests: it answers
// with the repo it was given and the path it received, which is what the
// router decides, and counts the request against its repo as a format does.
// A test that needs an oci answer to block sets the rig's ociStub.
type echoFormat struct {
	eng  *cache.Engine
	stub *atomic.Pointer[http.HandlerFunc]
}

func (echoFormat) Name() string              { return config.FormatOCI }
func (echoFormat) PackageName(string) string { return "" }
func (echoFormat) Guides() []guides.Template { return nil }
func (f echoFormat) Handler(repo *config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := f.stub.Load(); h != nil {
			(*h)(w, r)
			return
		}
		start := time.Now()
		w.Header().Set("X-Test-Prefix", format.Prefix(r, "none"))
		n, _ := io.WriteString(w, "repo="+repo.Name+" path="+r.URL.Path+"\n")
		f.eng.Record(r, repo.Name, cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Bytes: int64(n)}, time.Since(start))
	})
}

// logRecorder keeps the records a test asserts on.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *logRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *logRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *logRecorder) WithGroup(string) slog.Handler            { return h }

func (h *logRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

// find returns the attributes of the last record with that message.
func (h *logRecorder) find(msg string) (map[string]any, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.records) - 1; i >= 0; i-- {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		return attrs, true
	}
	return nil, false
}

// all returns the attributes of every record with that message, oldest
// first: what a test asks for when several requests are logged and it wants
// one of them by an attribute rather than by its place in the list.
func (h *logRecorder) all(msg string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for i := range h.records {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// rigOptions are what a test changes about the instance under it.
type rigOptions struct {
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
	Health     func() bool
	TLS        bool
	// TrustedProxies defaults to loopback, because that is where the tests
	// connect from and most of them are about what a proxy in front says. A
	// test about an untrusted peer sets it to an address nothing uses.
	TrustedProxies []string
	// LogRequests is `log.requests`; empty means the default, every request.
	LogRequests string
	// Dashboard, Status and Admin are the handlers of §11.2 and §11.3. The
	// server mounts whatever it is given; what they answer is their packages'
	// business, so the rig passes stubs.
	Dashboard, Status, Admin http.Handler
	AdminListen              string
	// AdminUI is the admin web UI of the step-3 spec, a stub here like the
	// three above: where it is mounted is the server's business, what it
	// answers is its package's.
	AdminUI http.Handler
	// Configure changes the configuration before the server is built: the
	// oci tests add repos, aliases, listeners and the default repo there.
	Configure func(*config.Config)
	// RealOCI serves oci repos with the oci format itself rather than with
	// echoFormat, for the tests that go through the whole stack.
	RealOCI bool
	// Auth builds the instance with an authz service over a real auth store
	// and audit log (auth spec §6): without it the server is the open one of
	// the earlier steps, which is what every older test here is about.
	Auth bool
	// MCP is the handler mounted at /_mcp, a stub like AdminUI.
	MCP http.Handler
	// Session stands for the admin UI's session lookup (Options.Session).
	Session func(*http.Request) (authz.Caller, bool)
}

// rig is a whole instance: a real engine over a real store, the raw format,
// the guides, and the server on a port the kernel chose.
type rig struct {
	t    *testing.T
	cfg  *config.Config
	eng  *cache.Engine
	st   *store.FS
	srv  *Server
	logs *logRecorder
	stub atomic.Pointer[http.HandlerFunc]
	// ociStub, when set, answers every request of echoFormat instead.
	ociStub atomic.Pointer[http.HandlerFunc]

	mu       sync.Mutex
	files    map[string]string
	hits     map[string]int
	methods  map[string]int // "<method> <path>": what a test that tells a HEAD from a GET reads
	outcomes []cache.Outcome

	client *http.Client
	served chan error

	// az, authDir and lim are the auth of an Auth rig: the service, the
	// data directory holding auth/ and audit/, and the limiter of failed
	// credentials, whose waits are recorded in holds instead of slept.
	az      *authz.Service
	audit   *audit.Log
	authDir string
	lim     *limiter.Limiter
	holds   []time.Duration
	// upHeaders is every header the upstream received, so that a test can
	// say that no client credential ever reached it (auth spec §6.4).
	upHeaders []http.Header
}

func newRig(t *testing.T, opts ...func(*rigOptions)) *rig {
	t.Helper()
	var o rigOptions
	for _, fn := range opts {
		fn(&o)
	}
	g := &rig{t: t, logs: &logRecorder{}, files: map[string]string{}, hits: map[string]int{}, methods: map[string]int{}}
	def := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "stub\n") })
	g.stub.Store(&def)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		g.methods[r.Method+" "+r.URL.Path]++
		g.upHeaders = append(g.upHeaders, r.Header.Clone())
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
	g.cfg = &config.Config{
		Listen: "127.0.0.1:0",
		Repos: []*config.Repo{
			{Name: "stubs", Format: "stub"},
			{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
				Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
				NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
			}}},
		},
	}
	if o.TrustedProxies == nil {
		o.TrustedProxies = []string{"127.0.0.1", "::1"}
	}
	if err := g.cfg.SetTrustedProxies(o.TrustedProxies); err != nil {
		t.Fatal(err)
	}
	g.cfg.Log.Requests = o.LogRequests
	if o.Configure != nil {
		o.Configure(g.cfg)
	}
	var caPEM []byte
	if o.TLS {
		var cert, key string
		cert, key, caPEM = selfSignedCert(t)
		g.cfg.TLS = config.TLS{Cert: cert, Key: key}
	}
	logger := slog.New(g.logs)
	reg := metrics.NewRegistry()
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: st, Index: nopIndex{}, Registry: reg,
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
		Logger: logger, OnRequest: g.record(RequestLog(logger, g.cfg.TrustsProxy, g.cfg.Log.Requests)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rawFormat := raw.New(format.Deps{Engine: g.eng, Index: nopIndex{}, Logger: logger})
	guideReg := guides.New()
	for _, tmpl := range rawFormat.Guides() {
		guideReg.Add(rawFormat.Name(), tmpl)
	}
	if o.Auth {
		g.setUpAuth(t)
	}
	if o.Admin != nil && o.AdminListen == "" {
		o.AdminListen = "127.0.0.1:0"
	}
	var ociFormat format.Format = echoFormat{eng: g.eng, stub: &g.ociStub}
	if o.RealOCI {
		ociFormat = oci.New(format.Deps{Engine: g.eng, Logger: logger})
	}
	g.srv, err = New(Options{
		Config: g.cfg, Engine: g.eng, Registry: reg, Logger: logger, Guides: guideReg,
		Formats: map[string]format.Format{
			config.FormatRaw: rawFormat, config.FormatOCI: ociFormat, "stub": stubFormat{h: &g.stub},
			// A hosted npm repo's front door (Plan R ruling R12): the stub
			// stands for the npm format.
			config.FormatNPM: stubFormat{h: &g.stub},
			// An hf repo's refusals (AI spec §5.4, survey U19).
			config.FormatHF: stubFormat{h: &g.stub},
			// A tunnel repo's stub format, for what /_metrics asks once one
			// is configured (tunnel spec §18.5).
			config.FormatTunnel: stubFormat{h: &g.stub},
		},
		Health:      o.Health,
		Dashboard:   o.Dashboard,
		Status:      o.Status,
		Admin:       o.Admin,
		AdminListen: o.AdminListen,
		AdminUI:     o.AdminUI,
		MCP:         o.MCP,
		Session:     o.Session,
		Authz:       g.az,
		Limiter:     g.lim,
		WriteGrace:  o.WriteGrace, WriteRate: o.WriteRate, WriteChunk: o.WriteChunk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.srv.Listen(); err != nil {
		t.Fatal(err)
	}
	g.served = make(chan error, 1)
	go func() { g.served <- g.srv.Serve(ctx) }()
	g.client = newClient(t, caPEM)
	t.Cleanup(func() {
		g.srv.Shutdown(ctx, 0, 5*time.Second)
		<-g.served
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

func (g *rig) setStub(h http.HandlerFunc) { g.stub.Store(&h) }

func (g *rig) setOCIStub(h http.HandlerFunc) { g.ociStub.Store(&h) }

func (g *rig) url(path string) string { return g.srv.URL() + path }

// get performs a GET on the instance and reads the whole body.
func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.try(http.MethodGet, path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

func (g *rig) try(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.url(path), nil)
	if err != nil {
		return nil, "", err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// prime fetches a raw path and waits for the object to be committed, so that
// the next request is a hit served from an *os.File.
func (g *rig) prime(repoPath, key string) {
	g.t.Helper()
	if resp, _ := g.get(repoPath); resp.StatusCode != http.StatusOK {
		g.t.Fatalf("GET %s: status %d", repoPath, resp.StatusCode)
	}
	id := store.ID{Repo: "tools", Upstream: "up", Key: key}
	eventually(g.t, "the commit of "+id.String(), func() bool {
		_, err := g.st.Stat(ctx, id)
		return err == nil
	})
}

// record keeps every outcome the engine reports before passing it to the
// real hook: a test about a transfer that was cut asserts what was recorded
// (the bytes, the abort), not only that a line was logged.
func (g *rig) record(next func(*http.Request, string, cache.Outcome, time.Duration)) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		g.mu.Lock()
		g.outcomes = append(g.outcomes, o)
		g.mu.Unlock()
		next(r, repo, o, took)
	}
}

// lastOutcome is what the engine recorded for the request that was answered
// last. It is read after the log line it belongs to has appeared, which is
// what requestLines waits for: the outcome is kept before the line is
// written.
func (g *rig) lastOutcome() cache.Outcome {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.outcomes) == 0 {
		g.t.Fatal("no request was answered")
	}
	return g.outcomes[len(g.outcomes)-1]
}

// requestLines is how many requests the log has recorded: what a test waits
// for when the client is the one that went away and has nothing to read.
func (g *rig) requestLines() int {
	g.logs.mu.Lock()
	defer g.logs.mu.Unlock()
	n := 0
	for _, r := range g.logs.records {
		if r.Message == "request" {
			n++
		}
	}
	return n
}

// eventually waits for something another goroutine brings about.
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
