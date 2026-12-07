package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/format/npm"
	"github.com/zone33hq/kissmirror/internal/format/pypi"
	"github.com/zone33hq/kissmirror/internal/glob"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

var (
	ctx  = context.Background()
	t0   = time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	root = authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}
)

// harness is the endpoint over a real authz service (a file store and an
// audit log in a temporary directory), a fake admin service, a status
// document and an event ring, behind a middleware that does what the
// server does: authenticate the Authorization header and store the caller.
//
// The identities: anonymous reads nothing (its '*' is revoked); agent-ops,
// a service account of the group readers, reads pypi and npm; alice is an
// admin user; nobody is a service account in no group. The repo secret is
// configured and readable by the admins alone.
type harness struct {
	authz  *authz.Service
	log    *audit.Log
	data   string
	cfg    *config.Config
	admin  *fakeAdmin
	events *metrics.Events
	logs   syncWriter
	srv    *httptest.Server
	tokens map[string]string // who → secret
	ids    map[string]string // who → token id
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{data: t.TempDir(), tokens: map[string]string{}, ids: map[string]string{}, logs: syncWriter{&bytes.Buffer{}, &sync.Mutex{}}}
	h.cfg = &config.Config{
		Auth: config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400},
		Repos: []*config.Repo{
			{Name: "npm", Format: config.FormatNPM, Upstreams: []*config.Upstream{{Name: "npmjs", URL: "https://registry.npmjs.org/"}}},
			{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "pypi.org", URL: "https://pypi.org/simple/"}}},
			{Name: "secret", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "internal", URL: "https://nexus.corp/simple/"}}},
		},
	}
	store, err := auth.OpenFileStore(filepath.Join(h.data, "auth"), func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	if h.log, err = audit.Open(filepath.Join(h.data, "audit"), audit.Options{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.log.Close() })
	h.authz = authz.New(authz.Options{Store: store, Audit: h.log, Config: h.cfg, PasswordIterations: 1})
	must(t, h.authz.Bootstrap(ctx))

	must(t, h.authz.RevokeGrant(ctx, root, auth.AnonymousGroup, auth.AllRepos))
	must(t, h.authz.CreateGroup(ctx, root, "readers", "read pypi and npm"))
	must(t, h.authz.Grant(ctx, root, "readers", "pypi", auth.Read))
	must(t, h.authz.Grant(ctx, root, "readers", "npm", auth.Read))
	must(t, h.authz.CreateServiceAccount(ctx, root, "agent-ops", "the agents", "", []string{"readers"}))
	must(t, h.authz.CreateServiceAccount(ctx, root, "nobody", "", "", nil))
	must(t, h.authz.CreateUser(ctx, root, "alice", "a long enough password", []string{auth.AdminsGroup}))
	h.token(t, "agent-ops", "agent-ops", false)
	h.token(t, "nobody", "nobody", false)
	h.token(t, "alice", "alice", false)
	h.token(t, "alice-ro", "alice", true)

	h.admin = &fakeAdmin{}
	h.events = metrics.NewEvents()
	h.events.Add(metrics.Event{Time: t0, Level: "warn", Repo: "secret", Upstream: "internal", Message: "upstream internal: connection refused"})
	h.events.Add(metrics.Event{Time: t0.Add(time.Minute), Level: "warn", Repo: "pypi", Upstream: "pypi.org", Message: "upstream pypi.org: 503"})
	h.events.Add(metrics.Event{Time: t0.Add(2 * time.Minute), Level: "info", Message: "index rebuilt"})

	reg := guides.New()
	for _, g := range pypi.Guides() {
		reg.Add(config.FormatPyPI, g)
	}
	for _, g := range npm.Guides() {
		reg.Add(config.FormatNPM, g)
	}
	handler := New(Deps{
		Authz: h.authz, Admin: h.admin, Status: h.status, Events: h.events, Guides: reg,
		Config: h.cfg, Audit: h.log, Logger: slog.New(slog.NewJSONHandler(h.logs, nil)),
	})
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// What the server's middleware does (lane B): one Authenticate per
		// request, the caller in the context, anonymous when the header is
		// missing or invalid: the endpoint decides what an invalid one gets.
		p, err := h.authz.Authenticate(r.Context(), r.Header.Get("Authorization"), "10.1.0.9")
		if err != nil {
			p = auth.Anonymous
		}
		c := authz.Caller{Principal: p, Via: audit.ViaAPI, IP: "10.1.0.9"}
		handler.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), c)))
	}))
	t.Cleanup(h.srv.Close)
	return h
}

// token makes a token for owner and keeps it under who.
func (h *harness) token(t *testing.T, who, owner string, readOnly bool) {
	t.Helper()
	secret, tok, err := h.authz.CreateToken(ctx, root, owner, authz.TokenSpec{Name: who, ReadOnly: readOnly})
	must(t, err)
	h.tokens[who], h.ids[who] = secret, tok.ID
}

// status is the document the dashboard would build: the three repos, each
// with an upstream, and store totals.
func (h *harness) status() dashboard.StatusDoc {
	at := t0.Add(-time.Hour)
	repo := func(name, format, upstream string) dashboard.RepoDoc {
		return dashboard.RepoDoc{
			Name: name, Format: format, Configured: true, Bytes: 1 << 20, Objects: 10,
			Upstreams:   []dashboard.UpstreamDoc{{Name: upstream, LastError: "connection refused", LastErrorAt: &at}},
			Day:         dashboard.CountersDoc{Hits: 9, Misses: 1, HitRatio: 0.9},
			Total:       dashboard.CountersDoc{Hits: 90, Misses: 10, HitRatio: 0.9},
			TopPackages: []dashboard.PackageDoc{{Name: name + "-top", Hits: 5}},
		}
	}
	doc := dashboard.StatusDoc{
		V: dashboard.StatusVersion, Version: "test", StartedAt: t0, UptimeSeconds: 60, IndexReady: true,
		Store: dashboard.StoreDoc{Bytes: 3 << 20, DiskFreeBytes: 1 << 30, DiskTotalBytes: 2 << 30},
		Repos: []dashboard.RepoDoc{
			repo("npm", config.FormatNPM, "npmjs"), repo("pypi", config.FormatPyPI, "pypi.org"), repo("secret", config.FormatPyPI, "internal"),
		},
	}
	// A tunnel repo a test adds to the configuration has a card, as the
	// dashboard builds one (tunnel spec §9.4).
	for _, r := range h.cfg.TunnelRepos() {
		doc.Repos = append(doc.Repos, dashboard.RepoDoc{Name: r.Name, Format: r.Format, Type: dashboard.TypeTunnel, Configured: true, Tunnel: &dashboard.TunnelDoc{}})
	}
	return doc
}

// connect opens a client session with who's token ("" for none).
func (h *harness) connect(t *testing.T, who string) *sdk.ClientSession {
	t.Helper()
	s, err := h.dial(who)
	if err != nil {
		t.Fatalf("connect as %s: %v", who, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func (h *harness) dial(who string) (*sdk.ClientSession, error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	hc := &http.Client{Transport: bearer{h.tokens[who]}}
	return client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: h.srv.URL + Path, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
}

// bearer adds the token to every request, as `claude mcp add --header` does.
type bearer struct{ secret string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.secret != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.secret)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// toolNames lists the tools a session is offered.
func toolNames(t *testing.T, s *sdk.ClientSession) []string {
	t.Helper()
	res, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// call calls a tool and decodes its structured answer into out. A tool
// error is returned as an error, with its text.
func call(t *testing.T, s *sdk.ClientSession, tool string, args map[string]any, out any) error {
	t.Helper()
	res, err := s.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	if res.IsError {
		var msg []string
		for _, c := range res.Content {
			if tc, ok := c.(*sdk.TextContent); ok {
				msg = append(msg, tc.Text)
			}
		}
		return fmt.Errorf("tool error: %s", strings.Join(msg, " "))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxBytes {
		t.Errorf("%s answered %d bytes, more than %d", tool, len(raw), MaxBytes)
	}
	if out != nil {
		// A field the answer omits must not keep the previous call's value.
		reflect.ValueOf(out).Elem().SetZero()
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %v\n%s", tool, err, raw)
		}
	}
	return nil
}

// fakeAdmin is the step-1 operations over a list of objects. Search is a
// case-insensitive substring of the key or name; Objects a glob of the key.
type fakeAdmin struct {
	mu      sync.Mutex
	objects []admin.Object
}

func (f *fakeAdmin) add(repo, upstream, key string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects = append(f.objects, admin.Object{
		Repo: repo, Upstream: upstream, Key: key, Kind: "file", Name: strings.SplitN(key, "/", 2)[0],
		Size: size, SHA256: strings.Repeat("ab", 32), FetchedAt: t0,
	})
}

func (f *fakeAdmin) Ready() bool { return true }

func (f *fakeAdmin) Objects(_ context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []admin.Object
	for _, o := range f.objects {
		if o.Repo != q.Repo || q.Upstream != "" && o.Upstream != q.Upstream || q.Glob != "" && !glob.Match(q.Glob, o.Key) {
			continue
		}
		if q.Limit > 0 && len(out) == q.Limit {
			break
		}
		out = append(out, o)
	}
	return admin.ObjectsResult{Source: "index", Count: len(out), Objects: out}, nil
}

func (f *fakeAdmin) Search(_ context.Context, text string, limit int, _ bool) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []admin.Object
	for _, o := range f.objects {
		if !strings.Contains(strings.ToLower(o.Key+" "+o.Name), strings.ToLower(text)) {
			continue
		}
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, o)
	}
	return admin.ObjectsResult{Source: "index", Count: len(out), Objects: out}, nil
}

func (f *fakeAdmin) Blobs(context.Context, string, int, bool) (admin.BlobsResult, error) {
	return admin.BlobsResult{}, nil
}

func (f *fakeAdmin) Purge(context.Context, admin.PurgeRequest) (admin.PurgeResult, error) {
	panic("MCP never purges")
}

func (f *fakeAdmin) Invalidate(context.Context, admin.InvalidateRequest) (admin.InvalidateResult, error) {
	panic("MCP never invalidates")
}

func (f *fakeAdmin) Cleanup(context.Context, string) (admin.CleanupResult, error) {
	panic("MCP never cleans up")
}

type syncWriter struct {
	b  *bytes.Buffer
	mu *sync.Mutex
}

func (w syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (h *harness) logText() string {
	h.logs.mu.Lock()
	defer h.logs.mu.Unlock()
	return h.logs.b.String()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
