package raw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// recAuditor records the audit records of the hosted service; down makes
// every write fail, as a broken audit log does.
type recAuditor struct {
	mu    sync.Mutex
	calls []string // "action result key"
	down  bool
}

func (a *recAuditor) Audit(_ context.Context, _ authz.Caller, action, _, key, result string, detail map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.down {
		return authz.ErrAuditUnavailable
	}
	line := action + " " + result + " " + key
	if old, ok := detail["old_sha256"]; ok && action == "overwrite" {
		line += fmt.Sprintf(" old=%v new=%v", old, detail["new_sha256"])
	}
	a.calls = append(a.calls, line)
	return nil
}

func (a *recAuditor) recorded() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

// usageStore is the real store with a disk usage the test sets.
type usageStore struct {
	*store.FS
	mu   sync.Mutex
	free uint64
}

func (s *usageStore) DiskUsage(context.Context) (store.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return store.Usage{FreeBytes: s.free, TotalBytes: 1 << 40}, nil
}

func (s *usageStore) setFree(free uint64) {
	s.mu.Lock()
	s.free = free
	s.mu.Unlock()
}

// readyIndex lets a test say that the index is being built.
type readyIndex struct {
	*index.Index
	mu      sync.Mutex
	unready bool
}

func (x *readyIndex) Ready() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return !x.unready
}

// hostedRig is a hosted raw repo "tools" over a real engine, store, index and
// hosted service, behind a front server that mounts it the way the server
// does and puts a caller in the context the way admission does: the header
// X-Test-Caller names it, "anonymous" for none, a service account by default.
type hostedRig struct {
	t       testing.TB
	repo    *config.Repo
	st      *usageStore
	ix      *readyIndex
	eng     *cache.Engine
	svc     *hosted.Service
	audit   *recAuditor
	reg     *metrics.Registry
	handler *hostedHandler
	front   *httptest.Server
	log     syncBuf // the format's log, which says why a 500 was one
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newHostedRig(t testing.TB, mods ...func(*config.Repo)) *hostedRig {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Rebuild(context.Background(), fs, time.Now()); err != nil {
		t.Fatal(err)
	}
	g := &hostedRig{t: t, st: &usageStore{FS: fs, free: 1 << 39}, ix: &readyIndex{Index: ix}, audit: &recAuditor{}, reg: metrics.NewRegistry()}
	g.repo = &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw, MaxUpload: 1 << 20}
	for _, m := range mods {
		m(g.repo)
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	cfg.Cleanup.MinFree = config.MinFree{Bytes: 1 << 20}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: g.st, Index: g.ix, Registry: g.reg, Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	g.svc, err = hosted.New(hosted.Deps{Config: cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: g.audit, Metrics: g.reg})
	if err != nil {
		t.Fatal(err)
	}
	f := New(format.Deps{Engine: g.eng, Index: nopIndex{}, Hosted: g.svc, Logger: slog.New(slog.NewTextHandler(&g.log, nil))})
	g.handler = f.Handler(g.repo).(*hostedHandler)
	g.front = httptest.NewServer(withCaller(http.StripPrefix("/tools", g.handler)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		ix.Close()
		fs.Close()
	})
	return g
}

func withCaller(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount, TokenID: "tok1"}
		switch name := r.Header.Get("X-Test-Caller"); name {
		case "":
		case "anonymous":
			p = auth.Anonymous
		case "none":
			h.ServeHTTP(w, r)
			return
		default:
			p = auth.Principal{Name: name, Kind: auth.KindUser}
		}
		h.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: p, Via: "http", IP: "10.0.0.9"})))
	})
}

// do sends one request with a body (nil for none) and headers in pairs.
func (g *hostedRig) do(method, path string, body io.Reader, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, body)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (g *hostedRig) put(path, body string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodPut, path, strings.NewReader(body), header...)
}

func (g *hostedRig) wantStatus(resp *http.Response, body string, want int) {
	g.t.Helper()
	if resp.StatusCode != want {
		g.t.Fatalf("%s %s: status %d, want %d (%q)", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, body)
	}
}

// raw sends a request as written, for what a Go client would not send, and
// returns the answer's status line.
func (g *hostedRig) raw(req string) string {
	g.t.Helper()
	conn, err := net.Dial("tcp", g.front.Listener.Addr().String())
	if err != nil {
		g.t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, req); err != nil {
		g.t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		g.t.Fatalf("no answer: %v", err)
	}
	return strings.TrimSpace(line)
}

func (g *hostedRig) tmpIsEmpty() bool {
	left, _ := os.ReadDir(filepath.Join(g.st.Root(), "tmp"))
	return len(left) == 0
}

func TestHostedPutThenGet(t *testing.T) {
	g := newHostedRig(t)
	resp, body := g.put("/tools/dist/v1/tool.tar.gz", "the bytes")
	g.wantStatus(resp, body, http.StatusCreated)
	if loc := resp.Header.Get("Location"); loc != "/tools/dist/v1/tool.tar.gz" {
		t.Errorf("Location %q", loc)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Error("no ETag")
	}
	resp, body = g.do(http.MethodGet, "/tools/dist/v1/tool.tar.gz", nil)
	g.wantStatus(resp, body, http.StatusOK)
	if body != "the bytes" || resp.Header.Get("ETag") != etag || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("GET: %q %v", body, resp.Header)
	}
	if resp.Header.Get("Content-Type") != "application/gzip" && resp.Header.Get("Content-Type") != "application/x-gzip" {
		t.Errorf("content type by extension: %q", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Content-Security-Policy") != hostedCSP || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("a hosted file runs in a sandbox: %v", resp.Header)
	}
	if resp.Header.Get("Last-Modified") == "" {
		t.Error("no Last-Modified")
	}
	resp, body = g.do(http.MethodHead, "/tools/dist/v1/tool.tar.gz", nil)
	g.wantStatus(resp, body, http.StatusOK)
	if resp.ContentLength != 9 || body != "" {
		t.Errorf("HEAD: %d %q", resp.ContentLength, body)
	}
	resp, body = g.do(http.MethodGet, "/tools/dist/v1/nothing", nil)
	g.wantStatus(resp, body, http.StatusNotFound)

	// The type the upload gave is kept; a malformed or overlong one is not.
	resp, body = g.put("/tools/page.html", "<p>hi</p>", "Content-Type", "text/plain; charset=utf-8")
	g.wantStatus(resp, body, http.StatusCreated)
	resp, _ = g.do(http.MethodGet, "/tools/page.html", nil)
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("given type %q", ct)
	}
	resp, body = g.put("/tools/blob", "x", "Content-Type", strings.Repeat("a", 300)+"/b")
	g.wantStatus(resp, body, http.StatusCreated)
	resp, _ = g.do(http.MethodGet, "/tools/blob", nil)
	if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("overlong type %q", ct)
	}
}

func TestHostedPutRules(t *testing.T) {
	g := newHostedRig(t)
	resp, body := g.put("/tools/a.txt", "one")
	g.wantStatus(resp, body, http.StatusCreated)
	// An identical retry is 200 and changes nothing.
	resp, body = g.put("/tools/a.txt", "one")
	g.wantStatus(resp, body, http.StatusOK)
	// Other bytes are 409 under overwrite: false.
	resp, body = g.put("/tools/a.txt", "two")
	g.wantStatus(resp, body, http.StatusConflict)
	if !strings.Contains(body, "does not allow overwriting") {
		t.Errorf("409 body %q", body)
	}
	_, got := g.do(http.MethodGet, "/tools/a.txt", nil)
	if got != "one" {
		t.Errorf("stored %q", got)
	}
	// DELETE is 204, then 404; the tombstone makes a PUT 409, naming it.
	resp, body = g.do(http.MethodDelete, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusNoContent)
	resp, body = g.do(http.MethodDelete, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusNotFound)
	resp, body = g.do(http.MethodGet, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusNotFound)
	resp, body = g.put("/tools/a.txt", "one")
	g.wantStatus(resp, body, http.StatusConflict)
	if !strings.Contains(body, "tombstone") {
		t.Errorf("409 body %q", body)
	}
	want := []string{"publish ok a.txt", "publish refused a.txt", "delete ok a.txt", "publish refused a.txt"}
	if got := g.audit.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n got %q\nwant %q", got, want)
	}
	// Published and deleted are the requests' results.
	var b bytes.Buffer
	g.reg.WriteText(&b)
	for _, line := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="published"} 2`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="deleted"} 1`,
		`kissmirror_hosted_uploads_total{repo="tools",result="published"} 1`,
		`kissmirror_hosted_uploads_total{repo="tools",result="identical"} 1`,
		`kissmirror_hosted_uploads_total{repo="tools",result="refused"} 2`,
	} {
		if !strings.Contains(b.String(), line) {
			t.Errorf("missing %s", line)
		}
	}
}

// A file and a directory cannot share a name (spec §4.3): the client's 409.
func TestHostedFileAndDirectoryConflict(t *testing.T) {
	g := newHostedRig(t)
	g.put("/tools/a", "file")
	resp, body := g.put("/tools/a/b", "under a file")
	g.wantStatus(resp, body, http.StatusConflict)
	g.put("/tools/d/x", "in a directory")
	resp, body = g.put("/tools/d", "over a directory")
	g.wantStatus(resp, body, http.StatusConflict)
}

func TestHostedOverwrite(t *testing.T) {
	g := newHostedRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.put("/tools/latest/tool", "v1")
	resp, body := g.put("/tools/latest/tool", "v2")
	g.wantStatus(resp, body, http.StatusCreated)
	_, got := g.do(http.MethodGet, "/tools/latest/tool", nil)
	if got != "v2" {
		t.Errorf("stored %q", got)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || !strings.HasPrefix(calls[1], "overwrite ok latest/tool old=") {
		t.Errorf("audit %q", calls)
	}
	// Under overwrite a deleted path is used again.
	g.do(http.MethodDelete, "/tools/latest/tool", nil)
	resp, body = g.put("/tools/latest/tool", "v3")
	g.wantStatus(resp, body, http.StatusCreated)
}

func TestHostedReadOnly(t *testing.T) {
	g := newHostedRig(t)
	g.put("/tools/a.txt", "a")
	g.repo.ReadOnly = true
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPost} {
		resp, body := g.do(method, "/tools/a.txt", strings.NewReader("b"))
		g.wantStatus(resp, body, http.StatusMethodNotAllowed)
		if allow := resp.Header.Get("Allow"); allow != "GET, HEAD" {
			t.Errorf("%s: Allow %q", method, allow)
		}
	}
	resp, body := g.do(http.MethodGet, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusOK)
	// No credentials: 401 first, which auth's records cover, not a publish.
	resp, body = g.put("/tools/a.txt", "b", "X-Test-Caller", "anonymous")
	g.wantStatus(resp, body, http.StatusUnauthorized)
	// The PUT and the DELETE of a caller admission let through are
	// refused writes, audited and counted (Plan P final review, ruling
	// R-T8 reversed); the POST is no write.
	want := []string{"publish ok a.txt", "publish refused a.txt", "delete refused a.txt"}
	if got := g.audit.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n got %q\nwant %q", got, want)
	}
	var b bytes.Buffer
	g.reg.WriteText(&b)
	if line := `kissmirror_hosted_uploads_total{repo="tools",result="refused"} 1`; !strings.Contains(b.String(), line) {
		t.Errorf("missing %s", line)
	}
}

func TestHostedMethodsAndPaths(t *testing.T) {
	g := newHostedRig(t)
	resp, body := g.do(http.MethodPost, "/tools/a.txt", strings.NewReader("a"))
	g.wantStatus(resp, body, http.StatusMethodNotAllowed)
	if allow := resp.Header.Get("Allow"); allow != "GET, HEAD, PUT, DELETE" {
		t.Errorf("Allow %q", allow)
	}
	// A directory takes no write.
	resp, body = g.put("/tools/dir/", "a")
	g.wantStatus(resp, body, http.StatusMethodNotAllowed)
	// Paths that cannot name a file, sent as written.
	for _, p := range []string{"/tools/a/../b", "/tools/a//b", "/tools/a/./b", "/tools/a%00b", "/tools/" + strings.Repeat("a", 251),
		"/tools/" + strings.Repeat("ab/", 700) + "c"} {
		if got := g.raw("PUT " + p + " HTTP/1.1\r\nHost: x\r\nContent-Length: 1\r\n\r\na"); !strings.Contains(got, " 400 ") {
			t.Errorf("PUT %.60s: %q", p, got)
		}
	}
	// No caller, or the anonymous one, never writes.
	for _, who := range []string{"none", "anonymous"} {
		resp, body = g.put("/tools/a.txt", "a", "X-Test-Caller", who)
		g.wantStatus(resp, body, http.StatusUnauthorized)
		resp, body = g.do(http.MethodDelete, "/tools/a.txt", nil, "X-Test-Caller", who)
		g.wantStatus(resp, body, http.StatusUnauthorized)
	}
	if len(g.audit.recorded()) != 0 {
		t.Errorf("audit %q", g.audit.recorded())
	}
}

// max_upload: a Content-Length over it is 413 before a byte is read; a
// chunked body is cut once it passes it. Each is a refused publish, audited
// and counted as too_large (Plan P final review I3).
func TestHostedMaxUpload(t *testing.T) {
	g := newHostedRig(t, func(r *config.Repo) { r.MaxUpload = 1000 })
	// The headers alone: an answer that waited for the body would never come.
	if got := g.raw("PUT /tools/big HTTP/1.1\r\nHost: x\r\nContent-Length: 1001\r\n\r\n"); !strings.Contains(got, " 413 ") {
		t.Errorf("declared: %q", got)
	}
	// curl's way with a large file: it waits for 100 Continue, which never
	// comes.
	if got := g.raw("PUT /tools/big HTTP/1.1\r\nHost: x\r\nExpect: 100-continue\r\nContent-Length: 1073741824\r\n\r\n"); !strings.Contains(got, " 413 ") {
		t.Errorf("declared, expecting 100-continue: %q", got)
	}
	// Chunked, no length: io.MultiReader hides the length from the client.
	resp, body := g.do(http.MethodPut, "/tools/big", io.MultiReader(strings.NewReader(strings.Repeat("x", 5000))))
	g.wantStatus(resp, body, http.StatusRequestEntityTooLarge)
	resp, body = g.do(http.MethodPut, "/tools/fits", io.MultiReader(strings.NewReader(strings.Repeat("x", 1000))))
	g.wantStatus(resp, body, http.StatusCreated)
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
	want := []string{"publish refused big", "publish refused big", "publish refused big", "publish ok fits"}
	if got := g.audit.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n got %q\nwant %q", got, want)
	}
	var b bytes.Buffer
	g.reg.WriteText(&b)
	if line := `kissmirror_hosted_uploads_total{repo="tools",result="too_large"} 3`; !strings.Contains(b.String(), line) {
		t.Errorf("missing %s", line)
	}
}

func TestHostedDiskFullIs507(t *testing.T) {
	g := newHostedRig(t)
	g.st.setFree(1 << 20) // min_free exactly: nothing fits
	resp, body := g.put("/tools/a.txt", "a")
	g.wantStatus(resp, body, http.StatusInsufficientStorage)
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0] != "publish refused a.txt" {
		t.Errorf("audit %q", calls)
	}
	// Reads continue.
	g.st.setFree(1 << 39)
	g.put("/tools/b.txt", "b")
	g.st.setFree(1 << 20)
	resp, body = g.do(http.MethodGet, "/tools/b.txt", nil)
	g.wantStatus(resp, body, http.StatusOK)
}

func TestHostedAuditDownIs503(t *testing.T) {
	g := newHostedRig(t)
	g.put("/tools/a.txt", "a")
	g.audit.mu.Lock()
	g.audit.down = true
	g.audit.mu.Unlock()
	resp, body := g.put("/tools/b.txt", "b")
	g.wantStatus(resp, body, http.StatusServiceUnavailable)
	resp, body = g.do(http.MethodDelete, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusServiceUnavailable)
	resp, body = g.do(http.MethodGet, "/tools/a.txt", nil)
	g.wantStatus(resp, body, http.StatusOK)
	resp, body = g.do(http.MethodGet, "/tools/b.txt", nil)
	g.wantStatus(resp, body, http.StatusNotFound)
}

func TestHostedWithoutTheServiceIs503(t *testing.T) {
	repo := &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw}
	eng, err := cache.New(cache.Options{Config: &config.Config{Repos: []*config.Repo{repo}}, Store: &usageStore{},
		Index: nopIndex{}, Registry: metrics.NewRegistry(), Tallies: metrics.NewTallies(), Events: metrics.NewEvents()})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	w := httptest.NewRecorder()
	New(format.Deps{Engine: eng}).Handler(repo).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/a", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d", w.Code)
	}
}

func TestHostedListing(t *testing.T) {
	g := newHostedRig(t)
	for _, p := range []string{"a.txt", "dir/b.txt", "dir/sub/c.txt", "dir/sub/deep/d.txt", "dir2/x", "<script>.txt"} {
		resp, body := g.put("/tools/"+p, "bytes of "+p)
		g.wantStatus(resp, body, http.StatusCreated)
	}
	resp, body := g.do(http.MethodGet, "/tools/", nil)
	g.wantStatus(resp, body, http.StatusOK)
	for _, want := range []string{`href="./a.txt"`, `href="./dir/"`, `href="./dir2/"`, "&lt;script&gt;.txt"} {
		if !strings.Contains(body, want) {
			t.Errorf("root listing lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "b.txt") {
		t.Errorf("root listing:\n%s", body)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Error("the listing has no CSP")
	}
	resp, body = g.do(http.MethodGet, "/tools/dir/", nil, "Accept", "application/json")
	g.wantStatus(resp, body, http.StatusOK)
	var doc listing
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Path != "dir/" || len(doc.Entries) != 2 || doc.Entries[0].Name != "b.txt" || doc.Entries[0].Type != "file" ||
		doc.Entries[0].Size != int64(len("bytes of dir/b.txt")) || doc.Entries[1].Name != "sub/" || doc.Entries[1].Type != "dir" {
		t.Errorf("dir listing %+v", doc)
	}
	resp, body = g.do(http.MethodGet, "/tools/nothing/", nil)
	g.wantStatus(resp, body, http.StatusNotFound)
	resp, body = g.do(http.MethodHead, "/tools/dir/", nil)
	g.wantStatus(resp, body, http.StatusOK)

	g.ix.mu.Lock()
	g.ix.unready = true
	g.ix.mu.Unlock()
	resp, body = g.do(http.MethodGet, "/tools/", nil)
	g.wantStatus(resp, body, http.StatusServiceUnavailable)
}

// A listing shows at most listMax entries, however many the directory holds.
func TestHostedListingIsBounded(t *testing.T) {
	g := newHostedRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < listMax+50; i++ {
		row := index.Row{Repo: "tools", Upstream: store.HostedUpstream, Key: fmt.Sprintf("many/f%05d", i), Kind: "raw",
			SHA256: strings.Repeat("0", 64), FetchedAt: now, LastAccess: now, PublishedAt: now}
		if err := g.ix.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}
	resp, body := g.do(http.MethodGet, "/tools/many/", nil, "Accept", "application/json")
	g.wantStatus(resp, body, http.StatusOK)
	var doc listing
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != listMax || !doc.Truncated {
		t.Errorf("%d entries, truncated %v", len(doc.Entries), doc.Truncated)
	}
}

// Ruling R8 through the handler: an upload that keeps sending outlives the
// server's ReadTimeout, and one that stalls past the idle deadline is cut.
func TestHostedUploadDeadline(t *testing.T) {
	g := newHostedRig(t)
	g.handler.idle = 250 * time.Millisecond
	srv := httptest.NewUnstartedServer(withCaller(http.StripPrefix("/tools", g.handler)))
	srv.Config.ReadTimeout = 300 * time.Millisecond // what the server's 30 s stands for
	srv.Start()
	defer srv.Close()
	send := func(key string, chunks int, gap time.Duration) string {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "PUT /tools/%s HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n", key)
		for i := 0; i < chunks; i++ {
			time.Sleep(gap)
			if _, err := io.WriteString(conn, "1\r\nx\r\n"); err != nil {
				return "write: " + err.Error()
			}
		}
		io.WriteString(conn, "0\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return "read: " + err.Error()
		}
		return strings.TrimSpace(line)
	}
	if got := send("slow", 20, 60*time.Millisecond); !strings.Contains(got, " 201 ") {
		t.Errorf("a flowing upload of four ReadTimeouts: %q", got)
	}
	if got := send("stalled", 2, 700*time.Millisecond); strings.Contains(got, " 201 ") {
		t.Errorf("a stalled upload was stored: %q", got)
	}
	if _, body := g.do(http.MethodGet, "/tools/slow", nil); body != strings.Repeat("x", 20) {
		t.Errorf("stored %q", body)
	}
	resp, _ := g.do(http.MethodGet, "/tools/stalled", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("the stalled upload: %d", resp.StatusCode)
	}
}

// A stalled upload is answered 400 with Connection: close (Plan Q ruling
// Q23), as a pypi upload is: the idle deadline cancels the request's
// context, and a handler that then wrote nothing answered 200, which a
// client still there takes for a publish.
func TestHostedStalledUploadIs400(t *testing.T) {
	g := newHostedRig(t)
	g.handler.idle = 200 * time.Millisecond
	srv := httptest.NewServer(withCaller(http.StripPrefix("/tools", g.handler)))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "PUT /tools/stalled.bin HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nxxxxx")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled upload: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !resp.Close || !strings.Contains(string(body), "could not be read whole") {
		t.Errorf("a stalled upload: %d, close %v, %q", resp.StatusCode, resp.Close, body)
	}
	if r, _ := g.do(http.MethodGet, "/tools/stalled.bin", nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("the stalled upload: %d", r.StatusCode)
	}
}

// A body that fails while the client is gone writes the same answer, for
// nobody, and is recorded as 499 (Plan Q ruling Q23).
func TestHostedFailedBodyOfAClientThatLeftIs499(t *testing.T) {
	g := newHostedRig(t)
	c := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}, Via: "http"}
	ctx, cancel := context.WithCancel(authz.WithCaller(context.Background(), c))
	r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/a.txt", iotest.ErrReader(errors.New("connection reset")))
	r.ContentLength = -1
	cancel()
	rec := httptest.NewRecorder()
	out := g.handler.put(rec, r, "a.txt")
	if out.Status != 499 || rec.Code != http.StatusBadRequest || rec.Header().Get("Connection") != "close" {
		t.Errorf("outcome %+v, answer %d %q", out, rec.Code, rec.Header().Get("Connection"))
	}
}

// A DELETE of a held file answers 409 with the hold's reason, and the file
// stays (Plan P ruling R28).
func TestHostedDeleteOfAHeldFileIs409(t *testing.T) {
	g := newHostedRig(t)
	g.put("/tools/rel/app.tgz", "app")
	admin := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: "cli"}
	if err := g.svc.Hold(context.Background(), admin, g.repo, "rel/app.tgz", "audit 2026"); err != nil {
		t.Fatal(err)
	}
	resp, body := g.do(http.MethodDelete, "/tools/rel/app.tgz", nil)
	g.wantStatus(resp, body, http.StatusConflict)
	if !strings.Contains(body, "rel/app.tgz is held (audit 2026): release it first") {
		t.Errorf("body %q", body)
	}
	if _, got := g.do(http.MethodGet, "/tools/rel/app.tgz", nil); got != "app" {
		t.Errorf("the held file serves %q", got)
	}
	if calls := g.audit.recorded(); calls[len(calls)-1] != "delete refused rel/app.tgz" {
		t.Errorf("audit %q", calls)
	}
}

// An upload over an object that does not match its sidecar answers 409 and
// says what to do, unless the repo allows overwriting (Plan P ruling R25).
func TestHostedPutOverAnUndescribedObject(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		g := newHostedRig(t, func(r *config.Repo) { r.Overwrite = overwrite })
		g.put("/tools/a/tool", "v1")
		object := filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "a", "tool")
		old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(object, old, old); err != nil {
			t.Fatal(err)
		}
		resp, body := g.put("/tools/a/tool", "v2")
		if !overwrite {
			g.wantStatus(resp, body, http.StatusConflict)
			if !strings.Contains(body, "the stored object does not match its sidecar (an interrupted write): run kissmirror index restamp, or delete it") {
				t.Errorf("body %q", body)
			}
			// The delete the answer offers removes the pair.
			resp, body = g.do(http.MethodDelete, "/tools/a/tool", nil)
			g.wantStatus(resp, body, http.StatusNoContent)
			if _, err := os.Lstat(object); !os.IsNotExist(err) {
				t.Errorf("the undescribed object is still there: %v", err)
			}
			continue
		}
		g.wantStatus(resp, body, http.StatusCreated)
		if _, got := g.do(http.MethodGet, "/tools/a/tool", nil); got != "v2" {
			t.Errorf("after the overwrite: %q", got)
		}
	}
}

// A PUT over a held file of a repo that allows overwriting answers 409 with
// the hold's reason, in the words of the refused delete, and the held bytes
// stay (Plan P ruling R28, review C1).
func TestHostedOverwriteOfAHeldFileIs409(t *testing.T) {
	g := newHostedRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.put("/tools/rel/app.tgz", "app")
	admin := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: "cli"}
	if err := g.svc.Hold(context.Background(), admin, g.repo, "rel/app.tgz", "audit 2026"); err != nil {
		t.Fatal(err)
	}
	resp, body := g.put("/tools/rel/app.tgz", "other")
	g.wantStatus(resp, body, http.StatusConflict)
	if !strings.Contains(body, "rel/app.tgz is held (audit 2026): release it first") {
		t.Errorf("body %q", body)
	}
	if _, got := g.do(http.MethodGet, "/tools/rel/app.tgz", nil); got != "app" {
		t.Errorf("the held file serves %q", got)
	}
	if calls := g.audit.recorded(); !strings.HasPrefix(calls[len(calls)-1], "overwrite refused rel/app.tgz") {
		t.Errorf("audit %q", calls)
	}
}

// A raw file is its own package (review M7): the uploads of one directory
// do not wait for each other, only two of one path do, and the record names
// the path as its package. The test holds the lock of the directory and of
// another file of it, and an upload of the directory still goes through.
func TestHostedUploadsOfOneDirectoryDoNotWaitForEachOther(t *testing.T) {
	g := newHostedRig(t)
	defer g.eng.PackageLock("tools", "dir")()
	defer g.eng.PackageLock("tools", "dir/other")()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.put("/tools/dir/f", "bytes")
		done <- resp.StatusCode
	}()
	select {
	case code := <-done:
		if code != http.StatusCreated {
			t.Fatalf("status %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an upload of dir/f waited for the lock of its directory")
	}
	m, err := g.st.Stat(context.Background(), store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: "dir/f"})
	if err != nil || m.Record.Package != "dir/f" {
		t.Errorf("record %+v %v", m, err)
	}
}

// A path whose tombstone would collide with another path's is refused with
// 409, not 500, in both orders (review I3).
func TestHostedTombstoneCollisionIs409(t *testing.T) {
	g := newHostedRig(t)
	for _, c := range []struct{ first, then string }{{"x.json/b", "x"}, {"y", "y.json/b"}} {
		g.put("/tools/"+c.first, "one")
		resp, body := g.do(http.MethodDelete, "/tools/"+c.first, nil)
		g.wantStatus(resp, body, http.StatusNoContent)
		resp, body = g.put("/tools/"+c.then, "two")
		g.wantStatus(resp, body, http.StatusConflict)
		if !strings.Contains(body, "its tombstone would have the name of another path's") {
			t.Errorf("%s after %s: %q", c.then, c.first, body)
		}
	}
}

// The server's ReadTimeout never applies to an upload, not even to what
// happens before its body is read (review I5): here the disk check waits
// for a cleanup longer than the ReadTimeout, then the body is read whole.
func TestHostedUploadOutlivesTheReadTimeoutBeforeItsBody(t *testing.T) {
	g := newHostedRig(t)
	g.handler.idle = 5 * time.Second
	g.st.setFree(1 << 20) // min_free is 1 MiB: nothing fits
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	cfg.Cleanup.MinFree = config.MinFree{Bytes: 1 << 20}
	svc, err := hosted.New(hosted.Deps{Config: cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: g.audit,
		Cleanup: func(context.Context) error {
			time.Sleep(700 * time.Millisecond) // longer than the ReadTimeout
			g.st.setFree(1 << 39)
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	g.handler.f.deps.Hosted = svc
	srv := httptest.NewUnstartedServer(withCaller(http.StripPrefix("/tools", g.handler)))
	srv.Config.ReadTimeout = 300 * time.Millisecond // what the server's 30 s stands for
	srv.Start()
	defer srv.Close()
	body := strings.Repeat("x", 256<<10) // more than the connection's buffer holds
	req, err := http.NewRequest(http.MethodPut, srv.URL+"/tools/big.bin", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d: %q", resp.StatusCode, b)
	}
	if _, got := g.do(http.MethodGet, "/tools/big.bin", nil); got != body {
		t.Errorf("stored %d bytes", len(got))
	}
}

// countingHosted counts the rows the listing reads from the hosted service.
type countingHosted struct {
	format.Hosted
	mu   sync.Mutex
	rows int
}

func (c *countingHosted) List(repo, after string, limit int) ([]index.Row, error) {
	rows, err := c.Hosted.List(repo, after, limit)
	c.mu.Lock()
	c.rows += len(rows)
	c.mu.Unlock()
	return rows, err
}

// A listing skips a subdirectory's subtree with a query of one row (review
// M6): directories of many files cost a row each, not a page each, and the
// listing is the same.
func TestHostedListingSkipsSubtreesCheaply(t *testing.T) {
	g := newHostedRig(t)
	now := time.Now().UTC()
	for d := 0; d < 5; d++ {
		for i := 0; i < 300; i++ {
			row := index.Row{Repo: "tools", Upstream: store.HostedUpstream, Key: fmt.Sprintf("d%d/f%03d", d, i), Kind: "raw",
				SHA256: strings.Repeat("0", 64), FetchedAt: now, LastAccess: now, PublishedAt: now}
			if err := g.ix.Upsert(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	g.put("/tools/top.txt", "top")
	c := &countingHosted{Hosted: g.handler.f.deps.Hosted}
	g.handler.f.deps.Hosted = c
	resp, body := g.do(http.MethodGet, "/tools/", nil, "Accept", "application/json")
	g.wantStatus(resp, body, http.StatusOK)
	var doc listing
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range doc.Entries {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "d0/,d1/,d2/,d3/,d4/,top.txt" {
		t.Errorf("entries %v", names)
	}
	// The first page (256 rows of d0), then one row per skip.
	if c.rows > listPage+10 {
		t.Errorf("the listing read %d rows for 6 entries", c.rows)
	}
}

// An upload over a file whose sidecar cannot be read answers 409 and says
// what to do, in a repo that allows overwriting too, and the file stays
// (Plan P re-review N1).
func TestHostedPutOverAnUnreadableSidecar(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		g := newHostedRig(t, func(r *config.Repo) { r.Overwrite = overwrite })
		g.put("/tools/a/tool", "v1")
		root := g.st.Root()
		object := filepath.Join(root, "objects", "tools", store.HostedUpstream, "a", "tool")
		sidecar := filepath.Join(root, "meta", "tools", store.HostedUpstream, "a", "tool.json")
		if err := os.WriteFile(sidecar, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, body := g.put("/tools/a/tool", "v2")
		g.wantStatus(resp, body, http.StatusConflict)
		if !strings.Contains(body, "a/tool: its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)") {
			t.Errorf("overwrite %v: body %q", overwrite, body)
		}
		if b, err := os.ReadFile(object); err != nil || string(b) != "v1" {
			t.Errorf("overwrite %v: the object holds %q (%v)", overwrite, b, err)
		}
		// A DELETE of it answers the same 409, not 404, audited as refused,
		// and leaves both files (Plan P final review M3).
		resp, body = g.do(http.MethodDelete, "/tools/a/tool", nil)
		g.wantStatus(resp, body, http.StatusConflict)
		if !strings.Contains(body, "a/tool: its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)") {
			t.Errorf("overwrite %v: DELETE body %q", overwrite, body)
		}
		if calls := g.audit.recorded(); len(calls) == 0 || calls[len(calls)-1] != "delete refused a/tool" {
			t.Errorf("overwrite %v: audit %q", overwrite, calls)
		}
		for _, p := range []string{object, sidecar} {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("overwrite %v: the DELETE removed %s: %v", overwrite, p, err)
			}
		}
	}
}

// A client that leaves while its upload waits for a full disk gets no 507
// and no record of one: the outcome is 499, nobody to answer (Plan P
// re-review N5).
func TestHostedUploadOfAClientThatLeftIs499(t *testing.T) {
	g := newHostedRig(t)
	g.st.setFree(1 << 20) // min_free exactly: the upload would wait for a cleanup
	c := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}, Via: "http"}
	ctx, cancel := context.WithCancel(authz.WithCaller(context.Background(), c))
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/a.txt", strings.NewReader("a"))
	out := g.handler.put(httptest.NewRecorder(), r, "a.txt")
	if out.Status != 499 {
		t.Errorf("outcome %+v, want 499", out)
	}
	if calls := g.audit.recorded(); len(calls) != 0 {
		t.Errorf("audit %q", calls)
	}
	if strings.Contains(g.log.String(), "upload failed") {
		t.Errorf("logged as a failure: %s", g.log.String())
	}
}
