package upstream

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// posted is what a test server saw of one request.
type posted struct {
	method string
	header http.Header
	body   string
}

// postServer records every request with its body and answers with what
// answer writes, or with the body it received.
type postServer struct {
	*httptest.Server
	mu     sync.Mutex
	seen   []posted
	answer func(w http.ResponseWriter, r *http.Request, body string)
}

func newPostServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, body string)) *postServer {
	t.Helper()
	ps := &postServer{answer: answer}
	ps.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ps.mu.Lock()
		ps.seen = append(ps.seen, posted{method: r.Method, header: r.Header.Clone(), body: string(b)})
		ps.mu.Unlock()
		if ps.answer != nil {
			ps.answer(w, r, string(b))
			return
		}
		io.WriteString(w, string(b))
	}))
	t.Cleanup(ps.Close)
	return ps
}

func (ps *postServer) requests() []posted {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return append([]posted(nil), ps.seen...)
}

const auditBody = `{"lodash":["4.17.20"]}`

// A POST carries the caller's body and Content-Type, asks for the bytes as
// they are (Accept-Encoding: identity), and goes out with the upstream's own
// credentials: a client's Authorization never reaches an upstream, whether
// the upstream has credentials of its own or not (npm spec §4.6, §6).
func TestPostSendsTheBodyWithTheUpstreamsOwnCredentials(t *testing.T) {
	ps := newPostServer(t, nil)
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	withAuth := newClient(t, newDeps(), ps.URL, auth, config.Egress{})
	header := http.Header{
		"Content-Type":  {"application/json"},
		"Accept":        {"application/json"},
		"Authorization": {"Bearer the-client-token"},
	}
	resp, err := withAuth.Post(ctx, ps.URL+"/-/npm/v1/security/advisories/bulk", header, []byte(auditBody))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body(t, resp) != auditBody {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if header.Get("Authorization") != "Bearer the-client-token" {
		t.Error("Post must not change the header it was handed")
	}

	anonymous := newClient(t, newDeps(), ps.URL, nil, config.Egress{})
	resp, err = anonymous.Post(ctx, ps.URL+"/-/npm/v1/security/audits/quick", header, []byte(auditBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	seen := ps.requests()
	if len(seen) != 2 {
		t.Fatalf("%d requests", len(seen))
	}
	for i, p := range seen {
		if p.method != http.MethodPost || p.body != auditBody {
			t.Errorf("request %d: %s with %q", i, p.method, p.body)
		}
		if p.header.Get("Content-Type") != "application/json" || p.header.Get("Accept") != "application/json" ||
			p.header.Get("Accept-Encoding") != "identity" || !strings.HasPrefix(p.header.Get("User-Agent"), "kissmirror/") {
			t.Errorf("request %d: headers %v", i, p.header)
		}
	}
	if user, pass, ok := (&http.Request{Header: seen[0].header}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the upstream's own credentials must replace the client's: %q", seen[0].header.Get("Authorization"))
	}
	if got := seen[1].header.Get("Authorization"); got != "" {
		t.Errorf("a client's Authorization reached an upstream without credentials: %q", got)
	}
}

// A POST is never replayed somewhere else: Go turns a 302 or a 303 into a GET
// without the body, and would send a 307 or a 308 on to wherever it points,
// credentials handling aside. The redirect is the upstream's answer, and it
// is returned as it is.
func TestPostDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	ps := newPostServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path == "/elsewhere" {
			elsewhere.Add(1)
			return
		}
		code := map[string]int{"/302": http.StatusFound, "/303": http.StatusSeeOther, "/307": http.StatusTemporaryRedirect, "/308": http.StatusPermanentRedirect}[r.URL.Path]
		http.Redirect(w, r, "/elsewhere", code)
	})
	c := newClient(t, newDeps(), ps.URL, nil, config.Egress{})
	for _, code := range []string{"302", "303", "307", "308"} {
		resp, err := c.Post(ctx, ps.URL+"/"+code, nil, []byte(auditBody))
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		body(t, resp)
		if got := strconv.Itoa(resp.StatusCode); got != code {
			t.Errorf("%s: status %s", code, got)
		}
		if resp.Header.Get("Location") != "/elsewhere" {
			t.Errorf("%s: Location %q", code, resp.Header.Get("Location"))
		}
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("a redirect was followed %d times", n)
	}
	// The same client still follows the redirects of a GET: the rule belongs
	// to the POST, not to the client.
	resp, err := c.Fetch(ctx, http.MethodGet, ps.URL+"/302", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || elsewhere.Load() != 1 {
		t.Errorf("a GET must still follow its redirect: %d, %d", resp.StatusCode, elsewhere.Load())
	}
}

// A POST goes to the upstream's own host or one of its file_hosts, like
// every other request (spec §8.4); a refusal sends nothing and says nothing
// about the upstream.
func TestPostKeepsTheHostFence(t *testing.T) {
	own, other := newPostServer(t, nil), newPostServer(t, nil)
	d := newDeps()
	c := newClient(t, d, own.URL, nil, config.Egress{})
	for _, bad := range []string{other.URL + "/-/npm/v1/security/audits", "ftp://registry.example/x", "/relative"} {
		if _, err := c.Post(ctx, bad, nil, []byte(auditBody)); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
	if n := len(own.requests()) + len(other.requests()); n != 0 {
		t.Errorf("%d requests were sent anyway", n)
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"] != (metrics.Counts{}) {
		t.Errorf("a refusal must not count: %+v", d.tallies.Snapshot()["pypi"])
	}
}

// A POST is counted like a GET, by class of answer and bytes received, and
// the breaker judges it the same way: a 5xx is a failure, and an open
// breaker refuses the POST without touching the network (spec §7.2).
func TestPostIsCountedAndBreaksLikeAFetch(t *testing.T) {
	var fail atomic.Bool
	ps := newPostServer(t, func(w http.ResponseWriter, r *http.Request, b string) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, b)
	})
	d := newDeps()
	c := newClient(t, d, ps.URL, nil, config.Egress{})
	resp, err := c.Post(ctx, ps.URL+"/-/npm/v1/security/audits", nil, []byte(auditBody))
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if got := d.m.Requests.Value("pypi", "up", "2xx"); got != 1 {
		t.Errorf("2xx = %d", got)
	}
	if got := d.m.Bytes.Value("pypi", "up"); got != uint64(len(auditBody)) {
		t.Errorf("bytes = %d", got)
	}

	fail.Store(true)
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Post(ctx, ps.URL+"/-/npm/v1/security/audits", nil, []byte(auditBody))
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
	}
	if got := d.m.Requests.Value("pypi", "up", "5xx"); got != breakerThreshold {
		t.Errorf("5xx = %d", got)
	}
	sent := len(ps.requests())
	if _, err := c.Post(ctx, ps.URL+"/-/npm/v1/security/audits", nil, []byte(auditBody)); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen", err)
	}
	if len(ps.requests()) != sent {
		t.Error("an open breaker must not touch the network")
	}
	want := metrics.Counts{UpstreamRequests: 1 + breakerThreshold, UpstreamErrors: breakerThreshold, BytesFetched: int64(len(auditBody))}
	if got := d.tallies.Snapshot()["pypi"]; got != want {
		t.Errorf("tallies %+v\nwant    %+v", got, want)
	}
}

// A Bearer challenge is answered as for a GET, and the retry carries the
// whole body again: the first attempt consumed its reader.
func TestPostAnswersABearerChallengeWithTheBodyAgain(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	var ps *postServer
	ps = newPostServer(t, func(w http.ResponseWriter, r *http.Request, b string) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+ts.URL+`/token",service="registry.test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, b)
	})
	c := newClient(t, newDeps(), ps.URL, nil, config.Egress{})
	resp, err := c.Post(ctx, ps.URL+"/-/npm/v1/security/advisories/bulk", nil, []byte(auditBody))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body(t, resp) != auditBody {
		t.Fatalf("status %d", resp.StatusCode)
	}
	seen := ps.requests()
	if len(seen) != 2 || seen[0].body != auditBody || seen[1].body != auditBody {
		t.Fatalf("requests: %+v", seen)
	}
}
