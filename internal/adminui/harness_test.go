package adminui

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/glob"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// testPassword is root's configured secret in every rig. The tests assert
// that it never reaches a page or a log line.
const testPassword = "correct horse battery staple"

// fakeService is admin.Service over a slice: the UI's tests cover rendering
// and the flows, and the semantics of a purge are the service's own tests'
// (step-3 spec §7). It records every request so that a test can assert what
// the UI asked for.
type fakeService struct {
	mu      sync.Mutex
	ready   bool
	objects []admin.Object
	blobs   []admin.Blob

	queries     []admin.ObjectsQuery
	searches    []string
	purges      []admin.PurgeRequest
	invalidates []admin.InvalidateRequest
	cleanups    []string

	// purgeFailAfter makes a purge stop with an error after deleting that
	// many objects, as the API's partial purge does; 0 never fails.
	purgeFailAfter int
	cleanupErr     error
}

func (f *fakeService) Ready() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready
}

func (f *fakeService) Objects(ctx context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	if q.Repo == "" {
		return admin.ObjectsResult{}, fmt.Errorf("%w: repo is required", admin.ErrInvalid)
	}
	if q.Glob == "[" {
		return admin.ObjectsResult{}, fmt.Errorf("%w: glob %q is malformed", admin.ErrInvalid, q.Glob)
	}
	source, err := f.source(q.Walk)
	if err != nil {
		return admin.ObjectsResult{}, err
	}
	return result(source, f.match(q.Repo, q.Upstream, q.Glob, q.Limit)), nil
}

func (f *fakeService) Search(ctx context.Context, text string, limit int, walk bool) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, text)
	source, err := f.source(walk)
	if err != nil {
		return admin.ObjectsResult{}, err
	}
	var out []admin.Object
	for _, o := range f.objects {
		if strings.Contains(o.Key, text) || strings.Contains(o.Name, text) {
			out = append(out, o)
			if limit > 0 && len(out) == limit {
				break
			}
		}
	}
	return result(source, out), nil
}

func (f *fakeService) Blobs(ctx context.Context, after string, limit int, walk bool) (admin.BlobsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	source, err := f.source(walk)
	if err != nil {
		return admin.BlobsResult{}, err
	}
	res := admin.BlobsResult{Source: source, Blobs: []admin.Blob{}}
	for _, b := range f.blobs {
		if b.Hex > after {
			res.Blobs = append(res.Blobs, b)
			if limit > 0 && len(res.Blobs) == limit {
				break
			}
		}
	}
	res.Count = len(res.Blobs)
	return res, nil
}

func (f *fakeService) Purge(ctx context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purges = append(f.purges, req)
	if !f.ready && !req.Walk {
		return admin.PurgeResult{}, admin.ErrIndexNotReady
	}
	victims := f.selected(req.Repo, req.Upstream, req.Glob, req.All, req.Keys)
	res := admin.PurgeResult{Source: "index", Configured: true}
	for _, o := range victims {
		if f.purgeFailAfter > 0 && res.Deleted == f.purgeFailAfter {
			return res, fmt.Errorf("admin: purge %s/%s/%s: disk on fire", o.Repo, o.Upstream, o.Key)
		}
		f.objects = slices.DeleteFunc(f.objects, func(x admin.Object) bool {
			return x.Repo == o.Repo && x.Upstream == o.Upstream && x.Key == o.Key
		})
		res.Deleted++
		res.Bytes += o.Size
	}
	return res, nil
}

func (f *fakeService) Invalidate(ctx context.Context, req admin.InvalidateRequest) (admin.InvalidateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidates = append(f.invalidates, req)
	if !f.ready && !req.Walk {
		return admin.InvalidateResult{}, admin.ErrIndexNotReady
	}
	n := len(f.selected(req.Repo, req.Upstream, req.Glob, false, req.Keys))
	return admin.InvalidateResult{Source: "index", Invalidated: n}, nil
}

func (f *fakeService) Cleanup(ctx context.Context, reason string) (admin.CleanupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanups = append(f.cleanups, reason)
	if f.cleanupErr != nil {
		return admin.CleanupResult{}, f.cleanupErr
	}
	if !f.ready {
		return admin.CleanupResult{}, admin.ErrIndexNotReady
	}
	return admin.CleanupResult{Cleanup: json.RawMessage(
		`{"reason":"admin","deleted":3,"bytes":4096,"by_rule":{"unused":{"deleted":3,"bytes":4096}},"failed":0}`)}, nil
}

func (f *fakeService) source(walk bool) (string, error) {
	if walk {
		return "store", nil
	}
	if !f.ready {
		return "", admin.ErrIndexNotReady
	}
	return "index", nil
}

func (f *fakeService) match(repo, upstream, pattern string, limit int) []admin.Object {
	var out []admin.Object
	for _, o := range f.objects {
		if o.Repo != repo || (upstream != "" && o.Upstream != upstream) || (pattern != "" && !glob.Match(pattern, o.Key)) {
			continue
		}
		out = append(out, o)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}

func (f *fakeService) selected(repo, upstream, pattern string, all bool, keys []string) []admin.Object {
	if len(keys) == 0 {
		return f.match(repo, upstream, pattern, 0)
	}
	var out []admin.Object
	for _, o := range f.match(repo, upstream, "", 0) {
		if slices.Contains(keys, o.Key) {
			out = append(out, o)
		}
	}
	return out
}

func result(source string, objs []admin.Object) admin.ObjectsResult {
	return admin.ObjectsResult{Source: source, Count: len(objs), Objects: append([]admin.Object{}, objs...)}
}

// fakeTemplate is a guide: this package does not import a format.
type fakeTemplate struct{ env string }

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return "Use " + f.env }

// Render gives an anonymous snippet and a "with a token" one, which carries
// the <TOKEN> placeholder unless Data.Token is set, as lane D's are written.
func (f fakeTemplate) Render(d guides.Data) (guides.Guide, error) {
	token := d.Token
	if token == "" {
		token = "<TOKEN>"
	}
	return guides.Guide{Purpose: "Point " + f.env + " here.", Title: "Use " + f.env, Snippets: []guides.Snippet{
		{ID: f.env + ".conf", Title: "anonymous", Body: "index = " + d.Host + "/" + d.Repo.Name + "/"},
		{ID: f.env + ".token", Title: "with a token", Body: "index = " + d.Host + "/" + d.Repo.Name + "/\npassword = " + token},
	}}, nil
}

var testTime = time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)

// rig is the UI over a fake service, a fake clock and a log buffer, with its
// limiter's waits recorded rather than slept. Identities are real: a file
// store and an audit log in a temporary directory, and the authz service
// over them, so that a page test sees the rights, the guards and the records
// the other fronts see (auth spec §2: one decision point).
type rig struct {
	t     *testing.T
	ui    *UI
	h     http.Handler
	svc   *fakeService
	clock *clock
	cfg   *config.Config
	logs  *syncBuffer
	mu    sync.Mutex
	waits []time.Duration

	az       *authz.Service
	audit    *audit.Log
	auditDir string
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testObjects() []admin.Object {
	at := testTime.Add(-time.Hour)
	return []admin.Object{
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/numpy-2.1.0.tar.gz", Kind: "file", Name: "numpy", Size: 2 << 20, LastAccess: &at, Hits: 12},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/numpy-2.0.0.tar.gz", Kind: "file", Name: "numpy", Size: 1 << 20, Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: "simple/numpy/", Kind: "page", Name: "numpy", Size: 4096, Hits: 40},
		{Repo: "pypi", Upstream: "mirror", Key: "files/requests-2.32.0.whl", Kind: "file", Name: "requests", Size: 65536},
		{Repo: "tools", Upstream: "up", Key: "bin/tool-1.0", Kind: "file", Size: 1000},
	}
}

func newRig(t *testing.T, build ...func(*Deps)) *rig {
	t.Helper()
	cfg := &config.Config{
		Cleanup: config.Cleanup{MaxSize: config.Size(100 << 30), UnusedDays: 90, At: config.ClockTime{Hour: 3, Minute: 30}},
		Repos: []*config.Repo{
			{Name: "pypi", Format: config.FormatPyPI, UnusedDays: 30, Upstreams: []*config.Upstream{{Name: "pypi.org"}, {Name: "mirror"}}},
			{Name: "tools", Format: config.FormatRaw, UnusedDays: 90, Upstreams: []*config.Upstream{{Name: "up"}}},
		},
		AdminUI: config.AdminUI{PasswordFile: "/etc/kissmirror/admin-password", SessionHours: 12},
		Auth:    config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400},
	}
	cfg.AdminUI.SetPassword(testPassword)
	reg := guides.New()
	reg.Add(config.FormatPyPI, fakeTemplate{env: "pip"})
	reg.Add(config.FormatPyPI, fakeTemplate{env: "uv"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl"})

	g := &rig{t: t, svc: &fakeService{ready: true, objects: testObjects()}, clock: &clock{t: testTime}, cfg: cfg, logs: &syncBuffer{}}
	data := t.TempDir()
	store, err := auth.OpenFileStore(filepath.Join(data, "auth"), g.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	g.auditDir = filepath.Join(data, "audit")
	if g.audit, err = audit.Open(g.auditDir, audit.Options{Now: g.clock.now}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.audit.Close() })
	d := Deps{
		Config:   cfg,
		Audit:    g.audit,
		AuditDir: g.auditDir,
		Service:  g.svc,
		Status:   func() dashboard.StatusDoc { return testStatus() },
		Guides:   reg,
		ClientAddr: func(r *http.Request) string {
			host, _, _ := strings.Cut(r.RemoteAddr, ":")
			return host
		},
		Logger:      slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:         g.clock.now,
		LimiterWait: 10 * time.Second,
	}
	for _, f := range build {
		f(&d)
	}
	// The service reads the configuration as the build left it: a rig
	// without root's password has no root.
	g.az = authz.New(authz.Options{Store: store, Audit: g.audit, Config: d.Config, Now: g.clock.now, PasswordIterations: 1})
	if err := g.az.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.Authz == nil {
		d.Authz = g.az
	} else if d.Authz == noAuthz {
		d.Authz = nil
	}
	g.ui = New(d)
	g.ui.limit.SetSleep(func(ctx context.Context, d time.Duration) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.waits = append(g.waits, d)
		return nil
	})
	g.h = g.ui.Handler()
	return g
}

// testStatus is the dashboard document the events and blobs pages read. Like
// the one dashboard.Build makes, it lists every configured repo, which is
// what dashboard.Filter reads to decide whether a visit may see the
// instance's figures at all.
func testStatus() dashboard.StatusDoc {
	failed := testTime.Add(-2 * time.Minute)
	remaining := int64(0)
	seen := testTime.Add(-time.Minute)
	return dashboard.StatusDoc{
		Store: dashboard.StoreDoc{Blobs: 4, BlobBytes: 40 << 20, BlobReferences: 9, BlobSavedBytes: 50 << 20},
		Repos: []dashboard.RepoDoc{
			{Name: "pypi", Format: "pypi", Configured: true, Upstreams: []dashboard.UpstreamDoc{
				{Name: "pypi.org", BreakerOpen: true, LastError: "dial tcp: connection refused", LastErrorAt: &failed},
				{Name: "mirror"},
			}},
			{Name: "docker", Format: "oci", Configured: true, Upstreams: []dashboard.UpstreamDoc{
				{Name: "docker.io", RateLimitLimit: 100, RateLimitRemaining: &remaining, RateLimitAt: &seen},
			}},
			{Name: "tools", Format: "raw", Configured: true, Upstreams: []dashboard.UpstreamDoc{{Name: "up"}}},
		},
		Events: []dashboard.EventDoc{
			{Time: testTime.Add(-time.Minute), Level: "warn", Repo: "pypi", Upstream: "pypi.org", Message: "the breaker opened"},
			{Time: testTime.Add(-time.Hour), Level: "info", Message: "the index was rebuilt from the store"},
		},
	}
}

// request is one request to the UI. from is the client's address; a
// session, when given, is sent as the cookie.
type request struct {
	method, target string
	form           url.Values
	session        *http.Cookie
	from           string
	headers        map[string]string
	// host is the Host header, "mirror.test:8080" when empty: a reverse
	// proxy that rewrites it sends another one.
	host string
	// tls makes the request arrive over the listener's own TLS, as
	// net/http marks it with a connection state.
	tls bool
}

func (g *rig) do(q request) *httptest.ResponseRecorder {
	g.t.Helper()
	var r *http.Request
	if q.form != nil {
		r = httptest.NewRequest(q.method, q.target, strings.NewReader(q.form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(q.method, q.target, nil)
	}
	r.Host = "mirror.test:8080"
	if q.host != "" {
		r.Host = q.host
	}
	r.RemoteAddr = "192.0.2.7:51000"
	if q.from != "" {
		r.RemoteAddr = q.from + ":51000"
	}
	if q.tls {
		r.TLS = &tls.ConnectionState{}
	}
	if q.session != nil {
		r.AddCookie(q.session)
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

func (g *rig) get(target string, s *http.Cookie) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(request{method: http.MethodGet, target: target, session: s})
}

func (g *rig) post(target string, s *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(request{method: http.MethodPost, target: target, session: s, form: form})
}

// noAuthz asks newRig for a UI built without an authz service.
var noAuthz = &authz.Service{}

// signIn signs in as root and returns the session cookie and the form token,
// the latter read off a page the way a browser would find it.
func (g *rig) signIn() (*http.Cookie, string) {
	g.t.Helper()
	return g.signInAs(auth.RootName, testPassword)
}

// signInAs signs a user in. The token is read off the account page, which
// every signed-in principal can open.
func (g *rig) signInAs(name, password string) (*http.Cookie, string) {
	g.t.Helper()
	w := g.post("/_admin/login", nil, url.Values{"name": {name}, "password": {password}})
	if w.Code != http.StatusSeeOther {
		g.t.Fatalf("sign-in as %s: status %d: %s", name, w.Code, w.Body.String())
	}
	cookie := sessionCookie(w)
	if cookie == nil {
		g.t.Fatal("sign-in set no session cookie")
	}
	page := g.get("/_admin/account", cookie)
	token := tokenOf(page.Body.String())
	if token == "" {
		g.t.Fatalf("no form token on a signed-in page:\n%s", page.Body.String())
	}
	return cookie, token
}

// sessionCookie is the session cookie an answer sets, nil for none.
func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

// rootCaller is root on the admin socket, which is how the tests set up
// identities without going through the pages they test.
var rootCaller = authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}

// user creates a user in groups whose password is set and need not be
// changed, and returns the password.
func (g *rig) user(name string, groups ...string) string {
	g.t.Helper()
	first, pw := name+"-first-password", name+"-password-long"
	if err := g.az.CreateUser(context.Background(), rootCaller, name, first, groups); err != nil {
		g.t.Fatal(err)
	}
	self := authz.Caller{Principal: auth.Principal{Name: name, Kind: auth.KindUser}, Via: audit.ViaUI}
	if err := g.az.SetUserPassword(context.Background(), self, name, first, pw); err != nil {
		g.t.Fatal(err)
	}
	return pw
}

// group creates a group with grants, repo → level.
func (g *rig) group(name string, admin bool, grants map[string]auth.Level) {
	g.t.Helper()
	ctx := context.Background()
	must(g.t, g.az.CreateGroup(ctx, rootCaller, name, ""))
	for repo, lvl := range grants {
		must(g.t, g.az.Grant(ctx, rootCaller, name, repo, lvl))
	}
	if admin {
		must(g.t, g.az.SetGroupAdmin(ctx, rootCaller, name, true))
	}
}

// closeAnonymous takes the anonymous group's '*: read' away, so that a user
// has only what their groups give.
func (g *rig) closeAnonymous() {
	g.t.Helper()
	must(g.t, g.az.RevokeGrant(context.Background(), rootCaller, auth.AnonymousGroup, auth.AllRepos))
}

// records is the whole audit log, oldest first.
func (g *rig) records() []audit.Record {
	g.t.Helper()
	var all []audit.Record
	for cursor := ""; ; {
		page, next, err := audit.ReadDir(context.Background(), g.auditDir, audit.Query{Cursor: cursor})
		if err != nil {
			g.t.Fatal(err)
		}
		all = append(all, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Reverse(all)
	return all
}

// lastRecord is the newest audit record with an action, and whether there is
// one.
func (g *rig) lastRecord(action string) (audit.Record, bool) {
	g.t.Helper()
	recs := g.records()
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Action == action {
			return recs[i], true
		}
	}
	return audit.Record{}, false
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var tokenRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func tokenOf(body string) string {
	if m := tokenRE.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func (g *rig) recordedWaits() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Duration{}, g.waits...)
}

// wantPage checks what every page of the UI must be: HTML under the
// signed-in CSP, never cached, with no script and nothing external (§5).
func wantPage(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d:\n%s", w.Code, status, w.Body.String())
	}
	h := w.Header()
	if ct := h.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	if csp := h.Get("Content-Security-Policy"); csp != dashboard.CSPForms {
		t.Errorf("content security policy %q, want %q", csp, dashboard.CSPForms)
	}
	if cc := h.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache control %q", cc)
	}
	body := w.Body.String()
	wantNoScript(t, body)
	return body
}

var srcHrefRE = regexp.MustCompile(`(?:src|href|action)="([^"]*)"`)

func wantNoScript(t *testing.T, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, bad := range []string{"<script", "javascript:", "@import", "url(", "<img", "<iframe", "<link", " on"} {
		if bad == " on" {
			if regexp.MustCompile(`<[^>]+\son[a-z]+=`).MatchString(lower) {
				t.Errorf("the page has an inline event handler")
			}
			continue
		}
		if strings.Contains(lower, bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	for _, m := range srcHrefRE.FindAllStringSubmatch(body, -1) {
		if strings.HasPrefix(m[1], "http://") || strings.HasPrefix(m[1], "https://") || strings.HasPrefix(m[1], "//") {
			t.Errorf("the page refers to %q", m[1])
		}
	}
	if strings.Contains(body, testPassword) {
		t.Error("the page contains the password")
	}
}
