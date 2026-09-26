package upstream

import (
	"bufio"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

var ctx = context.Background()

type deps struct {
	reg     *metrics.Registry
	m       *Metrics
	tallies *metrics.Tallies
	events  *metrics.Events
}

func newDeps() *deps {
	reg := metrics.NewRegistry()
	return &deps{reg: reg, m: NewMetrics(reg), tallies: metrics.NewTallies(), events: metrics.NewEvents()}
}

func (d *deps) options() Options {
	return Options{Metrics: d.m, Tallies: d.tallies, Events: d.events}
}

func newClient(t *testing.T, d *deps, baseURL string, auth *config.Auth, egress config.Egress, fileHosts ...string) *Client {
	t.Helper()
	up := &config.Upstream{Name: "up", URL: baseURL + "/", Auth: auth, FileHosts: fileHosts, MaxDownloads: 4}
	c, err := New("pypi", up, egress, d.options())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// loadAuth builds a resolved Auth through the configuration loader, the only
// way to set its secret.
func loadAuth(t *testing.T, yamlAuth string, env map[string]string) *config.Auth {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.yaml")
	text := "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x.example/\", auth: " + yamlAuth + " } ] } }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Repo("tools").Upstreams[0].Auth
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFetchHeadersAndScopedCredentials(t *testing.T) {
	var own, other http.Header
	ownSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		own = r.Header.Clone()
		io.WriteString(w, "own")
	}))
	defer ownSrv.Close()
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = r.Header.Clone()
		io.WriteString(w, "other")
	}))
	defer otherSrv.Close()

	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), ownSrv.URL, auth, config.Egress{}, "127.0.0.1")

	resp, err := c.Fetch(ctx, http.MethodGet, ownSrv.URL+"/simple/x/", http.Header{"If-None-Match": {`"abc"`}})
	if err != nil || body(t, resp) != "own" {
		t.Fatal(err)
	}
	if user, pass, ok := (&http.Request{Header: own}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the upstream's own host must get the credentials: %v", own)
	}
	if own.Get("Accept-Encoding") != "identity" || !strings.HasPrefix(own.Get("User-Agent"), "kissmirror/") || own.Get("If-None-Match") != `"abc"` {
		t.Errorf("headers: %v", own)
	}

	// A file URL on another host must never see the credentials.
	resp, err = c.Fetch(ctx, http.MethodGet, otherSrv.URL+"/packages/x.whl", nil)
	if err != nil || body(t, resp) != "other" {
		t.Fatal(err)
	}
	if other.Get("Authorization") != "" {
		t.Errorf("credentials leaked to another host: %v", other)
	}

	// Nor may a caller's own Authorization: the rule is the client's, and a
	// header it was handed carries credentials just as far.
	resp, err = c.Fetch(ctx, http.MethodGet, otherSrv.URL+"/packages/y.whl", http.Header{"Authorization": {"Basic Y2FsbGVyOnBhc3M="}})
	if err != nil || body(t, resp) != "other" {
		t.Fatal(err)
	}
	if other.Get("Authorization") != "" {
		t.Errorf("a caller's credentials leaked to another host: %v", other)
	}
}

// A page behind a reverse proxy without X-Forwarded-Proto lists its own
// host over plain http: the credentials must not follow (spec §7.1).
func TestCredentialsAreNotSentOnASchemeDowngrade(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rd, head := bufio.NewReader(conn), strings.Builder{}
		for {
			line, err := rd.ReadString('\n')
			head.WriteString(line)
			if err != nil || line == "\r\n" {
				break
			}
		}
		seen <- head.String()
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	}()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	// The upstream is https on that host and port; the page names http.
	c := newClient(t, newDeps(), "https://"+ln.Addr().String(), auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/files/x.whl", nil)
	if err == nil {
		resp.Body.Close()
	}
	if got := <-seen; strings.Contains(got, "Authorization:") {
		t.Errorf("the credentials went out in clear on a scheme downgrade:\n%s", got)
	}
}

// An upstream is read, never written, and only where the configuration says
// it lives (spec §8.4).
func TestFetchRefusesOtherMethodsAndOtherHosts(t *testing.T) {
	var seen atomic.Int32
	count := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) })
	own, other := httptest.NewServer(count), httptest.NewServer(count)
	defer own.Close()
	defer other.Close()
	d := newDeps()
	c := newClient(t, d, own.URL, nil, config.Egress{})
	for _, bad := range []struct {
		what string
		call func() error
	}{
		{"DELETE", func() error { _, err := c.Fetch(ctx, http.MethodDelete, own.URL+"/x", nil); return err }},
		{"POST", func() error { _, err := c.Fetch(ctx, http.MethodPost, own.URL+"/x", nil); return err }},
		{"a file on another host", func() error { _, err := c.Fetch(ctx, http.MethodGet, other.URL+"/x.whl", nil); return err }},
		// A URL that is not http is refused here, so that the transport's
		// "unsupported protocol scheme" never counts as a failure of the
		// upstream and never helps to open the breaker.
		{"an ftp URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "ftp://nexus.corp.example/x", nil); return err }},
		{"a schemeless URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "//nexus.corp.example/x", nil); return err }},
		{"a relative URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "/relative", nil); return err }},
	} {
		if err := bad.call(); err == nil {
			t.Errorf("%s must be refused", bad.what)
		}
	}
	// A refused URL is named without its query, whether it parses or not: the
	// refusal reaches the log and the dashboard, and the URLs that get here
	// come from upstream pages, which sign them.
	for _, secret := range []string{"ftp://nexus.corp.example/x?sig=SECRET", "http://[::1/x?sig=SECRET"} {
		err := func() error { _, err := c.Fetch(ctx, http.MethodGet, secret, nil); return err }()
		if err == nil {
			t.Fatalf("%s must be refused", secret)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("a refusal carries the query of the URL: %v", err)
		}
	}
	if seen.Load() != 0 {
		t.Errorf("%d requests were sent anyway", seen.Load())
	}
	// None of them said anything about the upstream.
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Error("a refusal must not count as a failure of the upstream")
	}
	// A host of file_hosts is reached, whatever its port.
	u, err := url.Parse(other.URL)
	if err != nil {
		t.Fatal(err)
	}
	withHost := newClient(t, d, own.URL, nil, config.Egress{}, u.Hostname())
	resp, err := withHost.Fetch(ctx, http.MethodGet, other.URL+"/x.whl", nil)
	if err != nil {
		t.Fatalf("a file_host must be reached: %v", err)
	}
	resp.Body.Close()
	if seen.Load() != 1 {
		t.Errorf("%d requests reached the file host", seen.Load())
	}
}

// The watchdog times the upstream, never the consumer: a client of a
// pass-through that stalls must not fail a body, nor open the breaker.
func TestASlowConsumerIsNotAnUpstreamFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "200000")
		w.Write(make([]byte, 200000)) // every byte is available at once
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 50 * time.Millisecond
	var wg sync.WaitGroup
	errs := make(chan error, breakerThreshold+1)
	for i := 0; i < breakerThreshold+1; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/f", nil)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if _, err := io.ReadFull(resp.Body, make([]byte, 1000)); err != nil {
				errs <- err
				return
			}
			time.Sleep(4 * c.idle) // the client stalls, the upstream does not
			if _, err := io.ReadAll(resp.Body); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("a stalled consumer failed its body: %v", err)
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Errorf("breaker open=%v, %d upstream errors", c.BreakerOpen(), d.tallies.Snapshot()["pypi"].UpstreamErrors)
	}
}

// One request, one failure: a 5xx is reported when it arrives, and its body
// breaking afterwards must not report it again.
func TestA5xxWhoseBodyBreaksIsOneFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "half of an error page")
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != 1 {
		t.Errorf("%d failures for one request", got)
	}
	if got := d.m.Requests.Value("pypi", "up", "5xx"); got != 1 {
		t.Errorf("%d requests counted", got)
	}
}

// A deadline that passed is how a request that took too long shows: it is a
// failure of the upstream, unlike a caller who cancelled.
func TestADeadlineThatPassesIsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 1 || d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("a deadline that passed must be counted as a failure")
	}
}

// A caller who cancelled is not counted at all.
func TestACancelledCallerIsNotCounted(t *testing.T) {
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/x", nil)
		done <- err
	}()
	<-arrived
	cancel()
	if err := <-done; err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 0 || d.tallies.Snapshot()["pypi"].UpstreamRequests != 0 {
		t.Error("a caller who cancelled must not be counted at all")
	}
}

// testClock is a time source the test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The dashboard reads the last error; the event ring gets at most one line
// per upstream per minute, whatever the rate of failures.
func TestFailuresAreRememberedAndAnnouncedOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d, clk := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o := d.options()
	o.Now = clk.now
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	if msg, at := c.LastError(); msg != "" || !at.IsZero() {
		t.Errorf("a fresh client has no last error: %q %v", msg, at)
	}
	for i := 0; i < 3; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	msg, at := c.LastError()
	if !strings.Contains(msg, "502") || !at.Equal(clk.now()) {
		t.Errorf("last error %q at %v", msg, at)
	}
	if ev := d.events.Recent(); len(ev) != 1 || ev[0].Level != "warn" || ev[0].Upstream != "up" {
		t.Fatalf("three failures in a minute make one event: %+v", ev)
	}
	clk.advance(2 * time.Minute)
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ev := d.events.Recent(); len(ev) != 2 {
		t.Errorf("a minute later the upstream is announced again: %+v", ev)
	}

	// The dashboard and the event ring are read by anyone: a request that
	// failed on a pre-signed URL must not show its signature. The URL that
	// fails here is the one a redirect led to.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + dead.Addr().String()
	dead.Close() // nothing listens there any more
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, gone+"/blob/abc?X-Amz-Signature=SECRETSIG#frag", http.StatusFound)
	}))
	defer front.Close()
	d2, clk2 := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o2 := d2.options()
	o2.Now = clk2.now
	c2, err := New("pypi", &config.Upstream{Name: "up", URL: front.URL + "/", FileHosts: []string{"127.0.0.1"}, MaxDownloads: 4}, config.Egress{}, o2)
	if err != nil {
		t.Fatal(err)
	}
	_, ferr := c2.Fetch(ctx, http.MethodGet, front.URL+"/files/private.whl", nil)
	if ferr == nil {
		t.Fatal("want an error")
	}
	failure, _ := c2.LastError()
	where := []string{"the error", ferr.Error(), "LastError", failure}
	for _, ev := range d2.events.Recent() {
		where = append(where, "an event", ev.Message)
	}
	for i := 0; i+1 < len(where); i += 2 {
		if strings.Contains(where[i+1], "SECRETSIG") || strings.Contains(where[i+1], "frag") {
			t.Errorf("%s carries the query of the failing URL: %s", where[i], where[i+1])
		}
		if !strings.Contains(where[i+1], "/blob/abc") {
			t.Errorf("%s should still say which path failed: %s", where[i], where[i+1])
		}
	}
}

// The series exists before anything happened, so that a dashboard draws the
// upstream from the start.
func TestTheBreakerGaugeExistsFromTheStart(t *testing.T) {
	d := newDeps()
	newClient(t, d, "http://nexus.corp.example", nil, config.Egress{})
	var b strings.Builder
	d.reg.WriteText(&b)
	if !strings.Contains(b.String(), `kissmirror_upstream_breaker_open{repo="pypi",upstream="up"} 0`) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

// One debug line per request, with neither the query nor a header.
func TestTheLoggerSeesOneLinePerRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	var log strings.Builder
	o := newDeps().options()
	o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/simple/x/?token=s3cret", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	line := log.String()
	if strings.Count(line, "upstream request") != 1 || !strings.Contains(line, "method=GET") || !strings.Contains(line, "status=200") {
		t.Errorf("log: %s", line)
	}
	if strings.Contains(line, "s3cret") || strings.Contains(line, "kissmirror/") {
		t.Errorf("neither the query nor a header may be logged: %s", line)
	}
}

func TestBearerToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer srv.Close()
	auth := loadAuth(t, "{ token_env: TOK }", map[string]string{"TOK": "tok-123"})
	c := newClient(t, newDeps(), srv.URL, auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodHead, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "Bearer tok-123" {
		t.Fatalf("Authorization = %q", got)
	}
}

// Go keeps the Authorization header on a redirect into a sub-domain of the
// host that was asked, so the upstream's password would reach a storage host
// that merely shares its domain. Both hops go through a proxy, so that no
// name has to resolve; the upstream is plain http, so that only the host rule
// can be what drops the credentials.
func TestCredentialsDoNotFollowARedirectToASubdomain(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		first := len(seen) == 1
		mu.Unlock()
		if first {
			http.Redirect(w, r, "http://cdn.nexus.corp.example/blob", http.StatusFound)
			return
		}
		io.WriteString(w, "bytes")
	}))
	defer proxy.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), "http://nexus.corp.example", auth, config.Egress{Proxy: proxy.URL})
	resp, err := c.Fetch(ctx, http.MethodGet, "http://nexus.corp.example/simple/x/", nil)
	if err != nil || body(t, resp) != "bytes" {
		t.Fatalf("the redirect must be followed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("%d requests went out", len(seen))
	}
	if user, pass, ok := (&http.Request{Header: seen[0]}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the upstream's own host must get the credentials: %v", seen[0])
	}
	if got := seen[1].Get("Authorization"); got != "" {
		t.Errorf("the credentials followed a redirect into a sub-domain: %q", got)
	}
}

func TestRedirectToAnotherHostDropsTheCredentials(t *testing.T) {
	var storage http.Header
	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storage = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer storageSrv.Close()
	// Same server, reached under another host name: Go compares host names.
	elsewhere := strings.Replace(storageSrv.URL, "127.0.0.1", "localhost", 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere+"/signed", http.StatusFound)
	}))
	defer front.Close()

	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), front.URL, auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, front.URL+"/release.tar.gz", nil)
	if err != nil || body(t, resp) != "bytes" {
		t.Fatalf("the redirect must be followed: %v", err)
	}
	if storage.Get("Authorization") != "" {
		t.Fatalf("credentials followed the redirect: %v", storage)
	}
}

func TestCountsAndClasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			io.WriteString(w, "12345")
		case "/304":
			w.WriteHeader(http.StatusNotModified)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/403":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for _, path := range []string{"/ok", "/304", "/gone", "/403", "/500"} {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
	}
	for class, want := range map[string]uint64{"2xx": 1, "304": 1, "404": 1, "4xx": 1, "5xx": 1, "error": 0} {
		if got := d.m.Requests.Value("pypi", "up", class); got != want {
			t.Errorf("code_class %s = %d, want %d", class, got, want)
		}
	}
	if got := d.m.Bytes.Value("pypi", "up"); got != 5 {
		t.Errorf("bytes = %d", got)
	}
	want := metrics.Counts{UpstreamRequests: 5, UpstreamErrors: 1, BytesFetched: 5}
	if got := d.tallies.Snapshot()["pypi"]; got != want {
		t.Errorf("tallies = %+v", got)
	}
}

func TestBreakerShortCircuits(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen", err)
	}
	if hits.Load() != breakerThreshold {
		t.Errorf("an open breaker must not touch the network: %d hits", hits.Load())
	}
	if !c.BreakerOpen() || d.m.BreakerOpen.Value("pypi", "up") != 1 {
		t.Error("the gauge must say open")
	}
	// One line for the failures, one for the breaker.
	if ev := d.events.Recent(); len(ev) != 2 || ev[0].Level != "warn" || ev[0].Upstream != "up" ||
		!strings.Contains(ev[0].Message, "circuit breaker opened") {
		t.Errorf("events: %+v", ev)
	}
}

// breakerRig is a client on a test clock, over a server that answers 502 on
// /fail and whatever the test scripts on /probe.
func breakerRig(t *testing.T, probe http.HandlerFunc) (*Client, *testClock, string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	mux.HandleFunc("/probe", probe)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	d, clk := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o := d.options()
	o.Now = clk.now
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/fail", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if !c.BreakerOpen() {
		t.Fatal("five 5xx must open the breaker")
	}
	return c, clk, srv.URL
}

// The probe's headers close the breaker: the requests behind it do not wait
// for the end of what can be a long download. Its body still owes the one
// report of the request, and a body that breaks reopens the breaker.
func TestAProbesHeadersUnblockTheOtherRequests(t *testing.T) {
	release := make(chan struct{})
	c, clk, base := breakerRig(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			panic(http.ErrAbortHandler) // the body breaks halfway
		case <-r.Context().Done(): // the client left: nothing keeps the server
		}
	})
	clk.advance(31 * time.Second)

	probe, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Body.Close()
	if c.BreakerOpen() || c.Blocked() {
		t.Fatal("the probe answered: the breaker closes at its headers, not at the end of its body")
	}
	// A second request goes through while the probe's body is still in flight.
	// Its own body is left open on purpose: it owes a report too, and that
	// report must not be what the probe's failure below is judged on.
	second, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatalf("a request behind an answering probe: %v", err)
	}
	defer second.Body.Close()

	close(release)
	if _, err := io.ReadAll(probe.Body); err == nil {
		t.Fatal("the probe's body must break")
	}
	if !c.BreakerOpen() {
		t.Error("a probe whose body fails must reopen the breaker")
	}
}

// A probe whose body ends well clears the failure count: it takes five fresh
// failures to open the breaker again.
func TestAProbeThatEndsWellClearsTheFailures(t *testing.T) {
	c, clk, base := breakerRig(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the object")
	})
	clk.advance(31 * time.Second)
	resp, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := body(t, resp); b != "the object" {
		t.Fatalf("the probe read %q", b)
	}
	if c.BreakerOpen() {
		t.Fatal("a probe that answered and ended must leave the breaker closed")
	}
	for i := 0; i < breakerThreshold-1; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, base+"/fail", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if c.BreakerOpen() {
		t.Error("four failures after a probe that succeeded must not open the breaker")
	}
	resp, err = c.Fetch(ctx, http.MethodGet, base+"/fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !c.BreakerOpen() {
		t.Error("the fifth failure must open the breaker again")
	}
}

func TestTransportErrorIsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there any more
	d := newDeps()
	c := newClient(t, d, url, nil, config.Egress{})
	if _, err := c.Fetch(ctx, http.MethodGet, url+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 1 || d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("a transport error must be counted as an error")
	}
}

func TestIdleBodyFails(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 100 * time.Millisecond
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	if err == nil || !strings.Contains(err.Error(), "no byte for") {
		t.Fatalf("got %v, want an idle timeout", err)
	}
	if d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("an idle body must be counted as an upstream error")
	}
}

// stalling answers 200, sends a few bytes and then says nothing: the upstream
// the 60 s watchdog exists for. Its answer is a 2xx, its body a failure.
func stalling(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

// An upstream that answers 200 and then stalls must open the breaker: the
// answer is only half known at its headers, so nothing is reported there and
// the body reports the one outcome of the request.
func TestIdleBodiesOpenTheBreaker(t *testing.T) {
	srv := stalling(t)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 50 * time.Millisecond
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Fatalf("request %d: want an idle timeout", i)
		}
		resp.Body.Close()
	}
	if !c.BreakerOpen() {
		t.Fatal("bodies that keep going idle must open the breaker")
	}
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen", err)
	}
	// The answer was a 200: that is the class it is counted under, and
	// UpstreamErrors is what says the request failed all the same.
	if got := d.m.Requests.Value("pypi", "up", "2xx"); got != breakerThreshold {
		t.Errorf("code_class 2xx = %d, want %d", got, breakerThreshold)
	}
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != breakerThreshold {
		t.Errorf("UpstreamErrors = %d, want %d", got, breakerThreshold)
	}
}

// A caller that stops reading says nothing against the upstream: closing a
// body before its end is the success of a request that was answered.
func TestABodyClosedBeforeItsEndIsASuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Header().Set("Content-Length", "100000")
			w.Write(make([]byte, 100000))
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold-1; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/502", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The run of failures was broken, so a fifth one does not open anything.
	resp, err = c.Fetch(ctx, http.MethodGet, srv.URL+"/502", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if c.BreakerOpen() {
		t.Error("a body closed before its end must reset the failure count")
	}
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != breakerThreshold {
		t.Errorf("UpstreamErrors = %d, want %d", got, breakerThreshold)
	}
}

// handRead is a body whose reads the test releases one at a time, so that a
// Close can be made to land exactly while a Read is doing its bookkeeping.
type handRead struct {
	release chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (h *handRead) Read(p []byte) (int, error) {
	select {
	case <-h.release:
		p[0] = 'x'
		return 1, nil
	case <-h.closed:
		return 0, errors.New("read on a closed body")
	}
}

func (h *handRead) Close() error {
	h.once.Do(func() { close(h.closed) })
	return nil
}

// The wrapper's state is written by Read and by Close, which run at the same
// time whenever a download is aborted from another goroutine. Under -race
// this says that they do not write it at once; it is also what says that
// bytes are not counted twice.
func TestAConcurrentCloseDoesNotRaceWithARead(t *testing.T) {
	d := newDeps()
	c := newClient(t, d, "http://nexus.corp.example", nil, config.Egress{})
	for i := 0; i < 50; i++ {
		h := &handRead{release: make(chan struct{}), closed: make(chan struct{})}
		cctx, cancel := context.WithCancel(ctx)
		b := c.watch(cctx, h, cancel, false)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			close(h.release) // every read from here on returns its byte
			for {
				if _, err := b.Read(make([]byte, 1)); err != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			b.Close()
		}()
		wg.Wait()
	}
	// One byte per read, and every read that returned one was counted once.
	if got := d.tallies.Snapshot()["pypi"].BytesFetched; got != int64(d.m.Bytes.Value("pypi", "up")) {
		t.Errorf("the tallies say %d bytes, the metrics %d", got, d.m.Bytes.Value("pypi", "up"))
	}
}

// http.Response.Body promises that Close unblocks a Read waiting in another
// goroutine, which is how a download is aborted.
func TestCloseFromAnotherGoroutineEndsABlockedRead(t *testing.T) {
	srv := stalling(t)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The bytes that came; the read that follows waits for a byte that never
	// arrives, well inside the idle timeout, which is the default 60 s here.
	if _, err := io.ReadFull(resp.Body, make([]byte, len("some bytes"))); err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		blocked <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := resp.Body.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	select {
	case err := <-blocked:
		if err == nil {
			t.Error("a read of a closed body must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not unblock the read")
	}
	if got := d.tallies.Snapshot()["pypi"].BytesFetched; got != int64(len("some bytes")) {
		t.Errorf("BytesFetched = %d, want %d", got, len("some bytes"))
	}
}

func TestACallerWhoGivesUpIsNotAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold+1; i++ {
		cctx, cancel := context.WithCancel(ctx)
		resp, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/big", nil)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Fatal("callers who give up must not open the breaker")
	}
}

func TestProxyAndNoProxy(t *testing.T) {
	var proxied []string
	var proxyAuth string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.URL.String())
		proxyAuth = r.Header.Get("Proxy-Authorization")
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "direct") }))
	defer direct.Close()

	path := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(path, []byte("data: /d\negress: { proxy: \""+proxy.URL+"\", proxy_auth: { username: svc, password_env: PP }, no_proxy: [\"127.0.0.1\"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(string) (string, bool) { return "hunter2", true }})
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, newDeps(), "http://pypi.invalid", nil, cfg.Egress, "127.0.0.1")

	resp, err := c.Fetch(ctx, http.MethodGet, "http://pypi.invalid/simple/x/", nil)
	if err != nil || body(t, resp) != "via proxy" {
		t.Fatalf("the request must go through the proxy: %v", err)
	}
	if len(proxied) != 1 || proxied[0] != "http://pypi.invalid/simple/x/" || !strings.HasPrefix(proxyAuth, "Basic ") {
		t.Errorf("proxied %v, Proxy-Authorization %q", proxied, proxyAuth)
	}
	resp, err = c.Fetch(ctx, http.MethodGet, direct.URL+"/x", nil)
	if err != nil || body(t, resp) != "direct" {
		t.Fatalf("a no_proxy host must be reached directly: %v", err)
	}
}

func TestBypassProxy(t *testing.T) {
	list := []string{"nexus.corp.example", ".internal.example", " Example.ORG "}
	for host, want := range map[string]bool{
		"nexus.corp.example": true, "a.nexus.corp.example": true, "corp.example": false,
		"x.internal.example": true, "internal.example": false,
		"example.org": true, "pypi.org": false,
	} {
		if got := bypassProxy(list, host); got != want {
			t.Errorf("bypassProxy(%q) = %v, want %v", host, got, want)
		}
	}
	if !bypassProxy([]string{"*"}, "anything") || bypassProxy(nil, "anything") {
		t.Error("star and empty list")
	}
}

func TestCAFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls") }))
	defer srv.Close()

	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil); err == nil {
		t.Fatal("an unknown authority must be refused")
	}

	ca := filepath.Join(t.TempDir(), "ca.pem")
	der := srv.Certificate().Raw
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	c = newClient(t, newDeps(), srv.URL, nil, config.Egress{CAFile: ca})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil || body(t, resp) != "tls" {
		t.Fatalf("the private authority of ca_file must be trusted: %v", err)
	}

	if _, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/"}, config.Egress{CAFile: filepath.Join(t.TempDir(), "absent.pem")}, Options{}); err == nil {
		t.Error("a missing ca_file must fail New")
	}
}

// N1, the same leak by another door: the upstream itself redirects to plain
// http on its own host name, which Go would follow with the credentials
// because it compares host names only.
func TestCredentialsDoNotFollowARedirectToPlainHTTP(t *testing.T) {
	var plain http.Header
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plain = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer plainSrv.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plainSrv.URL+"/simple/x/", http.StatusMovedPermanently)
	}))
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), tlsSrv.URL, auth, config.Egress{CAFile: ca}, "127.0.0.1")
	resp, err := c.Fetch(ctx, http.MethodGet, tlsSrv.URL+"/simple/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); got != "bytes" {
		t.Fatalf("the redirect must still be followed: %q", got)
	}
	if plain.Get("Authorization") != "" {
		t.Errorf("the credentials followed an https -> http redirect: %q", plain.Get("Authorization"))
	}
}

// An upstream configured as plain http that redirects to https keeps its
// credentials: the rule is a downgrade rule, not a scheme rule.
func TestCredentialsFollowAnUpgradeToHTTPS(t *testing.T) {
	var seen http.Header
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tlsSrv.URL+"/simple/x/", http.StatusMovedPermanently)
	}))
	defer front.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), front.URL, auth, config.Egress{CAFile: ca}, "127.0.0.1")
	resp, err := c.Fetch(ctx, http.MethodGet, front.URL+"/simple/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if user, pass, ok := (&http.Request{Header: seen}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("an upgrade to https must keep the credentials: %v", seen)
	}
}

// OwnHost is the upstream's scheme and host, port included, compared as the
// credential rule compares them: a file host, a storage back end on another
// port or the same host over plain http do not speak for the upstream (auth
// spec §16, C1).
func TestOwnHost(t *testing.T) {
	c := newClient(t, newDeps(), "https://Registry.example:8443/v2", nil, config.Egress{}, "files.example")
	for raw, want := range map[string]bool{
		"https://registry.example:8443/v2/x/blobs/sha256:00": true,
		"https://REGISTRY.example:8443/other":                true,
		"https://registry.example/v2/x":                      false,
		"https://registry.example:9000/v2/x":                 false,
		"http://registry.example:8443/v2/x":                  false,
		"https://files.example/x":                            false,
		"https://storage.example/signed?sig=abc":             false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.OwnHost(u); got != want {
			t.Errorf("OwnHost(%s) = %v, want %v", raw, got, want)
		}
	}
	if c.OwnHost(nil) {
		t.Error("OwnHost(nil) = true")
	}
}
