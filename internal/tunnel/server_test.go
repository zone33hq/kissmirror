package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// serverAz stands for authz.Service on the listener: km_good is the service
// account ci, as a Bearer token or as the password of any Basic user (Go's
// Transport sends the URL's user:password); anonymous may open nothing;
// repo "other" is not granted to ci. It is read-only, so safe for the
// connection goroutines.
type serverAz struct{}

func (serverAz) Authenticate(_ context.Context, h, _ string) (auth.Principal, error) {
	ci := auth.Principal{Name: "ci", Kind: auth.KindServiceAccount, TokenID: "tok1"}
	switch {
	case h == "":
		return auth.Anonymous, nil
	case h == "Bearer km_good":
		return ci, nil
	case strings.HasPrefix(h, "Basic "):
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
		if _, pw, ok := strings.Cut(string(raw), ":"); err == nil && ok && pw == "km_good" {
			return ci, nil
		}
	}
	return auth.Anonymous, &authz.CredentialError{Cause: auth.ErrInvalidToken}
}

func (serverAz) TunnelAllowed(p auth.Principal, repo *config.Repo, _ netip.Addr) string {
	switch {
	case p.Kind == auth.KindAnonymous:
		return "auth_required"
	case repo.Name == "other":
		return "denied_actor"
	}
	return ""
}

// fakeAudit records what the server audits.
type fakeAudit struct {
	mu      sync.Mutex
	refused []string // result of each TunnelRefused, with its host:port and repo
	failed  int
}

func (f *fakeAudit) TunnelRefused(c authz.Caller, repo *config.Repo, host string, port int, result string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := "-"
	if repo != nil {
		name = repo.Name
	}
	f.refused = append(f.refused, fmt.Sprintf("%s %s:%d %s", result, host, port, name))
}

func (f *fakeAudit) AuthFailed(authz.Caller, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed++
}

func (f *fakeAudit) snapshot() ([]string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.refused...), f.failed
}

// syncBuf is a log sink the connection goroutines can share.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// requestLines are the decoded `request` lines of the log.
func (s *syncBuf) requestLines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line %q: %v", l, err)
		}
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

type harness struct {
	t      *testing.T
	srv    *Server
	addr   string
	reg    *metrics.Registry
	events *metrics.Events
	audit  *fakeAudit
	logs   *syncBuf
	lim    *limiter.Limiter
	// hanging receives once per dial of hang.test, when the dial has
	// started: what a test that acts during a dial waits on.
	hanging chan struct{}

	mu     sync.Mutex
	recs   []Record
	opened []string
	now    time.Time
	serve  chan error
}

// The fixture addresses: the fake resolver maps names to documentation
// addresses, and the fake Dial maps those to local servers, since loopback
// is refused even with allow_private.
var (
	echoIP    = netip.MustParseAddr("203.0.113.10")
	timeoutIP = netip.MustParseAddr("203.0.113.20")
	tlsIP     = netip.MustParseAddr("203.0.113.30")
	hangIP    = netip.MustParseAddr("203.0.113.40")
	// closingIP connects, but CloseAll runs while it does: the dial wins
	// a race the drain has already ended.
	closingIP = netip.MustParseAddr("203.0.113.50")
)

type mapResolver map[string][]netip.Addr

func (m mapResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := m[host]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// echoServer copies back what it reads, then half-closes.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
				c.(*net.TCPConn).CloseWrite()
				io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

type harnessOpts struct {
	yaml    string // the tunnel block's extra keys and log.requests
	tlsAddr string
	header  time.Duration
	az      Authorizer // nil: serverAz
}

func newHarness(t *testing.T, ho harnessOpts) *harness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	y := `data: /d
` + ho.yaml + `
repos:
  payments: { format: tunnel, hosts: ["api.test", "example.com", "fail.test", "slow.test", "local.test", "hang.test", "closing.test"] }
  other: { format: tunnel, hosts: ["denied.test"] }
`
	if !strings.Contains(ho.yaml, "tunnel:") {
		y = strings.Replace(y, "data: /d\n", "data: /d\ntunnel: { listen: \"127.0.0.1:3128\" }\n", 1)
	}
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	echo := echoServer(t)
	h := &harness{
		t: t, reg: metrics.NewRegistry(), events: metrics.NewEvents(), audit: &fakeAudit{}, logs: &syncBuf{},
		now: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), serve: make(chan error, 1),
		hanging: make(chan struct{}, 16),
	}
	h.lim = limiter.New(h.clock, 10*time.Second)
	h.lim.SetSleep(func(context.Context, time.Duration) error { return nil })
	d := &Dialer{
		Resolver: mapResolver{
			"api.test":     {echoIP},
			"example.com":  {tlsIP},
			"slow.test":    {timeoutIP},
			"local.test":   {netip.MustParseAddr("127.0.0.1")},
			"denied.test":  {echoIP},
			"hang.test":    {hangIP},
			"closing.test": {closingIP},
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var nd net.Dialer
			switch addr {
			case netip.AddrPortFrom(timeoutIP, 443).String():
				return nil, fmt.Errorf("dial %s: %w", addr, os.ErrDeadlineExceeded)
			case netip.AddrPortFrom(hangIP, 443).String():
				// A destination that never answers: the dial ends only
				// when its context does.
				select {
				case h.hanging <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, ctx.Err()
			case netip.AddrPortFrom(tlsIP, 443).String():
				return nd.DialContext(ctx, network, ho.tlsAddr)
			case netip.AddrPortFrom(closingIP, 443).String():
				h.srv.CloseAll()
				return nd.DialContext(context.Background(), network, echo)
			}
			return nd.DialContext(ctx, network, echo)
		},
	}
	var az Authorizer = serverAz{}
	if ho.az != nil {
		az = ho.az
	}
	h.srv = New(Options{
		Config: cfg, Authz: az, Audit: h.audit, Limiter: h.lim, Dialer: d,
		Registry: h.reg, Events: h.events,
		Logger:  slog.New(slog.NewJSONHandler(h.logs, nil)),
		Observe: func(r Record) { h.mu.Lock(); h.recs = append(h.recs, r); h.mu.Unlock() },
		Opened:  func(repo string) { h.mu.Lock(); h.opened = append(h.opened, repo); h.mu.Unlock() },
		Now:     h.clock,
	})
	if ho.header > 0 {
		h.srv.headerTimeout = ho.header
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.addr = ln.Addr().String()
	go func() { h.serve <- h.srv.Serve(ln) }()
	t.Cleanup(func() {
		h.srv.StopAccepting()
		h.srv.CloseAll()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.srv.Wait(ctx); err != nil {
			t.Errorf("Wait: %v", err)
		}
	})
	return h
}

func (h *harness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

// records waits until n records have been observed and returns them.
func (h *harness) records(n int) []Record {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		got := append([]Record(nil), h.recs...)
		h.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("got %d records, want %d: %+v", len(got), n, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// dialStarted waits until a dial of hang.test is in progress.
func (h *harness) dialStarted() {
	h.t.Helper()
	select {
	case <-h.hanging:
	case <-time.After(10 * time.Second):
		h.t.Fatal("the dial of hang.test did not start")
	}
}

func (h *harness) dial() net.Conn {
	h.t.Helper()
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

// ask sends raw request text and reads the answer to a refusal.
func (h *harness) ask(req string) (*http.Response, string) {
	h.t.Helper()
	c := h.dial()
	if _, err := io.WriteString(c, req); err != nil {
		h.t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		h.t.Fatalf("reading the answer to %q: %v", req, err)
	}
	body, _ := io.ReadAll(resp.Body)
	c.Close()
	return resp, string(body)
}

func (h *harness) metricsText() string {
	var b strings.Builder
	if err := h.reg.WriteText(&b); err != nil {
		h.t.Fatal(err)
	}
	return b.String()
}

const established = "HTTP/1.1 200 Connection Established\r\n\r\n"

func connectReq(target string, hdr ...string) string {
	s := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	for _, x := range hdr {
		s += x + "\r\n"
	}
	return s + "\r\n"
}

const goodAuth = "Proxy-Authorization: Bearer km_good"

// openTunnel opens a tunnel to api.test and checks the 200.
func (h *harness) openTunnel() net.Conn {
	h.t.Helper()
	c := h.dial()
	io.WriteString(c, connectReq("api.test:443", goodAuth))
	buf := make([]byte, len(established))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != established {
		h.t.Fatalf("answer %q, %v", buf, err)
	}
	return c
}

func echoes(t *testing.T, c net.Conn, s string) {
	t.Helper()
	if _, err := io.WriteString(c, s); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(s))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != s {
		t.Fatalf("echo %q, %v", buf, err)
	}
}

func TestServeTunnelEcho(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.openTunnel()
	echoes(t, c, "ping!")
	c.(*net.TCPConn).CloseWrite()
	if rest, err := io.ReadAll(c); err != nil || len(rest) != 0 {
		t.Fatalf("after close: %q, %v", rest, err)
	}
	c.Close()

	r := h.records(1)[0]
	r.Duration = 0
	want := Record{Repo: "payments", Host: "api.test", Port: 443, Addr: netip.AddrPortFrom(echoIP, 443),
		Status: 200, Result: "tunnel", In: 5, Out: 5, Client: netip.MustParseAddr("127.0.0.1"), Actor: "ci", Token: "tok1"}
	if r != want {
		t.Fatalf("record\n got %+v\nwant %+v", r, want)
	}
	lines := h.logs.requestLines(t)
	if len(lines) != 1 {
		t.Fatalf("%d request lines: %v", len(lines), lines)
	}
	for _, k := range []string{"repo", "host", "port", "address", "status", "result", "bytes_in", "bytes_out", "duration_ms", "client", "actor", "token"} {
		if _, ok := lines[0][k]; !ok {
			t.Errorf("log line lacks %q: %v", k, lines[0])
		}
	}
	if lines[0]["address"] != "203.0.113.10:443" || lines[0]["result"] != "tunnel" || lines[0]["bytes_in"] != float64(5) {
		t.Errorf("log line %v", lines[0])
	}
	if refused, failed := h.audit.snapshot(); len(refused) != 0 || failed != 0 {
		t.Errorf("an opened tunnel is not audited: %v %d", refused, failed)
	}
	if len(h.srv.Open()) != 0 {
		t.Errorf("still open: %+v", h.srv.Open())
	}
}

// A tunnel is reported opened while it is open, once, and a refusal is
// never reported (tunnel spec §19.2: "opened" counts at admission).
func TestServeOpenedAtAdmission(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.openTunnel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		got := append([]string(nil), h.opened...)
		h.mu.Unlock()
		if len(got) == 1 && got[0] == "payments" {
			break
		}
		if len(got) > 1 || time.Now().After(deadline) {
			t.Fatalf("opened %v while the tunnel is open, want [payments]", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(h.srv.Open()); n != 1 {
		t.Fatalf("%d open, want 1", n)
	}
	c.Close()
	h.records(1)
	if resp, _ := h.ask(connectReq("api.test:443")); resp.StatusCode != 407 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	h.records(2)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.opened) != 1 {
		t.Errorf("opened %v after a refusal, want one", h.opened)
	}
}

func TestServePipelinedBytes(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.dial()
	io.WriteString(c, connectReq("api.test:443", goodAuth)+"hello")
	buf := make([]byte, len(established)+5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != established+"hello" {
		t.Fatalf("got %q, %v", buf, err)
	}
	echoes(t, c, " again")
}

func TestServeGoClient(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "through")
	}))
	defer ts.Close()
	h := newHarness(t, harnessOpts{tlsAddr: ts.Listener.Addr().String()})
	tr := ts.Client().Transport.(*http.Transport).Clone()
	proxy, _ := url.Parse("http://x:km_good@" + h.addr)
	tr.Proxy = http.ProxyURL(proxy)
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "through" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
}

func TestServeAnswers(t *testing.T) {
	const notConnect = "this listener only opens HTTPS tunnels (CONNECT); plain HTTP is not proxied\n"
	const badTarget = "the CONNECT target must be a host name and a port\n"
	for _, tc := range []struct {
		name, req string
		status    int
		result    string
		body      string
		header    [2]string
		audited   bool
	}{
		{"get", "GET http://api.test/ HTTP/1.1\r\nHost: api.test\r\n\r\n", 405, "bad_request", notConnect, [2]string{"Allow", "CONNECT"}, false},
		{"no port", connectReq("api.test", goodAuth), 400, "bad_request", badTarget, [2]string{}, false},
		{"ipv4 literal", connectReq("203.0.113.10:443", goodAuth), 400, "bad_request", badTarget, [2]string{}, false},
		{"ipv6 literal", connectReq("[::1]:443", goodAuth), 400, "bad_request", badTarget, [2]string{}, false},
		{"junk target", "CONNECT <script>:443 HTTP/1.1\r\n\r\n", 400, "bad_request", "", [2]string{}, false},
		{"host not listed", connectReq("nothere.test:443", goodAuth), 403, "denied_host", "nothere.test:443 is not in any tunnel repo of this instance\n", [2]string{}, true},
		{"no credentials", connectReq("api.test:443"), 407, "auth_required", "", [2]string{"Proxy-Authenticate", `Basic realm="KissMirror"`}, true},
		{"bad token", connectReq("api.test:443", "Proxy-Authorization: Bearer km_bad"), 407, "auth_failed", "", [2]string{"Proxy-Authenticate", `Basic realm="KissMirror"`}, false},
		{"not granted", connectReq("denied.test:443", goodAuth), 403, "denied_actor", "ci may not open tunnels to denied.test:443\n", [2]string{}, true},
		{"no such name", connectReq("fail.test:443", goodAuth), 502, "dns_error", "", [2]string{}, true},
		{"dial timeout", connectReq("slow.test:443", goodAuth), 504, "dial_error", "", [2]string{}, true},
		{"loopback answer", connectReq("local.test:443", goodAuth), 403, "denied_address", "local.test resolves to 127.0.0.1, a loopback address\n", [2]string{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, harnessOpts{})
			resp, body := h.ask(tc.req)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d (%q), want %d", resp.StatusCode, body, tc.status)
			}
			if tc.body != "" && body != tc.body {
				t.Errorf("body %q, want %q", body, tc.body)
			}
			if strings.Contains(body, "<script>") {
				t.Errorf("client text echoed: %q", body)
			}
			if tc.header[0] != "" && resp.Header.Get(tc.header[0]) != tc.header[1] {
				t.Errorf("%s: %q", tc.header[0], resp.Header.Get(tc.header[0]))
			}
			if !resp.Close || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
				t.Errorf("headers %v", resp.Header)
			}
			// One record arrives; a moment later it is still the only one.
			h.records(1)
			time.Sleep(20 * time.Millisecond)
			if recs := h.records(1); len(recs) != 1 || recs[0].Result != tc.result || recs[0].Status != tc.status {
				t.Fatalf("records %+v", recs)
			}
			lines := h.logs.requestLines(t)
			if len(lines) != 1 || lines[0]["result"] != tc.result {
				t.Fatalf("log %v", lines)
			}
			if tc.result == "denied_host" {
				if _, ok := lines[0]["repo"]; ok {
					t.Errorf("denied_host logs no repo: %v", lines[0])
				}
			}
			refused, failed := h.audit.snapshot()
			if tc.audited {
				if len(refused) != 1 || !strings.HasPrefix(refused[0], tc.result+" ") {
					t.Errorf("audit %v, want one %s", refused, tc.result)
				}
				// denied_host has no repo to key its record on; every
				// other refusal is attributed to one (spec §18.7).
				if len(refused) == 1 && strings.HasSuffix(refused[0], " -") != (tc.result == "denied_host") {
					t.Errorf("audit %v: repo attribution", refused)
				}
			} else if len(refused) != 0 {
				t.Errorf("audit %v, want none", refused)
			}
			if wantFailed := tc.result == "auth_failed"; (failed == 1) != wantFailed {
				t.Errorf("AuthFailed calls %d", failed)
			}
		})
	}
}

func TestServeHeaderLimits(t *testing.T) {
	h := newHarness(t, harnessOpts{header: 100 * time.Millisecond})

	// Both are answered 400 with a sentence of ours and recorded as
	// bad_request; neither opens anything.
	check := func(what string, got []byte, n int) {
		t.Helper()
		resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(got)), nil)
		if err != nil || resp.StatusCode != 400 {
			t.Fatalf("%s: answer %q, %v", what, got, err)
		}
		if r := h.records(n)[n-1]; r.Status != 400 || r.Result != "bad_request" || r.Host != "" {
			t.Fatalf("%s: record %+v", what, r)
		}
	}
	c := h.dial()
	io.WriteString(c, "CONNECT api.test:443 HTTP/1.1\r\n"+goodAuth+"\r\nX-Pad: "+strings.Repeat("a", 17<<10)+"\r\n\r\n")
	got, _ := io.ReadAll(c)
	check("oversized headers", got, 1)

	c = h.dial()
	start := time.Now()
	got, _ = io.ReadAll(c)
	if time.Since(start) > 3*time.Second {
		t.Fatalf("silent client closed after %s", time.Since(start))
	}
	check("silent client", got, 2)
}

func TestServeLimiter(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	var slept int
	h.lim.SetSleep(func(context.Context, time.Duration) error { slept++; return nil })
	bad := connectReq("api.test:443", "Proxy-Authorization: Bearer km_bad")
	for i := 1; i <= 5; i++ {
		if resp, _ := h.ask(bad); resp.StatusCode != 407 {
			t.Fatalf("attempt %d: %d", i, resp.StatusCode)
		}
	}
	if slept != 0 {
		t.Fatalf("waited before the sixth: %d", slept)
	}
	if resp, _ := h.ask(bad); resp.StatusCode != 407 || slept != 1 {
		t.Fatalf("sixth: %d, slept %d", resp.StatusCode, slept)
	}
	// The clock does not move, so the queue fills: attempts 7 to 10 wait,
	// the eleventh is refused outright.
	var resp *http.Response
	for i := 7; i <= 11; i++ {
		resp, _ = h.ask(bad)
	}
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "10" {
		t.Fatalf("eleventh: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	limited := 0
	for _, r := range h.records(11) {
		if r.Result == "auth_limited" && r.Status == 429 {
			limited++
		}
	}
	if limited != 1 {
		t.Fatalf("%d auth_limited records, want 1: %+v", limited, h.records(11))
	}
	if _, failed := h.audit.snapshot(); failed != 10 {
		t.Errorf("AuthFailed %d times, want 10: a limited attempt is not audited", failed)
	}
}

func TestServeBounds(t *testing.T) {
	h := newHarness(t, harnessOpts{yaml: `tunnel: { listen: "127.0.0.1:3128", max_tunnels_per_client: 1 }`})
	c := h.openTunnel()
	const msg = "the tunnel listener refused a connection: max_tunnels_per_client (1) reached for 127.0.0.1"
	for i := 0; i < 2; i++ {
		resp, _ := h.ask(connectReq("api.test:443", goodAuth))
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "1" {
			t.Fatalf("second tunnel: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}
	recs := h.records(2)
	if recs[0].Result != "limit" || recs[0].Status != 503 || recs[0].Repo != "payments" {
		t.Fatalf("record %+v", recs[0])
	}
	if refused, _ := h.audit.snapshot(); len(refused) != 0 {
		t.Errorf("limit is not audited: %v", refused)
	}
	ev := h.events.Recent()
	if len(ev) != 1 || ev[0].Message != msg || ev[0].Level != "warn" {
		t.Fatalf("events %+v", ev)
	}
	h.advance(61 * time.Minute)
	h.ask(connectReq("api.test:443", goodAuth))
	h.records(3)
	if ev := h.events.Recent(); len(ev) != 2 {
		t.Fatalf("an hour later: %+v", ev)
	}
	echoes(t, c, "still")
}

func TestServeStopAccepting(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.openTunnel()
	h.srv.StopAccepting()
	select {
	case err := <-h.serve:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	if c2, err := net.Dial("tcp", h.addr); err == nil {
		c2.Close()
		t.Fatal("a new connection was accepted")
	}
	echoes(t, c, "after stop")
	if o := h.srv.Open(); len(o) != 1 || o[0].Repo != "payments" || o[0].Addr != netip.AddrPortFrom(echoIP, 443) ||
		o[0].Actor != "ci" || o[0].Counters.In.Load() != 10 {
		t.Fatalf("Open: %+v", o)
	}
	h.srv.CloseAll()
	if _, err := io.ReadAll(c); err != nil && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("after CloseAll: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.srv.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

func TestServeLogErrorsOnly(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		lines int
	}{{"errors", 1}, {"none", 0}} {
		t.Run(tc.mode, func(t *testing.T) {
			h := newHarness(t, harnessOpts{yaml: "log: { requests: " + tc.mode + " }"})
			c := h.openTunnel()
			c.Close()
			h.records(1)
			h.ask(connectReq("nothere.test:443"))
			h.records(2)
			if lines := h.logs.requestLines(t); len(lines) != tc.lines {
				t.Fatalf("%d lines: %v", len(lines), lines)
			}
		})
	}
}

func TestServeMetrics(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	for _, want := range []string{
		`kissmirror_tunnel_requests_total{repo="other",result="tunnel"} 0`,
		`kissmirror_tunnels_open{repo="other"} 0`,
		`kissmirror_tunnel_bytes_total{repo="other",direction="out"} 0`,
	} {
		if !strings.Contains(h.metricsText(), want) {
			t.Errorf("not seeded: %s", want)
		}
	}
	c := h.openTunnel()
	if !strings.Contains(h.metricsText(), `kissmirror_tunnels_open{repo="payments"} 1`) {
		t.Errorf("open tunnel not counted:\n%s", h.metricsText())
	}
	echoes(t, c, "1234567")
	c.Close()
	h.records(1)
	h.ask(connectReq("nothere.test:443"))
	h.records(2)
	text := h.metricsText()
	for _, want := range []string{
		`kissmirror_tunnel_requests_total{repo="payments",result="tunnel"} 1`,
		`kissmirror_tunnel_requests_total{repo="",result="denied_host"} 1`,
		`kissmirror_tunnels_open{repo="payments"} 0`,
		`kissmirror_tunnel_bytes_total{repo="payments",direction="in"} 7`,
		`kissmirror_tunnel_bytes_total{repo="payments",direction="out"} 7`,
		`kissmirror_tunnel_duration_seconds_count{repo="payments"} 1`,
		// Tunnels last minutes to hours: buckets up to a day (spec §18.8).
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="60"} 1`,
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="300"} 1`,
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="900"} 1`,
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="3600"} 1`,
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="14400"} 1`,
		`kissmirror_tunnel_duration_seconds_bucket{repo="payments",le="86400"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
		}
	}
	if strings.Contains(text, "nothere") {
		t.Error("a host name reached a label")
	}
}

// A client that leaves while its destination is being dialled cancels the
// dial: one record, client_gone with no status, nothing audited, and its
// slot back.
func TestServeClientGoneDuringDial(t *testing.T) {
	h := newHarness(t, harnessOpts{yaml: `tunnel: { listen: "127.0.0.1:3128", max_tunnels_per_client: 1 }`})
	c := h.dial()
	io.WriteString(c, connectReq("hang.test:443", goodAuth))
	h.dialStarted()
	c.Close()
	r := h.records(1)[0]
	if r.Result != "client_gone" || r.Status != 0 || r.Host != "hang.test" {
		t.Fatalf("record %+v", r)
	}
	if refused, _ := h.audit.snapshot(); len(refused) != 0 {
		t.Errorf("audited: %v", refused)
	}
	echoes(t, h.openTunnel(), "slot freed")
}

// panicAz panics on one token, as a bug deep in authz would.
type panicAz struct{ serverAz }

func (p panicAz) Authenticate(ctx context.Context, h, ip string) (auth.Principal, error) {
	if h == "Bearer km_panic" {
		panic("authz bug")
	}
	return p.serverAz.Authenticate(ctx, h, ip)
}

// A panic on the tunnel path is the connection's, not the process's, which
// also serves the mirrors (tunnel spec §5, the listener inside serve).
func TestServePanicIsContained(t *testing.T) {
	h := newHarness(t, harnessOpts{az: panicAz{}})
	c := h.dial()
	io.WriteString(c, connectReq("api.test:443", "Proxy-Authorization: Bearer km_panic"))
	if got, _ := io.ReadAll(c); bytes.Contains(got, []byte("200")) {
		t.Fatalf("answered %q", got)
	}
	echoes(t, h.openTunnel(), "still serving")
	h.logs.mu.Lock()
	logged := h.logs.b.String()
	h.logs.mu.Unlock()
	if !strings.Contains(logged, `"level":"ERROR"`) || !strings.Contains(logged, "authz bug") || !strings.Contains(logged, "goroutine") {
		t.Fatalf("panic not logged with its stack:\n%s", logged)
	}
}

// A dial that succeeds after CloseAll has run is a shutdown too, not a
// client that left: the destination conn is closed, nothing is written, and
// nothing is audited.
func TestServeCloseAllAfterDial(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.dial()
	io.WriteString(c, connectReq("closing.test:443", goodAuth))
	got, _ := io.ReadAll(c)
	if len(got) != 0 {
		t.Fatalf("written %q", got)
	}
	if r := h.records(1)[0]; r.Result != "shutdown" || r.Status != 0 {
		t.Fatalf("record %+v", r)
	}
	if refused, _ := h.audit.snapshot(); len(refused) != 0 {
		t.Errorf("audited: %v", refused)
	}
}

// CloseAll during a dial ends it as a shutdown: not a dial_error, nothing
// written, nothing audited.
func TestServeCloseAllDuringDial(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.dial()
	io.WriteString(c, connectReq("hang.test:443", goodAuth))
	h.dialStarted()
	h.srv.CloseAll()
	got, _ := io.ReadAll(c)
	if len(got) != 0 {
		t.Fatalf("written %q", got)
	}
	if r := h.records(1)[0]; r.Result != "shutdown" || r.Status != 0 {
		t.Fatalf("record %+v", r)
	}
	if refused, _ := h.audit.snapshot(); len(refused) != 0 {
		t.Errorf("audited: %v", refused)
	}
}
