package cache

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// forwardMax is the request body cap of the /forward/ route.
const forwardMax = 64

// /forward/<upstream>/<path> relays the request to <path> of that upstream,
// query string included, as a format relays npm's audit and search requests
// (npm spec §4.5).
func init() {
	testRoutes["/forward/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, path, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		target := up.URL + path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		g.eng.Forward(w, r, ForwardRequest{Repo: g.repo, Upstream: up, URL: target, MaxBody: forwardMax})
	}
}

// relayed is what the fake upstream saw of a forwarded request.
type relayed struct {
	method, query, body string
	header              http.Header
}

// forwardRecorder answers path on u with status, a JSON Content-Type and answer,
// plus two headers that must not reach the client, and records every request
// it receives with its body.
func forwardRecorder(u *fakeUpstream, path string, status int, answer string) func() []relayed {
	var mu sync.Mutex
	var seen []relayed
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, relayed{method: r.Method, query: r.URL.RawQuery, body: string(b), header: r.Header.Clone()})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Set-Cookie", "session=upstream")
		w.Header().Set("X-Upstream-Only", "1")
		w.WriteHeader(status)
		io.WriteString(w, answer)
	})
	return func() []relayed {
		mu.Lock()
		defer mu.Unlock()
		return append([]relayed(nil), seen...)
	}
}

// send makes a request to the front server with a body and headers given as
// pairs.
func (g *rig) send(method, path string, body io.Reader, header ...string) (*http.Response, string) {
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
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp, string(b)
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

const (
	auditPath   = "/-/npm/v1/security/advisories/bulk"
	auditBody   = `{"lodash":["4.17.20"]}`
	auditAnswer = `{"lodash":[{"id":1,"severity":"high"}]}`
)

// A POST is relayed with its body, its Content-Type and its Accept, and
// nothing else of the client's: not its Authorization, which is the mirror's
// business and never an upstream's (npm spec §4.6), not the rest of its
// headers. The upstream's status, Content-Type and body come back, and none
// of its other headers. Nothing is cached; the request counts as a
// pass-through of that upstream.
func TestForwardRelaysAPostAndItsAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	seen := forwardRecorder(g.ups["up"], auditPath, http.StatusOK, auditAnswer)
	outcomes := make(chan Outcome, 1)
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) { outcomes <- o }

	resp, got := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(auditBody),
		"Content-Type", "application/json", "Accept", "application/json",
		"Authorization", "Bearer the-client-token", "Npm-Session", "abc123")
	if resp.StatusCode != http.StatusOK || got != auditAnswer {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if resp.Header.Get("Content-Type") != "application/json; charset=utf-8" || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("X-Upstream-Only") != "" {
		t.Errorf("headers %v", resp.Header)
	}
	reqs := seen()
	if len(reqs) != 1 {
		t.Fatalf("%d requests upstream", len(reqs))
	}
	p := reqs[0]
	if p.method != http.MethodPost || p.body != auditBody || p.header.Get("Content-Type") != "application/json" ||
		p.header.Get("Accept") != "application/json" || p.header.Get("Accept-Encoding") != "identity" {
		t.Errorf("upstream saw %s %q %v", p.method, p.body, p.header)
	}
	if p.header.Get("Authorization") != "" || p.header.Get("Npm-Session") != "" {
		t.Errorf("a client header reached the upstream: %v", p.header)
	}
	want := metrics.Counts{
		ClientRequests: 1, Passthrough: 1, UpstreamRequests: 1,
		BytesFromUpstream: int64(len(auditAnswer)), BytesFetched: int64(len(auditAnswer)),
	}
	if c := g.counts(1); c != want {
		t.Errorf("tallies %+v\nwant    %+v", c, want)
	}
	if outcome := <-outcomes; outcome != (Outcome{Result: Passthrough, Status: http.StatusOK, Upstream: "up", Bytes: int64(len(auditAnswer))}) {
		t.Errorf("outcome %+v", outcome)
	}
	if held, _ := os.ReadDir(filepath.Join(g.st.Root(), "tools")); len(held) != 0 {
		t.Errorf("a forwarded answer was stored: %v", held)
	}
}

// Whatever the upstream answers is the answer: a 400 about the payload, or
// the upstream's own 5xx, reaches the client as it was written.
func TestForwardRelaysTheUpstreamsStatus(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	forwardRecorder(g.ups["up"], auditPath, http.StatusBadRequest, `{"error":"malformed"}`)
	forwardRecorder(g.ups["up"], "/-/npm/v1/security/audits", http.StatusServiceUnavailable, `{"error":"later"}`)
	resp, got := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader("{"), "Content-Type", "application/json")
	if resp.StatusCode != http.StatusBadRequest || got != `{"error":"malformed"}` || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Errorf("400: %d %q %v", resp.StatusCode, got, resp.Header)
	}
	resp, got = g.send(http.MethodPost, "/forward/up/-/npm/v1/security/audits", strings.NewReader("{}"))
	if resp.StatusCode != http.StatusServiceUnavailable || got != `{"error":"later"}` {
		t.Errorf("503: %d %q", resp.StatusCode, got)
	}
}

// A GET is relayed with the query string the caller put in the URL: npm's
// search is a query (npm spec §4.5).
func TestForwardRelaysAGetWithItsQuery(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	seen := forwardRecorder(g.ups["up"], "/-/v1/search", http.StatusOK, `{"objects":[]}`)
	resp, got := g.send(http.MethodGet, "/forward/up/-/v1/search?text=lodash&size=2", nil, "Accept", "application/json")
	if resp.StatusCode != http.StatusOK || got != `{"objects":[]}` {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	reqs := seen()
	if len(reqs) != 1 || reqs[0].method != http.MethodGet || reqs[0].query != "text=lodash&size=2" ||
		reqs[0].header.Get("Accept") != "application/json" || reqs[0].body != "" {
		t.Errorf("upstream saw %+v", reqs)
	}
}

// A body over MaxBody is refused with 413 before the upstream is asked,
// whether the client declared its length or sent it in chunks; a body of
// exactly MaxBody goes through.
func TestForwardRefusesABodyOverMaxBody(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	seen := forwardRecorder(g.ups["up"], auditPath, http.StatusOK, "{}")
	over := strings.Repeat("x", forwardMax+1)
	if resp, _ := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(over)); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("declared: %d", resp.StatusCode)
	}
	chunked := iotest.OneByteReader(strings.NewReader(over)) // no length: sent chunked
	if resp, _ := g.send(http.MethodPost, "/forward/up"+auditPath, chunked); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("chunked: %d", resp.StatusCode)
	}
	if n := len(seen()); n != 0 {
		t.Fatalf("%d refused requests reached the upstream", n)
	}
	exact := strings.Repeat("y", forwardMax)
	if resp, _ := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(exact)); resp.StatusCode != http.StatusOK {
		t.Errorf("exactly MaxBody: %d", resp.StatusCode)
	}
	if reqs := seen(); len(reqs) != 1 || reqs[0].body != exact {
		t.Errorf("upstream saw %+v", reqs)
	}
	// A refusal is a request with no result, like a 400.
	if c := g.counts(3); c.ClientRequests != 3 || c.Passthrough != 1 || c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
}

// The upstream's own credentials go with the request, in place of the
// client's.
func TestForwardSendsTheUpstreamsCredentialsOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up", auth: tokenAuth(t, "upstream-token")})
	seen := forwardRecorder(g.ups["up"], auditPath, http.StatusOK, "{}")
	g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(auditBody), "Authorization", "Bearer the-client-token")
	g.send(http.MethodGet, "/forward/up"+auditPath, nil, "Authorization", "Bearer the-client-token")
	reqs := seen()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	for _, p := range reqs {
		if got := p.header.Get("Authorization"); got != "Bearer upstream-token" {
			t.Errorf("%s: Authorization %q", p.method, got)
		}
	}
}

// An upstream that cannot be reached, and then its open breaker, answer 502:
// there is nothing else to say about a request that is never cached.
func TestForwardAnswers502WhenTheUpstreamFails(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].Close()
	for i := 0; i < 6; i++ { // five failures open the breaker; the sixth is refused without a request
		resp, _ := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(auditBody))
		if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
			t.Fatalf("request %d: %d %v", i, resp.StatusCode, resp.Header)
		}
	}
	if !g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Error("the failures of a forwarded request count for the breaker")
	}
	if c := g.counts(6); c.Errors != 6 || c.Passthrough != 0 {
		t.Errorf("tallies %+v", c)
	}
}

// An answer over the cap is not relayed: it is read whole before anything is
// sent, so that the client gets a clean 502 rather than a truncated body.
func TestForwardRefusesAnAnswerOverTheCap(t *testing.T) {
	defer func(old int64) { maxForwardAnswer = old }(maxForwardAnswer)
	maxForwardAnswer = 16
	g := newRig(t, upstreamSpec{name: "up"})
	forwardRecorder(g.ups["up"], "/-/v1/search", http.StatusOK, strings.Repeat("z", 17))
	forwardRecorder(g.ups["up"], "/-/v1/small", http.StatusOK, strings.Repeat("z", 16))
	if resp, got := g.send(http.MethodGet, "/forward/up/-/v1/search", nil); resp.StatusCode != http.StatusBadGateway || strings.Contains(got, "zzz") {
		t.Errorf("over: %d %q", resp.StatusCode, got)
	}
	if resp, got := g.send(http.MethodGet, "/forward/up/-/v1/small", nil); resp.StatusCode != http.StatusOK || len(got) != 16 {
		t.Errorf("at the cap: %d %q", resp.StatusCode, got)
	}
}

// Forward relays reads and posts; anything else is refused before the
// upstream is asked.
func TestForwardRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		resp, _ := g.send(method, "/forward/up"+auditPath, strings.NewReader(auditBody))
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, POST" {
			t.Errorf("%s: %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// An answer without a Content-Type is relayed without one (review 1 M2):
// registry.npmjs.org sends its bulk advisories that way, and net/http would
// otherwise sniff the body and invent text/plain. nosniff tells the client
// not to guess either.
func TestForwardInventsNoContentType(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle(auditPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // the fake's own server must not sniff either
		io.WriteString(w, auditAnswer)
	})
	resp, got := g.send(http.MethodPost, "/forward/up"+auditPath, strings.NewReader(auditBody))
	if resp.StatusCode != http.StatusOK || got != auditAnswer {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if v, ok := resp.Header["Content-Type"]; ok {
		t.Errorf("Content-Type %q was invented", v)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v, want nosniff", resp.Header)
	}
	// An upstream that names its type still has it relayed, and nothing
	// is added.
	forwardRecorder(g.ups["up"], "/-/v1/search", http.StatusOK, `{}`)
	resp, _ = g.send(http.MethodGet, "/forward/up/-/v1/search", nil)
	if resp.Header.Get("Content-Type") != "application/json; charset=utf-8" || resp.Header.Get("X-Content-Type-Options") != "" {
		t.Errorf("headers %v", resp.Header)
	}
}

// /forward-headers/<upstream>/<path> is /forward/ for a format that names
// answer headers of its own to relay (the hf format's X-Error-Code and
// X-Error-Message; the review of Plan U, U-M2).
func init() {
	testRoutes["/forward-headers/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, path, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		g.eng.Forward(w, r, ForwardRequest{Repo: g.repo, Upstream: up, URL: up.URL + path, MaxBody: forwardMax, Headers: []string{"X-Upstream-Only"}})
	}
}

// The headers a format names are relayed with the answer, whatever its
// status; nothing else is, and a format that names none relays none.
func TestForwardRelaysTheHeadersAFormatNames(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	forwardRecorder(g.ups["up"], "/api/x", http.StatusNotFound, `{"error":"no"}`)
	resp, _ := g.send(http.MethodGet, "/forward-headers/up/api/x", nil)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("X-Upstream-Only") != "1" || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("named: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ := g.send(http.MethodGet, "/forward/up/api/x", nil); resp.Header.Get("X-Upstream-Only") != "" {
		t.Errorf("none named: %v", resp.Header)
	}
}
