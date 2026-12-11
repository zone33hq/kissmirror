package upstream

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// tokenServer is the realm of a registry (OCI spec §7.1): it hands out the
// token of its choice and records what it was asked.
type tokenServer struct {
	*httptest.Server
	mu      sync.Mutex
	asked   []*http.Request
	token   string // what the next answer carries
	expires int    // expires_in; 0 leaves the field out
	status  int    // 0 for 200
	gate    chan struct{}
}

func newTokenServer(t *testing.T, token string) *tokenServer {
	t.Helper()
	ts := &tokenServer{token: token}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.mu.Lock()
		ts.asked = append(ts.asked, r.Clone(ctx))
		token, expires, status, gate := ts.token, ts.expires, ts.status, ts.gate
		ts.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if status != 0 {
			http.Error(w, "no", status)
			return
		}
		doc := map[string]any{"token": token}
		if expires != 0 {
			doc["expires_in"] = expires
		}
		json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (ts *tokenServer) set(f func(ts *tokenServer)) {
	ts.mu.Lock()
	f(ts)
	ts.mu.Unlock()
}

func (ts *tokenServer) requests() []*http.Request {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]*http.Request(nil), ts.asked...)
}

// registry is a registry that wants a bearer token for everything under
// /v2/: a request without one of the accepted tokens gets the challenge of
// its image, as Docker Hub answers.
type registry struct {
	*httptest.Server
	mu       sync.Mutex
	accepted map[string]bool
	seen     []string // the Authorization of every request, "" for none
	extra    func(w http.ResponseWriter, r *http.Request)
}

func newRegistry(t *testing.T, realm string, accepted ...string) *registry {
	t.Helper()
	reg := &registry{accepted: map[string]bool{}}
	for _, a := range accepted {
		reg.accepted[a] = true
	}
	reg.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		reg.mu.Lock()
		reg.seen = append(reg.seen, auth)
		ok, extra := reg.accepted[strings.TrimPrefix(auth, "Bearer ")], reg.extra
		reg.mu.Unlock()
		if !ok {
			name := path.Dir(path.Dir(strings.TrimPrefix(r.URL.Path, "/v2/")))
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="registry.test",scope="repository:%s:pull"`, realm, name))
			http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, http.StatusUnauthorized)
			return
		}
		if extra != nil {
			extra(w, r)
			return
		}
		io.WriteString(w, "manifest of "+r.URL.Path)
	}))
	t.Cleanup(reg.Close)
	return reg
}

func (reg *registry) accept(tokens map[string]bool) {
	reg.mu.Lock()
	reg.accepted = tokens
	reg.mu.Unlock()
}

func (reg *registry) authorizations() []string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]string(nil), reg.seen...)
}

// clockedClient is a client of the registry on a test clock. It trusts
// realm.test with its credentials, as the Docker Hub preset trusts
// auth.docker.io (OCI spec §17).
func clockedClient(t *testing.T, d *deps, baseURL string, auth *config.Auth, egress config.Egress) (*Client, *testClock) {
	t.Helper()
	clk := &testClock{t: time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)}
	o := d.options()
	o.Now = clk.now
	up := &config.Upstream{Name: "hub", URL: baseURL + "/", Auth: auth, MaxDownloads: 4, TokenRealms: []string{"realm.test"}}
	c, err := New("docker", up, egress, o)
	if err != nil {
		t.Fatal(err)
	}
	return c, clk
}

// waitFor polls a condition that another goroutine brings about.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A 401 with a Bearer challenge fetches a token from the realm, which is
// neither the upstream's host nor a file host, and the request is retried
// once with it. The token is then sent up front for that image, until it is
// 30 seconds from its end (OCI spec §7.1).
func TestABearerChallengeIsAnsweredWithATokenFromTheRealm(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	ts.set(func(ts *tokenServer) { ts.expires = 120 })
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	d := newDeps()
	c, clk := clockedClient(t, d, reg.URL, nil, config.Egress{})

	resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); resp.StatusCode != 200 || got != "manifest of /v2/library/nginx/manifests/latest" {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	asked := ts.requests()
	if len(asked) != 1 {
		t.Fatalf("%d token requests", len(asked))
	}
	q := asked[0].URL.Query()
	if q.Get("service") != "registry.test" || q.Get("scope") != "repository:library/nginx:pull" {
		t.Errorf("token request query: %v", q)
	}
	if asked[0].Header.Get("Authorization") != "" {
		t.Error("an upstream without auth asks for an anonymous token")
	}
	if got := reg.authorizations(); len(got) != 2 || got[0] != "" || got[1] != "Bearer tok-1" {
		t.Errorf("the registry saw %q, want one challenge and one retry", got)
	}

	// The same image again, blobs included: the token goes up front, no 401.
	for _, path := range []string{"/v2/library/nginx/manifests/1.27", "/v2/library/nginx/manifests/latest"} {
		resp, err = c.Fetch(ctx, http.MethodGet, reg.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
	}
	if got := reg.authorizations(); len(got) != 4 || got[2] != "Bearer tok-1" || got[3] != "Bearer tok-1" {
		t.Errorf("a cached token is sent up front: %q", got)
	}
	if len(ts.requests()) != 1 {
		t.Errorf("%d token requests for one scope", len(ts.requests()))
	}

	// Another image is another scope, with a token of its own.
	resp, err = c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/redis/manifests/7", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if asked := ts.requests(); len(asked) != 2 || asked[1].URL.Query().Get("scope") != "repository:library/redis:pull" {
		t.Errorf("another image fetches its own token: %d requests", len(asked))
	}

	// 120 s of life, kept until 30 s before its end.
	clk.advance(89 * time.Second)
	resp, err = c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if len(ts.requests()) != 2 {
		t.Error("a token 89 s old of 120 is still good")
	}
	clk.advance(2 * time.Second)
	resp, err = c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if len(ts.requests()) != 3 {
		t.Errorf("a token 91 s old of 120 is renewed: %d token requests", len(ts.requests()))
	}
	// The challenge itself is an answer, not a failure.
	if c.BreakerOpen() || d.tallies.Snapshot()["docker"].UpstreamErrors != 0 {
		t.Error("a 401 with a challenge is not an upstream failure")
	}
}

// A token without expires_in is kept for 300 s less the 30 s margin.
func TestATokenWithoutExpiryIsKeptFiveMinutes(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	c, clk := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	fetch := func() {
		t.Helper()
		resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
	}
	fetch()
	clk.advance(269 * time.Second)
	fetch()
	if n := len(ts.requests()); n != 1 {
		t.Fatalf("%d token requests within 270 s", n)
	}
	clk.advance(2 * time.Second)
	fetch()
	if n := len(ts.requests()); n != 2 {
		t.Errorf("%d token requests after 271 s, want a renewal", n)
	}
}

// The basic credentials of the upstream go to the realm, which is how a
// Docker Hub account raises the pull limit; the registry itself only ever
// sees the token once one was issued.
func TestBasicCredentialsGoToTheRealm(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), reg.URL, auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/myco/app/manifests/v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	asked := ts.requests()
	if len(asked) != 1 {
		t.Fatalf("%d token requests", len(asked))
	}
	if user, pass, ok := asked[0].BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the realm must get the upstream's basic credentials: %v", asked[0].Header)
	}
	if got := reg.authorizations(); len(got) != 2 || got[1] != "Bearer tok-1" {
		t.Errorf("the registry saw %q", got)
	}
}

// A second 401 with a fresh token is the upstream's answer: it is returned
// as it is, and nothing is tried a third time.
func TestASecond401IsReturned(t *testing.T) {
	ts := newTokenServer(t, "tok-refused")
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want the second 401", resp.StatusCode)
	}
	if n, m := len(reg.authorizations()), len(ts.requests()); n != 2 || m != 1 {
		t.Errorf("%d registry requests and %d token requests, want 2 and 1", n, m)
	}
}

// A cached token the registry no longer accepts is dropped and replaced, and
// the request is retried once with the new one.
func TestARejectedCachedTokenIsReplaced(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	get := func() *http.Response {
		t.Helper()
		resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
		return resp
	}
	get()
	reg.accept(map[string]bool{"tok-2": true}) // the registry rotated its keys
	ts.set(func(ts *tokenServer) { ts.token = "tok-2" })
	if resp := get(); resp.StatusCode != 200 {
		t.Fatalf("status %d after a rotation", resp.StatusCode)
	}
	got := reg.authorizations()
	if want := []string{"", "Bearer tok-1", "Bearer tok-1", "Bearer tok-2"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("the registry saw %q, want %q", got, want)
	}
	get()
	if n := len(ts.requests()); n != 2 {
		t.Errorf("%d token requests, want 2", n)
	}
}

// Concurrent requests for one image wait for one token request.
func TestConcurrentChallengesShareOneTokenRequest(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	gate := make(chan struct{})
	ts.set(func(ts *tokenServer) { ts.gate = gate })
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	const n = 10
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
			if err != nil {
				failures.Add(1)
				return
			}
			io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				failures.Add(1)
			}
		}()
	}
	// Every request has had its challenge before the realm answers anyone.
	waitFor(t, "every request to be challenged", func() bool { return len(reg.authorizations()) == n })
	close(gate)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d requests failed", failures.Load())
	}
	if m := len(ts.requests()); m != 1 {
		t.Errorf("%d token requests for %d concurrent challenges", m, n)
	}
}

// A realm that fails is an error that names the realm's host, never the
// credentials, the token or the query of the token request; and no token is
// ever written to the log.
func TestTokensAndCredentialsNeverLeak(t *testing.T) {
	ts := newTokenServer(t, "tok-SECRET-VALUE")
	reg := newRegistry(t, ts.URL+"/token", "tok-SECRET-VALUE")
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "pw-SECRET"})
	var log strings.Builder
	d := newDeps()
	o := d.options()
	o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New("docker", &config.Upstream{Name: "hub", URL: reg.URL + "/", Auth: auth, MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)

	ts.set(func(ts *tokenServer) { ts.status = http.StatusInternalServerError })
	_, ferr := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/redis/manifests/latest", nil)
	if ferr == nil {
		t.Fatal("a realm that fails must fail the request")
	}
	if !strings.HasPrefix(ferr.Error(), "upstream docker/hub: ") || !strings.Contains(ferr.Error(), "500") {
		t.Errorf("error: %v", ferr)
	}
	last, _ := c.LastError()
	where := []string{ferr.Error(), last, log.String()}
	for _, ev := range d.events.Recent() {
		where = append(where, ev.Message)
	}
	for _, s := range where {
		for _, secret := range []string{"SECRET", "scope=", "repository:"} {
			if strings.Contains(s, secret) {
				t.Errorf("%q leaked into %q", secret, s)
			}
		}
	}
}

// A realm that refuses the scope (ghcr.io answers 403 for an unknown or
// private repository, a realm without credentials 401) is the registry's
// "not found", which appears nowhere else: the request is answered with the
// registry's own challenge, a 401 with its WWW-Authenticate and no body, so
// that the tag lookup maps it to not found (OCI spec §7.1, §15). It is
// neither retried by Page, nor a failure of the upstream: no last error, no
// event, no upstream error in the tallies. No token was issued, so none is
// held.
func TestARealmThatRefusesTheScopeAnswersWithTheChallenge(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ts := newTokenServer(t, "tok-1")
			ts.set(func(ts *tokenServer) { ts.status = status })
			reg := newRegistry(t, ts.URL+"/token", "tok-1")
			d := newDeps()
			c, _ := clockedClient(t, d, reg.URL, nil, config.Egress{})
			url := reg.URL + "/v2/owner/typo/manifests/latest"

			resp, err := c.Fetch(ctx, http.MethodGet, url, nil)
			if err != nil {
				t.Fatalf("Fetch = %v, want the challenge as the answer", err)
			}
			if b := body(t, resp); resp.StatusCode != http.StatusUnauthorized || b != "" {
				t.Errorf("status %d, body %q, want the 401 and no body", resp.StatusCode, b)
			}
			if ch, ok := parseChallenge(resp.Header); !ok || ch.scope != "repository:owner/typo:pull" {
				t.Errorf("the answer carries %q, want the registry's challenge", resp.Header.Values("WWW-Authenticate"))
			}
			if cl := resp.Header.Get("Content-Length"); cl != "" {
				t.Errorf("Content-Length %q on an answer without a body", cl)
			}

			page, err := c.Page(ctx, url, nil)
			if err != nil || page.Status != http.StatusUnauthorized || page.Header.Get("WWW-Authenticate") == "" {
				t.Fatalf("Page = %+v, %v, want the 401 with its challenge", page, err)
			}
			if n, m := len(reg.authorizations()), len(ts.requests()); n != 2 || m != 2 {
				t.Errorf("%d registry and %d realm requests, want one each per request: no retry", n, m)
			}
			if msg, _ := c.LastError(); msg != "" {
				t.Errorf("last error %q: a refused scope is not a failure", msg)
			}
			if ev := d.events.Recent(); len(ev) != 0 {
				t.Errorf("events %+v", ev)
			}
			if tl := d.tallies.Snapshot()["docker"]; tl.UpstreamErrors != 0 || tl.UpstreamRequests != 4 {
				t.Errorf("tallies %+v, want 4 requests and no error", tl)
			}
		})
	}
}

// With credentials, a realm's 401 is the realm refusing them (Docker Hub's
// auth.docker.io answers 401 to a wrong password): a misconfiguration that
// stays an upstream failure, so that a wrong password never turns every image
// into a silent 404 (OCI spec §7.1). A 403 is still the scope refused, and a
// realm that fails with a 5xx is an upstream failure as before.
func TestARealmRefusalWithCredentialsAndARealmFailure(t *testing.T) {
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "wrong"})
	for _, tc := range []struct {
		status int
		auth   *config.Auth
		failed bool
	}{
		{http.StatusUnauthorized, auth, true},
		{http.StatusForbidden, auth, false},
		{http.StatusInternalServerError, nil, true},
		{http.StatusServiceUnavailable, auth, true},
	} {
		t.Run(fmt.Sprintf("%d/auth=%v", tc.status, tc.auth != nil), func(t *testing.T) {
			ts := newTokenServer(t, "tok-1")
			ts.set(func(ts *tokenServer) { ts.status = tc.status })
			reg := newRegistry(t, ts.URL+"/token", "tok-1")
			c, _ := clockedClient(t, newDeps(), reg.URL, tc.auth, config.Egress{})
			resp, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/myco/app/manifests/latest", nil)
			if !tc.failed {
				if err != nil || resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("%v %v, want the challenge", resp, err)
				}
				body(t, resp)
				return
			}
			if err == nil {
				body(t, resp)
				t.Fatalf("status %d, want an upstream failure", resp.StatusCode)
			}
			if !strings.HasPrefix(err.Error(), "upstream docker/hub: ") || !strings.Contains(err.Error(), fmt.Sprint(tc.status)) {
				t.Errorf("error %v", err)
			}
			if msg, _ := c.LastError(); msg == "" {
				t.Error("a realm failure is the upstream's last error")
			}
		})
	}
}

// trustTLS returns the egress settings that trust the test certificate every
// httptest TLS server shares.
func trustTLS(t *testing.T, srv *httptest.Server) config.Egress {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Egress{CAFile: ca}
}

// An https upstream whose challenge names a plain http realm would have the
// basic credentials sent in clear: the realm is refused.
func TestAPlainHTTPRealmOfAnHTTPSUpstreamIsRefused(t *testing.T) {
	ts := newTokenServer(t, "tok-1")
	var reg *httptest.Server
	reg = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+ts.URL+`/token",service="registry.test",scope="repository:x:pull"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer reg.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), reg.URL, auth, trustTLS(t, reg))
	if _, err := c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/x/manifests/latest", nil); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Errorf("got %v, want the realm refused", err)
	}
	if len(ts.requests()) != 0 {
		t.Error("the realm was asked anyway")
	}
}

// Blob downloads are redirected to a CDN whose host changes without notice:
// FetchBlob follows a redirect to any https host and drops the Authorization
// header, even for a host name the upstream shares (OCI spec §7.2); Fetch
// keeps step 1's rule, which drops it only when the name changes.
func TestFetchBlobFollowsAnyHTTPSHostWithoutCredentials(t *testing.T) {
	var cdnAuth []string
	var mu sync.Mutex
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cdnAuth = append(cdnAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		io.WriteString(w, "layer bytes")
	}))
	defer cdn.Close()
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/signed/blob?X-Amz-Signature=SIG", http.StatusTemporaryRedirect)
	}))
	defer reg.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), reg.URL, auth, trustTLS(t, reg))

	resp, err := c.FetchBlob(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); got != "layer bytes" {
		t.Fatalf("body %q", got)
	}
	if resp.Request.Header.Get("Accept-Encoding") != "identity" {
		t.Error("a blob is fetched as it is stored")
	}
	// The same redirect through Fetch, which keeps the credentials for the
	// same host name on another port: the difference is FetchBlob's.
	resp, err = c.Fetch(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	mu.Lock()
	defer mu.Unlock()
	if len(cdnAuth) != 2 || cdnAuth[0] != "" {
		t.Errorf("FetchBlob sent %q to the CDN", cdnAuth)
	}
	if cdnAuth[1] == "" {
		t.Error("the Fetch control request should have kept the credentials; the test proves nothing")
	}
}

// A redirect of an https upstream's blob to plain http is refused, and the
// refusal carries neither the signature of the target nor the target's bytes.
func TestFetchBlobRefusesADowngradeToPlainHTTP(t *testing.T) {
	var hits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "layer bytes")
	}))
	defer plain.Close()
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/blob?sig=SECRETSIG", http.StatusTemporaryRedirect)
	}))
	defer reg.Close()
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, trustTLS(t, reg))
	_, err := c.FetchBlob(ctx, http.MethodGet, reg.URL+"/v2/x/blobs/sha256:abc", nil)
	if err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("got %v, want the redirect refused", err)
	}
	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("the refusal carries the signature: %v", err)
	}
	if hits.Load() != 0 {
		t.Error("the plain http host was asked anyway")
	}
}

// An upstream configured over plain http is not downgraded by a redirect to
// plain http: the rule is a downgrade rule, like the credentials' rule.
func TestFetchBlobOfAPlainHTTPUpstreamFollowsPlainHTTP(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "credentials", http.StatusBadRequest)
			return
		}
		io.WriteString(w, "layer bytes")
	}))
	defer cdn.Close()
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/blob", http.StatusTemporaryRedirect)
	}))
	defer reg.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), reg.URL, auth, config.Egress{})
	resp, err := c.FetchBlob(ctx, http.MethodGet, reg.URL+"/v2/x/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); resp.StatusCode != 200 || got != "layer bytes" {
		t.Errorf("%d %q", resp.StatusCode, got)
	}
}

// A HEAD of a blob follows the blob rule too (review 1, F10): the engine
// relays the HEAD of a blob it does not hold, and a registry redirects it
// like the GET. A redirect to plain http is refused, and one to any https
// host goes without the Authorization header.
func TestFetchBlobHeadFollowsTheBlobRule(t *testing.T) {
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
	}))
	defer plain.Close()
	var cdnAuth atomic.Value
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Length", "11")
	}))
	defer cdn.Close()
	var target atomic.Value
	target.Store(plain.URL)
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.Load().(string)+"/blob?sig=SECRETSIG", http.StatusTemporaryRedirect)
	}))
	defer reg.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), reg.URL, auth, trustTLS(t, reg))

	_, err := c.FetchBlob(ctx, http.MethodHead, reg.URL+"/v2/x/blobs/sha256:abc", nil)
	if err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("a HEAD led to plain http: %v, want the redirect refused", err)
	}
	if plainHits.Load() != 0 {
		t.Error("the plain http host was asked")
	}

	target.Store(cdn.URL)
	resp, err := c.FetchBlob(ctx, http.MethodHead, reg.URL+"/v2/x/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request.Method != http.MethodHead {
		t.Errorf("status %d, method %s", resp.StatusCode, resp.Request.Method)
	}
	if v := cdnAuth.Load(); v != "" {
		t.Errorf("the CDN saw %q", v)
	}
}

// FetchBlob reads, like Fetch: a method that would write is a bug of the
// caller, and nothing is sent.
func TestFetchBlobRefusesAMethodThatIsNotARead(t *testing.T) {
	var hits atomic.Int32
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer reg.Close()
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	if _, err := c.FetchBlob(ctx, http.MethodPut, reg.URL+"/v2/x/blobs/sha256:abc", nil); err == nil {
		t.Error("a PUT was accepted")
	}
	if hits.Load() != 0 {
		t.Error("the registry was asked")
	}
}

// dialNames makes the client reach host names that do not resolve at the
// listeners of the test servers: an address is looked up as "host:port"
// first, then as the host alone, which then stands for any port. A name that
// is not in the map fails to dial. The redirect rules compare host names, and
// two httptest servers share 127.0.0.1, so a test of those rules must give
// its servers names that genuinely differ. Nothing of the production client
// changes: the test replaces the dialer of the transport New built, and
// turns the proxy off so that the environment cannot reroute the names.
func dialNames(t *testing.T, c *Client, names map[string]string) {
	t.Helper()
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the client's transport is a %T", c.http.Transport)
	}
	tr.Proxy = nil
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		to, ok := names[addr]
		if !ok {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if to, ok = names[host]; !ok {
				return nil, fmt.Errorf("test dialer: %s is not a test host", addr)
			}
		}
		return d.DialContext(ctx, network, to)
	}
}

// addr is the listening address of a test server, for dialNames.
func addr(srv *httptest.Server) string { return srv.Listener.Addr().String() }

// testRealm is a token realm whose /token redirects where route says, and
// which records the Authorization header of every request it gets, by path.
// Past the redirect it hands out tok-1 only to the basic credentials
// ci:s3cret, as the realm of an account does.
type testRealm struct {
	*httptest.Server
	mu   sync.Mutex
	seen map[string][]string
}

func newRealm(t *testing.T, route func(r *http.Request) string) *testRealm {
	t.Helper()
	rl := &testRealm{seen: map[string][]string{}}
	rl.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rl.mu.Lock()
		rl.seen[r.URL.Path] = append(rl.seen[r.URL.Path], r.Header.Get("Authorization"))
		rl.mu.Unlock()
		if r.URL.Path == "/token" {
			http.Redirect(w, r, route(r), http.StatusTemporaryRedirect)
			return
		}
		if user, pass, ok := r.BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"token":"tok-1"}`)
	}))
	t.Cleanup(rl.Close)
	return rl
}

func (rl *testRealm) authorizations(path string) []string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return append([]string(nil), rl.seen[path]...)
}

// wantBasic fails unless at least one header was seen and every one of them
// is the basic credentials ci:s3cret.
func wantBasic(t *testing.T, what string, seen []string) {
	t.Helper()
	if len(seen) == 0 {
		t.Errorf("%s was never asked", what)
	}
	for _, h := range seen {
		r := &http.Request{Header: http.Header{"Authorization": {h}}}
		if user, pass, ok := r.BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
			t.Errorf("%s saw %q, want the basic credentials", what, h)
		}
	}
}

// The token request that a blob fetch triggers is not a blob fetch (review
// 1, F11): a realm that redirects follows step 1's rule, which keeps the
// basic credentials on the host they were sent to, and not the blob rule,
// which drops them on every hop. OCI spec §7.2: "manifests and tokens follow
// step 1's rule". The realm and the registry have names that differ, as
// auth.docker.io and registry-1.docker.io do: the host the credentials are
// held to is the realm's, the one that was asked, and not the upstream's.
func TestTheTokenRequestOfABlobFollowsStepOnesRedirectRule(t *testing.T) {
	realm := newRealm(t, func(r *http.Request) string { return "/v2/token?" + r.URL.RawQuery })
	reg := newRegistry(t, "http://realm.test/token", "tok-1")
	reg.extra = func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "layer bytes") }
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), "http://registry.test", auth, config.Egress{})
	dialNames(t, c, map[string]string{"registry.test": addr(reg.Server), "realm.test": addr(realm.Server)})

	resp, err := c.FetchBlob(ctx, http.MethodGet, "http://registry.test/v2/library/nginx/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatalf("FetchBlob = %v (the realm saw %q after its redirect)", err, realm.authorizations("/v2/token"))
	}
	if got := body(t, resp); got != "layer bytes" {
		t.Errorf("body %q", got)
	}
	wantBasic(t, "the realm before its redirect", realm.authorizations("/token"))
	wantBasic(t, "the realm after its redirect", realm.authorizations("/v2/token"))
}

// A realm that normalises its own path (/token to /token/) keeps the basic
// credentials: the redirect does not leave the host that was asked, although
// that host is not the upstream's.
func TestARealmThatRedirectsOnItsOwnHostKeepsTheCredentials(t *testing.T) {
	realm := newRealm(t, func(r *http.Request) string { return "/token/?" + r.URL.RawQuery })
	reg := newRegistry(t, "http://realm.test/token", "tok-1")
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), "http://registry.test", auth, config.Egress{})
	dialNames(t, c, map[string]string{"registry.test": addr(reg.Server), "realm.test": addr(realm.Server)})

	resp, err := c.Fetch(ctx, http.MethodGet, "http://registry.test/v2/myco/app/manifests/v1", nil)
	if err != nil {
		t.Fatalf("Fetch = %v (the realm saw %q after its redirect)", err, realm.authorizations("/token/"))
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
	body(t, resp)
	wantBasic(t, "the realm after its redirect", realm.authorizations("/token/"))
	if got := reg.authorizations(); len(got) != 2 || got[1] != "Bearer tok-1" {
		t.Errorf("the registry saw %q", got)
	}
}

// A realm that redirects to another host, even to one of its own sub-domains
// (which Go alone would let the header follow), does not hand that host the
// basic credentials.
func TestARealmThatRedirectsToAnotherHostDropsTheCredentials(t *testing.T) {
	var mu sync.Mutex
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
		mu.Unlock()
		io.WriteString(w, `{"token":"tok-1"}`)
	}))
	defer other.Close()
	realm := newRealm(t, func(r *http.Request) string { return "http://tokens.realm.test/token?" + r.URL.RawQuery })
	reg := newRegistry(t, "http://realm.test/token", "tok-1")
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c, _ := clockedClient(t, newDeps(), "http://registry.test", auth, config.Egress{})
	dialNames(t, c, map[string]string{
		"registry.test": addr(reg.Server), "realm.test": addr(realm.Server), "tokens.realm.test": addr(other),
	})

	resp, err := c.Fetch(ctx, http.MethodGet, "http://registry.test/v2/myco/app/manifests/v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	wantBasic(t, "the realm", realm.authorizations("/token"))
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) != 1 || elsewhere[0] != "" {
		t.Errorf("the host the realm redirected to saw %q, want no credentials", elsewhere)
	}
}

// An ordinary fetch keeps step 1's rule under distinct host names: a
// manifest redirected on the upstream's own host keeps the credentials, and
// one redirected to another host (its sub-domain cdn.example.com, which Go
// alone would let the header follow) or to plain http loses them. The
// upstream is https for the downgrade case, so its names are example.com and
// *.example.com, the ones the certificate of every httptest TLS server
// covers.
func TestAManifestRedirectFollowsStepOnesRule(t *testing.T) {
	for _, tc := range []struct {
		name, to string
		keep     bool
	}{
		{"same host", "https://example.com/v2/x/manifests/sha256:abc", true},
		{"another host", "https://cdn.example.com/v2/x/manifests/sha256:abc", false},
		{"plain http", "http://example.com:8080/v2/x/manifests/sha256:abc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var first, target []string
			record := func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				target = append(target, r.Header.Get("Authorization"))
				mu.Unlock()
				io.WriteString(w, "manifest")
			}
			front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/latest") {
					mu.Lock()
					first = append(first, r.Header.Get("Authorization"))
					mu.Unlock()
					http.Redirect(w, r, tc.to, http.StatusTemporaryRedirect)
					return
				}
				record(w, r)
			}))
			defer front.Close()
			cdn := httptest.NewTLSServer(http.HandlerFunc(record))
			defer cdn.Close()
			plain := httptest.NewServer(http.HandlerFunc(record))
			defer plain.Close()

			auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
			c := newClient(t, newDeps(), "https://example.com", auth, trustTLS(t, front))
			dialNames(t, c, map[string]string{
				"example.com:443":  addr(front),
				"example.com:8080": addr(plain),
				"cdn.example.com":  addr(cdn),
			})
			resp, err := c.Fetch(ctx, http.MethodGet, "https://example.com/v2/x/manifests/latest", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := body(t, resp); got != "manifest" {
				t.Fatalf("body %q", got)
			}
			mu.Lock()
			defer mu.Unlock()
			wantBasic(t, "the upstream", first)
			if tc.keep {
				wantBasic(t, "the redirect on the upstream's own host", target)
			} else if len(target) != 1 || target[0] != "" {
				t.Errorf("the redirect target saw %q, want no credentials", target)
			}
		})
	}
}

// A blob behind a Bearer challenge: the token is fetched, the retry is
// redirected, and the CDN never sees the token.
func TestFetchBlobAnswersAChallengeThenFollowsTheRedirect(t *testing.T) {
	var cdnAuth atomic.Value
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth.Store(r.Header.Get("Authorization"))
		io.WriteString(w, "layer bytes")
	}))
	defer cdn.Close()
	ts := newTokenServer(t, "tok-1")
	reg := newRegistry(t, ts.URL+"/token", "tok-1")
	reg.extra = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/blob", http.StatusTemporaryRedirect)
	}
	// The manifest request earns the token; the blob of the same image is
	// then sent with it up front.
	c, _ := clockedClient(t, newDeps(), reg.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodHead, reg.URL+"/v2/library/nginx/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = c.FetchBlob(ctx, http.MethodGet, reg.URL+"/v2/library/nginx/blobs/sha256:abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); got != "layer bytes" {
		t.Fatalf("body %q", got)
	}
	if got := reg.authorizations(); got[len(got)-1] != "Bearer tok-1" {
		t.Errorf("the blob request carried %q", got[len(got)-1])
	}
	if v := cdnAuth.Load(); v != "" {
		t.Errorf("the CDN saw %q", v)
	}
}

// parseChallenge reads the parameters of RFC 7235, quoted or not, and a
// comma inside quotes.
func TestParseChallenge(t *testing.T) {
	for _, tc := range []struct {
		header []string
		want   challenge
		ok     bool
	}{
		{[]string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"`},
			challenge{realm: "https://auth.docker.io/token", service: "registry.docker.io", scope: "repository:library/nginx:pull"}, true},
		{[]string{`bearer Realm="https://ghcr.io/token", scope="repository:a/b:pull,push", service=ghcr.io`},
			challenge{realm: "https://ghcr.io/token", service: "ghcr.io", scope: "repository:a/b:pull,push"}, true},
		{[]string{`Basic realm="nexus"`, `Bearer realm="https://r.example/t",scope="x \"quoted\""`},
			challenge{realm: "https://r.example/t", scope: `x "quoted"`}, true},
		{[]string{`Basic realm="nexus"`}, challenge{}, false},
		{[]string{`Bearer service="no realm"`}, challenge{}, false},
		// The Hugging Face Hub's answer to an anonymous request it refuses.
		{[]string{`Bearer realm="Authentication required", charset="UTF-8"`}, challenge{}, false},
		{[]string{`Bearer realm="/token"`}, challenge{}, false},
		{nil, challenge{}, false},
	} {
		got, ok := parseChallenge(http.Header{"Www-Authenticate": tc.header})
		if ok != tc.ok || got != tc.want {
			t.Errorf("%q: got %+v %v, want %+v %v", tc.header, got, ok, tc.want, tc.ok)
		}
	}
}

// scopeOf names the repository a registry request is about, so that a token
// can be sent before the challenge.
func TestScopeOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://registry-1.docker.io/v2/library/nginx/manifests/latest":        "repository:library/nginx:pull",
		"https://nexus.corp:8083/repository/docker/v2/myco/app/blobs/sha256:ab": "repository:myco/app:pull",
		"https://ghcr.io/v2/owner/image/tags/list?n=50":                         "repository:owner/image:pull",
		"https://quay.io/v2/a/manifests/x/referrers/y":                          "repository:a/manifests/x:pull",
		"https://quay.io/v2/":                  "",
		"https://files.example/packages/x.whl": "",
	} {
		if got := scopeOf(in); got != want {
			t.Errorf("scopeOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// Docker Hub's rate-limit headers reach RateLimit and the two gauges; an
// event says the budget is low at most once an hour (OCI spec §7.3).
func TestRateLimitHeaders(t *testing.T) {
	var limit, remaining atomic.Value
	limit.Store("100;w=21600")
	remaining.Store("76;w=21600")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/none" {
			return
		}
		w.Header().Set("RateLimit-Limit", limit.Load().(string))
		w.Header().Set("RateLimit-Remaining", remaining.Load().(string))
	}))
	defer srv.Close()
	d := newDeps()
	c, clk := clockedClient(t, d, srv.URL, nil, config.Egress{})
	if l, r, at := c.RateLimit(); l != 0 || r != 0 || !at.IsZero() {
		t.Errorf("nothing seen yet: %d %d %v", l, r, at)
	}
	head := func(path string) {
		t.Helper()
		resp, err := c.Fetch(ctx, http.MethodHead, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	head("/v2/library/nginx/manifests/latest")
	if l, r, at := c.RateLimit(); l != 100 || r != 76 || !at.Equal(clk.now()) {
		t.Errorf("RateLimit = %d %d %v", l, r, at)
	}
	if d.m.RateLimit.Value("docker", "hub") != 100 || d.m.RateRemaining.Value("docker", "hub") != 76 {
		t.Error("the gauges must follow the headers")
	}
	// An answer without the headers leaves the last pair alone.
	head("/v2/none")
	if l, r, _ := c.RateLimit(); l != 100 || r != 76 {
		t.Errorf("an answer without headers changed the pair: %d %d", l, r)
	}
	budgetEvents := func() int {
		n := 0
		for _, ev := range d.events.Recent() {
			if strings.Contains(ev.Message, "pull budget low") {
				n++
			}
		}
		return n
	}
	if budgetEvents() != 0 {
		t.Error("76 of 100 is not low")
	}
	remaining.Store("9;w=21600")
	head("/v2/library/nginx/manifests/latest")
	ev := d.events.Recent()
	if budgetEvents() != 1 || ev[0].Level != "warn" || ev[0].Message != "upstream hub: docker hub pull budget low (9/100)" || ev[0].Upstream != "hub" {
		t.Fatalf("events: %+v", ev)
	}
	remaining.Store("5;w=21600")
	clk.advance(59 * time.Minute)
	head("/v2/library/nginx/manifests/latest")
	if budgetEvents() != 1 {
		t.Error("the event fires at most once an hour")
	}
	if d.m.RateRemaining.Value("docker", "hub") != 5 {
		t.Error("the gauge moves every time")
	}
	clk.advance(time.Minute)
	head("/v2/library/nginx/manifests/latest")
	if budgetEvents() != 2 {
		t.Error("an hour later a budget still low is announced again")
	}
	// A header that does not parse is ignored.
	limit.Store("lots")
	head("/v2/library/nginx/manifests/latest")
	if l, _, _ := c.RateLimit(); l != 100 {
		t.Errorf("a malformed header replaced the limit: %d", l)
	}
}

func TestRateValue(t *testing.T) {
	for in, want := range map[string]int64{"100;w=21600": 100, "76": 76, " 5 ; w=1": 5, "": -1, "x;w=1": -1, "-3": -1} {
		got, ok := rateValue(in)
		if !ok {
			got = -1
		}
		if got != want {
			t.Errorf("rateValue(%q) = %d, want %d", in, got, want)
		}
	}
}
