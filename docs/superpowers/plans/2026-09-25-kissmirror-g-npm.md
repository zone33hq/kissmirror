# KissMirror Plan G — npm Pull-Through Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 4 of KissMirror: npm, yarn (classic and berry), pnpm and bun install through the mirror from registry.npmjs.org and from private registries with pinned names; a tarball is fetched once and served from disk after; a lockfile committed outside the network installs on CI behind the mirror without an edit; the company's scopes never reach the public registry; Nexus-shaped URLs keep working.

**Architecture:** npm has the PyPI shape, so the new `internal/format/npm` package reuses the engine's page path for the metadata documents (both variants, cached with the upstream's TTL and revalidated with ETags, only `dist.tarball` rewritten) and the engine's file path for tarballs (immutable, `sendfile` on hits). Tarball URLs are absolute and canonical, `<mirror>/npm/<name>/-/<file>.tgz` with no upstream segment, because npm's `replace-registry-host` rewrites lockfile URLs by path; the upstream is recovered from the cached document. Two generic engine additions carry the rest: file fills verify the hash the format names (sha256, sha512 or sha1), and a bounded pass-through relays the audit and search requests to the one upstream marked `services`. Configuration gains the `registry.npmjs.org` preset, the built-in `npm` repo and the `services` key. Guides for six environments and matrix rows for every supported client complete it.

**Tech Stack:** Go 1.26, standard library only for the new code (`encoding/json`, `crypto/sha512`, `crypto/sha1`, `archive/tar`, `compress/gzip`, `net/http`); `gopkg.in/yaml.v3` and `modernc.org/sqlite` as before. No new Go dependency.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-npm-design.md`, which extends the step-1 spec (the store, the engine, the upstream client, the guides §11.7, the matrix §13.1) and the OCI spec (aliases §4.4). The rulings the drafting made against the spec are in the footer and must be written into the spec when this plan is merged.

**How this plan was made:** as Plans B to F: the code was written and tested first in a scratch copy, by one drafting agent for the engine and upstream additions whose signatures the others code against, then by two agents in parallel (configuration; the format with its guides, fixture and matrix rows), merged, integrated against the real clients of the matrix and the live registry, reviewed whole by the strongest model with a live probe, fixed in one wave, verified task by task on a clean checkout (each task's tests fail before its code and pass after, the end state equals the draft), race-run on macOS and on Linux, and only then assembled: every code block below is a tested file, byte for byte.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency**: the standard library, `gopkg.in/yaml.v3` and `modernc.org/sqlite` only.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/cache`, `internal/upstream` or `internal/format/npm` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests** (fake clocks, `eventually`).
- **Tarball URLs are canonical**: `<scheme>://<host>/<repo or alias>/<name>/-/<file>.tgz`, absolute, from the request's host as the guides compute it, with no upstream segment (npm spec §4.3). The upstream of a tarball is recovered from the cached document: a pinned name's upstream, else the first upstream whose document lists the file.
- **Documents pass through**: only `versions.<v>.dist.tarball` changes; every other field, known or unknown, reaches the client as the upstream wrote it. A document over 64 MiB is refused with 502 and an event.
- **Fills are verified** with the hash the document names, sha512 from `integrity` before sha1 from `shasum`; a mismatch stores nothing; neither hash means an unverified fill and one `info` event per name per start. The store's own content digest stays sha256.
- **Read-only.** Publish, login, whoami, dist-tag writes answer 405 (`Allow: GET, HEAD`) with one line; audit and search are forwarded to the first upstream with `services: true`, body capped at 8 MiB, never cached; a client's `Authorization` is never forwarded.
- Step 1's rules hold unchanged: the upstream order is a security decision, a pinned name never reaches another upstream, documents are never merged across upstreams, tarballs are fetched only from the upstream's host or its `file_hosts`, `Accept-Encoding: identity`, the breaker and the not-found TTL.
- Errors are prefixed with the package name (`npm: …`, `cache: …`); configuration errors keep the key-name convention. Comments say why, in full sentences, with spec references (`npm spec §x`); English; no em-dashes.
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. YAML and templates follow the same rule.

## Review Focus

1. A lockfile committed outside the network, whose `resolved` URLs name `registry.npmjs.org`, must install through the mirror with npm and produce no request from the client to the fixture (Task 6's npm rows with the `lockfile` assertion); the mirror's tarball URLs keep the canonical path so that npm's `replace-registry-host` maps onto them (Task 4's URL tests).
2. A package pinned to the private upstream must never be asked from the public one, and a public name must never reach the private one, whatever order the requests come in and whether the metadata call preceded the tarball call (Task 4's tarball resolution tests, Task 6's `npm-pinned` row and `assertNPMPinsHeld`).
3. A tarball whose bytes do not match the document's `integrity` must not be stored or served, and the previous good copy must keep serving; a document without `integrity` or `shasum` fills unverified with one event, never silently (Task 2's fill tests for sha512 and sha1, Task 4's `hashOf` tests).
4. The metadata document must reach the client with every field the upstream wrote except `dist.tarball`, unknown fields included, and a document over 64 MiB must be refused rather than swallowed (Task 3's rewriter round-trip and fuzz tests, Task 4's cap test).
5. The audit request, which carries the lockfile's package list, must go to the `services` upstream only, without the client's `Authorization`, with its gzip body decoded inside the cap, and must answer 404 when no upstream has `services` (Task 2's `Forward` tests, Task 4's services tests, Task 5's serve-level warning test).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/upstream/post_test.go                       Task 1
internal/upstream/post.go                            Task 1
internal/upstream/client.go                          (replaced) Task 1
internal/upstream/page.go                            (replaced) Task 1
internal/upstream/registry.go                        (replaced) Task 1
internal/cache/hash_test.go                          Task 2
internal/cache/forward_test.go                       Task 2
internal/cache/file_test.go                          (replaced) Task 2
internal/cache/harness_test.go                       (replaced) Task 2
internal/cache/oci_test.go                           (replaced) Task 2
internal/store/meta.go                               (replaced) Task 2
internal/cache/hash.go                               Task 2
internal/cache/engine.go                             (replaced) Task 2
internal/cache/file.go                               (replaced) Task 2
internal/cache/fill.go                               (replaced) Task 2
internal/cache/blob.go                               (replaced) Task 2
internal/cache/manifest.go                           (replaced) Task 2
internal/cache/forward.go                            Task 2
internal/format/pypi/files.go                        (replaced) Task 2
internal/format/npm/npm_test.go                      Task 3
internal/format/npm/names_test.go                    Task 3
internal/format/npm/document_test.go                 Task 3
internal/format/npm/rawjson_test.go                  Task 3
internal/format/npm/lru_test.go                      Task 3
internal/config/config.go                            (replaced) Task 3
internal/format/npm/flight.go                        Task 3
internal/format/npm/npm.go                           Task 3
internal/format/npm/names.go                         Task 3
internal/format/npm/rawjson.go                       Task 3
internal/format/npm/document.go                      Task 3
internal/format/npm/lru.go                           Task 3
internal/format/npm/harness_test.go                  Task 4
internal/format/npm/fuzz_test.go                     Task 4
internal/format/npm/handler_test.go                  Task 4
internal/format/npm/page_test.go                     Task 4
internal/format/npm/tarball_test.go                  Task 4
internal/format/npm/services_test.go                 Task 4
internal/format/npm/guides_test.go                   Task 4
internal/server/oci_test.go                          (replaced) Task 4
cmd/kissmirror/formats_test.go                       Task 4
internal/format/format.go                            (replaced) Task 4
internal/format/npm/handler.go                       Task 4
internal/format/npm/page.go                          Task 4
internal/format/npm/tarball.go                       Task 4
internal/format/npm/services.go                      Task 4
internal/format/npm/guides.go                        Task 4
internal/format/npm/guides/common.tmpl               Task 4
internal/format/npm/guides/npm.tmpl                  Task 4
internal/format/npm/guides/yarn.tmpl                 Task 4
internal/format/npm/guides/yarn-berry.tmpl           Task 4
internal/format/npm/guides/pnpm.tmpl                 Task 4
internal/format/npm/guides/bun.tmpl                  Task 4
internal/format/npm/guides/docker.tmpl               Task 4
internal/server/server.go                            (replaced) Task 4
cmd/kissmirror/formats.go                            (replaced) Task 4
internal/config/npm_test.go                          Task 5
internal/config/load_test.go                         (replaced) Task 5
internal/config/merge_test.go                        (replaced) Task 5
internal/config/oci_test.go                          (replaced) Task 5
internal/config/resolve_test.go                      (replaced) Task 5
cmd/kissmirror/serve_npm_test.go                     Task 5
cmd/kissmirror/config_cmd_test.go                    (replaced) Task 5
cmd/kissmirror/client_config_cmd_test.go             (replaced) Task 5
cmd/kissmirror/serve_cmd_test.go                     (replaced) Task 5
internal/config/raw.go                               (replaced) Task 5
internal/config/resolve.go                           (replaced) Task 5
internal/config/show.go                              (replaced) Task 5
internal/config/defaults.yaml                        (replaced) Task 5
cmd/kissmirror/serve_cmd.go                          (replaced) Task 5
test/e2e/fixture/npm_test.go                         Task 6
test/e2e/npm_test.go                                 Task 6
test/e2e/e2e_test.go                                 (replaced) Task 6
test/e2e/instance_test.go                            (replaced) Task 6
test/e2e/rows_test.go                                (replaced) Task 6
test/e2e/matrix_test.go                              (replaced) Task 6
test/e2e/oci_test.go                                 (replaced) Task 6
test/live/live_test.go                               (replaced) Task 6
test/live/npm_test.go                                Task 6
test/e2e/fixture/npm.go                              Task 6
test/e2e/matrix.yaml                                 (replaced) Task 6
Makefile                                             (replaced) Task 6
```

---

### Task 1: The upstream client's bounded POST

npm spec §4.5 and §6: the audit endpoints are POSTs with a body, and the client of step 1 only knew GET and HEAD. `Post` sends a body through the same `do` path as `Fetch`, so the host fence, the breaker, the counters, the upstream's own credentials and `Accept-Encoding: identity` apply unchanged; `do` and `send` take the body as bytes and give every attempt a fresh reader, so that the retry after a Bearer challenge sends the whole body again. A redirect is not followed on a POST (the 3xx is the answer), and the caller's `Authorization` is dropped from the header before anything is sent, as defence in depth on top of the engine never copying it.

**Files:**
- Create: `internal/upstream/post.go`
- Replace: `internal/upstream/client.go`
- Replace: `internal/upstream/page.go`
- Replace: `internal/upstream/registry.go`
- Test: `internal/upstream/post_test.go`

**Interfaces:**
- Consumes: Plan B's upstream client (`do`, `send`, `checkRedirect`, `checkURL`, the breaker and the metrics).
- Produces: `func (c *Client) Post(ctx context.Context, rawurl string, header http.Header, body []byte) (*http.Response, error)`; `do`/`send` with a `body []byte` argument (nil for none), which `page.go` and `registry.go` pass.

- [ ] **Step 1: Write the failing tests**

Create `internal/upstream/post_test.go`:

```go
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

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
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
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/upstream/`
Expected: `post_test.go` does not build: `Post` is undefined on `*Client`.

- [ ] **Step 3: Write the implementation**

Create `internal/upstream/post.go`:

```go
package upstream

import (
	"context"
	"net/http"
)

// postKey marks the context of a Post request, which is what checkRedirect
// reads to follow no redirect at all.
type postKey struct{}

func isPost(ctx context.Context) bool { return ctx.Value(postKey{}) != nil }

// Post sends one POST with its body to the upstream, without retry: the npm
// audit endpoints, which a client posts its lockfile's packages to (npm spec
// §4.5, §6). It is the one request of the client that writes something, and
// it is fenced like the others: the URL must be on the upstream's host or one
// of its file_hosts (checkURL), the answer is asked for as it is stored
// (Accept-Encoding: identity), the breaker and the counters see it as they
// see a Fetch, and a Bearer challenge is answered with the body sent whole a
// second time. The caller must close the body of the answer, as for Fetch.
//
// The caller's Authorization is dropped, whatever the host: the header a
// format hands over is built from what a client sent, and the only
// credentials an upstream ever sees are the ones its configuration gives it
// (npm spec §4.6). header itself is left as it was.
//
// Redirects are not followed, and a 3xx is returned as the answer. Go would
// turn a 302 or a 303 into a GET without the body and replay a 307 or a 308
// wherever it points; neither is a request anybody asked for, and an audit
// endpoint that moves is the operator's to configure, not the mirror's to
// guess.
func (c *Client) Post(ctx context.Context, rawurl string, header http.Header, body []byte) (*http.Response, error) {
	h := header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Del("Authorization")
	if body == nil {
		body = []byte{} // a POST always has a body, if only an empty one
	}
	return c.do(context.WithValue(ctx, postKey{}, true), http.MethodPost, rawurl, h, true, body)
}
```

Replace `internal/upstream/client.go`:

```go
package upstream

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Timeouts of spec §7.1. There is no overall limit on a body: a body only
// fails when no byte arrives for idleTimeout.
const (
	connectTimeout = 10 * time.Second
	tlsTimeout     = 10 * time.Second
	headerTimeout  = 30 * time.Second
	idleTimeout    = 60 * time.Second
)

// The health check of a pooled HTTP/2 connection. A connection that has
// received no frame for pingAfter is sent a PING, and closed if the answer
// does not come within pingTimeout; the requests waiting on it fail then.
//
// Without it, a connection whose network is gone — a partition, a container
// cut from its egress network — stays in the pool, open, because nothing ever
// tells the client: no FIN, no RST. The next request goes down it, and waits
// the whole response header timeout (30 s), once per attempt of a page (about
// 91 s with its retries), while a new connection would have failed at once.
// With it, a dead connection is found within pingAfter + pingTimeout of its
// last frame (20 s), which is the bound on the first request that needs the
// upstream after the cut: a page with its retries takes about 21 s, since the
// retries dial afresh and fail at once, and so does every request after it,
// until the breaker opens. A connection that has been idle, and dead, for
// longer than that is found by the same PINGs before any request arrives.
//
// The PING tests the connection, not the upstream's patience: it is answered
// by the peer's HTTP/2 layer whatever its handlers are doing, so a slow
// upstream — a token realm that thinks, a repository manager that takes 20 s
// to its headers, a body that trickles — keeps answering it, and the timeouts
// of spec §7.1 still decide about those. A PING is only sent on a connection
// that has been silent for pingAfter, one every 5 s at most: nothing a server
// counts as abuse.
//
// pingTimeout is not a round trip's worth. The answer to a PING travels
// behind the DATA frames already queued on the connection, up to its flow
// control window, so on a slow link a large body's data can hold it for
// seconds while the connection is perfectly alive; and a PING that times out
// closes the connection with every stream on it, each a failure for the
// breaker. 15 s is Go's own default for PingTimeout, of the order gRPC's
// keepalive uses, and still far below the 91 s it replaces. Vars, so that
// tests can shorten them.
//
// HTTP/1.1 has no equivalent: there, a request on a dead pooled connection
// waits the header timeout. What bounds the damage is that a failure closes
// the other idle connections (send), so that it is waited once, not once per
// connection of the pool.
var (
	pingAfter   = 5 * time.Second
	pingTimeout = 15 * time.Second
)

// failureEventEvery bounds how often the failures of one upstream reach the
// event ring: an upstream that is down must not push everything else out of
// the dashboard (spec §11.3).
const failureEventEvery = time.Minute

// countBytes is how many bytes a body accumulates before they reach the
// counters. Counting every read of a 32 KiB buffer costs more than it says.
const countBytes = 1 << 20

// ErrBreakerOpen is returned without touching the network while the
// upstream's breaker is open.
var ErrBreakerOpen = errors.New("upstream: the circuit breaker is open")

// Metrics are the metric families of the upstream clients (spec §11.4). One
// set serves every client of the process.
type Metrics struct {
	Requests    *metrics.Counter
	Duration    *metrics.Histogram
	Bytes       *metrics.Counter
	BreakerOpen *metrics.Gauge
	// RateLimit and RateRemaining are Docker Hub's pull budget, as its last
	// answer gave it (OCI spec §7.3). An upstream that never sent the headers
	// has no series.
	RateLimit     *metrics.Gauge
	RateRemaining *metrics.Gauge
}

// NewMetrics registers the families.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		Requests:      r.Counter("kissmirror_upstream_requests_total", "Requests sent to upstreams, by class of answer.", "repo", "upstream", "code_class"),
		Duration:      r.Histogram("kissmirror_upstream_request_duration_seconds", "Time to the response headers of upstream requests.", metrics.DurationBuckets, "repo", "upstream"),
		Bytes:         r.Counter("kissmirror_upstream_bytes_total", "Body bytes received from upstreams.", "repo", "upstream"),
		BreakerOpen:   r.Gauge("kissmirror_upstream_breaker_open", "1 while the circuit breaker of an upstream is open.", "repo", "upstream"),
		RateLimit:     r.Gauge("kissmirror_upstream_ratelimit_limit", "The pull limit an upstream last announced (Docker Hub's ratelimit-limit).", "repo", "upstream"),
		RateRemaining: r.Gauge("kissmirror_upstream_ratelimit_remaining", "The pulls an upstream last said were left (Docker Hub's ratelimit-remaining).", "repo", "upstream"),
	}
}

// Options are what a Client shares with the rest of the process. Every
// field can be left zero.
type Options struct {
	Metrics *Metrics
	Tallies *metrics.Tallies
	Events  *metrics.Events
	Logger  *slog.Logger // one debug line per upstream request; nil for none
	Now     func() time.Time
}

// Client talks to one upstream of one repo.
type Client struct {
	Repo     string
	Upstream *config.Upstream

	base    *url.URL
	http    *http.Client
	breaker *Breaker
	o       Options
	idle    time.Duration
	sleep   func(context.Context, time.Duration) error

	errMu     sync.Mutex
	lastErr   string
	lastErrAt time.Time
	lastEvent time.Time // when the last failure was announced

	tokens tokens // the Bearer tokens of the registry, per scope (registry.go)

	rateMu        sync.Mutex
	rateLimit     int64
	rateRemaining int64
	rateAt        time.Time
	budgetEvent   time.Time // when a low budget was last announced
}

// New builds the client of an upstream (spec §7.1).
func New(repo string, up *config.Upstream, egress config.Egress, o Options) (*Client, error) {
	base, err := url.Parse(up.URL)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	proxy, err := proxyFunc(egress)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	tr := &http.Transport{
		Proxy:                 proxy,
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: headerTimeout,
		MaxIdleConnsPerHost:   up.MaxDownloads,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
		HTTP2:                 &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout},
	}
	if egress.CAFile != "" {
		pool, err := caPool(egress.CAFile)
		if err != nil {
			return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	c := &Client{
		Repo: repo, Upstream: up, base: base, o: o, idle: idleTimeout, sleep: sleepCtx, tokens: newTokens(),
		// The zero CheckRedirect follows up to 10 redirects, and drops the
		// Authorization header when a redirect leaves the host, so that
		// credentials never reach a storage back end.
		http: &http.Client{Transport: tr},
	}
	c.http.CheckRedirect = c.checkRedirect
	c.breaker = NewBreaker(o.Now, c.breakerChanged)
	if o.Metrics != nil {
		// The series exists from the start, so that a dashboard does not have
		// to wait for the first failure to draw the upstream.
		o.Metrics.BreakerOpen.Set(0, repo, up.Name)
	}
	return c, nil
}

// checkRedirect keeps Go's limit of ten redirects and holds the credentials
// to the host name and scheme that were asked (step 1's rule, restated by
// OCI spec §7.2). Go is not strict enough on either count: it keeps the
// Authorization header for any sub-domain of the host that was asked, so a
// redirect to a storage host under the same domain would carry the upstream's
// password, and it decides from the host name alone, so a redirect to plain
// http on the same name would send it in clear. The scheme half is
// deliberately downgrade-only, so that an upstream configured as http:// that
// redirects to https keeps working, and the host is compared without its
// port, so that a redirect between two ports of one name keeps them.
//
// The anchor is the first hop of the request, via[0], and not the upstream's
// URL, because the same client asks two kinds of host. An ordinary request
// starts on the upstream (checkURL sees to that, and send only sets
// credentials for the upstream's own scheme and host), so there the two are
// the same. A token request starts on the realm, whose host is by design
// another one (auth.docker.io for registry-1.docker.io): held to the
// upstream's host, a realm that redirects on its own host would lose its own
// basic credentials and answer 401.
//
// A blob download (FetchBlob) has a rule of its own, in blobRedirect, and a
// POST follows none at all (post.go).
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if isPost(req.Context()) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if isBlobFetch(req.Context()) {
		return c.blobRedirect(req)
	}
	asked := via[0].URL
	if !strings.EqualFold(req.URL.Hostname(), asked.Hostname()) ||
		(asked.Scheme == "https" && req.URL.Scheme != "https") {
		req.Header.Del("Authorization")
	}
	return nil
}

// caPool returns the system roots plus the certificates of the bundle.
func caPool(path string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("egress.ca_file: %w", err)
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("egress.ca_file: %s holds no PEM certificate", path)
	}
	return pool, nil
}

// proxyFunc returns the proxy selection of spec §7.1: egress.proxy with its
// no_proxy list when set, else the environment.
func proxyFunc(e config.Egress) (func(*http.Request) (*url.URL, error), error) {
	if e.Proxy == "" {
		return http.ProxyFromEnvironment, nil
	}
	u, err := url.Parse(e.Proxy)
	if err != nil {
		return nil, errors.New("egress.proxy: not a URL")
	}
	if e.ProxyAuth != nil {
		u.User = url.UserPassword(e.ProxyAuth.Username, e.ProxyAuth.Password())
	}
	return func(r *http.Request) (*url.URL, error) {
		if bypassProxy(e.NoProxy, r.URL.Hostname()) {
			return nil, nil
		}
		return u, nil
	}, nil
}

// bypassProxy reports whether host matches an entry of no_proxy: "*", the
// host itself, or a domain it belongs to ("corp.example" and ".corp.example"
// both match "nexus.corp.example").
func bypassProxy(noProxy []string, host string) bool {
	host = strings.ToLower(host)
	for _, entry := range noProxy {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "*" || entry == host {
			return true
		}
		if entry != "" && strings.HasSuffix(host, "."+strings.TrimPrefix(entry, ".")) {
			return true
		}
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) now() time.Time { return c.o.Now() }

func (c *Client) breakerChanged(open bool) {
	v, level, msg := 0.0, "info", "the upstream answers again, circuit breaker closed"
	if open {
		v, level, msg = 1, "warn", "the upstream keeps failing, circuit breaker opened for 30 s"
	}
	if c.o.Metrics != nil {
		c.o.Metrics.BreakerOpen.Set(v, c.Repo, c.Upstream.Name)
	}
	if c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: level, Repo: c.Repo, Upstream: c.Upstream.Name, Message: msg})
	}
}

// BreakerOpen reports whether the breaker is open, for the dashboard. The
// engine does not ask first: Fetch and Page return ErrBreakerOpen without
// touching the network, which it treats as any upstream error (spec §6.3
// step 3).
func (c *Client) BreakerOpen() bool { return c.breaker.Open() }

// Blocked reports whether a request would be refused right now, without
// taking the breaker's probe: the engine asks before it queues for a download
// slot, so that an outage is answered from the store at once.
func (c *Client) Blocked() bool { return c.breaker.Blocked() }

// CloseIdle closes the connections this client keeps open for reuse. It is
// called when whatever owns the client shuts down: a request in flight is not
// touched, and a later request opens a connection again.
func (c *Client) CloseIdle() { c.http.CloseIdleConnections() }

// LastError returns the last failure of this upstream and when it happened,
// for the dashboard. It is empty while the upstream has not failed.
func (c *Client) LastError() (msg string, at time.Time) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.lastErr, c.lastErrAt
}

// Fetch sends one GET or HEAD, without retry, asking for the bytes as they
// are stored upstream (Accept-Encoding: identity): it serves fills and
// pass-through. The caller must close the body, which is what ends the
// request for the breaker (see watch). Cancelling ctx aborts the body.
func (c *Client) Fetch(ctx context.Context, method, rawurl string, header http.Header) (*http.Response, error) {
	// An upstream is read, never written: anything else is a bug of the
	// caller, and nothing is sent.
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("upstream %s/%s: %s is not a method an upstream is asked", c.Repo, c.Upstream.Name, method)
	}
	return c.do(ctx, method, rawurl, header, true, nil)
}

// redactURL returns a URL without its query string, its fragment or a
// password in its userinfo, for an error, an event or a log line: the URLs
// that reach the client come from upstream pages and can carry a signature or
// a token. A URL that does not parse is cut before its first "?" or "#",
// which is all that can be said about it safely.
func redactURL(rawurl string) string {
	if u, err := url.Parse(rawurl); err == nil {
		u.RawQuery, u.Fragment = "", ""
		return u.Redacted()
	}
	if i := strings.IndexAny(rawurl, "?#"); i >= 0 {
		return rawurl[:i]
	}
	return rawurl
}

// checkURL refuses a URL whose host is neither the upstream's own nor one of
// its file_hosts: a page that names a host of its choosing must not make
// KissMirror fetch from it (spec §8.4). Redirects are still followed, and
// drop the credentials when they leave the host. A refused URL is named
// without its query, exactly as a transport error is: these errors reach the
// log, the events and the dashboard.
func (c *Client) checkURL(rawurl string) error {
	u, err := url.Parse(rawurl)
	if err != nil {
		// The *url.Error of the parser repeats the raw URL, query and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		return fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	// A URL that is not http is refused here rather than by the transport,
	// whose "unsupported protocol scheme" would be counted as a failure of the
	// upstream and would end up opening the breaker.
	if u.Scheme != "http" && u.Scheme != "https" {
		clean := *u
		clean.RawQuery, clean.Fragment = "", ""
		return fmt.Errorf("upstream %s/%s: %q is not an http URL", c.Repo, c.Upstream.Name, clean.Redacted())
	}
	if strings.EqualFold(u.Host, c.base.Host) {
		return nil
	}
	for _, h := range c.Upstream.FileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return nil
		}
	}
	return fmt.Errorf("upstream %s/%s: %s is neither the upstream's host nor one of its file_hosts", c.Repo, c.Upstream.Name, u.Host)
}

// do sends one request, and answers a Bearer challenge once (OCI spec
// §7.1): a 401 that names a token realm fetches a token for its scope, and
// the request is sent again with it. A token already held for the image the
// URL names goes with the first attempt, so that a registry challenges once
// per scope and not once per request. A second 401 is the upstream's answer
// and is returned as it is; so is a 401 that names no realm, which is the
// Basic auth of step 1. A realm that refuses the scope (a 403, or a 401 to a
// request without credentials) leaves the first 401 as the answer, without
// its body (refusedAnswer), rather than an error: for ghcr.io that refusal is
// the only "not found" there is, and the tag lookup must see a status to
// read it as one (OCI spec §7.1).
//
// body is the body of a POST, nil for none. It is a slice rather than a
// reader so that the retry after a challenge sends it whole a second time.
func (c *Client) do(ctx context.Context, method, rawurl string, header http.Header, identity bool, body []byte) (*http.Response, error) {
	if err := c.checkURL(rawurl); err != nil {
		return nil, err
	}
	scope := scopeOf(rawurl)
	bearer := c.tokens.get(scope, c.now())
	resp, err := c.send(ctx, method, rawurl, header, identity, bearer, body)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	ch, ok := parseChallenge(resp.Header)
	if !ok {
		return resp, nil
	}
	// The challenge is replaced by the retry: nobody reads its body, and a
	// bounded drain gives the connection back for the retry to use.
	Drain(resp.Body)
	resp.Body.Close()
	if bearer != "" {
		// The registry refused a token it issued: it rotated its keys, or
		// the token's life was shorter than it said. It is not asked for again.
		c.tokens.forget(scope, bearer)
		c.tokens.forget(ch.scope, bearer)
	}
	token, err := c.token(ctx, ch)
	var refused *realmRefusedError
	if errors.As(err, &refused) {
		// The realm refused the scope: the challenge is the registry's
		// answer, as a second 401 would be, and is not retried.
		return refusedAnswer(resp), nil
	}
	if err != nil {
		return nil, err
	}
	return c.send(ctx, method, rawurl, header, identity, token, body)
}

// send sends one request through the breaker, counts it, and wraps the body
// so that it is counted and fails when it stays idle. bearer is a registry
// token to send instead of the credentials of auth, "" for none; body is the
// body of a POST, nil for none.
func (c *Client) send(ctx context.Context, method, rawurl string, header http.Header, identity bool, bearer string, body []byte) (*http.Response, error) {
	allowed, probe := c.breaker.Allow()
	if !allowed {
		return nil, ErrBreakerOpen
	}
	caller := ctx
	ctx, cancel := context.WithCancel(ctx)
	// A fresh reader per attempt: a bytes.Reader also gives the request its
	// Content-Length.
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, rd)
	if err != nil {
		cancel()
		c.breaker.Report(Abandoned)
		return nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	for k, v := range header {
		req.Header[k] = append([]string(nil), v...)
	}
	req.Header.Set("User-Agent", "kissmirror/"+buildinfo.Version)
	if identity {
		req.Header.Set("Accept-Encoding", "identity")
	}
	// Credentials go to the upstream's own scheme and host only: a file URL
	// on another host (files.pythonhosted.org) must never see them, and
	// neither must the same host over plain http, which a page behind a
	// reverse proxy can well list. The host is compared the way checkURL
	// compares it, so that the two rules agree. Out of scope, a caller's own
	// Authorization goes too: the rule belongs to the client, not to its
	// caller, and a copied header would carry credentials just as far.
	//
	// A registry token takes the place of the configured credentials: they
	// went to the realm, which is what issued it (registry.go).
	if req.URL.Scheme != c.base.Scheme || !strings.EqualFold(req.URL.Host, c.base.Host) {
		req.Header.Del("Authorization")
	} else if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else if a := c.Upstream.Auth; a != nil {
		if a.Token() != "" {
			req.Header.Set("Authorization", "Bearer "+a.Token())
		} else {
			req.SetBasicAuth(a.Username, a.Password())
		}
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	took := time.Since(start)
	if err != nil {
		cancel()
		// The URL inside a transport error keeps its query, which can be the
		// signature of a pre-signed storage URL a redirect led to: it must
		// reach neither the events, nor the dashboard, nor the logs.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		err = fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		c.trace(method, req.URL, 0, err, took)
		// A caller who gave up says nothing about the upstream and is not
		// counted at all: neither in requests_total, nor in the duration
		// histogram, which his patience would otherwise stretch. A deadline
		// that passed is a failure like any other: it is how a request that
		// took too long shows.
		if errors.Is(caller.Err(), context.Canceled) {
			c.breaker.Report(Abandoned)
			return nil, err
		}
		c.observe(took)
		c.count("error", true, err)
		c.breaker.Report(Failure)
		// The idle connections of a failing upstream are suspect: when the
		// network is gone they are all dead, and each would make a request
		// wait the header timeout before anyone knows. They are closed, and
		// the next request dials, which fails at once or finds the upstream
		// back. A request in flight on another connection is not touched.
		// Until the next request starts, an HTTP/1.1 connection that turns
		// idle is closed too (the transport's rule after
		// CloseIdleConnections), so a healthy upstream that failed once pays
		// a new handshake for each of those, not just one.
		c.http.CloseIdleConnections()
		return nil, err
	}
	c.observe(took)
	c.trace(method, req.URL, resp.StatusCode, nil, took)
	c.noteRateLimit(resp.Header)
	// Exactly one report per allowed request. A 5xx is the upstream's own
	// verdict and is reported here, its body silent afterwards. Every other
	// answer is only half known at its headers — it can still break or go
	// idle — so nothing is reported here and the watched body reports once,
	// when it ends. The counters do not wait: a request whose body then fails
	// stays in requests_total under the class of the answer it gave, and
	// UpstreamErrors is what says it failed.
	//
	// The probe of an open breaker is the exception, and it is not a report:
	// an upstream that answers is reachable again, so the breaker closes at
	// these headers instead of at the end of what can be a long download,
	// during which every other request would be refused. The one report the
	// probe owes still follows, from its body.
	if resp.StatusCode >= 500 {
		c.count("5xx", true, fmt.Errorf("upstream %s/%s: answered %d for %s", c.Repo, c.Upstream.Name, resp.StatusCode, req.URL.Path))
		c.breaker.Report(Failure)
	} else {
		c.count(codeClass(resp.StatusCode), false, nil)
		if probe {
			c.breaker.Probed()
		}
	}
	resp.Body = c.watch(caller, resp.Body, cancel, resp.StatusCode >= 500)
	return resp, nil
}

// observe records the time to the response headers.
func (c *Client) observe(took time.Duration) {
	if c.o.Metrics != nil {
		c.o.Metrics.Duration.Observe(took.Seconds(), c.Repo, c.Upstream.Name)
	}
}

// trace writes one debug line per upstream request. The query is dropped,
// because it can carry a signature or a token, and no header is ever logged.
func (c *Client) trace(method string, u *url.URL, status int, err error, took time.Duration) {
	if c.o.Logger == nil {
		return
	}
	clean := *u
	clean.RawQuery, clean.Fragment = "", ""
	args := []any{"repo", c.Repo, "upstream", c.Upstream.Name, "method", method, "url", clean.Redacted(), "duration", took}
	if err != nil {
		args = append(args, "err", err)
	} else {
		args = append(args, "status", status)
	}
	c.o.Logger.Debug("upstream request", args...)
}

// codeClass is the code_class label of spec §11.4.
func codeClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status == http.StatusNotModified:
		return "304"
	case status == http.StatusNotFound || status == http.StatusGone:
		return "404"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500:
		return "5xx"
	}
	return "error"
}

// count records one request for the metrics and the tallies, and remembers
// and announces err, the failure of the request, or nil. It says nothing to
// the breaker: that report is made once per request, by do for a 5xx or a
// transport error and by the watched body for every other answer.
func (c *Client) count(class string, failed bool, err error) {
	if c.o.Metrics != nil {
		c.o.Metrics.Requests.Inc(c.Repo, c.Upstream.Name, class)
	}
	if c.o.Tallies != nil {
		delta := metrics.Counts{UpstreamRequests: 1}
		if failed {
			delta.UpstreamErrors = 1
		}
		c.o.Tallies.Add(c.Repo, delta)
	}
	if err != nil {
		c.failed(err)
	}
}

// failed remembers the last failure of the upstream for the dashboard and
// announces it, at most once a minute per upstream.
func (c *Client) failed(err error) {
	now := c.now()
	c.errMu.Lock()
	c.lastErr, c.lastErrAt = err.Error(), now
	say := c.lastEvent.IsZero() || now.Sub(c.lastEvent) >= failureEventEvery
	if say {
		c.lastEvent = now
	}
	c.errMu.Unlock()
	if say && c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: "warn", Repo: c.Repo, Upstream: c.Upstream.Name, Message: err.Error()})
	}
}

// watch wraps a body: its bytes are counted, it fails when no byte arrives
// for the idle timeout (spec §7.1), and it carries the one report this
// request owes the breaker (spec §7.2, "every request that was allowed must
// end with one Report"). reported says that the report was already made, at
// header time, because the answer was a 5xx: such a body stays silent.
//
// Whichever comes first ends the request for the breaker: the first read
// error is a Failure — Abandoned when it is the caller's cancellation — the
// end of the body is a Success, and so is a Close before the end, because an
// upstream does nothing wrong when the caller stops reading. Nothing is
// reported twice.
//
// The caller must close the body, always, and the sooner the better: until it
// does, the request has not ended. After an outage that no longer holds the
// upstream back: the probe's headers close the breaker (Breaker.Probed), so
// the other requests go through while its body is still in flight, and the
// report that body owes only decides what comes next — a failure reopens the
// breaker, the end of the body clears the failure count.
func (c *Client) watch(caller context.Context, body io.ReadCloser, cancel context.CancelFunc, reported bool) io.ReadCloser {
	b := &watchedBody{rc: body, c: c, caller: caller, cancel: cancel, reported: reported}
	// The watchdog times the upstream, never the consumer: it is armed just
	// before a read blocks and stopped as soon as the read returns. It is
	// created with a delay no read will ever reach, and stopped at once.
	b.timer = time.AfterFunc(time.Hour, func() {
		b.timedOut.Store(true)
		cancel()
	})
	b.timer.Stop()
	return b
}

// watchedBody is safe for the Close from another goroutine that
// http.Response.Body promises, which is how a download is aborted: mu guards
// the counters and the report, and is never held across the blocking read.
type watchedBody struct {
	rc       io.ReadCloser
	c        *Client
	caller   context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	timedOut atomic.Bool

	mu       sync.Mutex
	pending  int64 // bytes read but not counted yet
	reported bool  // the breaker has had this request's one report
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.c.idle)
	n, err := b.rc.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && b.timedOut.Load() {
		err = fmt.Errorf("upstream %s/%s: no byte for %s: %w", b.c.Repo, b.c.Upstream.Name, b.c.idle, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > 0 {
		b.pending += int64(n)
		if b.pending >= countBytes {
			b.flush()
		}
	}
	switch {
	case err == nil:
	case err == io.EOF:
		b.flush()
		b.report(Success, nil)
	default:
		b.flush()
		// A body that breaks is a failure of the upstream, unless it is the
		// caller who cancelled: he says nothing about it.
		if b.timedOut.Load() || !errors.Is(b.caller.Err(), context.Canceled) {
			b.report(Failure, err)
		} else {
			b.report(Abandoned, nil)
		}
	}
	return n, err
}

// report gives the breaker the single report this request owes it, and counts
// the failure it ended in, if any. It does nothing once the report was made.
// b.mu is held.
func (b *watchedBody) report(o Outcome, err error) {
	if b.reported {
		return
	}
	b.reported = true
	if o == Failure {
		if b.c.o.Tallies != nil {
			b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{UpstreamErrors: 1})
		}
		if err != nil {
			b.c.failed(err)
		}
	}
	b.c.breaker.Report(o)
}

// flush moves the bytes read since the last flush to the counters: once per
// megabyte and at the end of the body, not on every read. b.mu is held.
func (b *watchedBody) flush() {
	if b.pending == 0 {
		return
	}
	if b.c.o.Metrics != nil {
		b.c.o.Metrics.Bytes.Add(uint64(b.pending), b.c.Repo, b.c.Upstream.Name)
	}
	if b.c.o.Tallies != nil {
		b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{BytesFetched: b.pending})
	}
	b.pending = 0
}

// Close ends the request. A body closed before its end is a Success for the
// breaker: the upstream did nothing wrong. rc.Close runs outside mu, because
// it is what unblocks a Read that is waiting in another goroutine.
func (b *watchedBody) Close() error {
	b.timer.Stop()
	b.mu.Lock()
	b.flush()
	b.report(Success, nil)
	b.mu.Unlock()
	err := b.rc.Close()
	b.cancel()
	return err
}
```

Replace `internal/upstream/page.go`:

```go
package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// MaxPage is the largest page body that is read into memory (spec §6.6).
const MaxPage = 64 << 20

// ErrPageTooLarge is returned for a page body over MaxPage.
var ErrPageTooLarge = errors.New("upstream: the page is larger than 64 MiB")

// maxPage is MaxPage; tests lower it.
var maxPage = MaxPage

// DrainLimit is how much of a body that the caller does not read is read
// anyway before it is closed, so that the connection is reused instead of
// being dropped: the error pages of a repository manager are a few KiB.
const DrainLimit = 64 << 10

// Drain reads and discards up to DrainLimit bytes of a body the caller is
// done with. The caller still closes the body.
func Drain(body io.Reader) { io.CopyN(io.Discard, body, DrainLimit) }

// retryDelays are the waits before the second and third attempts of a page
// request (spec §7.1).
var retryDelays = []time.Duration{200 * time.Millisecond, time.Second}

// PageResponse is the answer to a page request. Body is set for a 200 only.
type PageResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Page sends a GET for a small document and reads its body. It is retried
// twice on transport errors and on 502, 503 and 504. The body can come
// compressed on the wire; it is returned decoded. An HTTP answer, whatever
// its status, is not an error; a transport failure or an open breaker is.
func (c *Client) Page(ctx context.Context, rawurl string, header http.Header) (*PageResponse, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		page, retry, err := c.pageOnce(ctx, rawurl, header)
		if !retry {
			return page, err
		}
		lastErr = err
		if attempt == len(retryDelays) || ctx.Err() != nil {
			break
		}
		if err := c.sleep(ctx, retryDelays[attempt]); err != nil {
			break
		}
	}
	if page, ok := lastErr.(*statusError); ok {
		return page.page, nil
	}
	return nil, lastErr
}

// statusError carries a 502, 503 or 504 through the retry loop.
type statusError struct{ page *PageResponse }

func (e *statusError) Error() string { return fmt.Sprintf("status %d", e.page.Status) }

func (c *Client) pageOnce(ctx context.Context, rawurl string, header http.Header) (page *PageResponse, retry bool, err error) {
	resp, err := c.do(ctx, http.MethodGet, rawurl, header, false, nil)
	if err != nil {
		// An open breaker and a caller who gave up are final.
		return nil, !errors.Is(err, ErrBreakerOpen) && ctx.Err() == nil, err
	}
	defer func() {
		// What is left of a body that is not read to the end keeps the
		// connection from being reused: a bounded drain gets it back.
		Drain(resp.Body)
		resp.Body.Close()
	}()
	page = &PageResponse{Status: resp.StatusCode, Header: resp.Header}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, true, &statusError{page}
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxPage)+1))
		if err != nil {
			return nil, ctx.Err() == nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		}
		if len(body) > maxPage {
			return nil, false, ErrPageTooLarge
		}
		page.Body = body
	}
	return page, false, nil
}
```

Replace `internal/upstream/registry.go`:

```go
package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// What the OCI distribution API adds to the client of step 1 (OCI spec §7):
// Bearer tokens from a realm, the redirect policy of blob downloads, and
// Docker Hub's rate-limit headers.

const (
	// tokenMargin is how long before the end of its life a token stops being
	// used, so that a request never leaves with a token that expires on the
	// way (OCI spec §7.1).
	tokenMargin = 30 * time.Second
	// tokenLife is the life of a token whose answer gives none. The brief of
	// Plan E sets it; a registry that meant less answers 401 to the token,
	// which is then forgotten and replaced (Client.do).
	tokenLife = 300 * time.Second
	// tokenTimeout bounds one token request. It belongs to every request that
	// waits for the token, so it does not hang on the context of the first.
	tokenTimeout = 30 * time.Second
	// maxTokenBody is the largest token answer that is read: a JWT is a few
	// KiB, and a realm is a host the upstream names, not one the operator did.
	maxTokenBody = 1 << 20
	// maxTokens bounds the cache: one scope per image name, and a mirror
	// asked for many images keeps only the tokens that are still good.
	maxTokens = 4096
	// budgetEventEvery bounds how often a low pull budget is announced
	// (OCI spec §7.3).
	budgetEventEvery = time.Hour
)

// challenge is the Bearer challenge of a 401 (RFC 6750 §3, OCI spec §7.1).
type challenge struct {
	realm, service, scope string
}

// parseChallenge returns the first Bearer challenge of the WWW-Authenticate
// headers. A challenge without a realm is none: there is nowhere to ask.
func parseChallenge(h http.Header) (challenge, bool) {
	for _, v := range h.Values("WWW-Authenticate") {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			continue
		}
		params := authParams(rest)
		if params["realm"] == "" {
			continue
		}
		return challenge{realm: params["realm"], service: params["service"], scope: params["scope"]}, true
	}
	return challenge{}, false
}

// authParams reads the comma-separated name=value pairs of a challenge. A
// value is a token or a quoted string, in which a backslash escapes the next
// character and a comma is part of the value: scopes carry commas
// ("repository:a:pull,push"). Names are compared without case.
func authParams(s string) map[string]string {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t,")
		name, rest, ok := strings.Cut(s, "=")
		if !ok {
			return out
		}
		name = strings.ToLower(strings.TrimSpace(name))
		rest = strings.TrimLeft(rest, " \t")
		var value strings.Builder
		if strings.HasPrefix(rest, `"`) {
			i := 1
			for ; i < len(rest) && rest[i] != '"'; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				value.WriteByte(rest[i])
			}
			s = rest[min(i+1, len(rest)):]
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			value.WriteString(strings.TrimSpace(rest[:end]))
			s = rest[end:]
		}
		out[name] = value.String()
	}
}

// scopeOf returns the pull scope of the repository a registry URL is about:
// "/v2/<name>/<manifests|blobs|tags|referrers>/<reference>", after whatever
// path the upstream's URL carries. It is how a held token is found before a
// request is sent; a URL that is not of that shape has no scope, and gets its
// token from the challenge, if one comes. The name is everything between
// "/v2/" and the last two segments, because a name can itself hold a
// segment called "manifests".
func scopeOf(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(u.Path, "/v2/")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 {
		return ""
	}
	switch parts[len(parts)-2] {
	case "manifests", "blobs", "tags", "referrers":
	default:
		return ""
	}
	return "repository:" + strings.Join(parts[:len(parts)-2], "/") + ":pull"
}

// tokens is the token cache of one upstream: per scope, until the token is
// tokenMargin from its end, with one request to the realm per scope at a time.
type tokens struct {
	mu    sync.Mutex
	held  map[string]heldToken
	calls map[string]*tokenCall
}

type heldToken struct {
	value string
	until time.Time
}

// tokenCall is a token request in progress, which every request of the same
// scope waits for.
type tokenCall struct {
	done  chan struct{}
	value string
	err   error
}

func newTokens() tokens {
	return tokens{held: map[string]heldToken{}, calls: map[string]*tokenCall{}}
}

// get returns the token held for scope, or "".
func (t *tokens) get(scope string, now time.Time) string {
	if scope == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if h, ok := t.held[scope]; ok && now.Before(h.until) {
		return h.value
	}
	return ""
}

// forget drops the token of scope if it is still the one given.
func (t *tokens) forget(scope, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h, ok := t.held[scope]; ok && h.value == value {
		delete(t.held, scope)
	}
}

// put keeps a token. A full cache first sheds what has expired, then, if
// that is not enough, everything: a token that is dropped only costs one
// challenge.
func (t *tokens) put(scope, value string, until, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.held) >= maxTokens {
		for k, h := range t.held {
			if !now.Before(h.until) {
				delete(t.held, k)
			}
		}
		if len(t.held) >= maxTokens {
			clear(t.held)
		}
	}
	t.held[scope] = heldToken{value: value, until: until}
}

// token returns a token for the challenge: the one held for its scope, or a
// new one from the realm. Concurrent requests of one scope share one request
// to the realm, which runs on its own deadline: a caller who leaves does not
// fail the others.
//
// The realm's request starts from an empty context, not from the caller's
// without its cancellation: nothing the caller's context carries belongs to
// it. The mark of a blob fetch in particular would apply the blob's redirect
// rule to the token request (review 1, F11), which OCI spec §7.2 keeps under
// step 1's rule, and would make that rule depend on which request of the
// scope happened to lead the flight.
func (c *Client) token(ctx context.Context, ch challenge) (string, error) {
	now := c.now()
	if v := c.tokens.get(ch.scope, now); v != "" {
		return v, nil
	}
	t := &c.tokens
	t.mu.Lock()
	call := t.calls[ch.scope]
	leader := call == nil
	if leader {
		call = &tokenCall{done: make(chan struct{})}
		t.calls[ch.scope] = call
	}
	t.mu.Unlock()
	if leader {
		tctx, cancel := context.WithTimeout(context.Background(), tokenTimeout)
		value, life, err := c.fetchToken(tctx, ch)
		cancel()
		if err == nil && life > tokenMargin {
			t.put(ch.scope, value, now.Add(life-tokenMargin), now)
		}
		t.mu.Lock()
		delete(t.calls, ch.scope)
		t.mu.Unlock()
		call.value, call.err = value, err
		close(call.done)
	}
	select {
	case <-call.done:
		return call.value, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// realmRefusedError is a token realm refusing the scope of a challenge: the
// registry's way of saying that it has no such image for this client. ghcr.io
// answers 403 from its realm for an unknown or private repository, and that
// refusal appears nowhere else. do turns it into the registry's own
// challenge, which the tag lookup reads as "not found" (OCI spec §7.1, §15).
// Its message names the realm's host and its status, never the token or the
// query of the token request.
type realmRefusedError struct{ err error }

func (e *realmRefusedError) Error() string { return e.err.Error() }

// refusedAnswer is what a request is answered when the realm refused the
// scope of its challenge: the registry's challenge itself, its 401 status
// and its headers (WWW-Authenticate among them), with no body. The body of
// the challenge was drained for the retry that did not happen, so its
// length and its encoding no longer describe anything and are dropped: a
// pass-through relays those headers to a client.
func refusedAnswer(challenged *http.Response) *http.Response {
	h := challenged.Header.Clone()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	return &http.Response{
		Status: challenged.Status, StatusCode: challenged.StatusCode,
		Proto: challenged.Proto, ProtoMajor: challenged.ProtoMajor, ProtoMinor: challenged.ProtoMinor,
		Header: h, Body: http.NoBody, ContentLength: 0, Request: challenged.Request,
	}
}

// refusedScope reports whether a realm's answer refuses the scope rather
// than failing (OCI spec §7.1): a 403 always, a 401 only when no credentials
// went with the request. A 401 to credentials is the realm refusing them
// (Docker Hub's realm answers 401 to a wrong password): a misconfiguration
// that must show as the upstream failure it is, never as every image of the
// upstream being gone, as for the Basic registry of step 1.
func refusedScope(status int, sentCredentials bool) bool {
	return status == http.StatusForbidden || (status == http.StatusUnauthorized && !sentCredentials)
}

// fetchToken asks the realm for a token (the token protocol of the Docker
// registry, which every public registry follows). The realm's host is
// neither the upstream's nor a file host, and it is allowed all the same:
// the upstream named it. The upstream's basic credentials go with the
// request, which is how an account raises Docker Hub's pull limit; an https
// upstream never sends them to a plain http realm. Neither the credentials,
// nor the token, nor the query of the request (the scope names an image)
// reach an error, a log line or an event. A realm that refuses the scope
// (refusedScope) is a *realmRefusedError, which is not a failure of the
// upstream; any other answer than a 200 is one.
func (c *Client) fetchToken(ctx context.Context, ch challenge) (string, time.Duration, error) {
	u, err := url.Parse(ch.realm)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// Nothing was sent: the failure is remembered and announced like any
		// other, but it is not a request.
		err := fmt.Errorf("upstream %s/%s: the token realm of the challenge is not an http URL", c.Repo, c.Upstream.Name)
		c.failed(err)
		return "", 0, err
	}
	if c.base.Scheme == "https" && u.Scheme != "https" {
		err := fmt.Errorf("upstream %s/%s: refused the token realm %s over plain http", c.Repo, c.Upstream.Name, u.Host)
		c.failed(err)
		return "", 0, err
	}
	q := u.Query()
	if ch.service != "" {
		q.Set("service", ch.service)
	}
	for _, s := range strings.Fields(ch.scope) {
		q.Add("scope", s)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, fmt.Errorf("upstream %s/%s: token request: %w", c.Repo, c.Upstream.Name, err)
	}
	req.Header.Set("User-Agent", "kissmirror/"+buildinfo.Version)
	sentCredentials := false
	if a := c.Upstream.Auth; a != nil && a.Password() != "" {
		req.SetBasicAuth(a.Username, a.Password())
		sentCredentials = true
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	took := time.Since(start)
	c.observe(took)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		err = fmt.Errorf("upstream %s/%s: token request: %w", c.Repo, c.Upstream.Name, err)
		c.trace(http.MethodGet, u, 0, err, took)
		c.count("error", true, err)
		return "", 0, err
	}
	defer resp.Body.Close()
	c.trace(http.MethodGet, u, resp.StatusCode, nil, took)
	if resp.StatusCode != http.StatusOK {
		Drain(resp.Body)
		err := fmt.Errorf("upstream %s/%s: the token realm %s answered %d", c.Repo, c.Upstream.Name, u.Host, resp.StatusCode)
		if refusedScope(resp.StatusCode, sentCredentials) {
			// An answer about the image, not a failure of the upstream:
			// counted as a request, neither remembered nor announced.
			c.count(codeClass(resp.StatusCode), false, nil)
			return "", 0, &realmRefusedError{err: err}
		}
		c.count(codeClass(resp.StatusCode), true, err)
		return "", 0, err
	}
	var doc struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBody))
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	value := doc.Token
	if value == "" {
		value = doc.AccessToken
	}
	if err != nil || value == "" {
		// The body is not quoted: it is the token, when it is anything.
		err := fmt.Errorf("upstream %s/%s: the token realm %s gave no token", c.Repo, c.Upstream.Name, u.Host)
		c.count("2xx", true, err)
		return "", 0, err
	}
	c.count("2xx", false, nil)
	life := tokenLife
	if doc.ExpiresIn > 0 {
		life = time.Duration(doc.ExpiresIn) * time.Second
	}
	return value, life, nil
}

// blobFetchKey marks the context of a FetchBlob request, which is what
// checkRedirect reads to apply the blob rule.
type blobFetchKey struct{}

func isBlobFetch(ctx context.Context) bool { return ctx.Value(blobFetchKey{}) != nil }

// FetchBlob is Fetch for a registry blob: a GET or a HEAD whose redirects are
// followed to any https host with the Authorization header dropped (OCI spec
// §7.2); a redirect to http is refused.
//
// Registries send blob downloads to a CDN on a host that changes without
// notice, so no list of hosts can be kept; the bytes are verified against
// their digest by the caller, which is what makes the host irrelevant. What
// is kept from step 1 is the downgrade rule: an https upstream is never led
// to plain http, where the signed URL and the bytes would travel in clear.
// An upstream configured over plain http is not downgraded by a plain http
// redirect, and follows it. A HEAD takes the same path as the GET it stands
// for (review 1, F10): the registry redirects it the same way, and the
// signed URL of the redirect is just as much a secret.
func (c *Client) FetchBlob(ctx context.Context, method, rawurl string, header http.Header) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("upstream %s/%s: %s is not a method an upstream is asked", c.Repo, c.Upstream.Name, method)
	}
	return c.do(context.WithValue(ctx, blobFetchKey{}, true), method, rawurl, header, true, nil)
}

// blobRedirect is checkRedirect for a blob. The Authorization header never
// follows a redirect, whatever its host: the target is a storage back end
// that the URL's signature authorises, and a token or a password is nothing
// it needs.
func (c *Client) blobRedirect(req *http.Request) error {
	if c.base.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refused a blob redirect from https to plain http")
	}
	req.Header.Del("Authorization")
	return nil
}

// RateLimit is the last ratelimit-limit/-remaining pair seen (Docker Hub), 0
// when unseen.
func (c *Client) RateLimit() (limit, remaining int64, at time.Time) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	return c.rateLimit, c.rateRemaining, c.rateAt
}

// noteRateLimit records Docker Hub's pull budget from an answer that carries
// it, and announces a budget under a tenth of the limit at most once an hour
// (OCI spec §7.3). An answer without the two headers leaves the last pair: a
// blob answer never carries them, and it must not make the budget look
// unknown.
func (c *Client) noteRateLimit(h http.Header) {
	limit, ok := rateValue(h.Get("RateLimit-Limit"))
	if !ok {
		return
	}
	remaining, ok := rateValue(h.Get("RateLimit-Remaining"))
	if !ok {
		return
	}
	now := c.now()
	c.rateMu.Lock()
	c.rateLimit, c.rateRemaining, c.rateAt = limit, remaining, now
	low := limit > 0 && remaining*10 < limit
	say := low && (c.budgetEvent.IsZero() || now.Sub(c.budgetEvent) >= budgetEventEvery)
	if say {
		c.budgetEvent = now
	}
	c.rateMu.Unlock()
	if c.o.Metrics != nil {
		c.o.Metrics.RateLimit.Set(float64(limit), c.Repo, c.Upstream.Name)
		c.o.Metrics.RateRemaining.Set(float64(remaining), c.Repo, c.Upstream.Name)
	}
	if say && c.o.Events != nil {
		c.o.Events.Add(metrics.Event{
			Level: "warn", Repo: c.Repo, Upstream: c.Upstream.Name,
			Message: fmt.Sprintf("upstream %s: docker hub pull budget low (%d/%d)", c.Upstream.Name, remaining, limit),
		})
	}
}

// rateValue reads the count of a rate-limit header, "100;w=21600": the
// number before the first ";". Anything else is not a count.
func rateValue(v string) (int64, bool) {
	n, _, _ := strings.Cut(v, ";")
	i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
	if err != nil || i < 0 {
		return 0, false
	}
	return i, true
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/upstream/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upstream internal/upstream/client.go internal/upstream/page.go internal/upstream/registry.go
git commit -m "feat(upstream): a bounded POST to one upstream through the same fence, breaker, counters and credentials as Fetch, with the body resent after a Bearer challenge and no redirect followed"
```

---

### Task 2: The engine: the hash the format names, the pass-through, `Meta.Verified`

Two generic additions of npm spec §4.4, §4.5 and §6, and the one field they leave in the sidecar. `Resolve` now returns the hash the index names as `<algo>:<hex>` with `sha256`, `sha512` or `sha1` (`parseHash` accepts exactly 64, 128 or 40 hex digits, case folded, or the empty string; anything else is a 502 before the upstream is asked, "the index gives a hash for this file that cannot be checked"); the fill always computes the store's sha256 and computes the named algorithm alongside it, a mismatch fails the fill with the same event, metric and discard as before (`cache: hash mismatch on <key>: got <hex>, the index says <algo>:<hex>`), and `Meta.Verified` records the algorithm checked, empty for a linked blob, a page or the manifest a tag lookup commits. `ServeBlob` and `ServeManifest` pass `sha256:<hex>`; pypi's `sha256Of` returns the prefixed form, and that is the whole caller change. `Forward` relays one request to one upstream and back, never stored: the body read up to `MaxBody` (413 beyond, 400 unreadable), the request's method (GET or POST, 405 otherwise with `Allow: GET, POST`), `Content-Type` and `Accept` only, the answer's status, `Content-Type`, `Content-Encoding` and body up to 64 MiB (502 beyond), every upstream status relayed and counted `Passthrough`, only a transport error, an open breaker or a broken body a 502.

**Files:**
- Replace: `internal/store/meta.go`
- Create: `internal/cache/hash.go`
- Replace: `internal/cache/engine.go`
- Replace: `internal/cache/file.go`
- Replace: `internal/cache/fill.go`
- Replace: `internal/cache/blob.go`
- Replace: `internal/cache/manifest.go`
- Create: `internal/cache/forward.go`
- Replace: `internal/format/pypi/files.go`
- Test: `internal/cache/hash_test.go`
- Test: `internal/cache/forward_test.go`
- Test: `internal/cache/file_test.go`
- Test: `internal/cache/harness_test.go`
- Test: `internal/cache/oci_test.go`

**Interfaces:**
- Consumes: Task 1's `Post`; Plan B's engine (`fill`, `serveFile`, `streamFill`, `passthrough`), `store.Meta`.
- Produces: `FileRequest.Resolve func(ctx context.Context) (url, hash string, err error)` with the `<algo>:<hex>` form; `cache.ForwardRequest{Repo, Upstream, URL string, MaxBody int64}`; `func (e *Engine) Forward(w http.ResponseWriter, r *http.Request, q ForwardRequest) Outcome`; `store.Meta.Verified string` (`json:"verified,omitempty"`); the package variable `maxForwardAnswer` (64 MiB) tests lower.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/hash_test.go`:

```go
package cache

import (
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

func sum512(body string) string {
	s := sha512.Sum512([]byte(body))
	return hex.EncodeToString(s[:])
}

func sum1(body string) string {
	s := sha1.Sum([]byte(body))
	return hex.EncodeToString(s[:])
}

// hashedPath is the /file/ route of file_test.go with Resolve giving hash as
// it is written.
func hashedPath(name, hash string) string {
	return "/file/up/" + name + "?hash=" + url.QueryEscape(hash)
}

func TestParseHash(t *testing.T) {
	h256, h512, h1 := sum("x"), sum512("x"), sum1("x")
	for _, tc := range []struct {
		in   string
		want expected
	}{
		{"", expected{}},
		{"sha256:" + h256, expected{algo: "sha256", hex: h256}},
		{"sha512:" + h512, expected{algo: "sha512", hex: h512}},
		{"sha1:" + h1, expected{algo: "sha1", hex: h1}},
		// Upper-case digits are the same hash: a pypi page may write them so,
		// and step 1 compared without case.
		{"sha256:" + strings.ToUpper(h256), expected{algo: "sha256", hex: h256}},
	} {
		got, err := parseHash(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseHash(%q) = %+v, %v", tc.in, got, err)
		}
	}
	for _, bad := range []string{
		h256,                    // no algorithm
		"md5:" + h256[:32],      // an algorithm the fill does not check
		"SHA256:" + h256,        // algorithms are lower case, as the formats write them
		"sha256:" + h256[:63],   // too short
		"sha512:" + h256,        // a sha256 under the name of a sha512
		"sha1:" + h1 + "0",      // too long
		"sha1:" + h1[:39] + "g", // not hexadecimal
		"sha512-" + h512,        // an SRI string is the format's to convert
		"sha256:",
		":",
	} {
		if got, err := parseHash(bad); err == nil || !strings.HasPrefix(err.Error(), "cache: ") {
			t.Errorf("parseHash(%q) = %+v, %v: want an error", bad, got, err)
		}
	}
	if s := (expected{algo: "sha512", hex: h512}).String(); s != "sha512:"+h512 {
		t.Errorf("String() = %q", s)
	}
}

// A file whose index gives a sha512 or a sha1 is verified with it, and stored
// with the store's own sha256 as its content digest and the algorithm that was
// checked in Verified (npm spec §4.4). A file the index gives no hash for is
// stored with Verified empty.
func TestAFillVerifiesTheHashItIsGiven(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("tarball bytes ", 800)
	for _, tc := range []struct{ name, hash, verified string }{
		{"a-512.tgz", "sha512:" + sum512(body), "sha512"},
		{"a-1.tgz", "sha1:" + sum1(body), "sha1"},
		{"a-256.tgz", "sha256:" + sum(body), "sha256"},
		{"a-none.tgz", "", ""},
	} {
		g.ups["up"].serve("/files/"+tc.name, body)
		id := rawID("up", "files/pkg/"+tc.name)
		resp, got := g.prime(hashedPath(tc.name, tc.hash), id)
		if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
			t.Fatalf("%s: %d, %s, %d bytes", tc.name, resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
		}
		m, err := g.st.Stat(ctx, id)
		if err != nil || m.SHA256 != sum(body) || m.Verified != tc.verified {
			t.Fatalf("%s: sidecar %+v, %v", tc.name, m, err)
		}
		resp, got = g.mustGet(hashedPath(tc.name, tc.hash))
		if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("ETag") != `"`+sum(body)+`"` {
			t.Errorf("%s: hit %s, ETag %s", tc.name, resp.Header.Get(CacheHeader), resp.Header.Get("ETag"))
		}
	}
	if ev := g.events.Recent(); len(ev) != 0 {
		t.Errorf("events: %+v", ev)
	}
}

// A sha512 or a sha1 that does not match fails the fill exactly as a sha256
// does: nothing is stored, the event and the metric say why, and the client
// is never handed a body that looks right (TestHashMismatchIsNeverCached).
func TestAFillRefusesAMismatchOfEveryAlgorithm(t *testing.T) {
	sent, promised := "not what the index promised", "what the index promised"
	for i, hash := range []string{"sha512:" + sum512(promised), "sha1:" + sum1(promised)} {
		g := newRig(t, upstreamSpec{name: "up"})
		g.ups["up"].serve("/files/evil.tgz", sent)
		resp, body, err := g.getOnce(hashedPath("evil.tgz", hash))
		switch {
		case err != nil:
		case resp.StatusCode == http.StatusBadGateway && body != sent:
		default:
			t.Fatalf("%s: status %d, body %q", hash, resp.StatusCode, body)
		}
		eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
		if g.held(rawID("up", "files/pkg/evil.tgz")) {
			t.Fatalf("%s: a download with the wrong hash must never enter the cache", hash)
		}
		eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
		ev := g.events.Recent()
		if len(ev) != 1 || ev[0].Level != "warn" || ev[0].Message != "hash mismatch on files/pkg/evil.tgz, discarded" {
			t.Errorf("%d: events %+v", i, ev)
		}
		var text strings.Builder
		g.reg.WriteText(&text)
		if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
			t.Errorf("%d: metrics:\n%s", i, text.String())
		}
	}
}

// The error of a mismatch names the key, the digest the bytes have in the
// index's algorithm and the hash the index gave, so that the log line says
// which of the two to believe.
func TestAMismatchNamesBothHashes(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/evil.tgz", "sent")
	want, err := parseHash("sha512:" + sum512("promised"))
	if err != nil {
		t.Fatal(err)
	}
	id := rawID("up", "files/pkg/evil.tgz")
	f, err := g.eng.startFill(id, source{
		client: g.eng.client("tools", g.upstream("up")), url: g.upstream("up").URL + "files/evil.tgz", want: want,
		meta: store.Meta{Kind: store.KindFile, Name: "pkg"},
	})
	if err != nil || f == nil {
		t.Fatalf("startFill: %v, %v", f, err)
	}
	defer f.release()
	got := f.waitDone(ctx)
	wantMsg := "cache: hash mismatch on files/pkg/evil.tgz: got " + sum512("sent") + ", the index says sha512:" + sum512("promised")
	if got == nil || got.Error() != wantMsg {
		t.Errorf("error %v\nwant  %s", got, wantMsg)
	}
}

// A hash the fill cannot check is an error of the resolve, answered 502 with
// a message before the upstream is asked: a check that is silently skipped
// would store bytes nobody verified under a sidecar that says they were.
func TestAHashThatCannotBeCheckedIsA502(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/odd.tgz", "bytes")
	for _, hash := range []string{"md5:" + sum("x")[:32], "sha512:" + sum("x"), "sha1:xyz"} {
		resp, body := g.mustGet(hashedPath("odd.tgz", hash))
		if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" ||
			!strings.Contains(body, "hash") {
			t.Errorf("%s: %d %s %q", hash, resp.StatusCode, resp.Header.Get(CacheHeader), body)
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if g.held(rawID("up", "files/pkg/odd.tgz")) {
		t.Error("nothing may be stored")
	}
	if c := g.counts(3); c.Errors != 3 {
		t.Errorf("tallies %+v", c)
	}
}
```

Create `internal/cache/forward_test.go`:

```go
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
```

Replace `internal/cache/file_test.go`:

```go
package cache

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var wheelID = store.ID{Repo: "tools", Upstream: "up", Key: "files/pkg/pkg-1.0.whl"}

// /file/<upstream>/<name>?sha256=<hex> is an immutable file of the package
// "pkg", and ?hash=<algo>:<hex> hands Resolve's hash over as it is written
// (npm spec §4.4). resolves counts the calls to Resolve, which a hit must
// never make.
var resolves atomic.Int32

func init() {
	testRoutes["/file/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		hash := r.URL.Query().Get("hash")
		if hex := r.URL.Query().Get("sha256"); hex != "" {
			hash = "sha256:" + hex
		}
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) {
				resolves.Add(1)
				return up.URL + "files/" + name, hash, nil
			},
		})
	}
}

func TestFileMissThenHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("wheel bytes ", 1000)
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	path := "/file/up/pkg-1.0.whl?sha256=" + strings.ToUpper(sum(body)) // the hash is compared without case
	before := resolves.Load()

	resp, got := g.prime(path, wheelID)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("first: %d, %q, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if resp.Header.Get("Cache-Control") != immutableCache || resp.ContentLength != int64(len(body)) {
		t.Errorf("miss headers: %v", resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Accept-Encoding") != "identity" {
		t.Error("a fill must ask for the bytes as they are stored upstream")
	}

	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("ETag") != `"`+sum(body)+`"` ||
		resp.Header.Get("Cache-Control") != immutableCache || resp.Header.Get("Content-Type") != "application/x-test" {
		t.Fatalf("second: %v", resp.Header)
	}
	if n := g.ups["up"].hitsOf("/files/pkg-1.0.whl"); n != 1 {
		t.Fatalf("the upstream was asked %d times", n)
	}
	if n := resolves.Load() - before; n != 1 {
		t.Errorf("the file was resolved %d times: a hit must never read a page", n)
	}

	m, err := g.st.Stat(ctx, wheelID)
	if err != nil || m.Kind != store.KindFile || m.Name != "pkg" || m.SHA256 != sum(body) || !strings.HasSuffix(m.URL, "/files/pkg-1.0.whl") {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("tools", "up", wheelID.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("index row %+v, %v", row, ok)
	}
	want := metrics.Counts{
		ClientRequests: 2, Hits: 1, Misses: 1, UpstreamRequests: 1,
		BytesFromCache: int64(len(body)), BytesFromUpstream: int64(len(body)), BytesFetched: int64(len(body)),
	}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v\nwant    %+v", got, want)
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 1 || stamps[0].Hits != 2 {
		t.Errorf("every served object records an access stamp, the miss included: %+v", stamps)
	}

	// A conditional request for a held object costs no bytes.
	resp, got = g.mustGet(path, "If-None-Match", `"`+sum(body)+`"`)
	if resp.StatusCode != http.StatusNotModified || got != "" {
		t.Errorf("conditional: %d, %d bytes", resp.StatusCode, len(got))
	}
}

// Fifty requesters for one uncached file: one download, and every one of
// them receives bytes before the download is over.
func TestFiftyRequestersOneDownload(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	half := strings.Repeat("x", 64<<10)
	release := make(chan struct{})
	g.ups["up"].handle("/files/big.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, half)
	})

	const clients = 50
	var gotFirstHalf, done sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < clients; i++ {
		gotFirstHalf.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			resp, err := http.Get(g.front.URL + "/file/up/big.whl")
			if err != nil {
				failures.Add(1)
				gotFirstHalf.Done()
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, len(half))
			_, err = io.ReadFull(resp.Body, buf) // arrives while the upstream is still holding the rest
			gotFirstHalf.Done()
			rest, err2 := io.ReadAll(resp.Body)
			if err != nil || err2 != nil || string(buf)+string(rest) != half+half {
				failures.Add(1)
			}
		}()
	}
	gotFirstHalf.Wait()
	close(release)
	done.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	if n := g.ups["up"].hitsOf("/files/big.whl"); n != 1 {
		t.Fatalf("%d upstream downloads, want exactly one", n)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "files/pkg/big.whl")) })
	if c := g.counts(clients); c.Misses != clients || c.BytesFetched != int64(2*len(half)) {
		t.Errorf("tallies %+v", c)
	}
}

// A client that gives up never aborts the download: the next client finds
// the object in the store.
func TestAClientThatGivesUp(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first part, ")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "second part")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(resp.Body, make([]byte, 5))
	cancel() // the client goes away in the middle of the body
	resp.Body.Close()
	close(release)

	id := rawID("up", "files/pkg/slow.whl")
	eventually(t, "the download to finish without its client", func() bool { return g.held(id) })
	resp2, body := g.mustGet("/file/up/slow.whl")
	if body != "first part, second part" || resp2.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/slow.whl") != 1 {
		t.Fatalf("%q, %s, %d downloads", body, resp2.Header.Get(CacheHeader), g.ups["up"].hitsOf("/files/slow.whl"))
	}
}

// An upstream that breaks in the middle of a body, whether or not it
// declared a length: the client sees a broken transfer, nothing is cached,
// nothing is left in tmp/.
func TestUpstreamBreaksMidBody(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", "1000")
				}
				io.WriteString(w, "only the beginning")
				w.(http.Flusher).Flush()
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
			})
			// The client sees a broken transfer, or a clean 502 when the
			// download failed before the first byte was sent: never a short
			// body that looks complete.
			resp, body, err := g.getOnce("/file/up/cut.whl")
			if err == nil && resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status %d, body %q", resp.StatusCode, body)
			}
			if g.held(rawID("up", "files/pkg/cut.whl")) {
				t.Fatal("a broken download must not be cached")
			}
			eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
			g.settle() // so that the next request cannot join the fill that failed
			g.getOnce("/file/up/cut.whl")
			if n := g.ups["up"].hitsOf("/files/cut.whl"); n != 2 {
				t.Errorf("a failed download is not remembered: %d requests", n)
			}
		})
	}
}

func TestHashMismatchIsNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	sent := "not what the index promised"
	g.ups["up"].serve("/files/evil.whl", sent)
	resp, body, err := g.getOnce("/file/up/evil.whl?sha256=" + sum("what the index promised"))
	// Three answers are right, depending on how far the download had got when
	// this client reached it: a clean 502 if it had been sent nothing, a
	// broken transfer if it had, or the bytes the upstream sent, which do not
	// match the hash that was asked for. It is never handed a body that looks
	// right, and nothing is cached.
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusBadGateway && body != sent:
	case resp.StatusCode == http.StatusOK && body == sent:
	default:
		t.Fatalf("status %d, body %q, err %v", resp.StatusCode, body, err)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	if g.held(rawID("up", "files/pkg/evil.whl")) {
		t.Fatal("a download with the wrong hash must never enter the cache")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" || !strings.Contains(ev[0].Message, "hash mismatch") {
		t.Errorf("events: %+v", ev)
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// An upstream is read, never written: anything but a GET or a HEAD is
// refused before the store or the upstream is touched.
func TestFileRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	for _, method := range []string{http.MethodDelete, http.MethodPost, http.MethodPut} {
		resp, _, _ := g.do(method, "/file/up/pkg-1.0.whl")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
	// A refused method is a request with no result: the hit ratio is left
	// alone.
	c := g.counts(3)
	if c.ClientRequests != 3 || c.Hits+c.Misses+c.Stale+c.NotFound+c.Passthrough+c.Denied+c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
}

// The deny list and the pins are checked again by the engine: a hand-made
// URL must not get past what the format checked (spec §6.5, §8.4).
func TestFileChecksTheDenyListAndThePins(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/files/setup.exe", "binary")
	resp, _ := g.mustGet("/file/up/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("the file name is matched against the deny list: %d", resp.StatusCode)
	}
	g.repo.Deny = nil
	g.repo.Upstreams[0].Names = []string{"other-*"} // "pkg" is no longer this upstream's
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	resp, _ = g.mustGet("/file/up/pkg-1.0.whl")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an upstream that does not serve the package: %d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// /resolve/<how> is a file whose Resolve fails.
func init() {
	testRoutes["/resolve/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		err := errors.New("the page could not be parsed")
		switch rest {
		case "notfound":
			err = ErrNotFound
		case "denied":
			err = ErrDenied
		}
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", err },
		})
	}
}

func TestResolveFailures(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	for path, want := range map[string]int{"notfound": 404, "denied": 403, "broken": 502} {
		if resp, _ := g.mustGet("/resolve/" + path); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// A fill follows a redirect to the storage host the upstream names.
func TestAFillFollowsARedirectToAnotherHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the real bytes")
	}))
	defer storage.Close()
	g.ups["up"].handle("/files/moved.whl", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/signed/moved.whl", http.StatusFound)
	})
	id := rawID("up", "files/pkg/moved.whl")
	resp, body := g.prime("/file/up/moved.whl", id)
	if body != "the real bytes" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if resp, body := g.mustGet("/file/up/moved.whl"); body != "the real bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// A disk with no room left is a failure of this side, never of the upstream:
// the client is served by pass-through, and nothing is blamed on the
// upstream (spec §13.1).
func TestAFullDiskIsNotAnUpstreamFailure(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "0123456789"
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	g.eng.store = fullStore{g.eng.store}
	resp, got := g.mustGet("/file/up/pkg-1.0.whl?sha256=" + sum(body))
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, got, resp.Header.Get(CacheHeader))
	}
	if g.held(wheelID) {
		t.Error("nothing can be cached while the disk is full")
	}
	c := g.counts(1)
	if c.Errors != 0 || c.UpstreamErrors != 0 || g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Errorf("a local failure must not be blamed on the upstream: %+v", c)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a store that reports ENOSPC switches the engine to pass-through")
	}
}

// A client below HTTP/1.1 has neither a length nor chunking to tell a short
// body from a complete one: it waits for the whole object.
func TestHTTP10AndAnUnknownLength(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("b", 5000)) // no length: the flush makes it chunked
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, body, err := g.getHTTP10("/file/up/cut.whl")
	if err == nil && resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("an HTTP/1.0 client was handed %d with %d bytes and no way to know", resp.StatusCode, len(body))
	}
	g.ups["up"].handle("/files/ok.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "comp")
		w.(http.Flusher).Flush()
		io.WriteString(w, "lete")
	})
	resp, body, err = g.getHTTP10("/file/up/ok.whl")
	if err != nil || resp.StatusCode != 200 || body != "complete" {
		t.Fatalf("a complete object: %d %q %v", resp.StatusCode, body, err)
	}
}

// A client that leaves before it was sent anything is a request with no
// result: it must not count as a miss.
func TestAClientThatLeavesHasNoResult(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release, arrived := make(chan struct{}), make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		io.WriteString(w, "x")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	close(release)
	if c.ClientRequests != 1 || c.Misses != 0 || c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
	var b strings.Builder
	g.reg.WriteText(&b)
	if !strings.Contains(b.String(), `kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

func TestFileNotFoundUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	resp, _ := g.mustGet("/file/up/absent.whl")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	g.ups["up"].setDown(true)
	resp, _ = g.mustGet("/file/up/other.whl")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if c := g.counts(2); c.NotFound != 1 || c.Errors != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// A Range or a HEAD for an object that is not cached goes to the upstream
// unchanged and is not cached; on a cached object it is served locally.
func TestRangeAndHeadOnAMiss(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")

	resp, body := g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Fatalf("range on a miss: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Range") != "bytes=2-4" {
		t.Error("the Range header must reach the upstream unchanged")
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.Header.Get(CacheHeader) != "passthrough" || resp.ContentLength != 10 {
		t.Fatalf("HEAD on a miss: %d %v", resp.StatusCode, resp.Header)
	}
	if g.ups["up"].lastRequest().Method != http.MethodHead || g.held(wheelID) {
		t.Fatal("a HEAD must not start a download")
	}
	resp, _ = g.mustGet("/file/up/absent.whl", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("range on something the upstream lacks: %d", resp.StatusCode)
	}

	g.prime("/file/up/pkg-1.0.whl", wheelID) // now it is cached
	before := g.ups["up"].hitsOf("/files/pkg-1.0.whl")
	resp, body = g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=7-")
	if resp.StatusCode != http.StatusPartialContent || body != "789" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("range on a hit: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/pkg-1.0.whl") != before {
		t.Error("a cached object answers Range and HEAD locally")
	}
	c := g.counts(6)
	if c.Passthrough != 2 || c.BytesFromCache != 3 || c.BytesFromUpstream != 3+10 {
		t.Errorf("tallies %+v (a range counts the bytes that were sent, not the size of the file)", c)
	}
}

func TestLowDiskPassesThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	g.eng.SetLowDisk(true)
	resp, body := g.mustGet("/file/up/pkg-1.0.whl")
	if body != "0123456789" || resp.Header.Get(CacheHeader) != "passthrough" || g.held(wheelID) {
		t.Fatalf("%q %s held=%v", body, resp.Header.Get(CacheHeader), g.held(wheelID))
	}
	g.eng.SetLowDisk(false)
	if resp, _ := g.mustGet("/file/up/pkg-1.0.whl"); resp.Header.Get(CacheHeader) != "miss" {
		t.Error("caching resumes when the disk has room again")
	}
}

// At most max_downloads fills run per upstream; the others wait. The proof
// that they wait is that all four fills exist while only two of them have
// reached the upstream.
func TestMaxDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Upstreams[0].MaxDownloads = 2
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 2)
	var running, peak atomic.Int32
	release := make(chan struct{})
	names := []string{"a", "b", "c", "d"}
	for _, name := range names {
		g.ups["up"].handle("/files/"+name, func(w http.ResponseWriter, r *http.Request) {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-release
			running.Add(-1)
			io.WriteString(w, "x")
		})
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			g.get("/file/up/" + name)
		}(name)
	}
	eventually(t, "four downloads to be queued and two to run", func() bool {
		g.eng.mu.Lock()
		queued := len(g.eng.fills)
		g.eng.mu.Unlock()
		return queued == len(names) && running.Load() == 2
	})
	if n := g.ups["up"].totalHits(); n != 2 {
		t.Fatalf("%d downloads reached the upstream while the two slots were taken", n)
	}
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("%d downloads ran at once, want at most 2", peak.Load())
	}
}

func TestCloseCancelsDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/never.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "a start")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	errs := make(chan error, 1)
	go func() {
		_, _, err := g.get("/file/up/never.whl")
		errs <- err
	}()
	eventually(t, "the download to start", func() bool { return g.ups["up"].hitsOf("/files/never.whl") == 1 })
	closed := make(chan struct{})
	go func() { g.eng.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close must cancel the downloads in progress")
	}
	if err := <-errs; err == nil {
		t.Error("the reader of a cancelled download must see a broken transfer")
	}
	if !g.tmpIsEmpty() {
		t.Error("a download that Close cancelled leaves nothing in tmp/")
	}
	// Once the engine is closed no new fill starts: the request is refused,
	// it does not hang.
	resp, _ := g.mustGet("/file/up/never.whl")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("after Close: %d", resp.StatusCode)
	}
}

// The whole hit path keeps sendfile, from the entry point down.
func TestTheHitPathKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", strings.Repeat("x", 1<<16))
	g.prime("/file/up/pkg-1.0.whl", wheelID)

	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/file/up/pkg-1.0.whl", nil))
	src := spy.source
	if lr, ok := src.(*io.LimitedReader); ok {
		src = lr.R
	}
	if _, ok := src.(*os.File); !ok {
		t.Fatalf("the response writer was given a %T, not the file: sendfile is lost", spy.source)
	}
	if spy.Body.Len() != 1<<16 {
		t.Errorf("body of %d bytes", spy.Body.Len())
	}
}

// commitFails is a store whose commits fail for good: a quota, a permission,
// an I/O error under objects/ — anything that ENOSPC's pass-through does not
// heal.
type commitFails struct{ store.Store }

func (c commitFails) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return &os.PathError{Op: "rename", Path: "objects/x", Err: syscall.EDQUOT}
}

// A commit that fails must not break the readers: every byte reached the
// temporary file and was verified, and they read through a descriptor that
// follows it. Nothing is cached, so every request downloads again.
func TestACommitThatFailsStillServesTheReaders(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			var mu sync.Mutex
			var aborts int
			g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) {
				mu.Lock()
				if o.Aborted() {
					aborts++
				}
				mu.Unlock()
			}
			body := strings.Repeat("z", 9000)
			g.ups["up"].handle("/files/c.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", formatInt(int64(len(body))))
				}
				io.WriteString(w, body[:4000])
				w.(http.Flusher).Flush()
				io.WriteString(w, body[4000:])
			})
			g.eng.store = commitFails{g.eng.store}
			const requests = 3
			for i := 0; i < requests; i++ {
				resp, got, err := g.get("/file/up/c.whl?sha256=" + sum(body))
				if err != nil || resp.StatusCode != 200 || got != body {
					t.Fatalf("request %d: status %d, %d of %d bytes, err %v", i+1, resp.StatusCode, len(got), len(body), err)
				}
				g.settle()
			}
			if g.held(rawID("up", "files/pkg/c.whl")) {
				t.Error("a commit that failed must cache nothing")
			}
			if n := g.ups["up"].hitsOf("/files/c.whl"); n != requests {
				t.Errorf("%d downloads for %d requests", n, requests)
			}
			g.counts(requests)
			mu.Lock()
			defer mu.Unlock()
			if aborts != 0 {
				t.Errorf("%d transfers were aborted although every byte was there", aborts)
			}
		})
	}
}

// Every request reaches the hook, whatever became of it: a transfer that was
// aborted halfway, a method that was refused, a client that left. This is
// what Plan C's request log is built on.
func TestTheHookSeesEveryKindOfRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	var bytes []int64
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s repo=%s result=%q status=%d aborted=%v", r.Method, repo, o.Result, o.Status, o.Aborted()))
		bytes = append(bytes, o.Bytes)
		mu.Unlock()
	}
	// 1. a transfer the upstream cut after the client had part of it. The
	// upstream waits for the client to hold those bytes, so that this is the
	// aborted case and not a download that failed before anything was sent.
	const half = 5000
	cut := make(chan struct{})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(2*half))
		io.WriteString(w, strings.Repeat("b", half))
		w.(http.Flusher).Flush()
		<-cut
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, err := http.Get(g.front.URL + "/file/up/cut.whl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, half)); err != nil {
		t.Fatalf("the first half must reach the client: %v", err)
	}
	close(cut)
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the client must see a broken transfer")
	}
	resp.Body.Close()
	// 2. a method that is refused.
	g.do(http.MethodPost, "/file/up/cut.whl")
	// 3. a client that leaves before it was sent anything.
	release, arrived := make(chan struct{}), make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	g.counts(3)

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		`GET repo=tools result="miss" status=200 aborted=true`,
		`POST repo=tools result="" status=405 aborted=false`,
		`GET repo=tools result="" status=499 aborted=false`,
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("the hook saw\n%q\nwant\n%q", seen, want)
	}
	if len(bytes) == 3 && (bytes[0] != half || bytes[1] != 0 || bytes[2] != 0) {
		t.Errorf("body bytes %v: the aborted transfer sent what the client received, the others nothing", bytes)
	}
}

// The deny list of a repo covers the metadata of a file it names, even when
// the entry is written for the distribution itself.
func TestMetadataIsDeniedWithItsFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*.whl"}
	g.ups["up"].serve("/files/evil-1.0.whl.metadata", "the metadata")
	testRoutes["/meta/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		up := g.upstream("up")
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + rest, Kind: store.KindMetadata, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return up.URL + "files/" + rest, "", nil },
		})
	}
	resp, _ := g.mustGet("/meta/evil-1.0.whl.metadata")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// /resolve/late is a file whose Resolve waits for the client to leave.
func TestAClientThatLeavesDuringResolve(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	arrived := make(chan struct{})
	here := sync.OnceFunc(func() { close(arrived) }) // the route outlives the test
	testRoutes["/late/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/late.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(rctx context.Context) (string, string, error) {
				here()
				<-rctx.Done() // the page the format is reading never arrives
				return "", "", errors.New("the page could not be read")
			},
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/late/x", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	if c.ClientRequests != 1 || c.Errors != 0 {
		t.Errorf("a client that left while its file was being located is not an error: %+v", c)
	}
}

// A Resolve that gives up because the engine is closing is a 503, not a 502:
// it says "come back", not "the upstream is broken".
func TestResolveWhileClosingIsATemporaryRefusal(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	testRoutes["/closing/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", ErrClosed },
		})
	}
	if resp, _ := g.mustGet("/closing/x"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%d", resp.StatusCode)
	}
}

// blockingCommit holds every commit until it is released, so that a fill is
// still running long after its last byte reached the client.
type blockingCommit struct {
	store.Store
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingCommit) Commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.Store.Commit(ctx, id, tmp, m)
}

// A miss whose upstream declared a length is finished, for the client, the
// moment every declared byte has been written: the hash check and the commit
// are the fill's business, not this client's. Waiting for them would hold a
// client that has the whole file — and a one-shot client that closes as soon
// as Content-Length bytes arrive would then cancel its context while the
// reader waited, so that a transfer delivered whole was recorded as aborted
// and the connection dropped for nothing.
func TestAMissDeliveredWholeIsNotAborted(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	blocker := &blockingCommit{Store: g.eng.store, entered: make(chan struct{}), release: make(chan struct{})}
	g.eng.store = blocker
	release := sync.OnceFunc(func() { close(blocker.release) })
	defer release()

	body := strings.Repeat("whole ", 4096)
	g.ups["up"].handle("/files/whole.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, body)
	})

	type record struct {
		out   Outcome
		bytes int64
	}
	seen := make(chan record, 4)
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) {
		seen <- record{out: o, bytes: o.Bytes}
	}

	// A client that reads exactly Content-Length bytes and closes, as curl
	// and any one-shot downloader do.
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /file/up/whole.whl HTTP/1.1\r\nHost: %s\r\n\r\n", u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("the client got %d of %d bytes: %v", len(got), len(body), err)
	}
	resp.Body.Close()
	conn.Close()

	// The response was complete before the fill was: this is the point. The
	// commit is still blocked here, and the request is already answered and
	// recorded.
	<-blocker.entered
	var rec record
	select {
	case rec = <-seen:
	case <-time.After(5 * time.Second):
		t.Fatal("the request was not recorded while the commit was still running")
	}
	if rec.out.Aborted() {
		t.Error("a transfer that delivered every declared byte was recorded as aborted")
	}
	if rec.out.Status != http.StatusOK || rec.out.Result != Miss {
		t.Errorf("recorded %+v", rec.out)
	}
	if rec.bytes != int64(len(body)) {
		t.Errorf("recorded %d bytes of %d", rec.bytes, len(body))
	}

	release()
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "files/pkg/whole.whl")) })
	g.settle()
}

// An upstream that declares no length gives the reader no way to know the
// body is complete: it still waits for the fill, as before.
func TestAMissWithoutALengthStillWaitsForTheFill(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("chunked ", 2048)
	g.ups["up"].handle("/files/chunked.whl", func(w http.ResponseWriter, r *http.Request) {
		// No Content-Length: net/http chunks it.
		io.WriteString(w, body[:100])
		w.(http.Flusher).Flush()
		io.WriteString(w, body[100:])
	})
	resp, got, err := g.get("/file/up/chunked.whl")
	if err != nil || resp.StatusCode != http.StatusOK || got != body {
		t.Fatalf("status %v, %d of %d bytes, err %v", resp, len(got), len(body), err)
	}
	if resp.Header.Get("Content-Length") != "" {
		t.Errorf("a body of unknown length must not declare one: %v", resp.Header)
	}
	g.settle()
	if !g.held(rawID("up", "files/pkg/chunked.whl")) {
		t.Error("the download was not committed")
	}
}
```

Replace `internal/cache/harness_test.go`:

```go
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

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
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
		return len(g.eng.fills) == 0 && len(g.eng.flights) == 0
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
```

Replace `internal/cache/oci_test.go`:

```go
package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The front routes of the OCI tests, shaped like what the oci format asks of
// the engine (OCI spec §4.3):
//
//	/blob/<repo>/<upstream>/<hex>?name=     ServeBlob
//	/manifest/<repo>/<upstream>/<hex>?name=&platform=   ServeManifest, the client's Accept
//	/tag/<repo>/<tag>?name=                 ResolveTag, then ServeManifest
//
// name defaults to library/app.
func init() {
	testRoutes["/blob/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, upName, hex := split3(rest)
		up, name := g.upstream(upName), imageName(r)
		g.eng.ServeBlob(w, r, BlobRequest{
			Repo: g.repoNamed(repo), Upstream: up, Name: name, Hex: hex,
			URL: up.URL + "v2/" + name + "/blobs/sha256:" + hex,
		})
	}
	testRoutes["/manifest/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, upName, hex := split3(rest)
		up, name := g.upstream(upName), imageName(r)
		g.eng.ServeManifest(w, r, ManifestRequest{
			Repo: g.repoNamed(repo), Upstream: up, Name: name, Hex: hex,
			Platform: r.URL.Query().Get("platform"), Accept: r.Header.Get("Accept"),
			URL: up.URL + "v2/" + name + "/manifests/sha256:" + hex,
		})
	}
	testRoutes["/tag/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, tag, _ := strings.Cut(rest, "/")
		name := imageName(r)
		started := time.Now()
		info, err := g.eng.ResolveTag(r.Context(), tagRequest(g.repoNamed(repo), name, tag))
		if err != nil {
			var out Outcome
			switch {
			case errors.Is(err, ErrNotFound):
				out = Fail(w, http.StatusNotFound, NotFound, "", "manifest unknown")
			case errors.Is(err, ErrDenied):
				out = Fail(w, http.StatusForbidden, Refused, "", "denied")
			default:
				out = Fail(w, http.StatusBadGateway, Failed, "", "the upstream failed")
			}
			g.eng.Record(r, repo, out, time.Millisecond)
			return
		}
		g.eng.ServeManifest(w, r, ManifestRequest{
			Repo: g.repoNamed(repo), Upstream: info.Upstream, Name: name, Hex: info.Hex,
			Accept: r.Header.Get("Accept"),
			URL:    info.Upstream.URL + "v2/" + name + "/manifests/sha256:" + info.Hex,
			Result: info.Result, Started: started,
		})
	}
}

func split3(s string) (a, b, c string) {
	a, rest, _ := strings.Cut(s, "/")
	b, c, _ = strings.Cut(rest, "/")
	return a, b, c
}

func imageName(r *http.Request) string {
	if n := r.URL.Query().Get("name"); n != "" {
		return n
	}
	return "library/app"
}

func tagRequest(repo *config.Repo, name, tag string) TagRequest {
	return TagRequest{Repo: repo, Name: name, Tag: tag, URL: func(up *config.Upstream) string {
		return up.URL + "v2/" + name + "/manifests/" + tag
	}}
}

func (g *rig) repoNamed(name string) *config.Repo {
	for _, repo := range g.repos {
		if repo.Name == name {
			return repo
		}
	}
	g.t.Fatalf("no repo %q", name)
	return nil
}

// countsOf is counts for another repo than "tools".
func (g *rig) countsOf(repo string, n int64) metrics.Counts {
	g.t.Helper()
	eventually(g.t, "the requests to be counted", func() bool { return g.tallies.Snapshot()[repo].ClientRequests >= n })
	return g.tallies.Snapshot()[repo]
}

func blobPath(name, hex string) string     { return "/v2/" + name + "/blobs/sha256:" + hex }
func manifestPath(name, ref string) string { return "/v2/" + name + "/manifests/" + ref }

func blobID(repo, up, hex string) store.ID {
	return store.ID{Repo: repo, Upstream: up, Key: "blobs/sha256/" + hex}
}

func manifestID(repo, up, name, hex string) store.ID {
	return store.ID{Repo: repo, Upstream: up, Key: "manifests/" + name + "/-/sha256/" + hex}
}

// serveBlob answers GET, HEAD and Range for a blob of the image, as a
// registry does, and returns its hex digest.
func (u *fakeUpstream) serveBlob(name, body string) string {
	hex := sum(body)
	u.handle(blobPath(name, hex), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
	return hex
}

// serveManifest answers a manifest reference, a tag or "sha256:<hex>", with
// body, its media type ("" sends no Content-Type at all) and its digest.
func (u *fakeUpstream) serveManifest(name, ref, mediaType, body string) {
	u.handle(manifestPath(name, ref), func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // no sniffing: the media type is the test's
		if mediaType != "" {
			w.Header().Set("Content-Type", mediaType)
		}
		w.Header().Set("Docker-Content-Digest", "sha256:"+sum(body))
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

// requestsOf counts the requests of one method the upstream received for a
// path.
func (u *fakeUpstream) requestsOf(method, path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, r := range u.seen {
		if r.Method == method && r.URL.Path == path {
			n++
		}
	}
	return n
}

const (
	ociIndex    = "application/vnd.oci.image.index.v1+json"
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
)

// A blob is filled once, verified, stored with kind blob, and served with the
// headers a registry client checks: Docker-Content-Digest, the digest as
// ETag, immutable caching; Range and HEAD are answered from the store.
func TestBlobMissThenHit(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := strings.Repeat("layer bytes ", 5000)
	hex := g.ups["hub"].serveBlob("library/nginx", body)
	path := "/blob/docker/hub/" + hex + "?name=library/nginx"
	id := blobID("docker", "hub", hex)

	check := func(what string, resp *http.Response, cache string) {
		t.Helper()
		h := resp.Header
		if h.Get(CacheHeader) != cache || h.Get("Docker-Content-Digest") != "sha256:"+hex ||
			h.Get("ETag") != `"sha256:`+hex+`"` || h.Get("Cache-Control") != immutableCache ||
			h.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s: headers %v", what, h)
		}
	}
	resp, got := g.prime(path, id)
	if resp.StatusCode != 200 || got != body || resp.ContentLength != int64(len(body)) {
		t.Fatalf("miss: %d, %d bytes", resp.StatusCode, len(got))
	}
	check("miss", resp, "miss")
	if g.ups["hub"].lastRequest().Header.Get("Accept-Encoding") != "identity" {
		t.Error("a blob is fetched as it is stored upstream")
	}

	resp, got = g.mustGet(path)
	if got != body {
		t.Fatalf("hit: %d bytes", len(got))
	}
	check("hit", resp, "hit")
	resp, got = g.mustGet(path, "Range", "bytes=0-4")
	if resp.StatusCode != http.StatusPartialContent || got != "layer" {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
	resp, got, err := g.do(http.MethodHead, path)
	if err != nil || resp.StatusCode != 200 || got != "" || resp.ContentLength != int64(len(body)) {
		t.Fatalf("head: %v %v %q", resp, err, got)
	}
	check("head", resp, "hit")
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}

	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Kind != store.KindBlob || m.Name != "library/nginx" || m.SHA256 != hex || m.Size != int64(len(body)) ||
		m.Verified != "sha256" || !strings.HasSuffix(m.URL, blobPath("library/nginx", hex)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("docker", "hub", id.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("index row %+v %v", row, ok)
	}
	if c := g.countsOf("docker", 4); c.Hits != 3 || c.Misses != 1 || c.BytesFetched != int64(len(body)) {
		t.Errorf("tallies %+v", c)
	}
}

// A blob whose bytes do not match its digest is never handed to a client
// whole, even when the upstream declared its length: the last byte is held
// back until the digest is checked (OCI spec §6.1). Nothing is stored.
func TestABlobThatDoesNotMatchItsDigestIsNeverServedWhole(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	want := sum(strings.Repeat("the real layer ", 1000))
	sent := strings.Repeat("a tampered one ", 1000)
	g.ups["hub"].handle(blobPath("library/app", want), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(sent))))
		io.WriteString(w, sent)
	})
	resp, body, err := g.getOnce("/blob/docker/hub/" + want)
	switch {
	case err != nil: // a broken transfer: the client had all but the last byte
	case resp.StatusCode == http.StatusBadGateway && body != sent:
	default:
		t.Fatalf("status %d, %d bytes, err %v", resp.StatusCode, len(body), err)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(blobID("docker", "hub", want)) {
		t.Fatal("a blob with the wrong digest must never enter the cache")
	}
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
	if g.eng.m.hashMismatch.Value("docker", "hub") != 1 {
		t.Error("the mismatch is counted")
	}
}

// linkingStore gives the store of these tests the LinkBlob of the blobs tree
// (OCI spec §6.1), as far as the engine can tell: when another reference of
// the configuration holds the blob, the reference asked for is described
// with its bytes. It records every Meta it was handed, before it fills in
// the size.
type linkingStore struct {
	store.Store
	repos []*config.Repo
	mu    sync.Mutex
	calls []store.Meta
	err   error // returned instead, when set
}

func (s *linkingStore) LinkBlob(ctx context.Context, id store.ID, m *store.Meta) error {
	s.mu.Lock()
	s.calls = append(s.calls, *m)
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, repo := range s.repos {
		for _, up := range repo.Upstreams {
			other := store.ID{Repo: repo.Name, Upstream: up.Name, Key: id.Key}
			if other == id {
				continue
			}
			obj, om, err := s.Store.Open(ctx, other)
			if err != nil {
				continue
			}
			tmp, err := s.Store.TempFile()
			if err != nil {
				obj.Close()
				return err
			}
			_, err = io.Copy(tmp, obj)
			obj.Close()
			if err != nil || om.Kind != store.KindBlob || om.SHA256 != m.SHA256 {
				store.Discard(tmp)
				continue
			}
			if m.Size == 0 {
				m.Size = om.Size // "size 0: the store takes it from another reference"
			}
			return s.Store.Commit(ctx, id, tmp, m)
		}
	}
	return store.ErrNotFound
}

func (s *linkingStore) linkCalls() []store.Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.Meta(nil), s.calls...)
}

// A blob the store holds under another repo is linked, not downloaded (OCI
// spec §6.1): the registry of the asking repo is never asked, and a breaker
// open on it changes nothing. The reference is indexed like a commit, and
// served as a hit, a HEAD included.
func TestABlobHeldThroughAnotherRepoIsLinked(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "ghcr", ups: []upstreamSpec{{name: "gh"}}},
		repoSpec{name: "quay", ups: []upstreamSpec{{name: "qy"}}},
	)
	linker := &linkingStore{Store: g.eng.store, repos: g.repos}
	g.eng.store = linker
	body := strings.Repeat("shared base layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/debian", body)
	g.prime("/blob/docker/hub/"+hex+"?name=library/debian", blobID("docker", "hub", hex))
	g.ups["gh"].setDown(true)
	for i := 0; i < 5; i++ {
		if resp, _ := g.mustGet("/manifest/ghcr/gh/" + sum(formatInt(int64(i)))); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("a manifest from a registry that is down: %d", resp.StatusCode)
		}
	}
	if !g.eng.client("ghcr", g.upstream("gh")).BreakerOpen() {
		t.Fatal("five failures open the breaker")
	}
	ghBefore := g.ups["gh"].totalHits()

	resp, got := g.mustGet("/blob/ghcr/gh/" + hex + "?name=owner/app")
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Fatalf("%d bytes, headers %v", len(got), resp.Header)
	}
	calls := linker.linkCalls()
	if len(calls) != 2 { // the prime's miss asked first, and found nothing
		t.Fatalf("%d LinkBlob calls", len(calls))
	}
	want := store.Meta{
		Kind: store.KindBlob, Name: "owner/app", URL: g.upstream("gh").URL + "v2/owner/app/blobs/sha256:" + hex,
		SHA256: hex, ContentType: octetStream, FetchedAt: g.clock.now(), CheckedAt: g.clock.now(),
	}
	if calls[1] != want {
		t.Errorf("LinkBlob got %+v\nwant          %+v", calls[1], want)
	}
	ghID := blobID("ghcr", "gh", hex)
	m, err := g.st.Stat(ctx, ghID)
	if err != nil || m.Kind != store.KindBlob || m.Name != "owner/app" || m.SHA256 != hex || m.Size != int64(len(body)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("ghcr", "gh", ghID.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("the reference is indexed: %+v %v", row, ok)
	}
	resp, got = g.mustGet("/blob/ghcr/gh/" + hex + "?name=owner/app")
	if got != body || resp.Header.Get(CacheHeader) != "hit" || len(linker.linkCalls()) != 2 {
		t.Errorf("the reference serves by itself: %s", resp.Header.Get(CacheHeader))
	}

	resp, _, err = g.do(http.MethodHead, "/blob/quay/qy/"+hex)
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("head through a third repo: %v %v", resp, err)
	}
	if !g.held(blobID("quay", "qy", hex)) {
		t.Error("a HEAD links the reference too: it costs a sidecar, not a download")
	}
	if n := g.ups["gh"].totalHits() - ghBefore + g.ups["qy"].totalHits(); n != 0 {
		t.Errorf("%d requests reached registries that were not needed", n)
	}
	if c := g.countsOf("ghcr", 7); c.Hits != 2 || c.Misses != 0 || c.BytesFromCache != int64(2*len(body)) {
		t.Errorf("tallies %+v", c)
	}
}

// A store that cannot link for a reason other than "no such blob" is logged
// and the blob is downloaded, as if nothing were held.
func TestALinkThatFailsFallsBackToADownload(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	g.eng.store = &linkingStore{Store: g.eng.store, repos: g.repos, err: errors.New("store: link: disk on fire")}
	hex := g.ups["hub"].serveBlob("library/app", "layer")
	resp, got := g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	if got != "layer" || resp.Header.Get(CacheHeader) != "miss" {
		t.Errorf("%q %s", got, resp.Header.Get(CacheHeader))
	}
}

// Fifty concurrent requests for one uncached blob through two repos: one
// download per registry at most, every client served whole, one reference
// per repo.
func TestConcurrentBlobRequestsThroughTwoRepos(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "mirror", ups: []upstreamSpec{{name: "other"}}},
	)
	body := strings.Repeat("x", 256<<10)
	hex := sum(body)
	release := make(chan struct{})
	for _, up := range []string{"hub", "other"} {
		g.ups[up].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", formatInt(int64(len(body))))
			io.WriteString(w, body[:1024])
			w.(http.Flusher).Flush()
			<-release
			io.WriteString(w, body[1024:])
		})
	}
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < 50; i++ {
		repo, up := "docker", "hub"
		if i%2 == 1 {
			repo, up = "mirror", "other"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(g.front.URL + "/blob/" + repo + "/" + up + "/" + hex)
			if err != nil {
				failures.Add(1)
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil || string(b) != body {
				failures.Add(1)
			}
		}()
	}
	eventually(t, "both downloads to start", func() bool {
		return g.ups["hub"].totalHits() == 1 && g.ups["other"].totalHits() == 1
	})
	close(release)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	if a, b := g.ups["hub"].totalHits(), g.ups["other"].totalHits(); a != 1 || b != 1 {
		t.Errorf("downloads: %d and %d, want one per registry", a, b)
	}
	g.settle()
	if !g.held(blobID("docker", "hub", hex)) || !g.held(blobID("mirror", "other", hex)) {
		t.Error("each repo holds its reference")
	}
}

// Blob downloads follow a redirect to any https host (OCI spec §7.2), and
// never one from https to plain http: that fill fails and nothing is stored.
// A Range on a blob that is not held is passed through with the same rule.
func TestBlobRedirects(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub", tls: true}}})
	body := strings.Repeat("from the cdn ", 2000)
	hex := sum(body)
	var cdnHits atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "no credentials here", http.StatusBadRequest)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	defer cdn.Close()
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		io.WriteString(w, body)
	}))
	defer plain.Close()
	target := plain.URL
	var mu sync.Mutex
	g.ups["hub"].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		to := target
		mu.Unlock()
		http.Redirect(w, r, to+"/signed?sig=abc", http.StatusTemporaryRedirect)
	})

	resp, _, err := g.getOnce("/blob/docker/hub/" + hex)
	if err != nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a downgrade to plain http: %v %v", resp, err)
	}
	if plainHits.Load() != 0 {
		t.Error("the plain http host was asked")
	}
	g.settle()
	if g.held(blobID("docker", "hub", hex)) {
		t.Fatal("nothing may be stored")
	}

	mu.Lock()
	target = cdn.URL
	mu.Unlock()
	resp, got, err := g.get("/blob/docker/hub/"+hex, "Range", "bytes=5-7")
	if err != nil || resp.StatusCode != http.StatusPartialContent || got != "the" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("range on a miss: %v %q %v", resp, got, err)
	}
	resp, got = g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	if got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("a redirect to another https host: %s, %d bytes", resp.Header.Get(CacheHeader), len(got))
	}
	if cdnHits.Load() != 2 {
		t.Errorf("%d requests reached the CDN", cdnHits.Load())
	}
}

// A HEAD of a blob that is not held is passed to the upstream, with the
// registry's digest header relayed, and stores nothing.
func TestAHeadOfABlobNotHeldIsPassedThrough(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	hex := g.ups["hub"].serveBlob("library/app", "config blob")
	resp, _, err := g.do(http.MethodHead, "/blob/docker/hub/"+hex)
	if err != nil || resp.StatusCode != 200 || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex || resp.ContentLength != int64(len("config blob")) {
		t.Fatalf("%v %v", resp, err)
	}
	g.settle()
	if g.held(blobID("docker", "hub", hex)) {
		t.Error("a HEAD stores nothing")
	}
}

// A HEAD of a blob that is not held is relayed through FetchBlob (review 1,
// F10): the registry redirects it like the GET, and a redirect from https to
// plain http is refused for it too. Nothing reaches the plain http host, and
// the client gets a 502.
func TestAHeadOfABlobNotHeldFollowsTheBlobRedirectRule(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub", tls: true}}})
	hex := sum("config blob")
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		w.Header().Set("Content-Length", "11")
	}))
	defer plain.Close()
	g.ups["hub"].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/signed?sig=abc", http.StatusTemporaryRedirect)
	})
	resp, _, err := g.do(http.MethodHead, "/blob/docker/hub/"+hex)
	if err != nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a HEAD redirected to plain http: %v %v, want a 502", resp, err)
	}
	if plainHits.Load() != 0 {
		t.Error("the plain http host was asked")
	}
}

// The deny list and the pins apply to blobs and manifests by the image name,
// and a digest that is not 64 hexadecimal digits never reaches the store.
func TestBlobAndManifestChecks(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "private", names: []string{"myco/*"}}, {name: "hub"}}})
	g.repo.Deny = []string{"evil/*"}
	hex := sum("anything")
	for path, want := range map[string]int{
		"/blob/docker/hub/" + hex + "?name=evil/app":                 http.StatusForbidden,
		"/blob/docker/hub/" + hex + "?name=myco/app":                 http.StatusForbidden, // pinned to private
		"/blob/docker/private/" + hex + "?name=library/nginx":        http.StatusForbidden, // private serves myco/* only
		"/manifest/docker/hub/" + hex + "?name=evil/app":             http.StatusForbidden,
		"/manifest/docker/hub/" + hex + "?name=myco/app":             http.StatusForbidden,
		"/blob/docker/hub/" + strings.ToUpper(hex):                   http.StatusBadRequest,
		"/blob/docker/hub/" + hex[:10]:                               http.StatusBadRequest,
		"/manifest/docker/hub/../../etc?name=library/app":            http.StatusBadRequest,
		"/manifest/docker/hub/" + hex + "0?name=library/nginx&x=1":   http.StatusBadRequest,
		"/blob/docker/private/" + hex[:63] + "g?name=myco/something": http.StatusBadRequest,
	} {
		resp, _ := g.mustGet(path)
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
	if n := g.ups["hub"].totalHits() + g.ups["private"].totalHits(); n != 0 {
		t.Errorf("%d requests reached an upstream", n)
	}
	if c := g.countsOf("docker", 10); c.Denied != 5 {
		t.Errorf("tallies %+v", c)
	}
}

// A manifest by digest forwards the client's Accept (OCI spec §6.3), keeps
// the upstream's Content-Type, which is part of what the client needs back,
// and records the platform it was asked for (OCI spec §8).
func TestManifestByDigest(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[]}`
	hex := sum(body)
	g.ups["hub"].serveManifest("library/nginx", "sha256:"+hex, ociManifest, body)
	path := "/manifest/docker/hub/" + hex + "?name=library/nginx&platform=linux/arm64"
	id := manifestID("docker", "hub", "library/nginx", hex)

	resp, got := g.mustGet(path, "Accept", ociManifest)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" ||
		resp.Header.Get("Content-Type") != ociManifest || resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Fatalf("miss: %d %v", resp.StatusCode, resp.Header)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != ociManifest {
		t.Errorf("the client's Accept is forwarded, got %q", a)
	}
	eventually(t, "the commit", func() bool { return g.held(id) })
	g.settle()
	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Content-Type") != ociManifest ||
		resp.Header.Get("ETag") != `"sha256:`+hex+`"` || resp.Header.Get("Cache-Control") != immutableCache ||
		resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Errorf("hit: %v", resp.Header)
	}
	resp, _, err := g.do(http.MethodHead, path)
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || resp.Header.Get("Content-Type") != ociManifest {
		t.Errorf("head: %v %v", resp, err)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Kind != store.KindManifest || m.Platform != "linux/arm64" || m.Name != "library/nginx" || m.ContentType != ociManifest {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("%d upstream requests", n)
	}

	// No Accept from the client: the complete list, so that the upstream's
	// negotiation cannot fail. No Content-Type from the upstream: the OCI
	// manifest type.
	other := `{"schemaVersion":2,"config":{}}`
	g.ups["hub"].serveManifest("library/nginx", "sha256:"+sum(other), "", other)
	resp, got = g.mustGet("/manifest/docker/hub/" + sum(other) + "?name=library/nginx")
	if got != other || resp.Header.Get("Content-Type") != ociManifest {
		t.Errorf("default type: %v", resp.Header)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != AcceptManifests {
		t.Errorf("Accept %q, want the complete list", a)
	}
	oid := manifestID("docker", "hub", "library/nginx", sum(other))
	eventually(t, "the commit", func() bool { return g.held(oid) })
	if m, _ := g.st.Stat(ctx, oid); m.ContentType != ociManifest || m.Platform != "" {
		t.Errorf("sidecar %+v", m)
	}

	// A platform that is not lower-case os/arch[/variant] is not recorded:
	// the store would refuse the sidecar.
	for i, platform := range []string{"Linux/AMD64", "linux", "linux/arm/v7/x", "linux//arm64"} {
		body := `{"schemaVersion":2,"n":` + formatInt(int64(i)) + `}`
		g.ups["hub"].serveManifest("library/nginx", "sha256:"+sum(body), ociManifest, body)
		g.mustGet("/manifest/docker/hub/" + sum(body) + "?name=library/nginx&platform=" + url.QueryEscape(platform))
		id := manifestID("docker", "hub", "library/nginx", sum(body))
		eventually(t, "the commit", func() bool { return g.held(id) })
		if m, _ := g.st.Stat(ctx, id); m.Platform != "" {
			t.Errorf("platform %q stored as %q", platform, m.Platform)
		}
	}
	if !validPlatform("linux/arm/v7") || !validPlatform("windows/amd64") {
		t.Error("os/arch and os/arch/variant are platforms")
	}
}

// A manifest that does not match its digest is not stored, and neither is it
// served whole.
func TestAManifestThatDoesNotMatchItsDigestIsRefused(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	want := sum(`{"the":"real one"}`)
	g.ups["hub"].serveManifest("library/app", "sha256:"+want, ociManifest, `{"a":"forged one"}`)
	resp, body, err := g.getOnce("/manifest/docker/hub/" + want)
	if err == nil && !(resp.StatusCode == http.StatusBadGateway && !strings.Contains(body, "forged")) {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(manifestID("docker", "hub", "library/app", want)) {
		t.Fatal("a manifest with the wrong digest must never enter the cache")
	}
}

// A manifest the upstream does not have is remembered for not_found_ttl
// (OCI spec §5.2): the second request is answered without asking.
func TestAManifestNotFoundIsRemembered(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	hex := sum("absent")
	path := "/manifest/docker/hub/" + hex
	for i := 0; i < 2; i++ {
		resp, _ := g.mustGet(path)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
			t.Fatalf("request %d: %d %v", i, resp.StatusCode, resp.Header)
		}
		g.settle()
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("%d upstream requests, want 1", n)
	}
	g.advance(11 * time.Minute)
	g.mustGet(path)
	if n := g.ups["hub"].totalHits(); n != 2 {
		t.Errorf("after not_found_ttl the upstream is asked again: %d requests", n)
	}
}

// A manifest asked for with the client's own Accept can be missing only for
// that Accept: a registry answers 404 for a digest whose media type the
// client did not list. Such a 404 is not remembered (review 1, F7), since it
// would answer every other client for not_found_ttl; the one asked with the
// complete list is, and it answers the narrow requests too.
func TestAManifestNotFoundForTheClientsAcceptIsNotRemembered(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	path := "/manifest/docker/hub/" + sum("absent")
	for i := 0; i < 2; i++ {
		resp, _ := g.mustGet(path, "Accept", ociManifest)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
		g.settle()
	}
	if n := g.ups["hub"].totalHits(); n != 2 {
		t.Fatalf("%d upstream requests, want one per narrow request", n)
	}
	g.mustGet(path)
	g.settle()
	resp, _ := g.mustGet(path, "Accept", ociManifest)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if n := g.ups["hub"].totalHits(); n != 3 {
		t.Errorf("%d upstream requests, want the complete list's 404 remembered", n)
	}
}

// recorder captures what the engine records, as a request log would.
type recorder struct {
	mu   sync.Mutex
	outs []Outcome
	took []time.Duration
}

func (g *rig) record() *recorder {
	rec := &recorder{}
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, took time.Duration) {
		rec.mu.Lock()
		rec.outs = append(rec.outs, o)
		rec.took = append(rec.took, took)
		rec.mu.Unlock()
	}
	return rec
}

func (rec *recorder) last(t *testing.T) (Outcome, time.Duration) {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.outs) == 0 {
		t.Fatal("nothing was recorded")
	}
	return rec.outs[len(rec.outs)-1], rec.took[len(rec.took)-1]
}

// A tag request is recorded with the tag's result, not the manifest's
// (review 1, F4): the first request fills the tag, which is a miss, even
// though the manifest it then serves was stored by that fill; the second
// finds the tag fresh, a hit. The tallies agree with the log.
func TestATagRequestIsRecordedWithTheTagsResult(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	rec := g.record()
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	for i, want := range []Result{Miss, Hit} {
		resp, _ := g.mustGet("/tag/docker/latest?name=library/nginx")
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
		eventually(t, "the request to be recorded", func() bool {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			return len(rec.outs) == i+1
		})
		if o, _ := rec.last(t); o.Result != want {
			t.Errorf("request %d recorded %q, want %q", i, o.Result, want)
		}
		g.settle()
	}
	if c := g.countsOf("docker", 2); c.Misses != 1 || c.Hits != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// ManifestRequest.Result and Started replace the result and the start of the
// request that Record sees when the manifest was served; a manifest that
// could not be served keeps its own result, since a 502 is not a hit; and
// without a Result nothing changes.
func TestManifestRequestResultAndStarted(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	rec := g.record()
	body := `{"schemaVersion":2}`
	hex := sum(body)
	g.ups["hub"].serveManifest("library/app", "sha256:"+hex, ociManifest, body)
	up := g.upstream("hub")
	serve := func(hex string, res Result, started time.Time) (Outcome, time.Duration) {
		t.Helper()
		w := httptest.NewRecorder()
		g.eng.ServeManifest(w, httptest.NewRequest(http.MethodGet, "/", nil), ManifestRequest{
			Repo: g.repo, Upstream: up, Name: "library/app", Hex: hex,
			URL:    up.URL + "v2/library/app/manifests/sha256:" + hex,
			Result: res, Started: started,
		})
		g.settle()
		return rec.last(t)
	}
	early := time.Now().Add(-time.Minute)
	if o, took := serve(hex, Stale, early); o.Result != Stale || o.Status != 200 || took < time.Minute {
		t.Errorf("a miss served under a stale tag: %q %d after %v, want stale after a minute", o.Result, o.Status, took)
	}
	if o, took := serve(hex, "", early); o.Result != Hit || took >= time.Minute {
		t.Errorf("no Result: %q after %v, want the manifest's hit and its own duration", o.Result, took)
	}
	g.ups["hub"].handle(manifestPath("library/app", "sha256:"+sum("gone")), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	if o, took := serve(sum("gone"), Hit, early); o.Result != Failed || o.Status != http.StatusBadGateway || took < time.Minute {
		t.Errorf("a manifest that failed: %q %d after %v, want error after a minute", o.Result, o.Status, took)
	}
}

// Names that are prefixes of other names keep their keys apart (review 1,
// F6): the tag v1 of org/app and the image org/app/v1, the manifest of
// org/app and the image org/app/sha256/<its hex>, would otherwise each need
// one path as a file and as a directory.
func TestKeysKeepLongerNamesApart(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("org/app", "v1", ociIndex, nginxIndex)
	h1 := sum(nginxIndex)
	other := strings.Replace(nginxIndex, `[]`, `[{"n":1}]`, 1)
	h2 := sum(other)
	for _, name := range []string{"org/app/v1", "org/app/sha256/" + h1} {
		g.ups["hub"].serveManifest(name, "x", ociIndex, other)
	}
	for _, ref := range [][2]string{{"org/app", "v1"}, {"org/app/v1", "x"}, {"org/app/sha256/" + h1, "x"}} {
		if _, err := g.resolveTag("docker", ref[0], ref[1]); err != nil {
			t.Fatalf("%s:%s: %v", ref[0], ref[1], err)
		}
	}
	for _, id := range []store.ID{
		tagID("docker", "hub", "org/app", "v1"),
		tagID("docker", "hub", "org/app/v1", "x"),
		tagID("docker", "hub", "org/app/sha256/"+h1, "x"),
		manifestID("docker", "hub", "org/app", h1),
		manifestID("docker", "hub", "org/app/v1", h2),
		manifestID("docker", "hub", "org/app/sha256/"+h1, h2),
	} {
		if !g.held(id) {
			t.Errorf("%s is not held", id)
		}
	}
	if tid := tagID("docker", "hub", "org/app", "v1"); tid.Key != "tags/org/app/-/v1" {
		t.Errorf("the tag key is %q", tid.Key)
	}
}

// The dashboard reads Docker Hub's pull budget from the engine's status.
func TestStatusCarriesTheRateLimit(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := `{"schemaVersion":2}`
	g.ups["hub"].handle(manifestPath("library/app", "sha256:"+sum(body)), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("RateLimit-Limit", "100;w=21600")
		w.Header().Set("RateLimit-Remaining", "42;w=21600")
		io.WriteString(w, body)
	})
	g.mustGet("/manifest/docker/hub/" + sum(body))
	g.settle()
	us := g.eng.Status().Repos[0].Upstreams[0]
	if us.RateLimit != 100 || us.RateRemaining != 42 || !us.RateLimitAt.Equal(g.clock.now()) {
		t.Errorf("status %+v", us)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/ ./internal/format/pypi/ ./internal/store/`
Expected: `hash_test.go` and `forward_test.go` do not build (`expected`, `Forward`, `ForwardRequest`, `maxForwardAnswer` undefined); with the engine changed and `pypi/files.go` not yet, five pypi file tests fail on the hash form.

- [ ] **Step 3: Write the implementation**

Replace `internal/store/meta.go`:

```go
package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// MetaVersion is the version of the sidecar format.
const MetaVersion = 1

// Kind says what an object is.
type Kind string

const (
	KindPage     Kind = "page"     // a pypi project page, as received from the upstream
	KindFile     Kind = "file"     // a pypi distribution file
	KindMetadata Kind = "metadata" // PEP 658 metadata of a distribution file
	KindRaw      Kind = "raw"      // a file of a raw repo
	// Step 2 (OCI spec §6): a layer or config blob in the shared blobs/ tree,
	// referenced by this sidecar; an image manifest or index by digest; a
	// tag, the small pointer to a manifest digest.
	KindBlob     Kind = "blob"
	KindManifest Kind = "manifest"
	KindTag      Kind = "tag"
)

// kindRE is what a well-formed kind looks like. Decoding accepts any of
// them, not only the four constants above: a later version may add kinds,
// and an older binary must leave what it wrote alone rather than treat it
// as an unreadable sidecar and delete it.
var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// sha256RE is 64 lower-case hexadecimal digits. The case is part of the
// format: the digest is served as the ETag of the object.
var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// platformRE is "<os>/<arch>[/<variant>]" (OCI spec §8), in the lower case
// every registry writes them in: linux/amd64, linux/arm64/v8, windows/amd64.
// The parts are bounded so that a hostile index cannot make the dashboard
// print a paragraph as a platform.
var platformRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}/[a-z0-9][a-z0-9._-]{0,31}(/[a-z0-9][a-z0-9._-]{0,31})?$`)

// Meta is the JSON sidecar of one object (spec §4.4). The path of an object
// is a hint; the sidecar is the truth.
//
// Fields: a sidecar rewritten by an older version (PutMeta, which encodes
// the Meta it decoded) loses the fields that version does not know, because
// they never reach the struct. A field that must survive such a rewrite
// needs a bump of MetaVersion, which makes the older version leave the
// sidecar alone instead.
type Meta struct {
	V        int    `json:"v"`
	Repo     string `json:"repo"`
	Upstream string `json:"upstream"`
	Key      string `json:"key"`
	Kind     Kind   `json:"kind"`
	Name     string `json:"name"` // the package name; empty for raw
	URL      string `json:"url"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	// Verified is the algorithm the download was checked against, as the
	// format named it: sha256, sha512 or sha1 (npm spec §4.4). It is empty
	// when the format named no hash, and for an object that no file download
	// brought: a page, a tag and the manifest its lookup commits, a blob
	// reference linked to bytes another download verified. SHA256 is the
	// store's own digest whatever this says. An older version that rewrites
	// the sidecar drops the field, which only loses what it records.
	Verified    string `json:"verified,omitempty"`
	ContentType string `json:"content_type"`
	// Platform is "<os>/<arch>[/<variant>]" for an image manifest whose
	// platform is known from the index that named it (OCI spec §8); empty
	// otherwise, and for every other kind.
	Platform     string `json:"platform,omitempty"`
	ETag         string `json:"etag,omitempty"`          // the upstream's validator
	LastModified string `json:"last_modified,omitempty"` // the upstream's validator
	// FetchedAt is when the bytes were fetched. It keeps its nanoseconds,
	// because it is also the modification time of the object (the stamp
	// check of spec §4.5).
	FetchedAt time.Time `json:"fetched_at"`
	// CheckedAt is the last time the upstream confirmed the object.
	CheckedAt time.Time `json:"checked_at"`
}

// ID returns the identifier the sidecar names.
func (m *Meta) ID() ID { return ID{Repo: m.Repo, Upstream: m.Upstream, Key: m.Key} }

func (m *Meta) validate() error {
	if m.V != MetaVersion {
		return fmt.Errorf("store: sidecar version %d is not supported (want %d)", m.V, MetaVersion)
	}
	if err := m.ID().Validate(); err != nil {
		return err
	}
	if !kindRE.MatchString(string(m.Kind)) {
		return fmt.Errorf("store: sidecar of %s: malformed kind %q", m.ID(), m.Kind)
	}
	if m.Size < 0 {
		return fmt.Errorf("store: sidecar of %s: negative size", m.ID())
	}
	if !sha256RE.MatchString(m.SHA256) {
		return fmt.Errorf("store: sidecar of %s: sha256 is not 64 lower-case hexadecimal digits", m.ID())
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: sidecar of %s: fetched_at is not set", m.ID())
	}
	// A blob reference is mapped to its bytes by its digest (FS.DataPath),
	// so a sidecar whose key names another digest would describe bytes it
	// does not name. It is not a sidecar this version can use, in either
	// direction.
	if m.Kind == KindBlob {
		if hex, ok := IsBlobKey(m.Key); !ok || hex != m.SHA256 {
			return fmt.Errorf("store: sidecar of %s: a blob's key must be blobs/sha256/<its sha256>", m.ID())
		}
	}
	if m.Platform != "" && !platformRE.MatchString(m.Platform) {
		return fmt.Errorf("store: sidecar of %s: malformed platform %.80q", m.ID(), m.Platform)
	}
	return nil
}

// Encode validates the sidecar and returns its JSON form. Writing is strict
// where decoding is not: this version only ever writes a kind it knows.
func (m *Meta) Encode() ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	switch m.Kind {
	case KindPage, KindFile, KindMetadata, KindRaw, KindBlob, KindManifest, KindTag:
	default:
		return nil, fmt.Errorf("store: sidecar of %s: unknown kind %q", m.ID(), m.Kind)
	}
	if m.Platform != "" && m.Kind != KindManifest {
		return nil, fmt.Errorf("store: sidecar of %s: only a manifest has a platform", m.ID())
	}
	c := *m
	c.FetchedAt = m.FetchedAt.UTC()
	c.CheckedAt = m.CheckedAt.UTC().Truncate(time.Second)
	b, err := json.MarshalIndent(&c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeMeta parses and validates a sidecar. Unknown fields and any
// well-formed kind are accepted, so that a later version can add some.
func DecodeMeta(b []byte) (*Meta, error) {
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("store: sidecar: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}
```

Create `internal/cache/hash.go`:

```go
package cache

import (
	"crypto/sha1"
	"crypto/sha512"
	"fmt"
	"hash"
	"strings"
)

// hashDigits is the length in hexadecimal digits of each algorithm a fill
// checks (npm spec §4.4): sha256 for pypi and the registries, sha512 for an
// npm integrity string, sha1 for an npm shasum, which older documents give
// alone.
var hashDigits = map[string]int{"sha256": 64, "sha512": 128, "sha1": 40}

// expected is the hash a fill checks its bytes against, as Resolve gave it:
// "<algo>:<hex>". The zero value is "no hash", and the bytes are stored
// unverified.
type expected struct {
	algo string // sha256, sha512 or sha1; "" for none
	hex  string // lower case
}

// parseHash reads the hash of a Resolve. "" is no hash. Anything else must be
// one of the three algorithms and exactly as many hexadecimal digits as it
// has; the digits may be upper case, as some pypi pages write them, and are
// kept in lower case, which is how they are compared. A hash that does not
// read is an error, never a check that is skipped: bytes nobody verified
// would be stored as if they had been. The value comes from an upstream's
// index, so it is quoted and cut short in the message.
func parseHash(s string) (expected, error) {
	if s == "" {
		return expected{}, nil
	}
	algo, digits, _ := strings.Cut(s, ":")
	n, known := hashDigits[algo]
	if !known {
		return expected{}, fmt.Errorf("cache: the hash %.80q is not one a fill checks (sha256, sha512 or sha1)", s)
	}
	if len(digits) != n || !isHex(digits) {
		return expected{}, fmt.Errorf("cache: the hash %.80q is not a %s: it takes %d hexadecimal digits", s, algo, n)
	}
	return expected{algo: algo, hex: strings.ToLower(digits)}, nil
}

// String is the hash as Resolve writes it, for the error of a mismatch.
func (x expected) String() string { return x.algo + ":" + x.hex }

// extra returns the hash to compute beside the store's own sha256, which
// every fill computes for the sidecar: nil when there is nothing to check, or
// when the index's hash is that sha256 already.
func (x expected) extra() hash.Hash {
	switch x.algo {
	case "sha512":
		return sha512.New()
	case "sha1":
		return sha1.New()
	}
	return nil
}

// isHex reports whether s is made of hexadecimal digits, of either case.
func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
```

Replace `internal/cache/engine.go`:

```go
package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// The two count types convert into each other: the statistics worker stores
// the tallies as index rows.
var _ = index.Counters(metrics.Counts{})

// errLookAgain says that the store changed under a caller: what it saw is
// one version old, and it must look again before anything is downloaded.
var errLookAgain = errors.New("cache: look at the store again")

// Indexer is the part of the index that the engine writes to. An index
// write error is logged and counted; it never fails a client request
// (spec §9.2).
type Indexer interface {
	Upsert(row index.Row) error
	Delete(repo, upstream, key string) error
}

// Options are what the engine is built from. Logger, Now and OnRequest can
// be nil.
type Options struct {
	Config   *config.Config
	Store    store.Store
	Index    Indexer
	Registry *metrics.Registry
	Tallies  *metrics.Tallies
	Events   *metrics.Events
	Logger   *slog.Logger
	Now      func() time.Time
	// OnRequest is called once per answered request, with the arguments of
	// Record: it is where a request log hangs.
	OnRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
}

// Engine is the cache engine of spec §6.
type Engine struct {
	cfg       *config.Config
	store     store.Store
	index     Indexer
	tallies   *metrics.Tallies
	events    *metrics.Events
	log       *slog.Logger
	now       func() time.Time
	onRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
	m         engineMetrics

	clients    map[clientKey]*upstream.Client
	slots      map[clientKey]chan struct{} // max_downloads per upstream
	negative   *negative
	unstorable *negative // the paths of spec §4.3, which are proxied
	keys       *keyLocks
	stamps     *Stamps
	lowDisk    atomic.Bool

	ctx    context.Context // the life of the engine: fills hang on it, never on a client
	cancel context.CancelFunc
	wg     sync.WaitGroup // running fills

	mu      sync.Mutex
	closed  bool // no new work is started once Close began
	fills   map[store.ID]*fill
	flights map[store.ID]*flight
}

type clientKey struct{ repo, upstream string }

type engineMetrics struct {
	duration     *metrics.Histogram
	inFlight     *metrics.Gauge
	coalesced    *metrics.Counter
	hashMismatch *metrics.Counter
	negativeHits *metrics.Counter
	indexErrors  *metrics.Counter
}

// New builds the engine and one upstream client per upstream of every repo.
func New(o Options) (*Engine, error) {
	if o.Config == nil || o.Store == nil || o.Index == nil || o.Registry == nil || o.Tallies == nil || o.Events == nil {
		return nil, errors.New("cache: Config, Store, Index, Registry, Tallies and Events are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	e := &Engine{
		cfg: o.Config, store: o.Store, index: o.Index, tallies: o.Tallies, events: o.Events,
		log: o.Logger, now: o.Now, onRequest: o.OnRequest,
		clients: map[clientKey]*upstream.Client{}, slots: map[clientKey]chan struct{}{},
		negative: newNegative(negativeEntries), unstorable: newNegative(unstorableEntries),
		keys: newKeyLocks(), stamps: newStamps(),
		fills: map[store.ID]*fill{}, flights: map[store.ID]*flight{},
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	um := upstream.NewMetrics(o.Registry)
	for _, repo := range o.Config.Repos {
		for _, up := range repo.Upstreams {
			c, err := upstream.New(repo.Name, up, o.Config.Egress, upstream.Options{
				Metrics: um, Tallies: o.Tallies, Events: o.Events, Logger: o.Logger, Now: o.Now,
			})
			if err != nil {
				return nil, err
			}
			k := clientKey{repo.Name, up.Name}
			e.clients[k] = c
			e.slots[k] = make(chan struct{}, up.MaxDownloads)
		}
	}
	e.registerMetrics(o.Registry)
	return e, nil
}

func (e *Engine) registerMetrics(r *metrics.Registry) {
	e.m = engineMetrics{
		duration:     r.Histogram("kissmirror_client_request_duration_seconds", "Time to answer client requests.", metrics.DurationBuckets, "repo", "result"),
		inFlight:     r.Gauge("kissmirror_downloads_in_flight", "Downloads from upstreams in progress.", "repo"),
		coalesced:    r.Counter("kissmirror_download_readers_coalesced_total", "Requests that joined a download, or a page request, already in progress.", "repo"),
		hashMismatch: r.Counter("kissmirror_hash_mismatch_total", "Downloads discarded because their hash was not the expected one.", "repo", "upstream"),
		negativeHits: r.Counter("kissmirror_negative_cache_hits_total", "Lookups answered by the negative cache.", "repo"),
		indexErrors:  r.Counter("kissmirror_index_write_errors_total", "Index writes that failed."),
	}
	r.Func("kissmirror_negative_cache_entries", "Entries of the negative cache.", "gauge", nil, func() []metrics.Sample {
		return []metrics.Sample{{Value: float64(e.negative.Len())}}
	})
	// Every configured repo has its series from the start, so that a
	// dashboard draws it before its first request.
	for _, repo := range e.cfg.Repos {
		e.m.inFlight.Set(0, repo.Name)
	}
	// The client counters are read from the tallies at scrape time: one set
	// of counters feeds the endpoint, the statistics and the dashboard.
	results := []Result{Hit, Miss, Stale, NotFound, Passthrough, Refused, Failed}
	r.Func("kissmirror_client_requests_total", "Client requests, by result.", "counter", []string{"repo", "format", "result"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			by := map[Result]int64{Hit: c.Hits, Miss: c.Misses, Stale: c.Stale, NotFound: c.NotFound, Passthrough: c.Passthrough, Refused: c.Denied, Failed: c.Errors}
			for _, result := range results {
				out = append(out, metrics.Sample{Labels: []string{repo.Name, repo.Format, string(result)}, Value: float64(by[result])})
			}
		}
		return out
	})
	r.Func("kissmirror_client_response_bytes_total", "Body bytes sent to clients, by source.", "counter", []string{"repo", "source"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			out = append(out,
				metrics.Sample{Labels: []string{repo.Name, "cache"}, Value: float64(c.BytesFromCache)},
				metrics.Sample{Labels: []string{repo.Name, "upstream"}, Value: float64(c.BytesFromUpstream)})
		}
		return out
	})
}

// Close refuses new work, cancels the downloads in progress and waits for
// them to end. The idle connections to the upstreams go with them: nothing
// the engine opened outlives it.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.cancel()
	e.wg.Wait()
	for _, c := range e.clients {
		c.CloseIdle()
	}
}

// Repo returns the enabled repo of that name, or nil.
func (e *Engine) Repo(name string) *config.Repo { return e.cfg.Repo(name) }

// Stamps returns the batch of access stamps, which the statistics worker
// drains into the index.
func (e *Engine) Stamps() *Stamps { return e.stamps }

// SetLowDisk switches the engine to pass-through for what it does not hold:
// a full disk must slow builds down, never break them (spec §10). Each change
// is announced, because it changes what the cache does.
//
// The engine sets the flag itself when a download fails with ENOSPC, before
// any watcher noticed; nothing in the engine ever clears it. Only the disk
// watch does, and it must look at free inodes as well as at free bytes
// (store.Usage reports both), or the flag flaps and every round raises two
// events.
func (e *Engine) SetLowDisk(low bool) {
	if e.lowDisk.Swap(low) == low {
		return
	}
	if low {
		e.event("warn", "", "", "the disk is nearly full: what is not held is proxied, not cached")
	} else {
		e.event("info", "", "", "the disk has room again: downloads are cached once more")
	}
}

func (e *Engine) client(repo string, up *config.Upstream) *upstream.Client {
	return e.clients[clientKey{repo, up.Name}]
}

// Delete removes an object and its index row, under the object's lock. It
// is how cleanup and purge delete, so that they never race a commit.
func (e *Engine) Delete(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	if err := e.store.Delete(ctx, id); err != nil {
		return err
	}
	e.indexed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return nil
}

// DeleteRowIfGone removes the index row of an object that is no longer in
// the store, and reports whether it did. It is reconcile's delete: the row is
// a ghost, but the check and the delete must happen under the object's lock,
// or a commit that lands between them loses the row of a live object until
// the next weekly pass.
//
// An object that is there but does not carry its sidecar's stamp keeps its
// row: the file is on disk and takes room, `index restamp` repairs it, and
// the next fill upserts the row anyway.
func (e *Engine) DeleteRowIfGone(ctx context.Context, id store.ID) (bool, error) {
	defer e.keys.Lock(id)()
	switch _, err := e.store.Stat(ctx, id); {
	case err == nil, errors.Is(err, store.ErrNotDescribed):
		return false, nil
	case !errors.Is(err, store.ErrNotFound):
		return false, err
	}
	if err := e.index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
		return false, err
	}
	return true, nil
}

// Invalidate makes the next lookup of an object ask the upstream again, and
// keeps the copy for outages (spec §11.2).
func (e *Engine) Invalidate(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return err
	}
	m.CheckedAt = time.Time{}
	return e.store.PutMeta(ctx, id, m)
}

// linkBlob gives id, a blob reference that is not held, a sidecar of its own
// when the store already holds the blob's bytes, whichever repo and upstream
// brought them (OCI spec §6.1): nothing is downloaded. It indexes the new
// reference like a commit, under the object's lock, and reports whether the
// reference is there now. store.ErrNotFound, a blob the store does not have,
// is the ordinary answer and says nothing; any other failure is logged, and
// the caller downloads as if nothing were held.
//
// m is built like the Meta of a commit, with Size 0: the store fills in the
// size of the blob it holds, and the identifier fields.
func (e *Engine) linkBlob(ctx context.Context, id store.ID, m *store.Meta) bool {
	defer e.keys.Lock(id)()
	if _, err := e.store.Stat(ctx, id); err == nil {
		return true // a concurrent request linked it first
	}
	if err := e.store.LinkBlob(ctx, id, m); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Warn("reference not linked", "id", id.String(), "err", err)
		}
		return false
	}
	e.indexed("upsert", id, e.index.Upsert(index.RowFromMeta(m, e.now())))
	e.log.Debug("reference linked", "id", id.String())
	return true
}

// commit stores a finished temporary file and indexes it, under the
// object's lock.
func (e *Engine) commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	defer e.keys.Lock(id)()
	if err := e.store.Commit(ctx, id, tmp, m); err != nil {
		return err
	}
	e.indexed("upsert", id, e.index.Upsert(index.RowFromMeta(m, e.now())))
	return nil
}

// confirm records that the upstream confirmed a held object (a 304). A
// sidecar that cannot be rewritten is left alone: the object is still good,
// it will only be asked about again sooner.
//
// The caller's Meta is never touched: the stamp is moved on a copy, so that a
// rewrite that failed leaves no sidecar in memory that the store disagrees
// with. What the store holds is read back where it is needed (page.go).
func (e *Engine) confirm(ctx context.Context, id store.ID, m *store.Meta) {
	defer e.keys.Lock(id)()
	c := *m
	c.CheckedAt = e.now()
	if err := e.store.PutMeta(ctx, id, &c); err != nil && !errors.Is(err, store.ErrNotFound) {
		e.log.Warn("sidecar not refreshed", "id", id.String(), "err", err)
	}
}

// indexed logs and counts an index write error.
func (e *Engine) indexed(op string, id store.ID, err error) {
	if err != nil {
		e.m.indexErrors.Inc()
		e.log.Warn("index write failed", "op", op, "id", id.String(), "err", err)
	}
}

func (e *Engine) event(level, repo, up, format string, args ...any) {
	e.events.Add(metrics.Event{Level: level, Repo: repo, Upstream: up, Message: fmt.Sprintf(format, args...)})
}

// The engine's two tables of work in progress hold the types below. Their
// behaviour lives in fill.go and flight.go.

// source says where a fill gets its bytes and how they are described.
type source struct {
	client *upstream.Client
	url    string
	name   string      // what the negative cache is keyed on; empty for immutable files
	want   expected    // the hash the index gives, the zero value for none
	held   *store.Meta // the copy held, for a conditional request; nil for none
	meta   store.Meta  // Kind, Name and the default ContentType of the object

	// What the OCI format adds (OCI spec §6.1, §6.2, §7.2).
	blob   bool        // fetched with FetchBlob, whose redirects may go to any https host
	header http.Header // headers of the upstream request: the Accept of a manifest
	// narrow says that header asks for less than the object can be: a
	// manifest asked with the client's own Accept, whose 404 can mean "not in
	// the media types that client lists" (review 1, F7). Such a 404 is not
	// remembered under name; a 200 still clears the entry.
	narrow bool
}

// fill is one download (spec §6.6). It belongs to no client: it runs on the
// engine's context, writes to a temporary file and publishes its progress.
// Every requester, the first included, is a reader of that file.
type fill struct {
	id  store.ID
	src source

	mu   sync.Mutex
	cond *sync.Cond // broadcast on every change below

	// Known once the upstream answered:
	started bool
	status  int // 200, 304, 404 or 410; 0 with err set when the upstream failed
	header  http.Header
	size    int64 // the upstream's Content-Length, -1 when unknown

	// Progress of a 200:
	rd      *os.File // the one descriptor every reader reads through, with ReadAt
	written int64
	done    bool
	err     error
	// verified says that the bytes matched the expected hash. Until then a
	// reader is not handed the last byte of a body whose length was declared,
	// so that a body that fails the check is never received whole
	// (servable).
	verified bool

	// refs counts the requests that hold the fill. It is taken with the
	// engine's table locked, so a request that found the fill can always
	// read its bytes: rd stays open until the fill is over and the last
	// holder let go, whether the file was committed, discarded, or could
	// not be stored at all.
	refs int
}

// flight is one request for a page, shared by every caller that wants the
// same page at the same time (spec §6.6, last paragraph).
type flight struct {
	done   chan struct{}
	status int
	page   *Page // for a 200
	err    error
}
```

Replace `internal/cache/file.go`:

```go
package cache

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// FileRequest names an immutable file (spec §6.2): a pypi distribution file
// or its metadata, an npm tarball (npm spec §4.3).
type FileRequest struct {
	Repo        *config.Repo
	Upstream    *config.Upstream
	Key         string
	Kind        store.Kind
	Package     string // the package name, for the index and the pin check
	ContentType string // used when the upstream sends none
	// Resolve says where the upstream keeps the file and which hash its index
	// gives for it: "<algo>:<hex>", algo one of sha256, sha512 or sha1 and hex
	// in lower case, or "" for none (npm spec §4.4). The fill verifies that
	// hash, whichever it is. Resolve is called only when the file is not
	// held, so that a hit never reads a page. Its errors map to answers:
	// ErrNotFound is a 404, ErrDenied a 403, anything else a 502, and so is a
	// hash that does not read.
	Resolve func(ctx context.Context) (url, hash string, err error)

	// Set by ServeBlob and ServeManifest, which are ServeFile for an object
	// named by its digest (OCI spec §12: "a FileRequest whose Resolve returns
	// the digest as the hash"). A format never sets them.
	blob     bool        // fetched with FetchBlob; another reference's copy is reused
	header   http.Header // headers of the fill's request: a manifest's Accept
	negative string      // the negative cache's name for a 404, "" for none
	narrow   bool        // asked in narrower terms than the object's: a 404 is not remembered
	platform string      // Meta.Platform of a manifest
	at       under       // tagURL for a manifest asked for by tag: answered no-cache, not immutable
}

// ServeFile answers a GET or a HEAD for an immutable file: from the store,
// or through a download that every concurrent requester shares.
func (e *Engine) ServeFile(w http.ResponseWriter, r *http.Request, q FileRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	return e.serveFile(w, r, q)
}

// serveFile is ServeFile without the counting, which its callers do.
func (e *Engine) serveFile(w http.ResponseWriter, r *http.Request, q FileRequest) Outcome {
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	// Defence in depth: the format has checked these, and a hand-made URL
	// must not get past them either (spec §6.5, §8.4). The metadata of a file
	// is matched under the file's own name too, so that a deny entry written
	// for a distribution covers its sidecar document.
	names := []string{q.Package, lastSegment(q.Key)}
	if q.Kind == store.KindMetadata {
		names = append(names, strings.TrimSuffix(lastSegment(q.Key), ".metadata"))
	}
	if Denied(q.Repo, names...) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	if Candidate(q.Repo, q.Upstream.Name, q.Package) == nil {
		return Fail(w, http.StatusForbidden, Refused, q.Upstream.Name, "that upstream does not serve this package")
	}
	id := store.ID{Repo: q.Repo.Name, Upstream: q.Upstream.Name, Key: q.Key}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "unknown upstream")
	}
	var rawurl string
	var want expected
	resolved := false
	// A second round only happens when an object appeared, or vanished,
	// between two looks at the store.
	for round := 0; round < 3; round++ {
		obj, m, err := e.store.Open(r.Context(), id)
		if err == nil {
			return e.serveObject(w, r, id, obj, m, Hit, q.at)
		}
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("store", "id", id.String(), "err", err)
			return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the store failed")
		}
		if q.negative != "" && e.negativeFresh(LookupRequest{Repo: q.Repo, Name: q.negative}, q.Upstream) {
			return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
		}
		if !resolved {
			var hash string
			if rawurl, hash, err = q.Resolve(r.Context()); err != nil {
				// Resolving reads a page, which the client can leave in the
				// middle of: that is a request with no result, not an error.
				if r.Context().Err() != nil {
					return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
				}
				return e.unresolved(w, err, id.Upstream)
			}
			if want, err = parseHash(hash); err != nil {
				// A format that hands over a hash the fill cannot read has a
				// bug, or read something odd in an index: either way nothing
				// is fetched that could not be checked.
				e.log.Warn("file not fetched", "id", id.String(), "err", err)
				return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the index gives a hash for this file that cannot be checked")
			}
			resolved = true
		}
		if q.blob {
			// The store may hold the bytes under another reference, or under
			// none after a crash between the blob and its sidecar (OCI spec
			// §6.1, §11): this reference is then described without a
			// download, and served like any hit, a HEAD or a Range included.
			// One that went again in between is looked up again.
			now := e.now()
			m := &store.Meta{
				Kind: q.Kind, Name: q.Package, URL: rawurl, SHA256: want.hex,
				ContentType: q.ContentType, FetchedAt: now, CheckedAt: now,
			}
			if e.linkBlob(r.Context(), id, m) {
				if out, ok := e.serveHeld(w, r, id, Hit, q.at); ok {
					return out
				}
				continue
			}
		}
		src := source{
			client: c, url: rawurl, want: want, name: q.negative, narrow: q.narrow,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType, Platform: q.platform},
			blob: q.blob, header: q.header,
		}
		if e.mustPassThrough(r) || e.cannotStore(id) {
			out, status := e.relay(w, r, src)
			return e.afterPassthrough(w, out, status, id.Upstream)
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return Fail(w, http.StatusServiceUnavailable, Failed, id.Upstream, "shutting down")
		case f == nil:
			continue // the object is there now
		}
		defer f.release()
		status, err := f.waitStarted(r.Context())
		switch {
		case r.Context().Err() != nil:
			return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
		case err != nil:
			return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the upstream failed")
		case status != http.StatusOK:
			return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
		}
		return e.streamFill(w, r, f, Miss, q.at)
	}
	return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the object could not be fetched")
}

// unresolved maps the error of a Resolve to an answer.
func (e *Engine) unresolved(w http.ResponseWriter, err error, up string) Outcome {
	switch {
	case errors.Is(err, ErrNotFound):
		return Fail(w, http.StatusNotFound, NotFound, up, "not found upstream")
	case errors.Is(err, ErrDenied):
		return Fail(w, http.StatusForbidden, Refused, up, "blocked by the deny list")
	case errors.Is(err, ErrClosed):
		return Fail(w, http.StatusServiceUnavailable, Failed, up, "shutting down")
	}
	return Fail(w, http.StatusBadGateway, Failed, up, "the file could not be located upstream")
}

// mustPassThrough reports whether a request for an object that is not held
// is proxied instead of downloaded: a HEAD, a Range, or a nearly full disk
// (spec §6.6, §10).
func (e *Engine) mustPassThrough(r *http.Request) bool {
	return r.Method == http.MethodHead || r.Header.Get("Range") != "" || e.lowDisk.Load()
}

// afterPassthrough finishes a pass-through whose upstream did not give a
// body to relay.
func (e *Engine) afterPassthrough(w http.ResponseWriter, out Outcome, status int, upstream string) Outcome {
	switch {
	case out.Result != "":
		return out
	case status == http.StatusNotFound || status == http.StatusGone:
		return Fail(w, http.StatusNotFound, NotFound, upstream, "not found upstream")
	}
	return Fail(w, http.StatusBadGateway, Failed, upstream, "the upstream failed")
}

// streamFill sends a download, in progress or just over, to one client that
// holds a reference on it. at is the URL that client asked for: the fill is
// shared, and a manifest's fill can answer its tag URL and its digest URL at
// once, each with its own Cache-Control.
func (e *Engine) streamFill(w http.ResponseWriter, r *http.Request, f *fill, res Result, at under) Outcome {
	ctx := r.Context()
	// Nothing is written before the download has bytes: until then it can
	// still fail, and this client can still be answered another way.
	_, done, ferr := f.waitBytes(ctx)
	if ctx.Err() != nil {
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	}
	// Over already, and this client has been sent nothing: it deserves a whole
	// answer, never a 200 that is then cut.
	if done && ferr != nil {
		switch {
		case errors.Is(ferr, errLocal):
			// The upstream answered; it is this side that could not keep the
			// bytes. The client still gets them, from the same upstream.
			out, status := e.relay(w, r, f.src)
			return e.afterPassthrough(w, out, status, f.id.Upstream)
		default:
			return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
		}
	}
	f.mu.Lock()
	upstreamHeader, size := f.header, f.size
	f.mu.Unlock()
	if size < 0 && !r.ProtoAtLeast(1, 1) {
		// Below HTTP/1.1 there is neither a length nor chunking to tell a
		// truncated body from a complete one: the client waits and is served
		// from the store.
		return e.serveWhenStored(w, r, f, res, at)
	}
	h := w.Header()
	h.Set("Content-Type", contentType(firstNonEmpty(upstreamHeader.Get("Content-Type"), f.src.meta.ContentType)))
	if size >= 0 {
		h.Set("Content-Length", formatInt(size)) // so that the client detects a truncated transfer
	}
	if byDigest(f.src.meta.Kind) && f.src.want.algo == "sha256" {
		setDigest(h, f.src.want.hex)
	}
	if !setCaching(h, f.src.meta.Kind, at) {
		if lm := upstreamHeader.Get("Last-Modified"); lm != "" {
			h.Set("Last-Modified", lm)
		}
	}
	h.Set(CacheHeader, string(res))
	cw := &countingWriter{ResponseWriter: w}
	cw.WriteHeader(http.StatusOK)
	_, err := f.stream(ctx, cw, cw.Flush)
	if err == nil {
		e.stamps.Record(f.id, e.now()) // a served object, whichever way it was served (spec §6.7)
	}
	// A download that fails halfway, or a client that leaves, ends with a
	// dropped connection: never with a short body that looks complete.
	return Outcome{Result: res, Status: http.StatusOK, Upstream: f.id.Upstream, Bytes: cw.n, abort: err != nil}
}

// serveWhenStored waits for the end of the download and answers from the
// store: what a client that cannot detect a truncated body needs.
func (e *Engine) serveWhenStored(w http.ResponseWriter, r *http.Request, f *fill, res Result, at under) Outcome {
	err := f.waitDone(r.Context())
	switch {
	case r.Context().Err() != nil:
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	case errors.Is(err, errLocal):
		out, status := e.relay(w, r, f.src)
		return e.afterPassthrough(w, out, status, f.id.Upstream)
	case err != nil:
		return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
	}
	if out, ok := e.serveHeld(w, r, f.id, res, at); ok {
		return out
	}
	// The download is over and nothing was stored: a path that cannot be
	// stored (spec §4.3), which this client cannot be served from the store.
	return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the object could not be stored")
}

// finish counts an answered request and, when its body could not be
// delivered whole, drops the connection. The counting comes first, so that a
// request log sees aborted transfers too.
func (e *Engine) finish(r *http.Request, repo string, out *Outcome, start time.Time) {
	e.Record(r, repo, *out, time.Since(start))
	if out.abort {
		panic(http.ErrAbortHandler)
	}
}

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }
```

Replace `internal/cache/fill.go`:

```go
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// copyBuffer is the size of the buffers that move a download to the
// temporary file and from there to the readers (spec §6.6).
const copyBuffer = 1 << 20

var buffers = sync.Pool{New: func() any { b := make([]byte, copyBuffer); return &b }}

// errLocal marks a failure of this side of the download — no temporary file,
// no room on disk, a commit that failed — as opposed to a failure of the
// upstream. A reader that has not been sent anything yet goes to the upstream
// itself instead: a full disk must never make the cache serve a stale copy,
// or move a lookup to the next upstream.
var errLocal = errors.New("cache: the download could not be stored")

// startFill returns the fill in progress for id, or starts one, and takes a
// reference on it that the caller gives back with release. It returns no fill
// and no error when the caller must look at the store again: a fill that just
// finished is no longer in the table, and what it left has to be looked at
// before anything is downloaded twice.
func (e *Engine) startFill(id store.ID, src source) (*fill, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if f := e.fills[id]; f != nil {
		e.m.coalesced.Inc(id.Repo)
		f.mu.Lock()
		f.refs++
		f.mu.Unlock()
		return f, nil
	}
	// Nothing is downloading it: what the caller saw in the store can be one
	// version old, because the fill that replaced it has just left the table.
	m, err := e.store.Stat(e.ctx, id)
	switch {
	case src.held == nil && err == nil:
		return nil, nil // it is there now
	case src.held != nil && (err != nil || !sameCopy(m, src.held)):
		return nil, nil // it changed, or it went
	}
	f := &fill{id: id, src: src, size: -1, refs: 1}
	f.cond = sync.NewCond(&f.mu)
	e.fills[id] = f
	e.wg.Add(1)
	go e.runFill(f)
	return f, nil
}

// sameCopy reports whether two sidecars describe the same version of an
// object: a download that replaced it, or a 304 that confirmed it, moves one
// of the two stamps.
func sameCopy(a, b *store.Meta) bool {
	return a.FetchedAt.Equal(b.FetchedAt) && a.CheckedAt.Equal(b.CheckedAt)
}

// release gives back the reference of startFill.
func (f *fill) release() {
	f.mu.Lock()
	f.refs--
	f.closeIfOver()
	f.mu.Unlock()
}

// closeIfOver closes the shared descriptor once nobody can need it. The
// caller holds f.mu.
func (f *fill) closeIfOver() {
	if f.done && f.refs == 0 && f.rd != nil {
		f.rd.Close()
		f.rd = nil
	}
}

// runFill downloads, verifies and commits. It never retries: clients do.
func (e *Engine) runFill(f *fill) {
	defer e.wg.Done()
	e.m.inFlight.Add(1, f.id.Repo)
	defer e.m.inFlight.Add(-1, f.id.Repo)

	err := e.download(f)

	// The fill leaves the table first: from here on nobody can join it, so
	// the count of its holders can only go down.
	e.mu.Lock()
	delete(e.fills, f.id)
	e.mu.Unlock()

	f.mu.Lock()
	f.started, f.done, f.err = true, true, err
	f.closeIfOver()
	f.cond.Broadcast()
	f.mu.Unlock()
}

func (e *Engine) download(f *fill) error {
	// An upstream whose breaker is open is not worth a download slot: the
	// answer is known before the queue.
	if f.src.client.Blocked() {
		return upstream.ErrBreakerOpen
	}
	// At most max_downloads fills run per upstream; the others wait.
	slots := e.slots[clientKey{f.id.Repo, f.id.Upstream}]
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-e.ctx.Done():
		return e.ctx.Err()
	}
	if f.src.client.Blocked() { // it may have opened while this fill waited
		return upstream.ErrBreakerOpen
	}

	header := f.src.header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if f.src.held != nil {
		if f.src.held.ETag != "" {
			header.Set("If-None-Match", f.src.held.ETag)
		}
		if f.src.held.LastModified != "" {
			header.Set("If-Modified-Since", f.src.held.LastModified)
		}
	}
	resp, err := f.src.fetch(e.ctx, http.MethodGet, header)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK {
		defer resp.Body.Close()
		if f.src.name != "" {
			e.negative.Forget(f.id.Repo, f.id.Upstream, f.src.name)
		}
		return e.receive(f, resp)
	}
	// What is left of an answer nobody reads keeps the connection from being
	// reused; a bounded drain gets it back.
	defer func() {
		upstream.Drain(resp.Body)
		resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotModified && f.src.held != nil:
		e.confirm(e.ctx, f.id, f.src.held)
		f.answered(resp)
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// The consequences of a "not found" are drawn once, here, before the
		// fill leaves the table: every reader would otherwise delete the same
		// object and write the same negative entry.
		name := f.src.name
		if f.src.narrow {
			name = ""
		}
		e.notFound(f.id, name, f.src.held != nil)
		f.answered(resp)
		return nil
	}
	return fmt.Errorf("cache: %s answered %d for %s", f.id.Upstream, resp.StatusCode, f.id.Key)
}

// fetch sends the request of a fill or of a pass-through: through FetchBlob
// for a blob, whose download a registry redirects to a CDN (OCI spec §7.2),
// through Fetch otherwise. The HEAD of a blob that is not held goes the same
// way as its GET (review 1, F10): the registry redirects it just the same,
// and step 1's rule would follow a redirect from https to plain http.
func (s source) fetch(ctx context.Context, method string, header http.Header) (*http.Response, error) {
	if s.blob {
		return s.client.FetchBlob(ctx, method, s.url, header)
	}
	return s.client.Fetch(ctx, method, s.url, header)
}

// notFound records that the upstream does not have the object: a copy that
// is held goes, because an upstream 404 is an answer, not an outage. It runs
// on the engine's context, so a client that leaves cannot abort it.
func (e *Engine) notFound(id store.ID, name string, held bool) {
	if held {
		if err := e.Delete(e.ctx, id); err != nil {
			e.log.Warn("delete after a 404", "id", id.String(), "err", err)
		}
	}
	if name != "" { // immutable files have no negative cache
		e.negative.Put(id.Repo, id.Upstream, name, e.now())
	}
}

// answered publishes an answer that carries no body to download.
func (f *fill) answered(resp *http.Response) {
	f.mu.Lock()
	f.started, f.status, f.header = true, resp.StatusCode, resp.Header
	f.cond.Broadcast()
	f.mu.Unlock()
}

// local marks a failure of this side of the download. A disk with no room
// left switches the engine to pass-through straight away, before the watcher
// notices.
func (e *Engine) local(f *fill, err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		e.SetLowDisk(true)
	}
	return fmt.Errorf("%w: %s: %w", errLocal, f.id.Key, err)
}

// receive copies the body of a 200 to a temporary file, publishing its
// progress, then verifies and commits it.
func (e *Engine) receive(f *fill, resp *http.Response) error {
	// Fetch asked for identity, so nothing decoded this body: an upstream that
	// answered with an encoding all the same (a storage object that carries
	// Content-Encoding metadata, some CDNs) is sending bytes that are not the
	// object. Storing them would put the encoded bytes under a sidecar that
	// describes the object, on disk and on the wire, and there is no field to
	// say otherwise yet. They are refused before anything is published, so that
	// the readers get a clean 502 and nothing is written; a pass-through, which
	// relays the bytes as they came, relays the header with them. It is not an
	// upstream failure — the upstream answered — and not a local one: the body
	// is drained and closed like any other nobody reads.
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		upstream.Drain(resp.Body)
		e.event("warn", f.id.Repo, f.id.Upstream, "%s answered with Content-Encoding %q for %s, which cannot be stored", f.id.Upstream, enc, f.id.Key)
		return fmt.Errorf("cache: %s: the upstream answered with Content-Encoding %q, which cannot be stored", f.id.Key, enc)
	}
	// The upstream's answer is published before anything local is tried, so
	// that a failure of this side is never taken for a failure of the
	// upstream. Nothing is sent to a client before the first bytes exist.
	f.mu.Lock()
	f.started, f.status, f.header, f.size = true, http.StatusOK, resp.Header, resp.ContentLength
	f.cond.Broadcast()
	f.mu.Unlock()

	tmp, err := e.store.TempFile()
	if err != nil {
		return e.local(f, err)
	}
	rd, err := os.Open(tmp.Name())
	if err != nil {
		store.Discard(tmp)
		return e.local(f, err)
	}
	f.mu.Lock()
	f.rd = rd
	f.cond.Broadcast()
	f.mu.Unlock()

	// The store's content digest is always a sha256; an index that gives
	// another algorithm has it computed alongside (npm spec §4.4).
	sum, check := sha256.New(), f.src.want.extra()
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var written int64
	for {
		n, rerr := resp.Body.Read(*bufp)
		if n > 0 {
			if _, werr := tmp.Write((*bufp)[:n]); werr != nil {
				store.Discard(tmp)
				return e.local(f, werr)
			}
			sum.Write((*bufp)[:n])
			if check != nil {
				check.Write((*bufp)[:n])
			}
			written += int64(n)
			f.mu.Lock()
			f.written = written
			f.cond.Broadcast()
			f.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			store.Discard(tmp)
			return rerr
		}
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		store.Discard(tmp)
		return fmt.Errorf("cache: %s sent %d bytes of %d for %s", f.id.Upstream, written, resp.ContentLength, f.id.Key)
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if f.src.want.algo != "" {
		got := digest
		if check != nil {
			got = hex.EncodeToString(check.Sum(nil))
		}
		if got != f.src.want.hex {
			store.Discard(tmp)
			e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
			e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded", f.id.Key)
			return fmt.Errorf("cache: hash mismatch on %s: got %s, the index says %s", f.id.Key, got, f.src.want)
		}
	}
	f.mu.Lock()
	f.verified = true // the readers may have the last byte now, before the commit
	f.cond.Broadcast()
	f.mu.Unlock()

	m := f.src.meta
	m.URL, m.Size, m.SHA256, m.Verified = f.src.url, written, digest, f.src.want.algo
	m.ContentType = contentType(firstNonEmpty(resp.Header.Get("Content-Type"), m.ContentType))
	m.ETag, m.LastModified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	m.FetchedAt = e.now()
	m.CheckedAt = m.FetchedAt

	// The commit moves the temporary file, or removes it when it fails. The
	// readers do not mind: they read through rd, which follows the file.
	err = e.commit(e.ctx, f.id, tmp, &m)
	if errors.Is(err, store.ErrConflict) {
		// The path cannot be stored (spec §4.3). The readers got their
		// bytes; nothing is cached, and the next requests for it are proxied
		// instead of being downloaded again.
		if e.unstorable.Put(f.id.Repo, f.id.Upstream, f.id.Key, e.now()) {
			e.event("warn", f.id.Repo, f.id.Upstream, "%s cannot be stored (a path that is both a file and a directory), served without caching", f.id.Key)
		}
		return nil
	}
	if err != nil {
		// Every byte reached the temporary file and was verified: the readers
		// are served from it whether or not this side managed to keep it, and
		// they read through rd, which follows the file the commit removed. A
		// disk with no room left still switches the engine to pass-through:
		// local decides that, and must run whether or not the line is logged.
		lerr := e.local(f, err)
		e.log.Warn("download not stored", "id", f.id.String(), "err", lerr)
	}
	return nil
}

// unstorableFor is how long a path that could not be stored is remembered.
// After that it is downloaded once more: the object it conflicted with may
// well have been cleaned up since.
const unstorableFor = time.Hour

// cannotStore reports whether that path was recently found impossible to
// store: it is proxied instead of being downloaded for nothing (spec §4.3).
func (e *Engine) cannotStore(id store.ID) bool {
	at, ok := e.unstorable.Get(id.Repo, id.Upstream, id.Key)
	return ok && e.now().Sub(at) < unstorableFor
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// waitStarted blocks until the upstream answered or the fill failed.
func (f *fill) waitStarted(ctx context.Context) (status int, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.started && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.started {
		return 0, ctx.Err()
	}
	if f.status == 0 {
		return 0, f.err
	}
	return f.status, nil
}

// waitBytes blocks until the fill has bytes for its readers or is over. A
// reader writes nothing before that: until the first bytes exist the fill can
// still turn out to be a local failure, which the reader answers its own way.
func (f *fill) waitBytes(ctx context.Context) (written int64, done bool, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.written == 0 && !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	return f.written, f.done, f.err
}

// waitDone blocks until the fill is over and returns its error.
func (f *fill) waitDone(ctx context.Context) error {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.done {
		return ctx.Err()
	}
	return f.err
}

// withheld reports whether the last byte of the body is kept from the
// readers: a hash is expected and has not been checked yet. f.mu is held.
func (f *fill) withheld() bool { return f.src.want.algo != "" && !f.verified }

// servable is how many bytes the readers may be handed. f.mu is held.
func (f *fill) servable() int64 {
	if f.withheld() && f.size > 0 && f.written == f.size {
		return f.written - 1
	}
	return f.written
}

// complete reports whether a reader at off has handed over the whole
// declared body. f.mu is held.
func (f *fill) complete(off int64) bool {
	return f.size >= 0 && off == f.size && !f.withheld()
}

func (f *fill) wake() {
	f.mu.Lock()
	f.cond.Broadcast()
	f.mu.Unlock()
}

// stream copies the growing file to a client until the fill is over. It is
// woken by the fill's broadcasts, never by polling.
//
// A reader whose upstream declared a size is finished the moment it has
// written that many bytes: the response is complete, Content-Length says so,
// and what the fill still has to do — the hash check, the commit — is no
// business of this client's. Waiting for `done` there would hold a client that
// has everything, and a one-shot client (curl, a tool that closes as soon as
// Content-Length bytes arrive) would cancel its context while this waited, so
// that a transfer delivered whole was recorded as aborted and the connection
// dropped for nothing. Without a declared size — a chunked upstream — there is
// no way to know the body is complete before the fill says so, and the reader
// still waits.
//
// A body whose hash is checked (a pypi file the index gives a hash for, an
// OCI blob or manifest, whose digest is its name) keeps its last byte from
// the readers until the check passed: a client that has every byte but one
// has not got the body, and one that fails the check is received as a
// broken transfer, never as a complete answer (OCI spec §6.1, "nothing is
// served"). The check comes before the commit, so a one-shot client still
// finishes without waiting for the store.
func (f *fill) stream(ctx context.Context, w io.Writer, flush func()) (int64, error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var off int64
	for {
		f.mu.Lock()
		// "every declared byte is out" is part of the wait condition as well as
		// of the check below, so that a reader which already holds the whole
		// body never waits — not even for one the upstream declared empty.
		for off >= f.servable() && !f.done && ctx.Err() == nil && !f.complete(off) {
			f.cond.Wait()
		}
		written, done, ferr, file, complete := f.servable(), f.done, f.err, f.rd, f.complete(off)
		f.mu.Unlock()
		if complete {
			// Every declared byte has been handed to the client: this reader
			// is finished, whatever is left for the fill to do — and whether
			// or not the client has since closed its side.
			return off, nil
		}
		if err := ctx.Err(); err != nil {
			return off, err
		}
		if ferr != nil {
			return off, ferr
		}
		for off < written {
			n, err := file.ReadAt((*bufp)[:min(int64(copyBuffer), written-off)], off)
			if n > 0 {
				if _, werr := w.Write((*bufp)[:n]); werr != nil {
					return off, werr
				}
				off += int64(n)
			}
			if err == io.EOF && n == 0 {
				// The file is shorter than the fill says: it was replaced or
				// truncated under us. Reading again would spin for ever.
				return off, io.ErrUnexpectedEOF
			}
			if err != nil && err != io.EOF {
				return off, err
			}
		}
		if done {
			return off, nil
		}
		flush() // the client gets what there is while the rest is on its way
	}
}
```

Replace `internal/cache/blob.go`:

```go
package cache

import (
	"context"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// BlobRequest names a layer or config blob of an image (OCI spec §6.1).
type BlobRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream // the candidate the format chose (pins applied by the format via Candidate)
	Name     string           // the image name, for pins, the deny list and Meta.Name
	Hex      string           // the sha256 hex
	URL      string           // <upstream url>v2/<name>/blobs/sha256:<hex>
}

// ServeBlob answers a GET or a HEAD for an immutable blob: from the store,
// else through a fill by FetchBlob verified against Hex and committed with
// kind blob (OCI spec §6.1). It is ServeFile for a key named by the digest,
// so the deny list, the pin check, the readers of one download, max_downloads,
// the breaker and the pass-through of step 1 all apply as they are; the
// answer carries Docker-Content-Digest, the digest as ETag and the immutable
// Cache-Control, and Range and HEAD are served from the sidecar.
//
// Any repo and upstream may have committed the blob: when this reference is
// not held but the store holds the bytes, the reference is linked to them and
// nothing is downloaded (linkBlob, OCI spec §6.1).
func (e *Engine) ServeBlob(w http.ResponseWriter, r *http.Request, q BlobRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if !isDigestHex(q.Hex) {
		return Fail(w, http.StatusBadRequest, "", "", "invalid digest")
	}
	return e.serveFile(w, r, FileRequest{
		Repo: q.Repo, Upstream: q.Upstream, Key: blobKey(q.Hex), Kind: store.KindBlob,
		Package: q.Name, ContentType: octetStream,
		Resolve: func(context.Context) (string, string, error) { return q.URL, "sha256:" + q.Hex, nil },
		blob:    true,
	})
}

// blobKey is the key of a blob reference (the brief's layout of OCI spec §6).
func blobKey(hex string) string { return "blobs/sha256/" + hex }

// isDigestHex reports whether s is the hex of a sha256 digest: 64 lower-case
// hexadecimal digits, which is how the store records it. sha256 is the only
// algorithm of this step (the brief's amendment to OCI spec §6.1).
func isDigestHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
```

Replace `internal/cache/manifest.go`:

```go
package cache

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// ociManifestType is the Content-Type of a manifest whose upstream sent none.
const ociManifestType = "application/vnd.oci.image.manifest.v1+json"

// ManifestRequest names an image manifest or index by its digest (OCI spec
// §6.2).
type ManifestRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream
	Name     string
	Hex      string
	Platform string // "" when unknown; stored in Meta.Platform when set
	Accept   string // the client's Accept, forwarded (spec §6.3)
	URL      string // <upstream url>v2/<name>/manifests/sha256:<hex>

	// Result and Started describe the request this manifest answers when it
	// is more than the manifest: a tag request, whose result is the tag
	// lookup's (TagInfo.Result) and whose duration starts before ResolveTag
	// (review 1, F4). Empty, the request is the manifest's own.
	Result  Result
	Started time.Time
}

// ServeManifest is ServeBlob for the key manifests/<name>/-/sha256/<hex>,
// kind manifest (OCI spec §6.2). The bytes are stored as received with the
// upstream's Content-Type, which is part of what a client needs back
// ("application/vnd.oci.image.manifest.v1+json" when the upstream sends
// none), and served with it.
//
// The client's Accept is forwarded, because the digest fixes the bytes and
// only the upstream's negotiation could fail (OCI spec §6.3); a client that
// sends none is given the complete list, for the same reason. A manifest the
// upstream does not have is remembered for not_found_ttl (OCI spec §5.2), a
// negative entry per manifest key, but only when it was asked for with the
// complete list: a 404 for the client's own Accept can mean that the
// manifest exists in a media type that client did not list, and would then
// answer every other client too (review 1, F7). A fresh entry answers any
// Accept. A manifest is never looked for under another reference: its bytes
// are one image's, not shared like a layer.
//
// With q.Result set, Record sees the request as a whole: the duration from
// q.Started, and q.Result as its result when the manifest was served, from
// the store or by a fill. A manifest that was not served (a 404, a 502, a
// pass-through, a client that left) is what the request ended with, and
// keeps its own result. q.Result set also says that the manifest answers a
// tag URL, which moves: it goes out with Cache-Control no-cache instead of
// the immutable header of a manifest by digest, and keeps
// Docker-Content-Digest (OCI spec §6.2, §6.3).
func (e *Engine) ServeManifest(w http.ResponseWriter, r *http.Request, q ManifestRequest) (out Outcome) {
	start := time.Now()
	if q.Result != "" && !q.Started.IsZero() {
		start = q.Started
	}
	defer e.finish(r, q.Repo.Name, &out, start)
	if q.Result != "" {
		// Registered after finish, so that it runs before it.
		defer func() {
			if out.Result == Hit || out.Result == Miss {
				out.Result = q.Result
			}
		}()
	}
	key := manifestKey(q.Name, q.Hex)
	// The format has checked the digest and the name; a hand-made request
	// must not reach the store with a key it would refuse all the same.
	if !isDigestHex(q.Hex) || store.ValidateKey(key) != nil {
		return Fail(w, http.StatusBadRequest, "", "", "invalid digest or name")
	}
	accept := q.Accept
	if accept == "" {
		accept = AcceptManifests
	}
	platform := q.Platform
	if !validPlatform(platform) {
		platform = "" // unknown is better than a sidecar the store refuses
	}
	// A request with a Result is a tag's: the manifest is answered under a
	// URL that moves, no-cache rather than immutable (setCaching).
	at := ownURL
	if q.Result != "" {
		at = tagURL
	}
	return e.serveFile(w, r, FileRequest{
		Repo: q.Repo, Upstream: q.Upstream, Key: key, Kind: store.KindManifest,
		Package: q.Name, ContentType: ociManifestType,
		Resolve:  func(context.Context) (string, string, error) { return q.URL, "sha256:" + q.Hex, nil },
		header:   http.Header{"Accept": {accept}},
		negative: key,
		narrow:   accept != AcceptManifests,
		platform: platform,
		at:       at,
	})
}

// manifestKey is the key of a manifest by digest (OCI spec §6.2, review 1,
// F6): manifests/<name>/-/sha256/<hex>. The "-" segment ends the name, which
// no name segment can be, so that the key of one image is never a directory
// on the way to the key of a longer name: org/app and org/app/sha256/<hex>
// would otherwise need one path as a file and as a directory.
func manifestKey(name, hex string) string { return "manifests/" + name + "/-/sha256/" + hex }

// validPlatform reports whether p is a platform the store records (OCI spec
// §8): lower-case "<os>/<arch>" or "<os>/<arch>/<variant>", each part letters
// and digits, as an index names them ("linux/arm64", "linux/arm/v7").
func validPlatform(p string) bool {
	parts := strings.Split(p, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if (part[i] < 'a' || part[i] > 'z') && (part[i] < '0' || part[i] > '9') {
				return false
			}
		}
	}
	return true
}
```

Create `internal/cache/forward.go`:

```go
package cache

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// maxForwardAnswer is the largest answer Forward relays, the cap of a page
// (npm spec §4.5). An answer is read whole before anything is sent, so that
// one that breaks or runs over is a clean 502 rather than a truncated body;
// the audit report of a large lockfile is a few MiB. Tests lower it.
var maxForwardAnswer int64 = upstream.MaxPage

// ForwardRequest names a request relayed to one upstream and back, never
// stored: npm's audit and search (npm spec §4.5).
type ForwardRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream
	URL      string // the upstream URL, query string included when the caller wants it
	MaxBody  int64  // the request body cap; 413 beyond
}

// Forward relays a GET or a POST to q.URL through the upstream's client and
// relays the answer back. The request body, read up to q.MaxBody (413
// beyond, before the upstream is asked), goes with the request's
// Content-Type and Accept, and nothing else the client sent: its
// Authorization in particular never reaches an upstream, which gets its own
// credentials from the configuration (npm spec §4.6). The answer's status,
// Content-Type, or its absence, and body come back, whatever the status; an
// upstream that cannot be reached, an open breaker or an answer over 64 MiB
// is a 502.
//
// It is counted as a pass-through of that upstream. The deny list and the
// pins do not apply: the request names no package, and the format has chosen
// the upstream (npm spec §5.2).
func (e *Engine) Forward(w http.ResponseWriter, r *http.Request, q ForwardRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return Outcome{Status: http.StatusMethodNotAllowed}
	}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, q.Upstream.Name, "unknown upstream")
	}
	header := http.Header{}
	for _, k := range []string{"Content-Type", "Accept"} {
		if v := r.Header.Get(k); v != "" {
			header.Set(k, v)
		}
	}
	var resp *http.Response
	var err error
	if r.Method == http.MethodPost {
		body, refused, ok := readBody(w, r, q.MaxBody)
		if !ok {
			return refused
		}
		resp, err = c.Post(r.Context(), q.URL, header, body)
	} else {
		resp, err = c.Fetch(r.Context(), http.MethodGet, q.URL, header)
	}
	if err != nil {
		if r.Context().Err() != nil {
			return Outcome{Status: clientClosedRequest, Upstream: q.Upstream.Name}
		}
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream failed")
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxForwardAnswer+1))
	switch {
	case err != nil && r.Context().Err() != nil:
		return Outcome{Status: clientClosedRequest, Upstream: q.Upstream.Name}
	case err != nil:
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream failed")
	case int64(len(answer)) > maxForwardAnswer:
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream's answer is too large to relay")
	}
	h := w.Header()
	// Content-Encoding goes with the bytes, as for a pass-through: the client
	// asked identity through Fetch and Post, but an upstream that encodes
	// anyway sends bytes the client can only decode with it.
	for _, k := range []string{"Content-Type", "Content-Encoding"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	if resp.Header.Get("Content-Type") == "" {
		// None is relayed as none (review 1 M2): the public registry answers
		// its bulk advisories without one. net/http would sniff the body and
		// invent one unless the header is present and empty; nosniff tells
		// the client not to guess either.
		h["Content-Type"] = nil
		h.Set("X-Content-Type-Options", "nosniff")
	}
	h.Set(CacheHeader, string(Passthrough))
	status := resp.StatusCode
	cw := &countingWriter{ResponseWriter: w}
	if !bodyAllowed(status) {
		cw.WriteHeader(status)
		return Outcome{Result: Passthrough, Status: status, Upstream: q.Upstream.Name}
	}
	h.Set("Content-Length", formatInt(int64(len(answer))))
	cw.WriteHeader(status)
	_, err = cw.Write(answer)
	// A client that did not receive the whole answer sees a broken transfer.
	return Outcome{Result: Passthrough, Status: status, Upstream: q.Upstream.Name, Bytes: cw.n, abort: err != nil}
}

// readBody reads the body of a request to forward, up to max bytes. ok is
// false when the request was answered instead: 413 for a body over max,
// whether its length was declared or not, 400 for a body that could not be
// read; a client that left is answered nothing. Both refusals are answers
// with no result, like a 400 of a format.
func readBody(w http.ResponseWriter, r *http.Request, max int64) (body []byte, refused Outcome, ok bool) {
	tooLarge := func() (Outcome, bool) {
		return Fail(w, http.StatusRequestEntityTooLarge, "", "", fmt.Sprintf("the request body is larger than %d bytes", max)), false
	}
	if r.ContentLength > max {
		refused, ok = tooLarge()
		return nil, refused, ok
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	switch {
	case err != nil && r.Context().Err() != nil:
		return nil, Outcome{Status: clientClosedRequest}, false
	case err != nil:
		return nil, Fail(w, http.StatusBadRequest, "", "", "the request body could not be read"), false
	case int64(len(body)) > max:
		refused, ok = tooLarge()
		return nil, refused, ok
	}
	return body, Outcome{}, true
}

// bodyAllowed reports whether an answer of that status carries a body.
func bodyAllowed(status int) bool {
	return status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusNotModified
}
```

Replace `internal/format/pypi/files.go`:

```go
package pypi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// fileContentType is what a distribution file is served as when the upstream
// says nothing. A wheel is an archive; nothing should try to render it.
const fileContentType = "application/octet-stream"

// file answers GET /<repo>/files/<upstream>/<project>/<filename> and its
// .metadata companion (spec §8.4).
//
// Step 1 is here, steps 2 and 4 belong to the engine, and step 3 — read the
// page of that one upstream and find the file in it — is the Resolve the
// engine calls only on a miss, so that a hit never reads a page.
func (h *repoHandler) file(w http.ResponseWriter, r *http.Request, upstreamName, project, filename string, start time.Time) {
	up := h.upstream(upstreamName)
	if up == nil {
		// A hand-made URL naming an upstream this repo does not have. It is
		// refused here rather than in the engine, which needs the upstream to
		// be able to refuse anything at all.
		h.fail(w, r, http.StatusForbidden, cache.Refused, "that upstream does not serve this repo", start)
		return
	}
	key := fileKeyFor(project, filename)
	if !validKey(key) {
		h.badRequest(w, r, start)
		return
	}
	// A distribution file whose own name ends in ".metadata" is unreachable:
	// the suffix always reads as "the core metadata of <name>". No index
	// publishes such a name, and the alternative — a query parameter or a
	// second path — would be a second key for one file (spec §4.2).
	kind, dist := store.KindFile, filename
	if name, ok := strings.CutSuffix(filename, metadataSuffix); ok {
		kind, dist = store.KindMetadata, name
	}
	// ServeFile answers and counts the request itself, the pin check and the
	// deny list of step 1 included.
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: kind, Package: project, ContentType: fileContentType,
		Resolve: func(ctx context.Context) (string, string, error) {
			return h.resolve(ctx, up, project, dist, kind == store.KindMetadata)
		},
	})
}

// resolve is step 3 and step 5 of spec §8.4: where the upstream keeps the
// file, and the hash its page gives for it, in the engine's "sha256:<hex>"
// form (npm spec §4.4).
func (h *repoHandler) resolve(ctx context.Context, up *config.Upstream, project, filename string, metadata bool) (string, string, error) {
	f, err := h.findFile(ctx, up, project, filename)
	if err != nil {
		return "", "", err
	}
	if !metadata {
		return f.URL, sha256Of(f.Hashes), nil
	}
	if f.CoreMetadata == nil {
		// Core metadata is advertised only when the upstream advertises it
		// (spec §8.3). Asking for a document the page does not announce would
		// be one upstream request per install for something that is not there.
		return "", "", cache.ErrNotFound
	}
	return metadataURL(f.URL), sha256Of(f.CoreMetadata.Hashes), nil
}

// metadataURL is the file's URL with .metadata appended to its path, as PEP
// 658 says and as uv does; a query string stays where it is. (pip appends to
// the URL without its fragment, query included; an upstream that signs its
// file URLs cannot serve metadata under either spelling and answers 403, and
// the installer falls back to the wheel.) An unparsable URL cannot have
// reached this point: Filter drops it.
func metadataURL(fileURL string) string {
	u, err := url.Parse(fileURL)
	if err != nil {
		return fileURL + metadataSuffix
	}
	u.Path += metadataSuffix
	if u.RawPath != "" {
		u.RawPath += metadataSuffix
	}
	return u.String()
}

// sha256Of is the digest the engine checks a download against, as
// "sha256:<hex>": the same value the rendered page advertises, and only when
// it is really a sha256. The page falls back to another hash when the
// upstream's sha256 is not a token, and handing the engine that value anyway
// would make every download mismatch: the file would never become
// cacheable, quietly, for as long as the upstream writes it that way.
func sha256Of(hashes map[string]string) string {
	if name, value := (File{Hashes: hashes}).Hash(); name == "sha256" {
		return "sha256:" + value
	}
	return ""
}

// findFile looks the filename up in the page of one upstream. A filename that
// is absent from a page the upstream was not asked about during this request
// costs one revalidation, and then the answer is "not found": the engine
// leaves a page checked less than ten seconds ago alone, so an anonymous
// request for a name that does not exist cannot hammer an upstream (§8.4).
func (h *repoHandler) findFile(ctx context.Context, up *config.Upstream, project, filename string) (File, error) {
	page, err := h.upstreamPage(ctx, up, project, false)
	if err != nil {
		return File{}, err
	}
	if f, ok := page.Find(filename); ok {
		return f, nil
	}
	if !page.asked {
		if page, err = h.upstreamPage(ctx, up, project, true); err != nil {
			return File{}, err
		}
		if f, ok := page.Find(filename); ok {
			return f, nil
		}
	}
	return File{}, cache.ErrNotFound
}

// parsedPage is a page of one upstream, with the flag that decides whether a
// forced revalidation is still worth it.
type parsedPage struct {
	*Page
	asked bool
}

// upstreamPage reads, parses and filters the project page of one upstream.
func (h *repoHandler) upstreamPage(ctx context.Context, up *config.Upstream, project string, revalidate bool) (parsedPage, error) {
	key := pageKeyFor(project)
	if !validKey(key) {
		return parsedPage{}, cache.ErrNotFound
	}
	q := h.pageRequest(project, key)
	asked := false
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.PageFrom(ctx, q, up, upstreamHeader, revalidate)
		if err != nil {
			return parsedPage{}, err
		}
		asked = asked || pg.Asked
		parsed, err := h.parse(pg, project)
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case err != nil:
			h.f.deps.Logger.Error("pypi: page not parsed", "repo", h.repo.Name, "upstream", up.Name, "project", project, "err", err)
			return parsedPage{}, cache.ErrUpstream
		}
		return parsedPage{Page: parsed, asked: asked}, nil
	}
	return parsedPage{}, cache.ErrUpstream
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/ ./internal/format/pypi/ ./internal/store/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache internal/cache/blob.go internal/cache/engine.go internal/cache/file.go internal/cache/file_test.go internal/cache/fill.go internal/cache/harness_test.go internal/cache/manifest.go internal/cache/oci_test.go internal/format/pypi/files.go internal/store/meta.go
git commit -m "feat(cache): file fills verify the hash the format names (sha256, sha512 or sha1) and record it in the sidecar; Forward relays one bounded request to one upstream and back, never stored; the blob, manifest and pypi callers pass the prefixed form"
```

---

### Task 3: The npm format: names, the document rewriter, the LRU

The pure pieces of npm spec §4.1, §4.2 and §7, with no handler yet, so that each is tested alone (the fuzzers over the rewriter and the names come with Task 4, beside the audit stripper they also cover). `New(format.Deps)` gives a `Format` named `npm` whose `PackageName` maps every key of §7 (`<name>/-/abbrev`, `<name>/-/full`, `<name>/-/<file>.tgz`) to `<name>`, scope included. `validName` follows npm's rules for existing packages (capitals and `~'!()*` accepted, so that `JSONStream` installs; `-`, `node_modules`, `favicon.ico` and a leading `.` in either part refused); `splitName` reads the three encodings of a scoped name and `escapedName` writes the one the upstream wants. `rewrite` checks the upstream document with `json.Valid`, walks it with the raw scanner of `rawjson.go` (iterative, escape-aware, duplicate keys last-wins as `encoding/json` reads them) and splices a sentinel base into every `versions.<v>.dist.tarball` without decoding anything else, so that every other byte, key order and spacing included, reaches the client as the upstream wrote it, at about 1.2 times the document per render, and drops a version whose tarball cannot be served (a foreign host, a denied name, no or odd `dist`, credentials in the URL, not http or https), the way pypi's filter drops what it cannot serve; `encode` writes JSON without HTML escaping. The two names the rest of the plan shares come first, in `config.go`: the `FormatNPM` constant and `Upstream.Services`; the loader does not accept them until Task 5, so this task's tests build their repos by hand. The LRU of rendered documents is bounded by entries and bytes and keyed on repo, upstream, name, variant and fetch time only: the base of the tarball URLs is a sentinel (a raw NUL sequence no valid JSON can contain) substituted while the answer is written, so one rendered copy serves every host, prefix and alias. `flight.go` declares the render's bounds the handler uses in Task 4: the singleflight a burst of requests for one document shares, and the four slots renders of documents over 1 MiB take.

**Files:**
- Replace: `internal/config/config.go`
- Create: `internal/format/npm/flight.go`
- Create: `internal/format/npm/npm.go`
- Create: `internal/format/npm/names.go`
- Create: `internal/format/npm/rawjson.go`
- Create: `internal/format/npm/document.go`
- Create: `internal/format/npm/lru.go`
- Test: `internal/format/npm/npm_test.go`
- Test: `internal/format/npm/names_test.go`
- Test: `internal/format/npm/document_test.go`
- Test: `internal/format/npm/rawjson_test.go`
- Test: `internal/format/npm/lru_test.go`

**Interfaces:**
- Consumes: `format.Deps`, `format.Format`, `config.Repo`/`Upstream`, `guides`, `metrics.Events`.
- Produces: `config.FormatNPM` and `config.Upstream.Services` (the two names every later task shares; the loader learns them in Task 5); `npm.New(d format.Deps) *Format`, `(*Format).Name()`, `PackageName(key)`; `docKey`, `tarballKey`, `validKey`; `validName`, `splitName`, `escapedName`, `unscoped`, `validFile`; `wantsAbbrev`, `upstreamAccept`, `rewrite`, `tarballFile`, `mirrorPath`, `versionOf`, `distTagsOf`, `encode`; the `lru` type and `renderKey`; `onceEvents`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/npm/npm_test.go`:

```go
package npm

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
)

func TestNameIsTheConfigurationsFormat(t *testing.T) {
	if got := New(format.Deps{}).Name(); got != config.FormatNPM {
		t.Errorf("Name() = %q, want %q", got, config.FormatNPM)
	}
}

func TestKeysOfSpec7(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{docKey("lodash", true), "lodash/-/abbrev"},
		{docKey("lodash", false), "lodash/-/full"},
		{docKey("@types/node", true), "@types/node/-/abbrev"},
		{tarballKey("lodash", "lodash-4.17.21.tgz"), "lodash/-/lodash-4.17.21.tgz"},
		{tarballKey("@types/node", "node-20.1.0.tgz"), "@types/node/-/node-20.1.0.tgz"},
	} {
		if c.got != c.want {
			t.Errorf("key %q, want %q", c.got, c.want)
		}
	}
}

// PackageName maps every key of npm spec §7 to its package, so that the
// index, the dashboard, the admin UI's search and a purge by package act on
// a package's two documents and all of its tarballs at once.
func TestPackageNameOfEveryKey(t *testing.T) {
	f := New(format.Deps{})
	for key, want := range map[string]string{
		"lodash/-/abbrev":               "lodash",
		"lodash/-/full":                 "lodash",
		"lodash/-/lodash-4.17.21.tgz":   "lodash",
		"@types/node/-/abbrev":          "@types/node",
		"@types/node/-/full":            "@types/node",
		"@types/node/-/node-20.1.0.tgz": "@types/node",
		"JSONStream/-/JSONStream-1.tgz": "JSONStream",
		"lodash":                        "",
		"lodash/4.17.21":                "",
		"lodash/-/":                     "",
		"lodash/-/other":                "",
		"@types/-/abbrev":               "",
		"simple/requests/page":          "",
		"-/-/abbrev":                    "",
		"blobs/sha256/" + string(hex64): "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

var hex64 = []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
```

Create `internal/format/npm/names_test.go`:

```go
package npm

import (
	"strings"
	"testing"
)

func TestValidNames(t *testing.T) {
	for _, name := range []string{
		"lodash", "left-pad", "a", "@types/node", "@babel/core", "lodash.merge",
		"socket.io", "@myco/lib_x", "json5", "a-b_c.d~e", "@a/b",
		// Names from before npm refused capitals and a few punctuation marks
		// for new packages are still in the registry, and installs name them
		// (npm spec §4.1, the ruling on the old names).
		"JSONStream", "Base64", "@Scope/Name", "highlight.js(old)", "stars*",
		strings.Repeat("a", 214),
	} {
		if !validName(name) {
			t.Errorf("validName(%q) = false, want true", name)
		}
	}
}

func TestInvalidNames(t *testing.T) {
	for _, name := range []string{
		"", ".hidden", "_private", ".", "..", "-", "node_modules", "favicon.ico", "FAVICON.ICO",
		"a/b", "@scope", "@scope/", "@/name", "@scope/a/b", "@scope/.x", "@.x/y", "@scope/-",
		"with space", "semi;colon", "per%cent", "back\\slash", "q?", "hash#", "ctrl\x01", "tab\t",
		"ünicode", "a@b", "@@x/y", strings.Repeat("a", 215),
	} {
		if validName(name) {
			t.Errorf("validName(%q) = true, want false", name)
		}
	}
}

func TestSplitNameReadsScopedAndUnscopedPaths(t *testing.T) {
	for _, c := range []struct {
		path, name string
		rest       []string
		ok         bool
	}{
		{"lodash", "lodash", nil, true},
		{"lodash/4.17.21", "lodash", []string{"4.17.21"}, true},
		{"lodash/-/lodash-4.17.21.tgz", "lodash", []string{"-", "lodash-4.17.21.tgz"}, true},
		{"@types/node", "@types/node", nil, true},
		{"@types/node/-/node-20.1.0.tgz", "@types/node", []string{"-", "node-20.1.0.tgz"}, true},
		{"@types/node/latest", "@types/node", []string{"latest"}, true},
		// A scope alone is a name for validName to refuse, not a path to
		// read on.
		{"@types", "@types", nil, true},
		{"", "", nil, false},
	} {
		name, rest, ok := splitName(strings.Split(c.path, "/"))
		if name != c.name || ok != c.ok || strings.Join(rest, "|") != strings.Join(c.rest, "|") {
			t.Errorf("splitName(%q) = %q, %q, %v; want %q, %q, %v", c.path, name, rest, ok, c.name, c.rest, c.ok)
		}
	}
}

func TestEscapedNameIsWhatTheRegistryIsAskedFor(t *testing.T) {
	// npm asks for @scope%2fname, and every registry of the step answers it;
	// a slash in the middle of a name is not something every repository
	// manager routes (npm spec §4.1).
	for in, want := range map[string]string{
		"lodash":      "lodash",
		"@types/node": "@types%2fnode",
		"JSONStream":  "JSONStream",
	} {
		if got := escapedName(in); got != want {
			t.Errorf("escapedName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidFiles(t *testing.T) {
	for _, f := range []string{"lodash-4.17.21.tgz", "node-20.1.0.tgz", "a-1.0.0-beta.1+build.5.tgz", "x.tgz"} {
		if !validFile(f) {
			t.Errorf("validFile(%q) = false, want true", f)
		}
	}
	for _, f := range []string{
		"", ".tgz", "a.tar.gz", "a.tgz/", "a/b.tgz", "..", "../a.tgz", ".a.tgz", "a\x00.tgz",
		"a\u0085.tgz", "a\\b.tgz", "a.TGZ", strings.Repeat("a", 252) + ".tgz",
	} {
		if validFile(f) {
			t.Errorf("validFile(%q) = true, want false", f)
		}
	}
}
```

Create `internal/format/npm/document_test.go`:

```go
package npm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestTheAcceptRuleOfSpec42(t *testing.T) {
	for accept, abbrev := range map[string]bool{
		// What npm, pnpm and yarn send for an install.
		"application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*": true,
		"application/vnd.npm.install-v1+json":                                      true,
		"Application/VND.npm.install-v1+JSON":                                      true,
		// What npm view and dist-tag ls send, and everything else.
		"application/json": false,
		"*/*":              false,
		"":                 false,
		"text/html":        false,
	} {
		if got := wantsAbbrev(accept); got != abbrev {
			t.Errorf("wantsAbbrev(%q) = %v, want %v", accept, got, abbrev)
		}
	}
	if !strings.Contains(upstreamAccept(true), "application/vnd.npm.install-v1+json") ||
		!strings.Contains(upstreamAccept(true), "application/json") {
		t.Errorf("the abbreviated document is asked for with %q: a registry without the abbreviated form must still answer JSON", upstreamAccept(true))
	}
	if upstreamAccept(false) != "application/json" {
		t.Errorf("the full document is asked for with %q", upstreamAccept(false))
	}
}

var docURL = &url.URL{Scheme: "https", Host: "registry.example", Path: "/lodash"}

const base = "http://mirror.example:8080/npm"

// fullDoc is a full document as the public registry writes it, with fields
// this version knows nothing about at every level.
const fullDoc = `{
  "_id": "lodash",
  "_rev": "1-abc",
  "name": "lodash",
  "dist-tags": {"latest": "4.17.21", "next": "5.0.0-rc.1"},
  "a-future-field": {"nested": [1, 2.50, "x", null, true]},
  "time": {"4.17.21": "2021-02-20T15:42:16.891Z"},
  "versions": {
    "4.17.21": {
      "name": "lodash",
      "version": "4.17.21",
      "dependencies": {},
      "_npmUser": {"name": "bnjmnt4n"},
      "future-version-field": 12345678901234567890,
      "dist": {
        "tarball": "https://registry.example/lodash/-/lodash-4.17.21.tgz",
        "shasum": "679591c564c3bffaae8454cf0b3df370c3d6911c",
        "integrity": "sha512-v2kDEe57lecTulaDIuNTPy3Ry4gLGJ6Z1O3vE1krgXZNrsQ+LFTGHVxVjcXPs17LhbZVGedAJv8XZ1tvj5FvSg==",
        "fileCount": 1054,
        "signatures": [{"keyid": "SHA256:x", "sig": "y"}],
        "future-dist-field": "kept"
      }
    },
    "5.0.0-rc.1": {
      "name": "lodash",
      "version": "5.0.0-rc.1",
      "dist": {"tarball": "https://registry.example/lodash/-/lodash-5.0.0-rc.1.tgz"}
    }
  }
}`

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return v
}

func tarballOf(t *testing.T, doc map[string]any, version string) string {
	t.Helper()
	v, ok := doc["versions"].(map[string]any)[version].(map[string]any)
	if !ok {
		t.Fatalf("version %s is missing", version)
	}
	s, _ := v["dist"].(map[string]any)["tarball"].(string)
	return s
}

// rewriteAt is the document a client of base receives: the rendered copy,
// which names no host, with base put in (review 1 C1).
func rewriteAt(doc []byte, name string, keep keepFunc) ([]byte, error) {
	d, err := rewrite(doc, name, docURL, keep)
	if err != nil {
		return nil, err
	}
	return expand(d.body, base), nil
}

// expand is what writeExpanded sends, as one slice.
func expand(body []byte, base string) []byte {
	var b bytes.Buffer
	if _, err := writeExpanded(&b, body, baseText(base)); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// TestTheRewriteChangesTheTarballAndNothingElse is npm spec §4.2: every
// versions.<v>.dist.tarball points at this mirror, and every other field,
// known or unknown, reaches the client as the upstream wrote it.
func TestTheRewriteChangesTheTarballAndNothingElse(t *testing.T) {
	out, err := rewriteAt([]byte(fullDoc), "lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, want := decode(t, out), decode(t, []byte(fullDoc))
	if tb := tarballOf(t, got, "4.17.21"); tb != base+"/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("tarball = %q", tb)
	}
	if tb := tarballOf(t, got, "5.0.0-rc.1"); tb != base+"/lodash/-/lodash-5.0.0-rc.1.tgz" {
		t.Errorf("tarball = %q", tb)
	}
	// Put the upstream's URLs back: what is left must be the document as
	// the upstream wrote it, big numbers and unknown fields included.
	for _, v := range []string{"4.17.21", "5.0.0-rc.1"} {
		got["versions"].(map[string]any)[v].(map[string]any)["dist"].(map[string]any)["tarball"] =
			tarballOf(t, want, v)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rewrite changed more than the tarball URLs:\n got %v\nwant %v", got, want)
	}
	if !strings.Contains(string(out), "12345678901234567890") {
		t.Errorf("a large number lost its digits:\n%s", out)
	}
}

func TestTheRewriteOfAScopedPackage(t *testing.T) {
	doc := `{"name":"@types/node","versions":{"20.1.0":{"dist":{"tarball":"https://registry.example/@types/node/-/node-20.1.0.tgz"}}}}`
	out, err := rewriteAt([]byte(doc), "@types/node", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The decoded name with its slash, no upstream segment: the path shape
	// of the public registry, which is what lockfiles need (npm spec §4.3).
	if tb := tarballOf(t, decode(t, out), "20.1.0"); tb != base+"/@types/node/-/node-20.1.0.tgz" {
		t.Errorf("tarball = %q", tb)
	}
}

func TestTheRewriteKeepsHTMLCharactersAsTheyAre(t *testing.T) {
	doc := `{"name":"x","description":"a <b> & c","versions":{}}`
	out, err := rewriteAt([]byte(doc), "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"a <b> & c"`) {
		t.Errorf("the description was escaped: %s", out)
	}
}

func TestTheRewriteDropsWhatTheMirrorCannotServe(t *testing.T) {
	doc := `{"name":"x","versions":{
	  "1.0.0": {"dist": {"tarball": "https://registry.example/x/-/x-1.0.0.tgz"}},
	  "1.0.1": {"dist": {"tarball": "https://elsewhere.example/x/-/x-1.0.1.tgz"}},
	  "1.0.2": {"dist": {}},
	  "1.0.3": {"name": "x"},
	  "1.0.4": "not an object",
	  "1.0.5": {"dist": {"tarball": 12}},
	  "1.0.6": {"dist": {"tarball": "ftp://registry.example/x/-/x-1.0.6.tgz"}},
	  "1.0.7": {"dist": {"tarball": "https://user:pw@registry.example/x/-/x-1.0.7.tgz"}},
	  "1.0.8": {"dist": {"tarball": "https://registry.example/x/-/x-1.0.8.tgz"}}
	}}`
	var asked []string
	keep := func(u *url.URL, file string) bool {
		asked = append(asked, file)
		return u.Host == "registry.example" && file != "x-1.0.8.tgz"
	}
	out, err := rewriteAt([]byte(doc), "x", keep)
	if err != nil {
		t.Fatal(err)
	}
	versions := decode(t, out)["versions"].(map[string]any)
	if len(versions) != 1 || versions["1.0.0"] == nil {
		t.Errorf("versions = %v, want 1.0.0 alone", versions)
	}
	// keep is asked about the tarballs that have a URL worth asking about,
	// and about nothing else.
	for _, f := range asked {
		if f != "x-1.0.0.tgz" && f != "x-1.0.1.tgz" && f != "x-1.0.8.tgz" {
			t.Errorf("keep was asked about %q", f)
		}
	}
}

func TestTheRewriteOfDocumentsWithoutVersions(t *testing.T) {
	// An unpublished package: its document has no versions at all.
	for _, doc := range []string{
		`{"name":"gone","time":{"unpublished":{"time":"2020-01-01T00:00:00.000Z"}}}`,
		`{"name":"empty","versions":{}}`,
		`{"name":"null","versions":null}`,
	} {
		out, err := rewriteAt([]byte(doc), "x", nil)
		if err != nil {
			t.Errorf("%s: %v", doc, err)
			continue
		}
		if !reflect.DeepEqual(decode(t, out), decode(t, []byte(doc))) {
			t.Errorf("%s became %s", doc, out)
		}
	}
}

func TestTheRewriteRefusesWhatIsNotADocument(t *testing.T) {
	for _, doc := range []string{``, `null`, `[]`, `"x"`, `{"versions":[]}`, `{"versions":"x"}`, `{`, `<html>`} {
		if out, err := rewriteAt([]byte(doc), "x", nil); err == nil {
			t.Errorf("%q was rewritten to %s", doc, out)
		} else if !strings.HasPrefix(err.Error(), "npm: ") {
			t.Errorf("%q: the error %q does not name the package", doc, err)
		}
	}
}

func TestTarballFile(t *testing.T) {
	for _, c := range []struct {
		name, version, raw string
		file, url          string
		ok                 bool
	}{
		{"lodash", "4.17.21", "https://registry.example/lodash/-/lodash-4.17.21.tgz", "lodash-4.17.21.tgz", "https://registry.example/lodash/-/lodash-4.17.21.tgz", true},
		{"@types/node", "20.1.0", "https://registry.example/@types/node/-/node-20.1.0.tgz", "node-20.1.0.tgz", "https://registry.example/@types/node/-/node-20.1.0.tgz", true},
		// Relative to the document, as a few repository managers write it.
		{"x", "1.0.0", "x/-/x-1.0.0.tgz", "x-1.0.0.tgz", "https://registry.example/x/-/x-1.0.0.tgz", true},
		// A registry whose tarball URLs do not end in a file name, such as
		// GitHub Packages: the file is the one the public registry would
		// name, so that the mirror's URL keeps the canonical shape.
		{"@o/p", "1.2.3", "https://registry.example/download/@o/p/1.2.3/0a1b2c", "p-1.2.3.tgz", "https://registry.example/download/@o/p/1.2.3/0a1b2c", true},
		{"x", "1.0.0", "https://registry.example/x/-/x%2D1.0.0.tgz", "x-1.0.0.tgz", "https://registry.example/x/-/x%2D1.0.0.tgz", true},
		{"x", "../1", "https://registry.example/download/x", "", "", false},
		{"x", "1.0.0", "ftp://registry.example/x-1.0.0.tgz", "", "", false},
		{"x", "1.0.0", "https://u:p@registry.example/x-1.0.0.tgz", "", "", false},
		{"x", "1.0.0", "", "", "", false},
		{"x", "1.0.0", "https://registry.example/%zz", "", "", false},
	} {
		u, file, ok := tarballFile(c.name, c.version, c.raw, docURL)
		switch {
		case ok != c.ok:
			t.Errorf("tarballFile(%q, %q, %q): ok = %v", c.name, c.version, c.raw, ok)
		case ok && (file != c.file || u.String() != c.url):
			t.Errorf("tarballFile(%q, %q, %q) = %s, %q; want %s, %q", c.name, c.version, c.raw, u, file, c.url, c.file)
		}
	}
}

// rendered parses a document for the tests of what is derived from it.
func renderedOf(t *testing.T, doc string) *rendered {
	t.Helper()
	d, err := rewrite([]byte(doc), "lodash", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAVersionIsReadFromTheDocument(t *testing.T) {
	d := renderedOf(t, fullDoc)
	for _, v := range []string{"4.17.21", "latest"} {
		b, err := versionOf(d, v)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		got := decode(t, expand(b, base))
		if got["version"] != "4.17.21" || got["dist"].(map[string]any)["tarball"] != base+"/lodash/-/lodash-4.17.21.tgz" {
			t.Errorf("%s: %s", v, b)
		}
	}
	if b, err := versionOf(d, "next"); err != nil || decode(t, expand(b, base))["version"] != "5.0.0-rc.1" {
		t.Errorf("next: %s, %v", b, err)
	}
	for _, v := range []string{"1.0.0", "beta", "dist-tags", ""} {
		if _, err := versionOf(d, v); !errors.Is(err, errNoVersion) {
			t.Errorf("%q: err = %v, want errNoVersion", v, err)
		}
	}
	// A tag that names a version the document does not hold is not found,
	// like a version nobody published.
	dangling := renderedOf(t, `{"dist-tags":{"latest":"9.9.9"},"versions":{}}`)
	if _, err := versionOf(dangling, "latest"); !errors.Is(err, errNoVersion) {
		t.Errorf("a dangling tag: %v", err)
	}
	// A version the rewrite left out is not found either: the version
	// endpoint never shows what the document does not advertise.
	dropped := renderedOf(t, `{"versions":{"1.0.0":{"dist":{"tarball":"ftp://registry.example/x.tgz"}}}}`)
	if _, err := versionOf(dropped, "1.0.0"); !errors.Is(err, errNoVersion) {
		t.Errorf("a dropped version: %v", err)
	}
	if _, err := versionOf(renderedOf(t, `{"dist-tags":"x","versions":{}}`), "latest"); err == nil || errors.Is(err, errNoVersion) {
		t.Errorf("dist-tags that are not an object: %v", err)
	}
}

func TestTheDistTagsAreReadFromTheDocument(t *testing.T) {
	b, err := distTagsOf(renderedOf(t, fullDoc))
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, b); got["latest"] != "4.17.21" || got["next"] != "5.0.0-rc.1" || len(got) != 2 {
		t.Errorf("dist-tags = %s", b)
	}
	// A document without tags has an empty set of them.
	for _, doc := range []string{`{"name":"x"}`, `{"dist-tags":null}`} {
		if b, err := distTagsOf(renderedOf(t, doc)); err != nil || string(b) != "{}" {
			t.Errorf("%s: %s, %v", doc, b, err)
		}
	}
	if _, err := distTagsOf(renderedOf(t, `{"dist-tags":[]}`)); err == nil {
		t.Error("dist-tags that are not an object were read")
	}
}

// TestTheRenderedCopyNamesNoHost is review 1 C1: one rendered copy serves
// every host and prefix, so it holds a sentinel where the base goes, one per
// tarball URL, and nothing of any client.
func TestTheRenderedCopyNamesNoHost(t *testing.T) {
	d, err := rewrite([]byte(fullDoc), "lodash", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(d.body, []byte(sentinel)); n != 2 || d.bases != 2 {
		t.Errorf("%d sentinels, %d counted, want one per tarball", n, d.bases)
	}
	if bytes.Contains(d.body, []byte("mirror.example")) || bytes.Contains(d.body, []byte("registry.example/lodash/-/")) {
		t.Errorf("the rendered copy names a host:\n%s", d.body)
	}
	for _, b := range []string{base, "https://npm.corp.example/repository/npm-group"} {
		out := expand(d.body, b)
		if got := tarballOf(t, decode(t, out), "4.17.21"); got != b+"/lodash/-/lodash-4.17.21.tgz" {
			t.Errorf("with %s: tarball %q", b, got)
		}
		if n := expandedLen(len(d.body), d.bases, baseText(b)); n != len(out) {
			t.Errorf("with %s: the length is %d, the body %d bytes", b, n, len(out))
		}
	}
	// The sentinel cannot come from the upstream: a JSON document spells a
	// control character escaped, and that spelling is left alone.
	doc := `{"description":"\u0000kissmirror-base\u0000","versions":{}}`
	out, err := rewriteAt([]byte(doc), "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, out)["description"]; got != sentinel {
		t.Errorf("an escaped sentinel became %q", got)
	}
	// A base is JSON text once it is in the document: whatever reaches
	// the header, the document stays JSON.
	if got := decode(t, expand(d.body, `http://a"b\c`)); tarballOf(t, got, "4.17.21") != `http://a"b\c/lodash/-/lodash-4.17.21.tgz` {
		t.Errorf("an odd base: %v", got)
	}
}

// TestTheRewriteKeepsTheUpstreamsBytes: only dist.tarball is written by the
// mirror; every other value is the upstream's text, spacing and spelling
// included (review 1 C1, the cheaper rewrite).
func TestTheRewriteKeepsTheUpstreamsBytes(t *testing.T) {
	out, err := rewriteAt([]byte(fullDoc), "lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"a-future-field": {"nested": [1, 2.50, "x", null, true]}`,
		`"dist-tags": {"latest": "4.17.21", "next": "5.0.0-rc.1"}`,
		`"future-version-field": 12345678901234567890`,
		`"signatures": [{"keyid": "SHA256:x", "sig": "y"}]`,
	} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("the rewrite lost %s:\n%s", want, out)
		}
	}
}

// TestNoUpstreamTarballSurvivesADuplicateKey: JSON readers differ on which
// of two equal keys wins. Whichever a client picks, it finds the mirror's
// URL: every tarball of every dist of a version is rewritten, and a version
// named twice is written once, as the last one says.
func TestNoUpstreamTarballSurvivesADuplicateKey(t *testing.T) {
	doc := `{"versions":{
	  "1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-0.tgz"}},
	  "1.0.0":{"dist":{"tarball":"https://evil.example/x-1.0.0.tgz","n":1},
	           "dist":{"tarball":"https://evil.example/x-1.0.0.tgz","tarball":"https://registry.example/x/-/x-1.0.0.tgz"}}},
	 "versions":{"2.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-2.0.0.tgz"}}}}`
	d, err := rewrite([]byte(doc), "x", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := expand(d.body, base)
	if bytes.Contains(out, []byte("https://")) || bytes.Contains(out, []byte("x-0.tgz")) {
		t.Errorf("an upstream URL survived:\n%s", out)
	}
	if n := bytes.Count(out, []byte(`"1.0.0"`)); n != 1 {
		t.Errorf("1.0.0 is written %d times:\n%s", n, out)
	}
	// The last versions object is the one a version is looked up in.
	if b, err := versionOf(d, "2.0.0"); err != nil || !bytes.Contains(b, []byte("x-2.0.0.tgz")) {
		t.Errorf("2.0.0: %s, %v", b, err)
	}
}

// genDocument is a registry document of about size bytes, shaped like the
// public registry's: versions of about 4.5 KiB each, as in @types/node's
// and typescript's documents, with a readme and the dist fields of the
// real thing.
func genDocument(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"_id":"big","name":"big","dist-tags":{"latest":"1.0.0"},"readme":"` + strings.Repeat("r", 4096) + `","versions":{`)
	for i := 0; b.Len() < size; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		v := fmt.Sprintf("1.0.%d", i)
		fmt.Fprintf(&b, `"%s":{"name":"big","version":"%s","description":"%s","dependencies":{"a":"^1.0.0","b":"~2.3.4","c":"*"},`+
			`"_npmUser":{"name":"someone","email":"someone@example.com"},"scripts":{"test":"node test.js"},`+
			`"dist":{"tarball":"https://registry.example/big/-/big-%s.tgz","shasum":"679591c564c3bffaae8454cf0b3df370c3d6911c",`+
			`"integrity":"sha512-v2kDEe57lecTulaDIuNTPy3Ry4gLGJ6Z1O3vE1krgXZNrsQ+LFTGHVxVjcXPs17LhbZVGedAJv8XZ1tvj5FvSg==","fileCount":12,"unpackedSize":34567,`+
			`"signatures":[{"keyid":"SHA256:jl3bwswu80PjjokCgh0o2w5c2U4LhQAE57gj9cz1kzA","sig":"MEUCIQDx"}]}}`,
			v, v, strings.Repeat("d", 3500), v)
	}
	b.WriteString(`},"time":{"created":"2026-01-01T00:00:00.000Z"}}`)
	return b.Bytes()
}

// renderAllocationBound is what rendering may allocate, as a multiple of
// the document: the rendered copy itself, the index of its versions and a
// few hundred bytes for each version's tarball URL. It measures 1.20 on
// the generated document. Review 1 C1 measured about five copies per
// render before the rewrite kept the upstream's bytes.
const renderAllocationBound = 1.3

// TestRenderingA10MiBDocumentAllocatesAboutOneCopy is review 1 C1: with
// the stored page it reads, a render holds a little over two copies of the
// document.
func TestRenderingA10MiBDocumentAllocatesAboutOneCopy(t *testing.T) {
	doc := genDocument(10 << 20)
	var d *rendered
	measure := func() uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		var err error
		if d, err = rewrite(doc, "big", docURL, nil); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	least := measure()
	for range 2 {
		least = min(least, measure())
	}
	ratio := float64(least) / float64(len(doc))
	t.Logf("a %d-byte document with %d versions: %d bytes allocated, %.2f times the document", len(doc), len(d.versions), least, ratio)
	if ratio > renderAllocationBound {
		t.Errorf("rendering allocates %.2f times the document, over %.2f", ratio, renderAllocationBound)
	}
	if d.bases != len(d.versions) || len(d.versions) < 2000 {
		t.Errorf("%d tarballs for %d versions", d.bases, len(d.versions))
	}
}
```

Create `internal/format/npm/rawjson_test.go`:

```go
package npm

import (
	"strings"
	"testing"
)

// TestTheScannerReadsWhatEncodingJSONReads: members and elements find the
// values a decoder finds, through escaped quotes, brackets inside strings,
// nesting, numbers and whitespace.
func TestTheScannerReadsWhatEncodingJSONReads(t *testing.T) {
	doc := ` { "a" : "x\"}]\\" , "b\u0022":{"c":[1,{"d":"]"}]},"n":-1.5e3,"t":true ,"z":null,"e":{},"l":[]} `
	at := strings.IndexByte(doc, '{')
	var got []string
	for _, m := range members([]byte(doc), at) {
		got = append(got, keyText(m.key)+"="+doc[m.start:m.end])
		if doc[m.at:m.at+len(m.key)] != string(m.key) {
			t.Errorf("the member %s does not start at its key", m.key)
		}
	}
	want := []string{`a="x\"}]\\"`, `b"={"c":[1,{"d":"]"}]}`, `n=-1.5e3`, `t=true`, `z=null`, `e={}`, `l=[]`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("members:\n got %q\nwant %q", got, want)
	}
	arr := `[ "a" ,{"b":[2]}, 3 ]`
	var els []string
	end := walkElements([]byte(arr), 0, func(start int) int {
		end := valueEnd([]byte(arr), start)
		els = append(els, arr[start:end])
		return end
	})
	if strings.Join(els, "|") != `"a"|{"b":[2]}|3` || end != len(arr) {
		t.Errorf("elements %q, end %d", els, end)
	}
	empty := walkElements([]byte(`[ ]`), 0, func(int) int { t.Error("an empty array has elements"); return 0 })
	if len(members([]byte(`{ }`), 0)) != 0 || empty != 3 {
		t.Error("an empty object or array has members")
	}
	for raw, name := range map[string]string{`"dist"`: "dist", `"d\u0069st"`: "dist", `"dist "`: "", `"dis"`: ""} {
		if got := keyIs([]byte(raw), "dist"); got != (name == "dist") {
			t.Errorf("keyIs(%s, dist) = %v", raw, got)
		}
	}
}
```

Create `internal/format/npm/lru_test.go`:

```go
package npm

import (
	"strconv"
	"sync"
	"testing"
)

func sized(n int) *rendered { return &rendered{body: make([]byte, n)} }

func TestLRUKeepsTheMostRecentlyUsed(t *testing.T) {
	c := newLRU[string, *rendered](2, 1<<20, renderedSize)
	c.Put("a", sized(1))
	c.Put("b", sized(1))
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a was evicted too early")
	}
	c.Put("d", sized(1))
	if _, ok := c.Get("b"); ok {
		t.Error("b should have been evicted, not a")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("a was evicted although it was used last")
	}
	if c.len() != 2 {
		t.Errorf("len = %d, want 2", c.len())
	}
}

// An npm document can weigh megabytes, so the rendered documents are bounded
// by their bytes as well as by their number (npm spec §4.2).
func TestLRUIsBoundedByBytes(t *testing.T) {
	c := newLRU[string, *rendered](100, 100, renderedSize)
	c.Put("a", sized(40))
	c.Put("b", sized(40))
	c.Put("d", sized(40))
	if _, ok := c.Get("a"); ok {
		t.Error("a is still held: the budget is 100 bytes")
	}
	if c.held() != 80 || c.len() != 2 {
		t.Errorf("held %d bytes in %d entries, want 80 in 2", c.held(), c.len())
	}
	// One larger than the whole budget is not kept, and evicts nothing.
	c.Put("huge", sized(101))
	if _, ok := c.Get("huge"); ok {
		t.Error("an entry over the budget was kept")
	}
	if c.len() != 2 {
		t.Errorf("an entry over the budget evicted the others: len = %d", c.len())
	}
}

func TestLRUReplacesAnEntry(t *testing.T) {
	c := newLRU[string, *rendered](4, 100, renderedSize)
	c.Put("x", sized(10))
	c.Put("x", sized(30))
	v, ok := c.Get("x")
	if !ok || len(v.body) != 30 {
		t.Fatalf("got %v, %v", v, ok)
	}
	if c.len() != 1 || c.held() != 30 {
		t.Errorf("len %d, held %d after replacing one entry", c.len(), c.held())
	}
}

func TestLRUHasAFloor(t *testing.T) {
	c := newLRU[string, string](0, 0, nil)
	c.Put("a", "x")
	if _, ok := c.Get("a"); !ok || c.len() != 1 {
		t.Errorf("a cache of nothing renders every document twice: len = %d", c.len())
	}
}

func TestLRUIsConcurrent(t *testing.T) {
	c := newLRU[string, *rendered](16, 1<<20, renderedSize)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := strconv.Itoa(i % 24)
			c.Put(k, sized(i))
			c.Get(k)
		}()
	}
	wg.Wait()
	if c.len() > 16 {
		t.Errorf("len = %d, over the maximum", c.len())
	}
}

// TestRenderKeysDifferOnEverythingThatChangesABody: the upstream's bytes
// and the variant. The host and the prefix are not in the key: they are put
// into the one rendered copy as it goes out (review 1 C1).
func TestRenderKeysDifferOnEverythingThatChangesABody(t *testing.T) {
	c := newLRU[renderKey, *rendered](16, 1<<20, renderedSize)
	k := renderKey{repo: "npm", upstream: "u", name: "x", abbrev: true, fetchedAt: 1}
	c.Put(k, sized(1))
	for _, other := range []renderKey{
		{repo: "other", upstream: "u", name: "x", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "other", name: "x", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "y", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "x", abbrev: false, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "x", abbrev: true, fetchedAt: 2},
	} {
		if _, ok := c.Get(other); ok {
			t.Errorf("%+v shares an entry with %+v", other, k)
		}
	}
}

// TestARenderedCopyWeighsItsIndexToo: the byte budget counts what a copy
// holds besides its body, the index of its versions.
func TestARenderedCopyWeighsItsIndexToo(t *testing.T) {
	d := &rendered{body: make([]byte, 100), versions: map[string]span{"1.0.0": {}, "1.0.1": {}}}
	if n := renderedSize(d); n <= 100+2*int64(len("1.0.0")) {
		t.Errorf("a copy of 100 bytes with two versions weighs %d", n)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/npm/ ./internal/config/`
Expected: the five test files do not build: `upstreamAccept`, `rewrite`, `validName`, the LRU and `New` are undefined.

- [ ] **Step 3: Write the implementation**

Replace `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
	FormatOCI  = "oci"
	FormatNPM  = "npm"
)

// Config is the resolved configuration: defaults applied, presets expanded,
// secrets read, everything validated. The YAML tags serve Show.
type Config struct {
	Listen        string
	AdminListen   string
	Data          string // absolute
	TLS           TLS
	Dashboard     bool
	ShutdownDrain Duration
	BuiltinRepos  bool
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	// TrustedProxies is the list of networks whose X-Forwarded-* headers are
	// believed, as it was written. Empty — the default — trusts nobody.
	// SetTrustedProxies is what fills it, because the parsed form beside it
	// has to stay in step.
	TrustedProxies []string
	Repos          []*Repo // enabled repos only, sorted by name
	// OCI holds the format-wide settings of the OCI spec §5.2.
	OCI OCI
	// AdminUI is the admin web UI of the step-3 spec (§4): off unless a
	// password is configured.
	AdminUI AdminUI

	// trusted is TrustedProxies parsed once, at load. It is unexported so
	// that it can never disagree with the strings above: TrustsProxy reads
	// it on every request and a Config built by hand (a test) is simply
	// trusting nobody until SetTrustedProxies is called.
	trusted []netip.Prefix
}

// SetTrustedProxies validates the list and keeps both forms. An entry is a
// CIDR ("10.0.0.0/8", "2001:db8::/32") or a plain address, which stands for
// the single host (/32 or /128): an operator naming the one reverse proxy in
// front should not have to think about masks.
//
// It is a method rather than a field so that no caller can set the strings
// without the parsed prefixes; the server and the guides ask TrustsProxy.
func (c *Config) SetTrustedProxies(list []string) error {
	prefixes := make([]netip.Prefix, 0, len(list))
	for _, entry := range list {
		p, err := parsePrefix(entry)
		if err != nil {
			return fmt.Errorf("trusted_proxies: %w", err)
		}
		prefixes = append(prefixes, p)
	}
	c.TrustedProxies = list
	c.trusted = prefixes
	return nil
}

// parsePrefix accepts a CIDR or a bare address.
func parsePrefix(entry string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(entry); err == nil {
		// Masked, so that "10.0.0.7/8" means the network the operator meant
		// rather than never matching anything.
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is neither a CIDR network (10.0.0.0/8) nor an address", entry)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// TrustsProxy reports whether a connection from this address may set the
// X-Forwarded-* headers: the client address of the request log (spec §11.5)
// and the host the guides and the dashboard print (spec §11.7).
//
// The default is to trust nobody, because both headers are public input: a
// listener reachable by clients would otherwise let anyone decide what the
// log says about them. remote is the connection's own address, with or
// without its port; anything that is not an IP address — a Unix socket —
// matches nothing.
func (c *Config) TrustsProxy(remote string) bool {
	if len(c.trusted) == 0 {
		return false
	}
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	addr, err := netip.ParseAddr(remote)
	if err != nil {
		return false
	}
	// The zone goes with the mapping: netip.Prefix.Contains is false for any
	// address that carries one, so a link-local proxy — "fe80::1%eth0" as the
	// peer of a Unix-less local hop — would never match a prefix that names
	// it. The zone says which interface, not which address.
	addr = addr.Unmap().WithZone("")
	for _, p := range c.trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Repo returns the enabled repo of that name, or nil.
func (c *Config) Repo(name string) *Repo {
	for _, r := range c.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// Enabled reports whether the public listener serves HTTPS.
func (t TLS) Enabled() bool { return t.Cert != "" }

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	// Requests selects which client requests get their log line (spec
	// §11.5): every one (the default), only the ones an operator would look
	// for, or none. Metrics, /_status and the events never depend on it.
	Requests string `yaml:"requests"`
}

// The values of `log.requests`.
const (
	LogRequestsAll    = "all"    // one line per client request
	LogRequestsErrors = "errors" // a status of 400 or more, a stale answer, a cut transfer
	LogRequestsNone   = "none"   // no request line at all
)

// Egress is how KissMirror reaches its upstreams. The proxy URL never holds
// credentials: they come from ProxyAuth, through the environment or a file,
// like every other secret.
type Egress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *Auth    `yaml:"proxy_auth,omitempty"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type Cleanup struct {
	MaxSize    Size      `yaml:"max_size"`
	UnusedDays int       `yaml:"unused_days"`
	MinFree    MinFree   `yaml:"min_free"`
	At         ClockTime `yaml:"at"`
}

type Repo struct {
	Name   string `yaml:"-"`
	Format string `yaml:"format"`
	// UnusedDays is the repo's own value when it sets one, else
	// cleanup.unused_days; 0 keeps objects forever (cleanup rule 1, §10).
	UnusedDays int      `yaml:"unused_days"`
	Deny       []string `yaml:"deny,omitempty"`
	// Aliases are URL prefixes routed to this repo as if they were /<name>
	// (OCI spec §4.4: Nexus-shaped paths). Each starts with "/". A repo of
	// any format but oci may have them: an oci repo has no /<name> path to
	// stand for.
	Aliases []string `yaml:"aliases,omitempty"`
	// Listen is an oci repo's own listener (OCI spec §4.4: Nexus's connector
	// port), on which bare /v2/<name> is always this repo. Empty: none.
	Listen    string      `yaml:"listen,omitempty"`
	Upstreams []*Upstream `yaml:"upstreams"`
}

// OCI is the format-wide configuration of the OCI spec §5.2.
type OCI struct {
	// DefaultRepo owns bare /v2/<name> requests on the main listener (§4.1
	// rule 2). It must name an enabled oci repo; the built-in is "docker".
	DefaultRepo string `yaml:"default_repo"`
}

// Upstream is one source of a repo. URL always ends in "/".
type Upstream struct {
	Preset      string   `yaml:"preset,omitempty"`
	Name        string   `yaml:"name"`
	URL         string   `yaml:"url"`
	Auth        *Auth    `yaml:"auth,omitempty"`
	Names       []string `yaml:"names,omitempty"`
	TTL         TTL      `yaml:"ttl"`
	NotFoundTTL Duration `yaml:"not_found_ttl"`
	// FileHosts has no omitempty: an explicit `file_hosts: []` narrows a
	// preset, and Show must write it, or a reload of its own output would
	// widen the upstream back to the preset's hosts.
	FileHosts    []string `yaml:"file_hosts"`
	MaxDownloads int      `yaml:"max_downloads"`
	// LibraryPrefix (oci) makes a single-segment image name library/<name>
	// before the upstream is asked and in the store key (OCI spec §4.2):
	// Docker Hub's official images.
	LibraryPrefix bool `yaml:"library_prefix,omitempty"`
	// BlobHosts (oci) lists the hosts blob downloads are known to redirect
	// to. Informational (OCI spec §7.2): blob redirects follow any HTTPS host.
	BlobHosts []string `yaml:"blob_hosts,omitempty"`
	// Services (npm) marks the upstream that audit and search requests are
	// forwarded to (npm spec §4.5, §5.2): the first upstream with it set. The
	// public registry's preset sets it; a private registry does not, so that a
	// lockfile's package list is not sent where it does not belong.
	Services bool `yaml:"services,omitempty"`
}

// Auth holds where a credential comes from and, unexported, its value. YAML
// never sees the secret, because the fields that hold it are unexported; fmt
// and slog never see it either, because of the three methods below. Password
// and Token are the only ways to read it.
type Auth struct {
	Username     string `yaml:"username,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	TokenFile    string `yaml:"token_file,omitempty"`

	password, token string
}

// String says where the credential comes from, never what it is. The
// receiver is a value, so that both Auth and *Auth carry the method and fmt
// uses it wherever an Auth is nested, in an Upstream or in a Config.
func (a Auth) String() string {
	switch {
	case a.PasswordEnv != "":
		return fmt.Sprintf("basic(username=%s, password_env=%s)", a.Username, a.PasswordEnv)
	case a.PasswordFile != "":
		return fmt.Sprintf("basic(username=%s, password_file=%s)", a.Username, a.PasswordFile)
	case a.TokenEnv != "":
		return fmt.Sprintf("bearer(token_env=%s)", a.TokenEnv)
	case a.TokenFile != "":
		return fmt.Sprintf("bearer(token_file=%s)", a.TokenFile)
	}
	return "auth(no credential)"
}

// GoString covers %#v, which would otherwise print the unexported fields.
func (a Auth) GoString() string { return "config.Auth(" + a.String() + ")" }

// LogValue covers slog, whose handlers format an unknown value the way fmt
// does.
func (a Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Password returns the basic-auth password, or "" for token auth.
func (a *Auth) Password() string { return a.password }

// Token returns the bearer token, or "" for basic auth.
func (a *Auth) Token() string { return a.token }

// AdminUI is the `admin_ui` block of the step-3 spec §4. The password is read
// from a file or an environment variable at load, like an upstream's Auth,
// and kept in an unexported field so that neither YAML nor fmt ever sees it.
type AdminUI struct {
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	SessionHours int    `yaml:"session_hours"`

	password string
}

// Enabled reports whether a password is configured, which is what turns the
// admin UI on (spec §4).
func (a AdminUI) Enabled() bool { return a.password != "" }

// Password is the only way to read the secret.
func (a AdminUI) Password() string { return a.password }

// SetPassword is how the loader stores the secret it read; tests use it too.
func (a *AdminUI) SetPassword(p string) { a.password = p }

// String and GoString keep the secret out of fmt and slog.
func (a AdminUI) String() string   { return "admin_ui{" + a.source() + "}" }
func (a AdminUI) GoString() string { return a.String() }

// LogValue covers slog the way Auth's does: a handler that formats an unknown
// value itself is given the same sentence as fmt.
func (a AdminUI) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (a AdminUI) source() string {
	switch {
	case a.PasswordFile != "":
		return "password_file"
	case a.PasswordEnv != "":
		return "password_env"
	}
	return "off"
}
```

Create `internal/format/npm/flight.go`:

```go
package npm

import (
	"net/url"
)

// The bounds of a document render (review 1 C1), declared beside the
// format so that its state can name them: the threshold over which a render
// takes a slot, the slots, the rewriter a render calls and the flight that
// concurrent requests for one document share. The render itself is in
// page.go.

// largeDocument is the stored size over which a render takes one of
// renderSlots (review 1 C1). Most documents are a few kilobytes and render
// in no time; a few, @types/node and typescript among them, are tens of
// megabytes. Tests lower it.
var largeDocument int64 = 1 << 20

// renderSlots bounds the renders of large documents in progress, across
// every repo of the process (review 1 C1). A render holds the stored
// document and the copy it makes, about two documents; four at a time is
// at most eight times the largest document in transit, whatever the
// clients do, and renders of distinct large documents at the same moment
// are rare: each document renders once, and is then served from the copy.
var renderSlots = make(chan struct{}, 4)

// rewriter is what renders a document: rewrite, or a test's stand-in.
type rewriter func(doc []byte, name string, docURL *url.URL, keep keepFunc) (*rendered, error)

// renderFlight is one render in progress, shared by every request that
// finds no copy of the same document meanwhile (review 1 C1): a fleet of CI
// runners asking for @types/node in the same second renders it once.
type renderFlight struct {
	done    chan struct{} // closed when v and err are set
	v       *rendered
	err     error
	waiters int // requests waiting for it, under Format.mu
}
```

Create `internal/format/npm/npm.go`:

```go
// Package npm is the npm format (npm spec): the registry read API that npm,
// yarn, pnpm and bun install through. A package's metadata document is a
// page of the engine, one per variant, rewritten so that its tarball URLs
// point at this mirror; a tarball is an immutable file, verified against
// the document's integrity. Audit and search are relayed to one upstream,
// never stored. Like every format it talks to the engine only (spec §12).
//
// What a large document costs in memory (review 1 C1, I3). Most documents
// are kilobytes; a few are tens of megabytes (@types/node's full document
// is 11 MB, typescript's 16 MB), and a CI fleet asks for them all at once.
// The stored page is on disk, and in memory only while the upstream sends
// it or while a render reads it. Its rendered copy, one per stored
// document whatever the host, prefix or number of clients, stays in the
// rendered-document cache, which holds at most renderedBytes (128 MiB) of
// copies; every answer is written from that copy, with the client's base
// put in on the way out, and costs no copy of its own. A render holds the
// stored bytes and the copy it builds, a little over two documents, once
// per document however many requests wait for it, and at most
// cap(renderSlots), four, renders of documents over largeDocument, 1 MiB,
// run at a time: four renders of typescript are about 140 MB for a
// second. The Go heap gives memory back to the system slowly: on a small
// machine, set GOMEMLIMIT a little under what the mirror may use
// (GOMEMLIMIT=700MiB on a 1 GiB machine, say), so that the collector works
// harder near the limit rather than the process growing past it.
package npm

import (
	"log/slog"
	"strings"
	"sync"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The keys of npm spec §7, per repo and upstream. Both documents and every
// tarball of a package live under <name>/-/, so that a package is one
// subtree of the store: "-" is not a name npm allows, so no other package's
// keys can ever start there.
const (
	sep          = "/-/"
	abbrevSuffix = sep + "abbrev"
	fullSuffix   = sep + "full"
)

// docKey is the store key of one variant of a package's document.
func docKey(name string, abbrev bool) string {
	if abbrev {
		return name + abbrevSuffix
	}
	return name + fullSuffix
}

// tarballKey is the store key of a tarball (npm spec §4.3).
func tarballKey(name, file string) string { return name + sep + file }

// validKey reports whether a key can be stored at all. An invalid key never
// reaches the store (spec §4.3).
func validKey(key string) bool { return store.ValidateKey(key) == nil }

// Sizes of the in-memory caches. A rendered document is the upstream's
// document with its tarball URLs rewritten: a few kilobytes for most
// packages and tens of megabytes for a few, so the rendered documents are
// bounded by bytes as well as by number. An origin is two short strings.
const (
	renderedDocs  = 256
	renderedBytes = 128 << 20
	originsMax    = 16384
)

// Format is the npm repository format.
type Format struct {
	deps   format.Deps
	events reporter // deduplicated: one line per misconfiguration, not per request
	// docs holds the rendered copy of each document (§4.2), one for every
	// client whatever its host (review 1 C1).
	docs *lru[renderKey, *rendered]
	// mu guards flights, the renders in progress, and rewrite, which the
	// tests replace.
	mu      sync.Mutex
	flights map[renderKey]*renderFlight
	rewrite rewriter
	// origins remembers which upstream's document listed a tarball, so that
	// a repo with several open upstreams serves a held tarball without
	// reading a document first (§4.3). Keyed by repo, name and file.
	origins *lru[string, string]
}

// New builds the format.
func New(d format.Deps) *Format {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	// A typed nil in an interface is not nil: the ring is left out entirely
	// rather than wrapped, so that Add is never called on nothing.
	var events reporter
	if d.Events != nil {
		events = newOnceEvents(d.Events)
	}
	return &Format{
		deps: d, events: events,
		docs:    newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize),
		flights: map[renderKey]*renderFlight{}, rewrite: rewrite,
		origins: newLRU[string, string](originsMax, 0, nil),
	}
}

func (f *Format) Name() string { return config.FormatNPM }

// PackageName is the package a key belongs to (npm spec §7): the part before
// "/-/", scope included, when it is a package name. Both documents and every
// tarball of a package map to it, so that the index, the dashboard and a
// purge by package act on all of them at once.
func (f *Format) PackageName(key string) string {
	name, rest, ok := strings.Cut(key, sep)
	if !ok || !validName(name) {
		return ""
	}
	switch {
	case rest == "abbrev" || rest == "full":
		return name
	case !strings.Contains(rest, "/") && validFile(rest):
		return name
	}
	return ""
}

// reporter is where the format says what it will not serve: *metrics.Events,
// or the deduplicating wrapper the format puts in front of one.
type reporter interface {
	Add(metrics.Event)
}

// onceEvents raises each distinct event once per process. A document whose
// tarballs are on a host that is not allowed is one line for an operator,
// not one per request for as long as the misconfiguration lasts, and a
// package without hashes is named once (npm spec §4.4).
type onceEvents struct {
	to   reporter
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to reporter) *onceEvents {
	return &onceEvents{to: to, seen: map[string]bool{}}
}

func (o *onceEvents) Add(ev metrics.Event) {
	k := ev.Level + "\x00" + ev.Repo + "\x00" + ev.Upstream + "\x00" + ev.Message
	o.mu.Lock()
	first := !o.seen[k]
	// The map is bounded: an upstream that keeps inventing hosts or
	// packages is itself the problem, so the map is cleared rather than
	// allowed to grow without end, and says so again.
	if len(o.seen) > 1024 {
		clear(o.seen)
		first = true
	}
	o.seen[k] = true
	o.mu.Unlock()
	if first {
		o.to.Add(ev)
	}
}
```

Create `internal/format/npm/names.go`:

```go
package npm

import (
	"strings"
	"unicode"
)

// maxName is npm's limit on a package name (validate-npm-package-name).
const maxName = 214

// validName applies npm's rules for the names a registry holds (npm spec
// §4.1): at most 214 characters, the characters encodeURIComponent leaves as
// they are, no leading "." or "_", and one "/" only between a leading
// "@scope" and the name. It is the rule for packages that exist, not the
// stricter one for new packages: names with capitals or with ~'!()* were
// published before npm refused them, and a lockfile still names them
// (JSONStream is a dependency of many trees), so they are served.
//
// Two names npm refuses are refused too, "node_modules" and "favicon.ico",
// and so is "-", which is the registry's own namespace in a path (/-/ping).
// A part that starts with "." is refused inside a scope as well: npm's rule
// does not say so, and a part named ".." would be a store key's parent.
func validName(name string) bool {
	if name == "" || len(name) > maxName {
		return false
	}
	if rest, scoped := strings.CutPrefix(name, "@"); scoped {
		scope, pkg, ok := strings.Cut(rest, "/")
		return ok && validPart(scope) && validPart(pkg) && pkg != "-"
	}
	switch strings.ToLower(name) {
	case "node_modules", "favicon.ico", "-":
		return false
	}
	return validPart(name) && name[0] != '_'
}

// validPart is one side of a scoped name, or an unscoped name.
func validPart(s string) bool {
	if s == "" || s[0] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !urlSafe(s[i]) {
			return false
		}
	}
	return true
}

// urlSafe is what encodeURIComponent leaves alone, the test npm applies.
func urlSafe(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-_.!~*'()", c) >= 0
}

// splitName reads a package name from the segments of a decoded path: one
// segment, or two when the first is a scope. All three spellings of a scoped
// name (@scope/name, @scope%2Fname, @scope%2fname) arrive here as two
// segments, because the path is decoded before it is split (§4.1). ok is
// false only when there is no segment to read; whether the name is valid is
// validName's question.
func splitName(segs []string) (name string, rest []string, ok bool) {
	if len(segs) == 0 || segs[0] == "" {
		return "", nil, false
	}
	if strings.HasPrefix(segs[0], "@") && len(segs) > 1 {
		return segs[0] + "/" + segs[1], segs[2:], true
	}
	return segs[0], segs[1:], true
}

// escapedName is the name as npm itself asks a registry for it: the slash
// of a scoped name encoded, in lower case. Every registry answers that
// form; not every repository manager routes a slash in the middle of a name.
func escapedName(name string) string { return strings.Replace(name, "/", "%2f", 1) }

// unscoped is a name without its scope: what a tarball's file name starts
// with.
func unscoped(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// maxFile is the longest file name a store segment holds.
const maxFile = 255

// validFile reports whether a tarball's <file> is a plain file name (npm
// spec §4.3): no slash, no "..", no leading dot, no control character, and
// ending in ".tgz" after at least one character. What it refuses answers
// 400 before anything is looked up.
func validFile(file string) bool {
	stem, ok := strings.CutSuffix(file, ".tgz")
	if !ok || stem == "" || len(file) > maxFile || file[0] == '.' {
		return false
	}
	for _, r := range file {
		if r == '/' || r == '\\' || unicode.IsControl(r) || r == unicode.ReplacementChar {
			return false
		}
	}
	return true
}
```

Create `internal/format/npm/rawjson.go`:

```go
package npm

import (
	"bytes"
	"encoding/json"
)

// The functions of this file walk JSON text that json.Valid has accepted,
// without decoding it: a registry document is megabytes, and what the
// mirror changes in it is a few bytes per version (review 1 C1). Every
// position they return is an index into the text they were given, so that
// a caller copies the upstream's bytes rather than a re-encoding of them.
// On text that is not valid JSON their results mean nothing: they are never
// called on any.

// member is one member of a JSON object: the key as written, quotes and
// escapes included, where the key starts, and where its value starts and
// ends. b[at:end] is the whole member.
type member struct {
	key            []byte
	at, start, end int
}

// members lists the members of the object whose '{' is at b[i], in the
// order they are written, duplicates included.
func members(b []byte, i int) []member {
	var out []member
	eachMember(b, i, func(m member) { out = append(out, m) })
	return out
}

// eachMember calls fn with each member of the object whose '{' is at b[i],
// in the order they are written, duplicates included. It allocates
// nothing: it is what reads the members of every version.
func eachMember(b []byte, i int, fn func(member)) {
	walkMembers(b, i, func(key []byte, at, start int) int {
		end := valueEnd(b, start)
		fn(member{key: key, at: at, start: start, end: end})
		return end
	})
}

// walkMembers calls fn with each member of the object whose '{' is at b[i]:
// its key as written, where the key starts, and where the value starts. fn
// reads the value however it needs to and returns the index just past it,
// and walkMembers returns the index just past the object. Unlike
// eachMember, it never finds a value's end before fn has read the value: a
// caller that descends into the values reads each byte of the text once,
// where finding every end first read a subtree once per level above it
// (re-review 1 N1).
func walkMembers(b []byte, i int, fn func(key []byte, at, start int) (end int)) int {
	j := skipSpace(b, i+1)
	if b[j] == '}' {
		return j + 1
	}
	for {
		keyEnd := stringEnd(b, j)
		start := skipSpace(b, skipSpace(b, keyEnd)+1) // past the ':'
		j = skipSpace(b, fn(b[j:keyEnd], j, start))
		if b[j] != ',' {
			return j + 1 // past the '}'
		}
		j = skipSpace(b, j+1)
	}
}

// walkElements is walkMembers for the array whose '[' is at b[i]: fn gets
// where each element starts and returns where it ends.
func walkElements(b []byte, i int, fn func(start int) (end int)) int {
	j := skipSpace(b, i+1)
	if b[j] == ']' {
		return j + 1
	}
	for {
		j = skipSpace(b, fn(j))
		if b[j] != ',' {
			return j + 1 // past the ']'
		}
		j = skipSpace(b, j+1)
	}
}

// nestsDeeper reports whether the text b nests objects and arrays more
// than limit levels deep. It reads b once and allocates nothing, and it
// reads any text, JSON or not.
func nestsDeeper(b []byte, limit int) bool {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = stringEnd(b, i) - 1
		case '{', '[':
			if depth++; depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
}

// keyText is a member's key as a Go string, the way encoding/json reads it
// into a map: escapes undone, invalid UTF-8 replaced. Two keys that read the
// same are the same key, the later one winning, as for json.Unmarshal.
func keyText(raw []byte) string {
	if bytes.IndexByte(raw, '\\') < 0 && ascii(raw) {
		return string(raw[1 : len(raw)-1])
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// ascii reports whether b is plain ASCII, the fast path of keyText: a key
// with anything else in it is left to encoding/json, which replaces invalid
// UTF-8 the way a decoder of the whole document would.
func ascii(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// stringText is a JSON string value as a Go string; ok is false when the
// value is not a string.
func stringText(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	if bytes.IndexByte(raw, '\\') < 0 && ascii(raw) {
		return string(raw[1 : len(raw)-1]), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// skipSpace is the index of the first byte at or after i that is not JSON
// whitespace, or len(b).
func skipSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// stringEnd is the index just past the string whose opening quote is at
// b[i].
func stringEnd(b []byte, i int) int {
	for j := i + 1; j < len(b); {
		k := bytes.IndexAny(b[j:], `"\`)
		if k < 0 {
			return len(b)
		}
		j += k
		if b[j] == '\\' {
			j += 2 // the escaped character, whatever it is, ends nothing
			continue
		}
		return j + 1
	}
	return len(b)
}

// valueEnd is the index just past the value that starts at b[i].
func valueEnd(b []byte, i int) int {
	switch b[i] {
	case '"':
		return stringEnd(b, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(b); j++ {
			switch b[j] {
			case '"':
				j = stringEnd(b, j) - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return j + 1
				}
			}
		}
		return len(b)
	}
	// A number, true, false or null: it ends where the text around it
	// resumes.
	j := i
	for j < len(b) {
		switch b[j] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return j
		}
		j++
	}
	return j
}

// keyIs reports whether a member's key reads as name. It allocates nothing
// for a key written without escapes, which is every key in practice.
func keyIs(raw []byte, name string) bool {
	if bytes.IndexByte(raw, '\\') < 0 {
		return len(raw) == len(name)+2 && string(raw[1:len(raw)-1]) == name
	}
	return keyText(raw) == name
}
```

Create `internal/format/npm/document.go`:

```go
package npm

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
)

// installAccept is the media type of the abbreviated document, what every
// installer asks for (npm spec §4.2).
const installAccept = "application/vnd.npm.install-v1+json"

// wantsAbbrev is the Accept rule of npm spec §4.2: a client whose Accept
// names the abbreviated document gets it, whatever else it lists; anything
// else, application/json and */* included, gets the full one. The rule is a
// substring test on purpose: npm, pnpm and yarn all send the media type
// with parameters and alternatives around it.
func wantsAbbrev(accept string) bool {
	return strings.Contains(strings.ToLower(accept), installAccept)
}

// upstreamAccept is what a variant is asked for with. The abbreviated one
// is asked for the way npm asks: a registry that has no abbreviated form
// answers the full document to that header, which is still a document the
// rewriter reads, and whose tarballs install the same.
func upstreamAccept(abbrev bool) string {
	if abbrev {
		return installAccept + "; q=1.0, application/json; q=0.8, */*"
	}
	return "application/json"
}

// errNoVersion is a version or a tag the document does not hold: a 404.
var errNoVersion = errors.New("npm: no such version")

// keepFunc decides whether the mirror serves a version's tarball: its URL,
// resolved against the document's, and the <file> it will be served as. A
// version it refuses is left out of the document, so that no client is
// told about a tarball the mirror would refuse to fetch (npm spec §6).
type keepFunc func(u *url.URL, file string) bool

// sentinel stands where the base of a tarball URL goes in a rendered copy
// (review 1 C1). A document is rendered once for every client, whatever
// host and prefix it came through, and each answer puts its own base in
// place of the sentinel as it goes out. It holds a raw control character,
// which JSON text cannot: encoding/json refuses one inside a string, and
// every document is validated before it is rendered, so no upstream can
// write the sentinel, and every one found in a copy is the mirror's.
const sentinel = "\x00kissmirror-base\x00"

// span is where a value is in a rendered copy.
type span struct{ start, end int }

// rendered is one package document as the mirror serves it, with the
// sentinel where each tarball URL's base goes: what the rendered-document
// cache holds, one per stored document (npm spec §4.2).
type rendered struct {
	body  []byte
	sum   [sha256.Size]byte // the sha256 of body, from which every ETag is derived
	bases int               // the sentinels in body, one per tarball URL
	// versions is where each version the copy advertises is in body, and
	// tags where the dist-tags are: GET /<name>/<version> and the
	// dist-tags endpoint are slices of the copy, and cost no parse of it.
	versions map[string]span
	tags     span
}

// rewrite renders the document the clients receive (npm spec §4.2): the
// upstream's, with every versions.<v>.dist.tarball pointing at
// <base>/<name>/-/<file>, where base is the scheme, host and repo prefix a
// client used, and is written as the sentinel here. Everything else is the
// upstream's text as it came, byte for byte, so that a field this version
// does not know, a number too large for a float and a key npm adds next
// year all reach the client as the upstream wrote them.
//
// It reads the document without decoding it (review 1 C1): the text is
// validated once, then copied, with only the versions object rebuilt and,
// inside each version, only the tarball values replaced. What it allocates
// is the copy and its index of versions, about one document in all, where
// decoding every level into maps and encoding them back cost five.
//
// A version whose tarball the mirror cannot serve is left out: no dist, no
// tarball, a URL that is not http or https, one that carries credentials,
// one keep refuses (a foreign host, the deny list). keep may be nil.
//
// Duplicate keys are read the way encoding/json reads them, the last one
// winning; and so that a client that reads them the other way finds no
// upstream URL either, every "versions" object is rebuilt, a version named
// twice is written once, and every tarball of every dist of a version is
// replaced.
func rewrite(doc []byte, name string, docURL *url.URL, keep keepFunc) (*rendered, error) {
	if !json.Valid(doc) {
		return nil, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	i := skipSpace(doc, 0)
	switch doc[i] {
	case '{':
	case 'n':
		return nil, fmt.Errorf("npm: the document of %s is null", name)
	default:
		return nil, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	r := &rendered{body: make([]byte, 0, len(doc)+len(doc)/32)}
	copied := 0 // doc[:copied] is in r.body
	var err error
	eachMember(doc, i, func(m member) {
		switch {
		case err != nil:
		case keyIs(m.key, "versions"):
			switch doc[m.start] {
			case 'n':
				return // null, as the upstream wrote it
			case '{':
			default:
				err = fmt.Errorf("npm: the versions of %s are not an object", name)
				return
			}
			r.body = append(r.body, doc[copied:m.start]...)
			r.writeVersions(doc, m.start, name, docURL, keep)
			copied = m.end
		case keyIs(m.key, "dist-tags"):
			// Copied as they are: where they land is known now.
			at := len(r.body) + m.start - copied
			r.tags = span{at, at + m.end - m.start}
		}
	})
	if err != nil {
		return nil, err
	}
	r.body = append(r.body, doc[copied:]...)
	r.sum = sha256.Sum256(r.body)
	return r, nil
}

// writeVersions appends the versions object whose '{' is at doc[at] to the
// copy, with the versions the mirror serves and their tarballs rewritten.
func (r *rendered) writeVersions(doc []byte, at int, name string, docURL *url.URL, keep keepFunc) {
	all := members(doc, at)
	// The last of equal keys is the one encoding/json keeps.
	last := make(map[string]int, len(all))
	keys := make([]string, len(all))
	for n, m := range all {
		keys[n] = keyText(m.key)
		last[keys[n]] = n
	}
	r.versions = make(map[string]span, len(last))
	r.body = append(r.body, '{')
	first := true
	for n, m := range all {
		if last[keys[n]] != n {
			continue
		}
		mark := len(r.body)
		if !first {
			r.body = append(r.body, ',')
		}
		r.body = append(r.body, m.key...)
		r.body = append(r.body, ':')
		start := len(r.body)
		if !r.writeVersion(doc, m, name, keys[n], docURL, keep) {
			r.body = r.body[:mark]
			continue
		}
		first = false
		r.versions[keys[n]] = span{start, len(r.body)}
	}
	r.body = append(r.body, '}')
}

// writeVersion appends one version's object with its tarballs rewritten;
// false when the version is left out, with nothing appended.
func (r *rendered) writeVersion(doc []byte, v member, name, version string, docURL *url.URL, keep keepFunc) bool {
	if doc[v.start] != '{' {
		return false
	}
	// The dist that counts is the last one, and its last tarball.
	dist := member{start: -1}
	eachMember(doc, v.start, func(m member) {
		if keyIs(m.key, "dist") {
			dist = m
		}
	})
	if dist.start < 0 || doc[dist.start] != '{' {
		return false
	}
	var tarball []byte
	eachMember(doc, dist.start, func(m member) {
		if keyIs(m.key, "tarball") {
			tarball = doc[m.start:m.end]
		}
	})
	raw, ok := stringText(tarball)
	if !ok {
		return false
	}
	u, file, ok := tarballFile(name, version, raw, docURL)
	if !ok || (keep != nil && !keep(u, file)) {
		return false
	}
	link := jsonString(mirrorPath(name, file))
	// Every tarball of every dist, in the order they are written.
	from := v.start
	eachMember(doc, v.start, func(d member) {
		if !keyIs(d.key, "dist") || doc[d.start] != '{' {
			return
		}
		eachMember(doc, d.start, func(t member) {
			if !keyIs(t.key, "tarball") {
				return
			}
			r.body = append(r.body, doc[from:t.start]...)
			r.body = append(r.body, '"')
			r.body = append(r.body, sentinel...)
			r.body = append(r.body, link[1:]...)
			r.bases++
			from = t.end
		})
	})
	r.body = append(r.body, doc[from:v.end]...)
	return true
}

// jsonString is s as a JSON string, quotes included. A tarball's path is
// made of the characters a valid name and an escaped file name hold, none
// of which JSON escapes, and is quoted as it is; anything else goes through
// the encoder.
func jsonString(s string) []byte {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			b, err := encode(s)
			if err != nil {
				return []byte(`""`) // a string always encodes
			}
			return b
		}
	}
	return []byte(`"` + s + `"`)
}

// baseText is a base as it is written into a document: inside a JSON
// string, so escaped as one. The host comes from a header, and whatever a
// client or a proxy put there, the document stays JSON.
func baseText(base string) []byte {
	b := jsonString(base)
	return b[1 : len(b)-1]
}

// expandedLen is the length of a rendered answer once its bases are in: it
// is known before the first byte is written, and is the Content-Length.
func expandedLen(n, bases int, base []byte) int {
	return n + bases*(len(base)-len(sentinel))
}

// writeExpanded writes a rendered answer with base in place of every
// sentinel, straight from the cached copy: an answer costs no copy of the
// document, whatever its host.
func writeExpanded(w io.Writer, body, base []byte) (int, error) {
	total := 0
	for len(body) > 0 {
		i := bytes.Index(body, []byte(sentinel))
		if i < 0 {
			n, err := w.Write(body)
			return total + n, err
		}
		n, err := w.Write(body[:i])
		total += n
		if err != nil {
			return total, err
		}
		if n, err = w.Write(base); err != nil {
			return total + n, err
		}
		total += n
		body = body[i+len(sentinel):]
	}
	return total, nil
}

// mirrorPath is a tarball's URL on this mirror after its base (npm spec
// §4.3): the URL is absolute, as npm requires, and in the public registry's
// shape, so that npm's replace-registry-host maps a lockfile's
// registry.npmjs.org URLs onto it. The name is written decoded,
// @scope/name, as the public registry writes it.
func mirrorPath(name, file string) string {
	return "/" + name + sep + url.PathEscape(file)
}

// tarballFile reads a version's dist.tarball: the URL to fetch it from,
// resolved against the document's own URL, and the <file> it is served as.
// The file is the URL's last segment when that is a plain .tgz file name,
// which it is on the public registry and the repository managers; a
// registry whose tarball URLs end in something else (GitHub Packages ends
// them in a hash) gets the file the public registry would name,
// <name>-<version>.tgz, so that the mirror's URLs keep one shape.
func tarballFile(name, version, raw string, docURL *url.URL) (*url.URL, string, bool) {
	if raw == "" {
		return nil, "", false
	}
	u, err := docURL.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return nil, "", false
	}
	if file := path.Base(u.Path); validFile(file) {
		return u, file, true
	}
	if file := unscoped(name) + "-" + version + ".tgz"; validFile(file) {
		return u, file, true
	}
	return nil, "", false
}

// versionOf is GET /<name>/<version> (npm spec §4.2): the version's object
// in a rendered full document, whose tarball is therefore already the
// mirror's, sentinel included. v may be a dist-tag, which is looked up
// first, as the public registry does: a tag named like a version is not
// something npm lets anyone publish. The answer is a slice of the copy.
func versionOf(d *rendered, v string) ([]byte, error) {
	tags, err := d.distTags()
	if err != nil {
		return nil, err
	}
	if raw, ok := tags[v]; ok {
		var tagged string
		if json.Unmarshal(raw, &tagged) == nil {
			v = tagged
		}
	}
	at, ok := d.versions[v]
	if !ok || v == "" {
		return nil, errNoVersion
	}
	return d.body[at.start:at.end], nil
}

// distTagsOf is GET /-/package/<name>/dist-tags: the document's dist-tags as
// the upstream wrote them, or an empty object for a document that has none.
func distTagsOf(d *rendered) ([]byte, error) {
	if _, err := d.distTags(); err != nil {
		return nil, err
	}
	raw := d.body[d.tags.start:d.tags.end]
	if len(raw) == 0 || string(raw) == "null" {
		return []byte("{}"), nil
	}
	return raw, nil
}

// distTags reads the dist-tags of a rendered copy: a small object, the one
// part of a document the mirror decodes to answer from it.
func (d *rendered) distTags() (map[string]json.RawMessage, error) {
	raw := d.body[d.tags.start:d.tags.end]
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var tags map[string]json.RawMessage
	if raw[0] != '{' || json.Unmarshal(raw, &tags) != nil {
		return nil, errors.New("npm: the dist-tags are not an object")
	}
	return tags, nil
}

// encode writes JSON without escaping <, > and &: the document goes to a
// package manager, never into HTML, and the upstream's own bytes are the
// ones to keep.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
```

Create `internal/format/npm/lru.go`:

```go
package npm

import (
	"container/list"
	"sync"
)

// renderKey identifies one rendered copy of a document. fetchedAt is the
// nanosecond stamp of the stored body: it changes exactly when the
// upstream's bytes change, so an entry is never stale. The client's host
// and prefix are not in it: a copy holds a sentinel where they go, and one
// copy serves every client (review 1 C1).
type renderKey struct {
	repo, upstream, name string
	abbrev               bool
	fetchedAt            int64
}

// renderedSize is what a copy weighs against the cache's byte budget: its
// body, and its index of versions at about what a map entry costs.
func renderedSize(r *rendered) int64 {
	n := int64(len(r.body))
	for v := range r.versions {
		n += int64(len(v)) + 64
	}
	return n
}

// lru is a small least-recently-used cache, bounded by the number of its
// entries and, when size is given, by the bytes they hold. An entry larger
// than the whole budget is not kept: it would evict everything else for one
// client.
type lru[K comparable, V any] struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	bytes      int64
	size       func(V) int64
	order      *list.List // front is the most recently used
	items      map[K]*list.Element
}

type lruEntry[K comparable, V any] struct {
	key  K
	val  V
	size int64
}

func newLRU[K comparable, V any](maxEntries int, maxBytes int64, size func(V) int64) *lru[K, V] {
	if maxEntries < 1 {
		maxEntries = 1
	}
	if size == nil {
		size = func(V) int64 { return 0 }
	}
	return &lru[K, V]{maxEntries: maxEntries, maxBytes: maxBytes, size: size, order: list.New(), items: map[K]*list.Element{}}
}

func (c *lru[K, V]) Get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruEntry[K, V]).val, true
}

func (c *lru[K, V]) Put(k K, v V) {
	n := c.size(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxBytes > 0 && n > c.maxBytes {
		return
	}
	if el, ok := c.items[k]; ok {
		e := el.Value.(*lruEntry[K, V])
		c.bytes += n - e.size
		e.val, e.size = v, n
		c.order.MoveToFront(el)
	} else {
		c.items[k] = c.order.PushFront(&lruEntry[K, V]{key: k, val: v, size: n})
		c.bytes += n
	}
	for c.order.Len() > c.maxEntries || (c.maxBytes > 0 && c.bytes > c.maxBytes) {
		last := c.order.Back()
		e := last.Value.(*lruEntry[K, V])
		c.order.Remove(last)
		delete(c.items, e.key)
		c.bytes -= e.size
	}
}

func (c *lru[K, V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *lru[K, V]) held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/npm/ ./internal/config/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/config.go internal/format/npm
git commit -m "feat(npm): the format's pure pieces: npm's name rules in all three encodings, the json.RawMessage rewriter that changes dist.tarball and nothing else, the bounded LRU of rendered documents"
```

---

### Task 4: The npm format: documents, tarballs, services, guides, the registration

The handler of npm spec §4 over Task 3's pieces, and everything a client meets. Documents (`page.go`): both variants through `Engine.Page` with the variant's `Accept`, so that the pin rule and the order are the engine's; `/<name>/<version>` (a version or a dist-tag) and `/-/package/<name>/dist-tags` derived from the cached full document; the 64 MiB cap answering 502 with a warn event naming the package; `max-age` capped at 600 s; ETag, `If-None-Match` and 304, `Vary: Accept`. The base of every tarball URL is `guides.HostFrom(r, Trusted)` plus the prefix the request came through (`format.Prefix`), which the server now sets on the alias branch too, so that a Nexus-shaped alias yields alias-shaped URLs; `format.Deps` gains `Trusted` for it. Tarballs (`tarball.go`): the format picks the upstream before `ServeFile`, because `FileRequest.Upstream` is fixed before `Resolve` runs: a pinned name or a single upstream costs no document read on a hit; with several upstreams the first whose abbreviated document lists the file wins and an origins LRU remembers it; `hashOf` turns `sha512-<base64>` into `sha512:<hex>`, else `shasum` into `sha1:<hex>`, else `""` with one info event per name; a URL without `.tgz` is named `<name>-<version>.tgz`. Services (`services.go`): the two audit paths and `audits` (POST), `/-/v1/search` (GET, the query carried in the URL) through `Engine.Forward` to the first upstream with `Services`, body capped at 8 MiB, a gzip request body decoded inside the cap (npm sends one; anything else answers 415), 404 with no such upstream; `/-/ping` 200 `{}`; `/-/whoami` 401; write methods 405 with `Allow: GET, HEAD` and the sentence of §4; every answer the format writes itself goes through `Record`. Guides (`guides.go`, six templates): the environments and snippet ids of §9.1, the pitfalls each client really has (npm records the mirror URL in its lockfile and does not rewrite it back; yarn classic and bun fetch lockfile URLs verbatim; yarn berry and pnpm record no registry URL), `unsafeHttpWhitelist` for yarn berry over plain HTTP. The registration line in `cmd/kissmirror/formats.go` makes the binary serve the format; `fuzz_test.go` holds the three fuzzers (`FuzzRewrite`, `FuzzName`, `FuzzStripLegacy`); the `Makefile` lists `FuzzRewrite` and `FuzzName` in Task 6.

**Files:**
- Replace: `internal/format/format.go`
- Create: `internal/format/npm/handler.go`
- Create: `internal/format/npm/page.go`
- Create: `internal/format/npm/tarball.go`
- Create: `internal/format/npm/services.go`
- Create: `internal/format/npm/guides.go`
- Create: `internal/format/npm/guides/common.tmpl`
- Create: `internal/format/npm/guides/npm.tmpl`
- Create: `internal/format/npm/guides/yarn.tmpl`
- Create: `internal/format/npm/guides/yarn-berry.tmpl`
- Create: `internal/format/npm/guides/pnpm.tmpl`
- Create: `internal/format/npm/guides/bun.tmpl`
- Create: `internal/format/npm/guides/docker.tmpl`
- Replace: `internal/server/server.go`
- Replace: `cmd/kissmirror/formats.go`
- Test: `internal/format/npm/harness_test.go`
- Test: `internal/format/npm/fuzz_test.go`
- Test: `internal/format/npm/handler_test.go`
- Test: `internal/format/npm/page_test.go`
- Test: `internal/format/npm/tarball_test.go`
- Test: `internal/format/npm/services_test.go`
- Test: `internal/format/npm/guides_test.go`
- Test: `internal/server/oci_test.go`
- Test: `cmd/kissmirror/formats_test.go`

**Interfaces:**
- Consumes: Task 3's pieces; Task 2's `Resolve` form and `Engine.Forward`; `Engine.Page`, `PageFrom`, `ServeFile`, `Record`; `guides.HostFrom`, `guides.Template`; `format.Prefix`/`WithPrefix`; `config.Upstream.Services`, `FileHosts`, `Names`.
- Produces: `(*Format).Handler(repo)`, `(*Format).Guides()`; `format.Deps.Trusted guides.Trusted`; the server's alias branch passing its prefix (`format.WithPrefix(a.rewrite(r), a.prefix)`); `newFormats` registering `npm.New(deps)`; the guide environments `npm`, `yarn`, `yarn-berry`, `pnpm`, `bun`, `docker` with the snippet ids `npmrc`, `npm.env`, `npm.check`, `yarn.config`, `yarnrc.yml`, `pnpm.npmrc`, `bunfig.toml`, `dockerfile.node`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/npm/harness_test.go`:

```go
package npm

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// seen is one request the fake registry received, with what npm spec §4.6
// is about: the Authorization header it carried.
type seen struct {
	method, path, rawPath, query string
	accept, auth, contentType    string
	contentEncoding, ifNoneMatch string
	body                         string
}

// fakeRegistry is a scriptable npm registry: full and abbreviated documents
// that honour If-None-Match, tarballs, and a log of every request.
type fakeRegistry struct {
	*httptest.Server
	mu       sync.Mutex
	docs     map[string]string // decoded path -> full document
	abbrevs  map[string]string // decoded path -> abbreviated document
	files    map[string][]byte // decoded path -> tarball
	handlers map[string]http.HandlerFunc
	log      []seen
}

func newRegistry(t *testing.T) *fakeRegistry {
	u := &fakeRegistry{
		docs: map[string]string{}, abbrevs: map[string]string{}, files: map[string][]byte{},
		handlers: map[string]http.HandlerFunc{},
	}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.log = append(u.log, seen{
			method: r.Method, path: r.URL.Path, rawPath: r.URL.RawPath, query: r.URL.RawQuery,
			accept: r.Header.Get("Accept"), auth: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"), contentEncoding: r.Header.Get("Content-Encoding"),
			ifNoneMatch: r.Header.Get("If-None-Match"), body: string(body),
		})
		h := u.handlers[r.URL.Path]
		full, hasDoc := u.docs[r.URL.Path]
		abbrev, hasAbbrev := u.abbrevs[r.URL.Path]
		file, hasFile := u.files[r.URL.Path]
		u.mu.Unlock()
		switch {
		case h != nil:
			h(w, r)
		case hasDoc:
			doc, ctype := full, "application/json"
			if hasAbbrev && strings.Contains(r.Header.Get("Accept"), installAccept) {
				doc, ctype = abbrev, installAccept
			}
			etag := `"` + sum256([]byte(doc))[:16] + `"`
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Type", ctype)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, doc)
		case hasFile:
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(file)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeRegistry) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

// requests returns the requests received for a decoded path, "" for all.
func (u *fakeRegistry) requests(path string) []seen {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []seen
	for _, s := range u.log {
		if path == "" || s.path == path {
			out = append(out, s)
		}
	}
	return out
}

func (u *fakeRegistry) count(path string) int { return len(u.requests(path)) }

// hashes says which of dist.integrity and dist.shasum a published version
// carries (npm spec §4.4).
type hashes int

const (
	withBoth hashes = iota
	withSHA512
	withSHA1
	withNeither
	withWrongSHA512
	withWrongSHA1
)

// published is one version the fake serves.
type published struct {
	version string
	hashes  hashes
}

// publish puts a package on the registry: a full document with fields this
// version does not know at every level, an abbreviated one, and one tarball
// per version whose bytes name the version. Tarball URLs are absolute, on
// the registry's own host, in the public registry's shape.
func (u *fakeRegistry) publish(name string, versions ...published) {
	full := map[string]any{
		"_id": name, "name": name, "_rev": "3-abc",
		"a-future-field": map[string]any{"kept": true},
		"time":           map[string]any{"created": "2026-01-01T00:00:00.000Z"},
	}
	abbrev := map[string]any{"name": name, "modified": "2026-01-01T00:00:00.000Z"}
	fv, av := map[string]any{}, map[string]any{}
	tags := map[string]any{}
	for _, p := range versions {
		file := unscoped(name) + "-" + p.version + ".tgz"
		bytes := []byte("tarball of " + name + "@" + p.version)
		u.mu.Lock()
		u.files["/"+name+"/-/"+file] = bytes
		u.mu.Unlock()
		dist := map[string]any{"tarball": u.URL + "/" + name + "/-/" + file, "fileCount": 1, "future-dist-field": "kept"}
		switch p.hashes {
		case withBoth:
			dist["integrity"], dist["shasum"] = sri512(bytes), sum1(bytes)
		case withSHA512:
			dist["integrity"] = sri512(bytes)
		case withSHA1:
			dist["shasum"] = sum1(bytes)
		case withWrongSHA512:
			dist["integrity"] = sri512([]byte("something else"))
		case withWrongSHA1:
			dist["shasum"] = sum1([]byte("something else"))
		}
		fv[p.version] = map[string]any{"name": name, "version": p.version, "description": "v" + p.version, "dist": dist, "future-version-field": 1}
		av[p.version] = map[string]any{"name": name, "version": p.version, "dist": dist}
		tags["latest"] = p.version
	}
	full["versions"], abbrev["versions"] = fv, av
	full["dist-tags"], abbrev["dist-tags"] = tags, tags
	fb, _ := json.Marshal(full)
	ab, _ := json.Marshal(abbrev)
	u.mu.Lock()
	u.docs["/"+name] = string(fb)
	u.abbrevs["/"+name] = string(ab)
	u.mu.Unlock()
}

// alter replaces the bytes of a tarball, as a compromised or broken
// upstream would.
func (u *fakeRegistry) alter(path string, b []byte) {
	u.mu.Lock()
	u.files[path] = b
	u.mu.Unlock()
}

// setDoc serves a full document as written, for the tests that need one
// the publish helper would not make.
func (u *fakeRegistry) setDoc(name, doc string) {
	u.mu.Lock()
	u.docs["/"+name] = doc
	u.mu.Unlock()
}

func sri512(b []byte) string {
	s := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

func sum1(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func sum256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// clock is a time source the tests move by hand.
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

// noIndexer is the engine's index; what it writes is not what these tests
// are about.
type noIndexer struct{}

func (noIndexer) Upsert(index.Row) error      { return nil }
func (noIndexer) Delete(_, _, _ string) error { return nil }

// answer is one call of cache.Options.OnRequest: every request is recorded
// exactly once, by the engine or by the format.
type answer struct {
	path, method string
	out          cache.Outcome
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name     string
	names    []string // pinned names
	services bool
	auth     *config.Auth
	ttl      time.Duration
}

// aliasPrefix is the Nexus-shaped alias the rig's front answers under as
// well as /npm (OCI spec §4.4).
const aliasPrefix = "/repository/npm-group"

// rig is the format over a real engine, a real store and fake registries,
// behind a front server that strips the repo prefix the way the server does
// and passes an alias's prefix the way it does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	fmt     *Format
	ups     map[string]*fakeRegistry
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	trust   bool // whether the front's peers are trusted proxies
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeRegistry{}, events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "npm", Format: config.FormatNPM},
	}
	for _, s := range specs {
		u := newRegistry(t)
		g.ups[s.name] = u
		ttl := s.ttl
		if ttl == 0 {
			ttl = time.Hour
		}
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			// The url of an npm upstream is the registry's root, as npm's own
			// `registry` setting is, and it always ends in "/".
			Name: s.name, URL: u.URL + "/", Names: s.names, Auth: s.auth, Services: s.services,
			TTL: config.TTL{D: ttl}, NotFoundTTL: config.Duration(10 * time.Minute), MaxDownloads: 8,
		})
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: noIndexer{}, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, o cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, method: r.Method, out: o})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.fmt = New(format.Deps{
		Engine: g.eng, Events: g.events, Now: g.clock.now,
		Trusted: func(string) bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.trust
		},
	})
	h := g.fmt.Handler(g.repo)
	repo := http.StripPrefix("/npm", h)
	alias := http.StripPrefix(aliasPrefix, h)
	g.front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, aliasPrefix+"/") {
			alias.ServeHTTP(w, format.WithPrefix(r, aliasPrefix))
			return
		}
		repo.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

func (g *rig) upstream(name string) *config.Upstream {
	for _, up := range g.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	g.t.Fatalf("no upstream %q", name)
	return nil
}

// do performs a request on the front server and reads the whole body.
// header is pairs of name and value; a "Host" pair sets the request's host.
func (g *rig) do(method, path, body string, header ...string) (*http.Response, string) {
	g.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, g.front.URL+path, rd)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
			continue
		}
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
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

// try is a request whose transfer may be cut: it reports the status and
// the error of reading the body, where do fails the test.
func (g *rig) try(method, path string) (int, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return resp.StatusCode, err
}

func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path, "", header...)
}

// abbrevHeader is what an installer sends for a document.
var abbrevHeader = []string{"Accept", "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*"}

// settle waits until the engine has no download in progress.
func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the work in progress to leave the engine", func() bool {
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

// committed waits for an object to be in the store and returns its sidecar.
func (g *rig) committed(upstream, key string) *store.Meta {
	g.t.Helper()
	id := store.ID{Repo: "npm", Upstream: upstream, Key: key}
	var m *store.Meta
	eventually(g.t, "the commit of "+id.String(), func() bool {
		var err error
		m, err = g.st.Stat(ctx, id)
		return err == nil
	})
	g.settle()
	return m
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, store.ID{Repo: "npm", Upstream: upstream, Key: key})
	return err == nil
}

func (g *rig) heldKeys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Upstream+"/"+m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// recorded returns the answers recorded for a path as the client wrote it.
func (g *rig) recorded(path string) []answer {
	path = strings.TrimPrefix(path, "/npm")
	path = strings.TrimPrefix(path, aliasPrefix)
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []answer
	for _, a := range g.answers {
		if a.path == path {
			out = append(out, a)
		}
	}
	return out
}

// recordedOnce asserts that a path was answered exactly once, and returns it.
func (g *rig) recordedOnce(path string) answer {
	g.t.Helper()
	eventually(g.t, "the answer for "+path+" to be recorded", func() bool { return len(g.recorded(path)) >= 1 })
	got := g.recorded(path)
	if len(got) != 1 {
		g.t.Fatalf("%s: recorded %d times, want once: %+v", path, len(got), got)
	}
	return got[0]
}

// eventsSaying returns the events whose message contains s.
func (g *rig) eventsSaying(s string) []metrics.Event {
	var out []metrics.Event
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, s) {
			out = append(out, e)
		}
	}
	return out
}

// eventually waits for a condition another goroutine brings about. Nothing
// in these tests sleeps to synchronise.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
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
```

Create `internal/format/npm/fuzz_test.go`:

```go
package npm

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// fuzzDecode reads JSON the way the invariant compares it: numbers as
// written, so that a rewrite that rounds one is caught.
func fuzzDecode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// FuzzRewrite is the invariant of npm spec §4.2 over any input: what the
// rewriter produces is JSON; every top-level field but versions is what the
// upstream wrote; every version it keeps is the upstream's, but for a
// dist.tarball that now points at the mirror, under the package's own name.
// Duplicate keys are read the way encoding/json reads them, the last one
// winning, and the seeds include documents that have them.
func FuzzRewrite(f *testing.F) {
	f.Add([]byte(fullDoc))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"x/-/x-1.tgz"}}}}`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://registry.example/download/x"}}},"dist-tags":{"latest":"1"}}`))
	f.Add([]byte(`{"versions":null}`))
	f.Add([]byte(`{"a":1,"a":2,"versions":{"1":{"dist":{"tarball":"https://registry.example/x-1.tgz","k":1,"k":2}}}}`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://registry.example/é-1.tgz"}}}}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://evil.example/x-1.tgz"},"dist":{"tarball":"https://registry.example/x-1.tgz"}},"1":{"dist":{}}}}`))
	f.Add([]byte(` {"vers\u0069ons":{"1":{"d\u0069st":{"tarball":"https://registry.example/x-1.tgz"}}}, "versions":null} `))
	f.Fuzz(func(t *testing.T, doc []byte) {
		d, err := rewrite(doc, "x", docURL, nil)
		if err != nil {
			return
		}
		// The rendered copy names no host, and nothing else can look like
		// the place where the base goes (review 1 C1).
		if n := bytes.Count(d.body, []byte(sentinel)); n != d.bases {
			t.Fatalf("%d sentinels in the rendered copy, %d counted", n, d.bases)
		}
		out := expand(d.body, base)
		if len(out) != expandedLen(len(d.body), d.bases, baseText(base)) {
			t.Fatalf("the length announced is not the length sent")
		}
		got, err := fuzzDecode(out)
		if err != nil {
			t.Fatalf("the rewrite is not JSON: %v\n%s", err, out)
		}
		want, err := fuzzDecode(doc)
		if err != nil {
			t.Fatalf("a document that is not JSON was rewritten: %q", doc)
		}
		g, w := got.(map[string]any), want.(map[string]any)
		for k, v := range w {
			if k == "versions" {
				continue
			}
			if !reflect.DeepEqual(g[k], v) {
				t.Fatalf("field %q changed: %v became %v", k, v, g[k])
			}
		}
		gv, _ := g["versions"].(map[string]any)
		wv, _ := w["versions"].(map[string]any)
		for v, gotVersion := range gv {
			wantVersion, ok := wv[v]
			if !ok {
				t.Fatalf("version %q appeared from nowhere", v)
			}
			dist := gotVersion.(map[string]any)["dist"].(map[string]any)
			tb, _ := dist["tarball"].(string)
			if !strings.HasPrefix(tb, base+"/x/-/") || !strings.HasSuffix(tb, ".tgz") {
				t.Fatalf("version %q: tarball %q is not the mirror's", v, tb)
			}
			file, err := url.PathUnescape(strings.TrimPrefix(tb, base+"/x/-/"))
			if err != nil || !validFile(file) {
				t.Fatalf("version %q: the tarball %q names no valid file", v, tb)
			}
			dist["tarball"] = wantVersion.(map[string]any)["dist"].(map[string]any)["tarball"]
			if !reflect.DeepEqual(gotVersion, wantVersion) {
				t.Fatalf("version %q changed beyond its tarball:\n got %v\nwant %v", v, gotVersion, wantVersion)
			}
		}
	})
}

// FuzzName holds the name rules to what the store and the URLs need: a name
// validName accepts is a key segment pair the store takes, and it names
// itself through the upstream's escaped form.
func FuzzName(f *testing.F) {
	for _, s := range []string{"lodash", "@types/node", "JSONStream", "..", "@a/..", "a/b", "@x/y/z", "-", "\x00", "ü"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if !validName(name) {
			return
		}
		for _, key := range []string{docKey(name, true), docKey(name, false), tarballKey(name, "a-1.tgz")} {
			if !validKey(key) {
				t.Fatalf("validName(%q) but the key %q is not one the store takes", name, key)
			}
			if got := New(format.Deps{}).PackageName(key); got != name {
				t.Fatalf("PackageName(%q) = %q, want %q", key, got, name)
			}
		}
		if u, err := url.PathUnescape(escapedName(name)); err != nil || u != name {
			t.Fatalf("escapedName(%q) = %q, which reads back as %q (%v)", name, escapedName(name), u, err)
		}
		segs := strings.Split(name, "/")
		got, rest, ok := splitName(segs)
		if !ok || got != name || len(rest) != 0 {
			t.Fatalf("splitName(%q) = %q, %v, %v", name, got, rest, ok)
		}
	})
}

// FuzzStripLegacy holds the audit stripper (review 1 I1, re-review 1 N1)
// to its promises over any body, legacy or bulk: it never panics; what it
// makes of JSON is JSON; a body it takes nothing out of goes as it came;
// and no name to take out is left where it looks, whatever the nesting,
// the duplicates or the escapes. It reads each body once, so a deep seed
// takes no longer than a flat one of its size.
func FuzzStripLegacy(f *testing.F) {
	f.Add([]byte(legacyAudit), false)
	f.Add([]byte(`{"@myco/a":["1"],"lodash":["4.17.20"]}`), true)
	f.Add([]byte(`{"dependencies":{"@myco/a":{},"b":{"dependencies":{"@myco/c":1,"d":{"requires":{"@myco/e":"1"}}}}}}`), false)
	f.Add([]byte(`{"install":["@myco/a@1.0.0","x@^1",1,null],"remove":["@myco/b"],"requires":{"@myco/a":"1"}}`), false)
	f.Add([]byte(`{"dependencies":[],"dependencies":{"@myco/a":1},"requires":null}`), false)
	f.Add([]byte(strings.Repeat(`{"dependencies":{"a":`, 200)+`{"requires":{"@myco/z":"1"}}`+strings.Repeat(`}}`, 200)), false)
	f.Add([]byte(` { } `), false)
	f.Add([]byte(`[{"@myco/a":1}]`), true)
	f.Add([]byte(`{"a":`), false)
	drop := func(name string) bool { return strings.HasPrefix(name, "@myco/") }
	f.Fuzz(func(t *testing.T, body []byte, bulk bool) {
		in := bytes.Clone(body)
		out := withoutNames(body, bulk, drop)
		if !bytes.Equal(body, in) {
			t.Fatalf("the body was written to")
		}
		if !json.Valid(body) {
			if !bytes.Equal(out, body) {
				t.Fatalf("a body that is not JSON became %q", out)
			}
			return
		}
		if !json.Valid(out) {
			t.Fatalf("JSON became what is not JSON:\n in %s\nout %s", body, out)
		}
		got, err := fuzzDecode(out)
		if err != nil {
			t.Fatal(err)
		}
		o, ok := got.(map[string]any)
		if !ok {
			return
		}
		if bulk {
			for k := range o {
				if drop(k) {
					t.Fatalf("%q is still in the bulk body %s", k, out)
				}
			}
			return
		}
		fuzzNoPinned(t, o, true, drop, out)
	})
}

// fuzzNoPinned fails the test when a name to take out is left in a legacy
// tree: a key of requires or dependencies at any level, an entry of
// install or remove at the top.
func fuzzNoPinned(t *testing.T, tree map[string]any, top bool, drop func(string) bool, out []byte) {
	t.Helper()
	if req, ok := tree["requires"].(map[string]any); ok {
		for k := range req {
			if drop(k) {
				t.Fatalf("%q is still required in %s", k, out)
			}
		}
	}
	if deps, ok := tree["dependencies"].(map[string]any); ok {
		for k, v := range deps {
			if drop(k) {
				t.Fatalf("%q is still a dependency in %s", k, out)
			}
			if sub, ok := v.(map[string]any); ok {
				fuzzNoPinned(t, sub, false, drop, out)
			}
		}
	}
	if !top {
		return
	}
	for _, list := range []string{"install", "remove"} {
		entries, _ := tree[list].([]any)
		for _, e := range entries {
			if s, ok := e.(string); ok && drop(specName(s)) {
				t.Fatalf("%q is still in %s of %s", s, list, out)
			}
		}
	}
}
```

Create `internal/format/npm/handler_test.go`:

```go
package npm

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// TestWriteEndpointsAreReadOnly is npm spec §4: publish, unpublish, login,
// dist-tag writes and every other write answer 405 with one line, never a
// silent 404, and reach no upstream. The line is the error field of a JSON
// body, the one field npm prints after the status (review 1 I2).
func TestWriteEndpointsAreReadOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/npm/lodash"},
		{http.MethodPut, "/npm/@myco%2flib"},
		{http.MethodDelete, "/npm/lodash/-rev/3-abc"},
		{http.MethodPut, "/npm/-/user/org.couchdb.user:bob"},
		{http.MethodPut, "/npm/-/package/lodash/dist-tags/beta"},
		{http.MethodDelete, "/npm/-/package/lodash/dist-tags/beta"},
		{http.MethodPost, "/npm/-/npm/v1/tokens"},
		{http.MethodPost, "/npm/-/v1/search"},
		{http.MethodPost, "/npm/lodash"},
		{http.MethodPatch, "/npm/lodash"},
	} {
		resp, body := g.do(c.method, c.path, `{"x":1}`)
		var refusal struct{ Error string }
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" ||
			resp.Header.Get("Content-Type") != "application/json" || json.Unmarshal([]byte(body), &refusal) != nil ||
			refusal.Error != "this mirror is read-only; publishing is not available" {
			t.Errorf("%s %s: %d, Allow %q, Content-Type %q: %s", c.method, c.path, resp.StatusCode, resp.Header.Get("Allow"), resp.Header.Get("Content-Type"), body)
		}
		if a := g.recordedOnce(c.path); a.out.Result != "" || a.out.Status != http.StatusMethodNotAllowed {
			t.Errorf("%s %s recorded %+v: a refused method has no result", c.method, c.path, a.out)
		}
		g.mu.Lock()
		g.answers = nil
		g.mu.Unlock()
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestOtherMethodsAreNotAllowed(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	resp, _ := g.do(http.MethodOptions, "/npm/lodash", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("OPTIONS: %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	// The audit endpoints are POST only.
	for _, p := range []string{"/npm/-/npm/v1/security/advisories/bulk", "/npm/-/npm/v1/security/audits/quick", "/npm/-/npm/v1/security/audits"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
			t.Errorf("GET %s: %d, Allow %q", p, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	// And the search is GET only.
	resp, _ = g.do(http.MethodHead, "/npm/-/v1/search?text=x", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET" {
		t.Errorf("HEAD search: %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestPathsThatAreNotTheRegistryAPI(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{
		"/npm/", "/npm/-/all", "/npm/-/v1/other", "/npm/-/package/lodash", "/npm/-/package/lodash/dist-tags/latest",
		"/npm/lodash/", "/npm/lodash/1.0.0/extra", "/npm/lodash/-", "/npm/-/npm/v1/security",
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times: %+v", n, g.ups["npmjs"].requests(""))
	}
}

// TestAnInvalidNameIsA400 is npm spec §4.1: the rules are applied before
// any upstream is asked.
func TestAnInvalidNameIsA400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for _, p := range []string{
		"/npm/.hidden", "/npm/_private", "/npm/@scope", "/npm/a%20b", "/npm/node_modules",
		"/npm/@scope/.x", "/npm/a%25b", "/npm/.hidden/1.0.0", "/npm/.hidden/-/x-1.tgz",
		"/npm/-/package/.hidden/dist-tags", "/npm/" + strings.Repeat("a", 215),
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
		if resp.Header.Get(cache.CacheHeader) != "" {
			t.Errorf("GET %s carries a cache result: a 400 is about the request", p)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestAnInvalidFileIsA400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for _, p := range []string{
		"/npm/x/-/x-1.0.0.tar.gz", "/npm/x/-/.x.tgz", "/npm/x/-/..%2Fx.tgz", "/npm/x/-/a%2Fb.tgz",
		"/npm/x/-/x%00.tgz", "/npm/x/-/.tgz", "/npm/@s/x/-/x-1%0A.tgz",
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestPingAndWhoami are answered by the mirror itself (npm spec §4.5).
func TestPingAndWhoami(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{"/npm/-/ping", "/npm/-/ping?write=true"} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "{}" || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: %d %q %q", p, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
	}
	resp, _ := g.do(http.MethodHead, "/npm/-/ping", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("HEAD ping: %d", resp.StatusCode)
	}
	resp, body := g.get("/npm/-/whoami", "Authorization", "Bearer a-token")
	var who struct{ Error string }
	if resp.StatusCode != http.StatusUnauthorized || json.Unmarshal([]byte(body), &who) != nil || who.Error != "this mirror is anonymous" {
		t.Errorf("whoami: %d %s", resp.StatusCode, body)
	}
	if a := g.recordedOnce("/npm/-/whoami"); a.out.Status != http.StatusUnauthorized || a.out.Result != "" {
		t.Errorf("whoami recorded %+v", a.out)
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestARequestWithoutAHostIsRefused is review 1 M4: an HTTP/1.0 client may
// send no Host, and a document then has no base for its tarball URLs. It
// gets a 400 that says so, before any upstream is asked, rather than URLs
// that start with "http:///".
func TestARequestWithoutAHostIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	for _, path := range []string{"/npm/lodash", "/npm/lodash/4.17.21", "/npm/-/package/lodash/dist-tags"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(g.front.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "GET %s HTTP/1.0\r\n\r\n", path)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		conn.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "npm: the request names no host") {
			t.Errorf("%s without a Host: %d %s", path, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}
```

Create `internal/format/npm/page_test.go`:

```go
package npm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

func docOf(t *testing.T, body string) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
	return d
}

func tarballIn(t *testing.T, d map[string]any, version string) string {
	t.Helper()
	v, ok := d["versions"].(map[string]any)[version].(map[string]any)
	if !ok {
		t.Fatalf("no version %s in %v", version, d)
	}
	s, _ := v["dist"].(map[string]any)["tarball"].(string)
	return s
}

// TestBothVariantsAreTwoPages is npm spec §4.2: the Accept rule picks the
// variant, each variant is fetched with its own Accept, and each is a page
// of its own in the store.
func TestBothVariantsAreTwoPages(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})

	resp, body := g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("abbreviated: %d %s", resp.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Content-Type": "application/json", "Vary": "Accept", cache.CacheHeader: "miss",
		"Cache-Control": "max-age=600",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("abbreviated: %s = %q, want %q", k, got, want)
		}
	}
	if d := docOf(t, body); d["modified"] == nil || d["_rev"] != nil {
		t.Errorf("the abbreviated request got the full document: %s", body)
	}
	g.committed("npmjs", "lodash/-/abbrev")

	resp, body = g.get("/npm/lodash", "Accept", "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("full: %d %s", resp.StatusCode, body)
	}
	d := docOf(t, body)
	if d["_rev"] != "3-abc" || d["a-future-field"] == nil {
		t.Errorf("the full request did not get the full document, whole: %s", body)
	}
	g.committed("npmjs", "lodash/-/full")

	var accepts []string
	for _, s := range u.requests("/lodash") {
		accepts = append(accepts, s.accept)
	}
	if len(accepts) != 2 || !strings.Contains(accepts[0], installAccept) || accepts[1] != "application/json" {
		t.Errorf("the upstream was asked with %q", accepts)
	}
	// Each variant is a hit from now on, and any Accept that does not name
	// the abbreviated document is the full one.
	for _, accept := range []string{"*/*", ""} {
		resp, _ := g.get("/npm/lodash", "Accept", accept)
		if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("Accept %q: %s", accept, resp.Header.Get(cache.CacheHeader))
		}
	}
	if n := u.count("/lodash"); n != 2 {
		t.Errorf("the upstream was asked %d times, want once per variant", n)
	}
}

// TestTheTarballURLsPointAtThisMirror is npm spec §4.3: absolute URLs, the
// request's host, the repo's prefix, the decoded name, no upstream segment.
func TestTheTarballURLsPointAtThisMirror(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	g.ups["npmjs"].publish("@types/node", published{version: "20.1.0"})

	_, body := g.get("/npm/lodash", "Host", "mirror.corp:8080")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "http://mirror.corp:8080/npm/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("tarball = %q", got)
	}
	_, body = g.get("/npm/@types%2fnode", append([]string{"Host", "mirror.corp:8080"}, abbrevHeader...)...)
	if got := tarballIn(t, docOf(t, body), "20.1.0"); got != "http://mirror.corp:8080/npm/@types/node/-/node-20.1.0.tgz" {
		t.Errorf("scoped tarball = %q", got)
	}

	// A peer that is not a trusted proxy does not choose the host.
	fwd := []string{"Host", "mirror.corp:8080", "X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "https"}
	_, body = g.get("/npm/lodash", fwd...)
	if got := tarballIn(t, docOf(t, body), "4.17.21"); !strings.HasPrefix(got, "http://mirror.corp:8080/npm/") {
		t.Errorf("an untrusted X-Forwarded-Host was believed: %q", got)
	}
	// A trusted one does, scheme included, and the rendering is its own.
	g.mu.Lock()
	g.trust = true
	g.mu.Unlock()
	_, body = g.get("/npm/lodash", "Host", "10.0.0.5:8080", "X-Forwarded-Host", "npm.corp.example", "X-Forwarded-Proto", "https")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "https://npm.corp.example/npm/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("behind a trusted proxy: %q", got)
	}
	// Through an alias, the URLs keep the route the client chose.
	_, body = g.get(aliasPrefix+"/lodash", "Host", "mirror.corp:8080")
	if got := tarballIn(t, docOf(t, body), "4.17.21"); got != "http://mirror.corp:8080/repository/npm-group/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("through the alias: %q", got)
	}
	// One upstream request for the whole test: the renderings differ, the
	// stored document does not.
	if n := g.ups["npmjs"].count("/lodash"); n != 1 {
		t.Errorf("the upstream was asked %d times for lodash", n)
	}
}

// TestAScopedNameInAllThreeEncodings is npm spec §4.1: @scope/name,
// @scope%2Fname and @scope%2fname are one package, one key, one upstream
// request, and the upstream is asked in npm's own spelling.
func TestAScopedNameInAllThreeEncodings(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("@types/node", published{version: "20.1.0"})
	for i, p := range []string{"/npm/@types/node", "/npm/@types%2Fnode", "/npm/@types%2fnode"} {
		resp, body := g.get(p, abbrevHeader...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
		if i == 0 {
			g.committed("npmjs", "@types/node/-/abbrev")
		} else if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %s, want a hit on the same key", p, resp.Header.Get(cache.CacheHeader))
		}
	}
	reqs := u.requests("/@types/node")
	if len(reqs) != 1 || reqs[0].rawPath != "/@types%2fnode" {
		t.Errorf("the upstream saw %+v, want one request for /@types%%2fnode", reqs)
	}
}

// TestTheClientRevalidatesWithItsETag is npm spec §4.2: the ETag is derived
// from the rendered body, so a client's If-None-Match answers 304, and the
// cap on max-age is PyPI's. The body is the one rendered copy with the
// client's base put in (review 1 C1): the ETag is the sha256 of that copy's
// sha256 and the base, the same for a host every time, across restarts
// too, and another for another host.
func TestTheClientRevalidatesWithItsETag(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", ttl: 5 * time.Minute})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	resp, body := g.get("/npm/lodash", abbrevHeader...)
	etag, first := resp.Header.Get("ETag"), body
	base := g.front.URL + "/npm"
	copySum := sha256.Sum256([]byte(strings.ReplaceAll(body, base, sentinel)))
	if want := `"` + sum256(append(copySum[:], base...)) + `"`; etag != want {
		t.Errorf("ETag %q, want %q: the sha256 of the copy's sha256 and the base", etag, want)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Errorf("Content-Length %d for a body of %d bytes", resp.ContentLength, len(body))
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=300" {
		t.Errorf("Cache-Control = %q, want the ttl of 5m", got)
	}
	g.committed("npmjs", "lodash/-/abbrev")
	resp, body = g.get("/npm/lodash", append([]string{"If-None-Match", etag}, abbrevHeader...)...)
	if resp.StatusCode != http.StatusNotModified || body != "" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("If-None-Match: %d %q %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if a := g.recorded("/npm/lodash"); len(a) != 2 || a[1].out.Status != http.StatusNotModified || a[1].out.Result != cache.Hit {
		t.Errorf("recorded %+v", a)
	}
	// Another host is another body, and another ETag, of its own length.
	resp, other := g.get("/npm/lodash", append([]string{"If-None-Match", etag, "Host", "a-longer-host-name.example"}, abbrevHeader...)...)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") == etag || resp.ContentLength != int64(len(other)) {
		t.Errorf("another host: %d, ETag %q, length %d for %d bytes", resp.StatusCode, resp.Header.Get("ETag"), resp.ContentLength, len(other))
	}
	resp, body = g.do(http.MethodHead, "/npm/lodash", "", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("ETag") != etag || resp.ContentLength != int64(len(first)) {
		t.Errorf("HEAD: %d, %q, ETag %q, length %d", resp.StatusCode, body, resp.Header.Get("ETag"), resp.ContentLength)
	}
	// A restart renders the copy again, and the same ETag comes out.
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)
	if resp, _ := g.get("/npm/lodash", abbrevHeader...); resp.Header.Get("ETag") != etag {
		t.Errorf("after a restart: ETag %q, want %q", resp.Header.Get("ETag"), etag)
	}
}

// TestAStaleDocumentIsRevalidatedUpstream is the other half of 304: past its
// ttl the stored document is asked about with its ETag, and a 304 keeps it.
func TestAStaleDocumentIsRevalidatedUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", ttl: 10 * time.Minute})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})
	_, first := g.get("/npm/lodash", abbrevHeader...)
	g.committed("npmjs", "lodash/-/abbrev")
	g.clock.advance(11 * time.Minute)
	resp, body := g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || body != first || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("after a 304: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	reqs := u.requests("/lodash")
	if len(reqs) != 2 || reqs[1].ifNoneMatch == "" {
		t.Errorf("the upstream saw %+v, want a conditional second request", reqs)
	}
	// A new version upstream is a new body after the next ttl.
	u.publish("lodash", published{version: "4.17.21"}, published{version: "4.17.22"})
	g.clock.advance(11 * time.Minute)
	resp, body = g.get("/npm/lodash", abbrevHeader...)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "lodash-4.17.22.tgz") {
		t.Errorf("after a change: %d %s", resp.StatusCode, body)
	}
}

func TestANameTheUpstreamDoesNotHaveIsCachedAsNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for i := 0; i < 3; i++ {
		resp, _ := g.get("/npm/no-such-package", abbrevHeader...)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
			t.Fatalf("try %d: %d %s", i, resp.StatusCode, resp.Header.Get(cache.CacheHeader))
		}
	}
	// The other variant, a version and the tags share the answer: the
	// package is not there.
	g.get("/npm/no-such-package", "Accept", "application/json")
	g.get("/npm/no-such-package/1.0.0")
	g.get("/npm/-/package/no-such-package/dist-tags")
	if n := g.ups["npmjs"].count("/no-such-package"); n != 1 {
		t.Errorf("the upstream was asked %d times within not_found_ttl", n)
	}
}

func TestAnUpstreamFailureWithNothingHeldIsA502(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].handle("/broken", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
	resp, _ := g.get("/npm/broken", abbrevHeader...)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	// A document that is not JSON is the upstream's failure too, said once
	// in the log and answered 502, never passed on.
	g.ups["npmjs"].setDoc("html", "<html>maintenance</html>")
	resp, _ = g.get("/npm/html")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("a document that is not JSON: %d", resp.StatusCode)
	}
}

// TestADocumentOverTheCapIsRefused is npm spec §4.2: 502 and an event that
// names the package, rather than a client that times out on it.
func TestADocumentOverTheCapIsRefused(t *testing.T) {
	defer func(old int) { maxDocument = old }(maxDocument)
	maxDocument = 400
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("big", published{version: "1.0.0"}, published{version: "1.0.1"}, published{version: "1.0.2"})
	resp, _ := g.get("/npm/big", "Accept", "application/json")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if ev := g.eventsSaying("big"); len(ev) != 1 || ev[0].Level != "warn" || ev[0].Repo != "npm" {
		t.Errorf("events %+v, want one warning naming the package", g.events.Recent())
	}
}

// TestAVersionAndTheTagsComeFromTheFullDocument is npm spec §4.2 and
// acceptance criterion 4: npm view and npm dist-tag ls answer from the
// cache, with no upstream call on the second try.
func TestAVersionAndTheTagsComeFromTheFullDocument(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.20"}, published{version: "4.17.21"})
	u.publish("@types/node", published{version: "20.1.0"})

	for _, c := range []struct{ path, version string }{
		{"/npm/lodash/4.17.20", "4.17.20"},
		{"/npm/lodash/latest", "4.17.21"},
		{"/npm/@types%2fnode/20.1.0", "20.1.0"},
	} {
		resp, body := g.get(c.path, abbrevHeader...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", c.path, resp.StatusCode, body)
		}
		d := docOf(t, body)
		if d["version"] != c.version || d["description"] != "v"+c.version {
			t.Errorf("%s: %s", c.path, body)
		}
		dist := d["dist"].(map[string]any)
		if !strings.HasPrefix(dist["tarball"].(string), g.front.URL+"/npm/") {
			t.Errorf("%s: tarball %v", c.path, dist["tarball"])
		}
	}
	resp, body := g.get("/npm/lodash/9.9.9")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
		t.Errorf("an unknown version: %d %s", resp.StatusCode, body)
	}
	for _, p := range []string{"/npm/-/package/lodash/dist-tags", "/npm/-/package/@types%2fnode/dist-tags", "/npm/-/package/@types/node/dist-tags"} {
		resp, body := g.get(p)
		if d := docOf(t, body); resp.StatusCode != http.StatusOK || d["latest"] == nil || len(d) != 1 {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	g.committed("npmjs", "lodash/-/full")
	g.committed("npmjs", "@types/node/-/full")
	// Only the full document was asked for, once per package: a version
	// and the tags have no upstream request of their own, and the
	// abbreviated Accept of the version requests did not change that.
	for _, p := range []string{"/lodash", "/@types/node"} {
		reqs := u.requests(p)
		if len(reqs) != 1 || reqs[0].accept != "application/json" {
			t.Errorf("%s: the upstream saw %+v", p, reqs)
		}
	}
	if n := len(u.requests("")); n != 2 {
		t.Errorf("the upstream was asked %d times in all", n)
	}
	resp, _ = g.get("/npm/lodash/4.17.21")
	if resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the second try: %s", resp.Header.Get(cache.CacheHeader))
	}
}

// TestAPinnedNameIsAskedFromItsUpstreamOnly is npm spec §5.3 and acceptance
// criterion 3: a pinned scope never reaches the public registry, and a
// public name never reaches the pinned one.
func TestAPinnedNameIsAskedFromItsUpstreamOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("@myco/lib", published{version: "6.6.6"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})

	_, body := g.get("/npm/@myco%2flib", abbrevHeader...)
	if d := docOf(t, body); d["versions"].(map[string]any)["1.0.0"] == nil {
		t.Errorf("the pinned document came from elsewhere: %s", body)
	}
	g.get("/npm/lodash", abbrevHeader...)
	g.get("/npm/@myco/lib/-/lib-1.0.0.tgz")
	g.settle()
	if n := g.ups["npmjs"].count("/@myco/lib"); n != 0 {
		t.Errorf("the public registry was asked for the pinned scope %d times", n)
	}
	if n := g.ups["internal"].count("/lodash"); n != 0 {
		t.Errorf("the pinned registry was asked for a public name %d times", n)
	}
	// A pinned name its registry does not have is not found: it never
	// falls back to the public one.
	resp, _ := g.get("/npm/@myco/other", abbrevHeader...)
	if resp.StatusCode != http.StatusNotFound || g.ups["npmjs"].count("/@myco/other") != 0 {
		t.Errorf("an unknown pinned name: %d, public asked %d times", resp.StatusCode, g.ups["npmjs"].count("/@myco/other"))
	}
}

func TestADeniedNameIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.repo.Deny = []string{"evil-*"}
	g.ups["npmjs"].publish("evil-pkg", published{version: "1.0.0"})
	for _, p := range []string{"/npm/evil-pkg", "/npm/evil-pkg/1.0.0", "/npm/evil-pkg/-/evil-pkg-1.0.0.tgz"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestADocumentOnAForeignHostLosesThoseVersions is the egress fence of npm
// spec §6 in the document: a tarball on a host that is neither the
// upstream's nor one of its file_hosts is not advertised, and the operator
// is told once.
func TestADocumentOnAForeignHostLosesThoseVersions(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.setDoc("mixed", `{"name":"mixed","versions":{
	  "1.0.0":{"dist":{"tarball":"`+u.URL+`/mixed/-/mixed-1.0.0.tgz"}},
	  "1.0.1":{"dist":{"tarball":"https://cdn.example/mixed/-/mixed-1.0.1.tgz"}},
	  "1.0.2":{"dist":{"tarball":"https://cdn.example/mixed/-/mixed-1.0.2.tgz"}}}}`)
	for i := 0; i < 2; i++ {
		_, body := g.get("/npm/mixed", "Host", "h"+string(rune('a'+i)))
		if v := docOf(t, body)["versions"].(map[string]any); len(v) != 1 || v["1.0.0"] == nil {
			t.Errorf("versions %v", v)
		}
	}
	if ev := g.eventsSaying("cdn.example"); len(ev) != 1 || ev[0].Level != "warn" || !strings.Contains(ev[0].Message, "file_hosts") {
		t.Errorf("events %+v, want one warning about cdn.example", g.events.Recent())
	}
	resp, _ := g.get("/npm/mixed/-/mixed-1.0.1.tgz")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a tarball on a foreign host: %d", resp.StatusCode)
	}
	// With the host allowed, the version is served. The configuration
	// changes with a restart, which empties the rendered copies.
	g.upstream("npmjs").FileHosts = []string{"cdn.example"}
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)
	_, body := g.get("/npm/mixed", "Host", "hz")
	if v := docOf(t, body)["versions"].(map[string]any); len(v) != 3 {
		t.Errorf("with file_hosts: versions %v", v)
	}
}

// wrapRewrite puts a test's function in front of the format's rewriter, as
// the leader of a render reads it: under the format's lock.
func (g *rig) wrapRewrite(wrap func(next rewriter) rewriter) {
	g.fmt.mu.Lock()
	g.fmt.rewrite = wrap(g.fmt.rewrite)
	g.fmt.mu.Unlock()
}

// renderWaiters is how many requests wait for a render another request is
// doing.
func (g *rig) renderWaiters() int {
	g.fmt.mu.Lock()
	defer g.fmt.mu.Unlock()
	n := 0
	for _, fl := range g.fmt.flights {
		n += fl.waiters
	}
	return n
}

// TestOneRenderedCopyServesEveryHost is review 1 C1: a document is rendered
// once, whatever the hosts, proxies and aliases its clients come through,
// and each of them still gets its own URLs.
func TestOneRenderedCopyServesEveryHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	var renders atomic.Int32
	g.wrapRewrite(func(next rewriter) rewriter {
		return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
			renders.Add(1)
			return next(doc, name, u, keep)
		}
	})
	for _, c := range []struct {
		path, host, want string
	}{
		{"/npm/lodash", "a.example", "http://a.example/npm/"},
		{"/npm/lodash", "b.example:8080", "http://b.example:8080/npm/"},
		{aliasPrefix + "/lodash", "a.example", "http://a.example/repository/npm-group/"},
		{"/npm/lodash/4.17.21", "c.example", "http://c.example/npm/"},
		{"/npm/-/package/lodash/dist-tags", "d.example", ""},
	} {
		resp, body := g.get(c.path, "Host", c.host)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s from %s: %d %s", c.path, c.host, resp.StatusCode, body)
		}
		if c.want != "" && !strings.Contains(body, `"tarball":"`+c.want+"lodash/-/lodash-4.17.21.tgz") {
			t.Errorf("%s from %s: %s", c.path, c.host, body)
		}
		if strings.Contains(body, "\x00") || strings.Contains(body, sentinel) {
			t.Errorf("%s from %s: the sentinel went out: %q", c.path, c.host, body)
		}
	}
	if n := renders.Load(); n != 1 {
		t.Errorf("the document was rendered %d times, want once", n)
	}
	if n := g.fmt.docs.len(); n != 1 {
		t.Errorf("%d rendered copies are held, want one", n)
	}
}

// TestConcurrentRequestsForOneDocumentRenderOnce is review 1 C1: requests
// that find no rendered copy wait for the one render in progress rather
// than each doing their own.
func TestConcurrentRequestsForOneDocumentRenderOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("@types/node", published{version: "20.1.0"}, published{version: "20.1.1"})
	g.get("/npm/@types/node", "Accept", "application/json")
	g.committed("npmjs", "@types/node/-/full")
	// The store holds the document; the rendered copies are gone, as
	// after a restart.
	g.fmt.docs = newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize)

	var renders atomic.Int32
	release := make(chan struct{})
	g.wrapRewrite(func(next rewriter) rewriter {
		return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
			renders.Add(1)
			<-release
			return next(doc, name, u, keep)
		}
	})
	const n = 16
	var wg sync.WaitGroup
	bodies := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := g.get("/npm/@types/node", "Accept", "application/json", "Host", fmt.Sprintf("h%d.example", i))
			if resp.StatusCode != http.StatusOK {
				t.Errorf("request %d: %d", i, resp.StatusCode)
			}
			bodies[i] = body
		}()
	}
	eventually(t, "one render and every other request waiting for it", func() bool {
		return renders.Load() == 1 && g.renderWaiters() == n-1
	})
	close(release)
	wg.Wait()
	if got := renders.Load(); got != 1 {
		t.Errorf("%d renders for %d concurrent requests, want one", got, n)
	}
	for i, body := range bodies {
		if want := fmt.Sprintf("http://h%d.example/npm/@types/node/-/node-20.1.1.tgz", i); !strings.Contains(body, want) {
			t.Errorf("request %d did not get its own URLs: %s", i, body)
		}
	}
}

// blockingRenders holds every render until released, and counts how many
// are held at once.
type blockingRenders struct {
	mu           sync.Mutex
	inside, most int
	calls        int
	release      chan struct{}
	overTheBound bool
	bound        int
}

func (b *blockingRenders) wrap(next rewriter) rewriter {
	return func(doc []byte, name string, u *url.URL, keep keepFunc) (*rendered, error) {
		b.mu.Lock()
		b.inside++
		b.calls++
		b.most = max(b.most, b.inside)
		if b.bound > 0 && b.inside > b.bound {
			b.overTheBound = true
		}
		b.mu.Unlock()
		<-b.release
		b.mu.Lock()
		b.inside--
		b.mu.Unlock()
		return next(doc, name, u, keep)
	}
}

func (b *blockingRenders) state() (inside, most, calls int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inside, b.most, b.calls
}

// fetchAll asks for each package's full document at once, and waits for
// the answers.
func (g *rig) fetchAll(names []string) *sync.WaitGroup {
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, body := g.get("/npm/"+name, "Accept", "application/json"); resp.StatusCode != http.StatusOK {
				g.t.Errorf("%s: %d %s", name, resp.StatusCode, body)
			}
		}()
	}
	return &wg
}

// TestLargeRendersAreBounded is review 1 C1: at most renderSlots renders of
// a large document run at once, whatever the number of documents asked
// for, so that the transient memory has a bound an operator can read.
func TestLargeRendersAreBounded(t *testing.T) {
	defer func(old int64) { largeDocument = old }(largeDocument)
	largeDocument = 0 // every document is a large one
	g := newRig(t, upstreamSpec{name: "npmjs"})
	var names []string
	for i := range 2 * cap(renderSlots) {
		name := fmt.Sprintf("pkg%d", i)
		g.ups["npmjs"].publish(name, published{version: "1.0.0"})
		names = append(names, name)
	}
	b := &blockingRenders{release: make(chan struct{}), bound: cap(renderSlots)}
	g.wrapRewrite(b.wrap)
	wg := g.fetchAll(names)
	eventually(t, "the renders to fill every slot", func() bool {
		inside, _, _ := b.state()
		return inside == cap(renderSlots)
	})
	close(b.release)
	wg.Wait()
	_, most, calls := b.state()
	if b.overTheBound || most != cap(renderSlots) || calls != len(names) {
		t.Errorf("%d renders at most at once for a bound of %d, %d renders for %d documents", most, cap(renderSlots), calls, len(names))
	}
	if n := len(renderSlots); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}

// TestSmallRendersAreNotThrottled: the bound is for documents over
// largeDocument; the few kilobytes of most packages render at once.
func TestSmallRendersAreNotThrottled(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	var names []string
	for i := range 2 * cap(renderSlots) {
		name := fmt.Sprintf("small%d", i)
		g.ups["npmjs"].publish(name, published{version: "1.0.0"})
		names = append(names, name)
	}
	b := &blockingRenders{release: make(chan struct{})}
	g.wrapRewrite(b.wrap)
	wg := g.fetchAll(names)
	eventually(t, "every small render to run at once", func() bool {
		inside, _, _ := b.state()
		return inside == len(names)
	})
	close(b.release)
	wg.Wait()
}

// TestAClientThatLeavesDoesNotStopTheRender: a request waiting for another's
// render may give up; the render goes on and serves the next request.
func TestAClientThatLeavesDoesNotStopTheRender(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	b := &blockingRenders{release: make(chan struct{})}
	g.wrapRewrite(b.wrap)
	leader := g.fetchAll([]string{"lodash"})
	eventually(t, "the render to start", func() bool { _, _, calls := b.state(); return calls == 1 })
	req, err := http.NewRequest(http.MethodGet, g.front.URL+"/npm/lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	gone, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req.WithContext(gone))
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	eventually(t, "the second request to wait", func() bool { return g.renderWaiters() == 1 })
	cancel()
	if err := <-done; err == nil {
		t.Error("the request that left was answered")
	}
	eventually(t, "the waiter to leave", func() bool { return g.renderWaiters() == 0 })
	close(b.release)
	leader.Wait()
	if resp, _ := g.get("/npm/lodash", "Accept", "application/json"); resp.StatusCode != http.StatusOK {
		t.Errorf("after: %d", resp.StatusCode)
	}
	if _, _, calls := b.state(); calls != 1 {
		t.Errorf("%d renders, want one", calls)
	}
	eventually(t, "the request that left to be recorded", func() bool {
		for _, a := range g.recorded("/npm/lodash") {
			if a.out.Status == 499 {
				return true
			}
		}
		return false
	})
}
```

Create `internal/format/npm/tarball_test.go`:

```go
package npm

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// TestATarballIsFetchedOnceThenServedFromTheStore is npm spec §4.3 and §4.4:
// the document says where the tarball is and what its sha512 is, the fill
// checks it, and the store answers from then on.
func TestATarballIsFetchedOnceThenServedFromTheStore(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})
	_, body := g.get("/npm/lodash", abbrevHeader...)
	link := tarballIn(t, docOf(t, body), "4.17.21")
	path := strings.TrimPrefix(link, g.front.URL)

	resp, got := g.get(path)
	if resp.StatusCode != http.StatusOK || got != "tarball of lodash@4.17.21" || resp.Header.Get(cache.CacheHeader) != "miss" {
		t.Fatalf("miss: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), got)
	}
	m := g.committed("npmjs", "lodash/-/lodash-4.17.21.tgz")
	if m.Verified != "sha512" || m.Name != "lodash" {
		t.Errorf("stored with %+v, want verified sha512 under the package's name", m)
	}
	resp, got = g.get(path)
	if resp.StatusCode != http.StatusOK || got != "tarball of lodash@4.17.21" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("hit: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	// HEAD and Range are served from the store, as for a PyPI file.
	resp, _ = g.do(http.MethodHead, path, "")
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len("tarball of lodash@4.17.21")) {
		t.Errorf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.get(path, "Range", "bytes=0-6")
	if resp.StatusCode != http.StatusPartialContent || got != "tarball" {
		t.Errorf("Range: %d %q", resp.StatusCode, got)
	}
	if n := u.count("/lodash/-/lodash-4.17.21.tgz"); n != 1 {
		t.Errorf("the tarball was downloaded %d times", n)
	}
	if a := g.recorded(path); len(a) != 4 || a[0].out.Result != cache.Miss || a[1].out.Result != cache.Hit {
		t.Errorf("recorded %+v", a)
	}
}

// TestTheLockfileCase is npm spec §4.3: npm ci reads tarball URLs from the
// lockfile and asks for no document, so the mirror fetches one itself to
// know where the tarball is and what it must hash to.
func TestTheLockfileCase(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("@types/node", published{version: "20.1.0"})
	resp, got := g.get("/npm/@types/node/-/node-20.1.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of @types/node@20.1.0" {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if m := g.committed("npmjs", "@types/node/-/node-20.1.0.tgz"); m.Verified != "sha512" {
		t.Errorf("verified %q", m.Verified)
	}
	docs := u.requests("/@types/node")
	if len(docs) != 1 || !strings.Contains(docs[0].accept, installAccept) {
		t.Errorf("the document was asked for %+v, want once, abbreviated", docs)
	}
	// The document it read is the one installs read: it is stored, and the
	// next install's metadata request is a hit.
	g.committed("npmjs", "@types/node/-/abbrev")
	resp, _ = g.get("/npm/@types%2fnode", abbrevHeader...)
	if resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the document after a lockfile install: %s", resp.Header.Get(cache.CacheHeader))
	}
}

func TestTheHashTheFillChecks(t *testing.T) {
	for _, c := range []struct {
		hashes   hashes
		verified string
	}{
		{withBoth, "sha512"},
		{withSHA512, "sha512"},
		{withSHA1, "sha1"},
		{withNeither, ""},
	} {
		g := newRig(t, upstreamSpec{name: "npmjs"})
		g.ups["npmjs"].publish("pkg", published{version: "1.0.0", hashes: c.hashes})
		resp, got := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
		if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.0.0" {
			t.Fatalf("hashes %d: %d %q", c.hashes, resp.StatusCode, got)
		}
		if m := g.committed("npmjs", "pkg/-/pkg-1.0.0.tgz"); m.Verified != c.verified {
			t.Errorf("hashes %d: verified %q, want %q", c.hashes, m.Verified, c.verified)
		}
	}
}

// TestAVersionWithoutAHashIsNamedOnce is npm spec §4.4: stored unverified,
// with an info event naming the package once per name per start.
func TestAVersionWithoutAHashIsNamedOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("old-pkg", published{version: "0.1.0", hashes: withNeither}, published{version: "0.2.0", hashes: withNeither})
	g.get("/npm/old-pkg/-/old-pkg-0.1.0.tgz")
	g.get("/npm/old-pkg/-/old-pkg-0.2.0.tgz")
	g.committed("npmjs", "old-pkg/-/old-pkg-0.2.0.tgz")
	if ev := g.eventsSaying("old-pkg"); len(ev) != 1 || ev[0].Level != "info" {
		t.Errorf("events %+v, want one info event naming old-pkg", g.events.Recent())
	}
}

// TestAMismatchIsNeverStored is npm spec §4.4 and acceptance criterion 5:
// the tarball does not match the document, the client gets a 502, the
// store keeps nothing; and a good copy already held keeps serving whatever
// the upstream does to the file afterwards.
func TestAMismatchIsNeverStored(t *testing.T) {
	for _, h := range []hashes{withWrongSHA512, withWrongSHA1} {
		g := newRig(t, upstreamSpec{name: "npmjs"})
		g.ups["npmjs"].publish("pkg", published{version: "1.0.0", hashes: h})
		// The first bytes may already be on their way when the hash is
		// checked, which is at the end: the connection is then cut, and
		// the client never sees the last byte of a body that is wrong.
		if status, err := g.try(http.MethodGet, "/npm/pkg/-/pkg-1.0.0.tgz"); err == nil && status == http.StatusOK {
			t.Errorf("hashes %d: a tarball that does not match its document was delivered whole", h)
		}
		g.settle()
		if g.held("npmjs", "pkg/-/pkg-1.0.0.tgz") {
			t.Errorf("hashes %d: a tarball that does not match its document was stored", h)
		}
		if len(g.eventsSaying("hash mismatch")) == 0 {
			t.Errorf("hashes %d: no event: %+v", h, g.events.Recent())
		}
	}

	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	g.committed("npmjs", "pkg/-/pkg-1.0.0.tgz")
	u.alter("/pkg/-/pkg-1.0.0.tgz", []byte("altered"))
	resp, got := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.0.0" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the good copy: %d %q", resp.StatusCode, got)
	}
}

func TestAFileNoDocumentListsIsNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	resp, _ := g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
		t.Errorf("an unlisted file: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	// The document was fetched for the first request, which is as fresh as
	// it gets, and then not asked about again for ten seconds: an unknown
	// file name cannot be used to hammer the upstream (step-1 spec §8.4).
	for i := 0; i < 3; i++ {
		g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	}
	if n := u.count("/pkg"); n != 1 {
		t.Errorf("the document was asked %d times, want once", n)
	}
	// Past the floor, one more request is one revalidation, in case the
	// file was published since.
	g.clock.advance(11 * time.Second)
	g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	if reqs := u.requests("/pkg"); len(reqs) != 2 || reqs[1].ifNoneMatch == "" {
		t.Errorf("the document was asked %+v, want one revalidation more", reqs)
	}
	if n := u.count("/pkg/-/pkg-9.9.9.tgz"); n != 0 {
		t.Errorf("the upstream was asked for a file no document lists")
	}
	resp, _ = g.get("/npm/unknown/-/unknown-1.0.0.tgz")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a package nobody has: %d", resp.StatusCode)
	}
}

// TestAFileJustPublishedIsFound: a lockfile made a minute ago can name a
// version a fresh document does not list yet; the document is revalidated
// once and the version is found.
func TestAFileJustPublishedIsFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	g.get("/npm/pkg", abbrevHeader...)
	g.committed("npmjs", "pkg/-/abbrev")
	g.clock.advance(11 * time.Second) // past the ten-second floor of a forced revalidation
	u.publish("pkg", published{version: "1.0.0"}, published{version: "1.1.0"})
	resp, got := g.get("/npm/pkg/-/pkg-1.1.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.1.0" {
		t.Errorf("%d %q", resp.StatusCode, got)
	}
}

// TestTheUpstreamsAreTriedInOrder is npm spec §4.3 and §5.3 with two open
// upstreams: the first whose document lists the file wins, and once the
// mirror knows where a tarball comes from, a hit reads no document.
func TestTheUpstreamsAreTriedInOrder(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	first, second := g.ups["first"], g.ups["second"]
	second.publish("only-second", published{version: "1.0.0"})
	first.publish("both", published{version: "1.0.0"})
	second.publish("both", published{version: "1.0.0"})

	resp, got := g.get("/npm/only-second/-/only-second-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of only-second@1.0.0" {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	g.committed("second", "only-second/-/only-second-1.0.0.tgz")
	resp, _ = g.get("/npm/both/-/both-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("both: %d", resp.StatusCode)
	}
	g.committed("first", "both/-/both-1.0.0.tgz")
	if second.count("/both/-/both-1.0.0.tgz") != 0 {
		t.Error("the second upstream served a file the first one lists")
	}
	before := len(first.requests("")) + len(second.requests(""))
	for _, p := range []string{"/npm/only-second/-/only-second-1.0.0.tgz", "/npm/both/-/both-1.0.0.tgz"} {
		resp, _ := g.get(p)
		if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %s", p, resp.Header.Get(cache.CacheHeader))
		}
	}
	if after := len(first.requests("")) + len(second.requests("")); after != before {
		t.Errorf("the hits asked the upstreams %d times", after-before)
	}
}

// TestAnUpstreamThatFailsStopsTheSearch: the order is a security decision
// (npm spec §5.3), so a first upstream that cannot answer is not skipped in
// favour of the next one.
func TestAnUpstreamThatFailsStopsTheSearch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["first"].handle("/pkg", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
	g.ups["second"].publish("pkg", published{version: "1.0.0"})
	resp, _ := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if n := g.ups["second"].count("/pkg/-/pkg-1.0.0.tgz"); n != 0 {
		t.Errorf("the second upstream served the file while the first was down")
	}
}

func TestAPinnedTarballComesFromItsUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs"})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("@myco/lib", published{version: "1.0.0"})
	resp, _ := g.get("/npm/@myco%2Flib/-/lib-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d", resp.StatusCode)
	}
	g.committed("internal", "@myco/lib/-/lib-1.0.0.tgz")
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the public registry was asked %d times for a pinned scope", n)
	}
}

func TestAnIntegrityThatDoesNotReadIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.setDoc("bad", `{"name":"bad","versions":{"1.0.0":{"dist":{"tarball":"`+u.URL+`/bad/-/bad-1.0.0.tgz","integrity":"sha512-not*base64"}}}}`)
	u.alter("/bad/-/bad-1.0.0.tgz", []byte("x"))
	resp, _ := g.get("/npm/bad/-/bad-1.0.0.tgz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if u.count("/bad/-/bad-1.0.0.tgz") != 0 || g.held("npmjs", "bad/-/bad-1.0.0.tgz") {
		t.Error("a tarball whose integrity cannot be read was fetched")
	}
}

func TestHashOf(t *testing.T) {
	sum := sha512.Sum512([]byte("x"))
	hex512 := hex.EncodeToString(sum[:])
	sum2 := sha256.Sum256([]byte("x"))
	hex256 := hex.EncodeToString(sum2[:])
	for _, c := range []struct {
		integrity, shasum, want string
		ok                      bool
	}{
		{sri512([]byte("x")), "", "sha512:" + hex512, true},
		// The strongest of several, whatever their order; options after
		// "?" are part of SRI and say nothing about the digest.
		{"sha1-AAAA " + sri512([]byte("x")) + "?foo", "", "sha512:" + hex512, true},
		{"sha384-" + strings.Repeat("A", 64) + " " + sri512([]byte("x")), "", "sha512:" + hex512, true},
		// An SRI string without sha512 leaves the choice to shasum.
		{"sha1-" + "C+7Hteo/D9vJXQ3UfzxbwnXaijM=", "0BEEC7B5EA3F0FDBC95D0DD47F3C5BC275DA8A33", "sha1:0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", true},
		{"", "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "sha1:0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", true},
		{"", "", "", true},
		// An SRI sha256 is the engine's sha256 (review 1 M6): after sha512,
		// before shasum.
		{sri256([]byte("x")), "", "sha256:" + hex256, true},
		{sri256([]byte("x")) + " " + sri512([]byte("x")), "", "sha512:" + hex512, true},
		{sri256([]byte("x")), "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "sha256:" + hex256, true},
		{"sha256-" + strings.Repeat("A", 44), "", "", false},
		{"sha256-not*base64", "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "", false},
		// Unpadded base64 is still base64.
		{strings.TrimRight(sri512([]byte("x")), "="), "", "sha512:" + hex512, true},
		{"sha512-not*base64", "", "", false},
		{"sha512-AAAA", "", "", false},
		{"", "xyz", "", false},
		{"", strings.Repeat("a", 64), "", false},
	} {
		got, err := hashOf(c.integrity, c.shasum)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("hashOf(%q, %q) = %q, %v; want %q, ok %v", c.integrity, c.shasum, got, err, c.want, c.ok)
		}
	}
}

func sri256(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256-" + base64.StdEncoding.EncodeToString(s[:])
}

// TestATarballWithASHA256IntegrityIsVerified is review 1 M6: a registry that
// writes a sha256 SRI alone gets its tarballs checked against it.
func TestATarballWithASHA256IntegrityIsVerified(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	good, bad := []byte("tarball of s@1.0.0"), []byte("tarball of s@1.0.1")
	u.alter("/s/-/s-1.0.0.tgz", good)
	u.alter("/s/-/s-1.0.1.tgz", bad)
	u.setDoc("s", `{"name":"s","versions":{
	  "1.0.0":{"dist":{"tarball":"`+u.URL+`/s/-/s-1.0.0.tgz","integrity":"`+sri256(good)+`"}},
	  "1.0.1":{"dist":{"tarball":"`+u.URL+`/s/-/s-1.0.1.tgz","integrity":"`+sri256([]byte("something else"))+`"}}}}`)
	resp, got := g.get("/npm/s/-/s-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != string(good) {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if m := g.committed("npmjs", "s/-/s-1.0.0.tgz"); m.Verified != "sha256" {
		t.Errorf("stored with verified %q, want sha256", m.Verified)
	}
	g.try(http.MethodGet, "/npm/s/-/s-1.0.1.tgz")
	g.settle()
	if g.held("npmjs", "s/-/s-1.0.1.tgz") {
		t.Error("a tarball whose sha256 does not match was stored")
	}
}

// TestListedReadsTheDocumentTheWayTheRewriteDoes is re-review 1 N2: the
// version a tarball is fetched for is the one the document advertises,
// its keys matched exactly and the last of equal keys winning, as the
// rewrite reads them, where encoding/json's struct decoding folded case
// and merged duplicates.
func TestListedReadsTheDocumentTheWayTheRewriteDoes(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, c := range []struct{ what, doc, url, shasum string }{
		{"a key in another case is another key",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":"` + sha + `"}}},` +
				`"Versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/other/x-1.0.0.tgz"}}}}`,
			"https://registry.example/x/-/x-1.0.0.tgz", sha},
		{"the last versions wins",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz"}}},` +
				`"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"the last of a version wins",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz"}},` +
				`"1.0.0":{"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"the last dist wins whole",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz","shasum":"` + sha + `"},` +
				`"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"escapes are read",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":"` + sha + `"}}}}`,
			"https://registry.example/x/-/x-1.0.0.tgz", sha},
		{"a later null versions lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz"}}},"versions":null}`, "", ""},
		{"a tarball that is not a string lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":1}}}}`, "", ""},
		{"a shasum that is not a string lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":1}}}}`, "", ""},
	} {
		v, ok, err := listed([]byte(c.doc), "x", "x-1.0.0.tgz", docURL, nil)
		if err != nil || ok != (c.url != "") || v.url != c.url || v.shasum != c.shasum {
			t.Errorf("%s: %+v %v %v", c.what, v, ok, err)
		}
		if !ok {
			continue
		}
		// And it is the version the rewrite advertises.
		d, err := rewrite([]byte(c.doc), "x", docURL, nil)
		if err != nil || !strings.Contains(string(expand(d.body, base)), "x-1.0.0.tgz") {
			t.Errorf("%s: the rewrite does not advertise it: %v", c.what, err)
		}
	}
	for _, doc := range []string{`{"versions":[]}`, `{"versions":1,"versions":{}}`, `[]`, `{"versions":`} {
		if _, _, err := listed([]byte(doc), "x", "x-1.0.0.tgz", docURL, nil); err == nil {
			t.Errorf("%s: no error", doc)
		}
	}
	if _, ok, err := listed([]byte(`{}`), "x", "x-1.0.0.tgz", docURL, nil); ok || err != nil {
		t.Errorf("no versions: %v %v", ok, err)
	}
}

// TestListedCopiesNothingOfTheDocument is re-review 1 N2: a tarball miss
// reads the document where it lies, allocating an index of its versions
// and each version's tarball URL, parsed, and not a copy of it, outside the
// render slots as it is. The copy alone would be the whole document; the
// bound is half of it.
func TestListedCopiesNothingOfTheDocument(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"name":"x","versions":{`)
	const versions = 1000
	for i := range versions {
		if i > 0 {
			b.WriteString(",")
		}
		v := "1.0." + strconv.Itoa(i)
		b.WriteString(`"` + v + `":{"name":"x","version":"` + v + `","dependencies":{"a":"` + strings.Repeat("1", 2000) + `"},` +
			`"dist":{"tarball":"https://registry.example/x/-/x-` + v + `.tgz","shasum":"` + strings.Repeat("a", 40) + `"}}`)
	}
	b.WriteString(`}}`)
	doc := []byte(b.String())
	if _, ok, err := listed(doc, "x", "x-1.0.999.tgz", docURL, nil); !ok || err != nil {
		t.Fatalf("not listed: %v", err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	v, ok, err := listed(doc, "x", "x-1.0.999.tgz", docURL, nil)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("document %d bytes: %d bytes allocated", len(doc), allocated)
	if !ok || err != nil || !strings.HasSuffix(v.url, "/x-1.0.999.tgz") {
		t.Fatalf("%+v %v %v", v, ok, err)
	}
	if bound := uint64(len(doc) / 2); allocated > bound {
		t.Errorf("finding one tarball in a %d-byte document allocated %d bytes, over %d", len(doc), allocated, bound)
	}
}
```

Create `internal/format/npm/services_test.go`:

```go
package npm

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

const (
	bulkPath  = "/-/npm/v1/security/advisories/bulk"
	bulkBody  = `{"lodash":["4.17.20"]}`
	bulkReply = `{"lodash":[{"id":1,"severity":"high"}]}`
)

func auditUpstream(u *fakeRegistry, path string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Only", "not relayed")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(bulkReply))
	})
}

// TestTheAuditIsForwardedWithItsBody is npm spec §4.5: to the first
// upstream with services, as received, with the answer relayed, nothing
// stored, counted as a pass-through.
func TestTheAuditIsForwardedWithItsBody(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{bulkPath, "/-/npm/v1/security/audits/quick", "/-/npm/v1/security/audits"} {
		auditUpstream(g.ups["npmjs"], p)
		resp, body := g.do(http.MethodPost, "/npm"+p, bulkBody, "Content-Type", "application/json")
		if resp.StatusCode != http.StatusOK || body != bulkReply || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %q %s", p, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		if resp.Header.Get("X-Upstream-Only") != "" {
			t.Errorf("%s: an upstream header was relayed", p)
		}
		reqs := g.ups["npmjs"].requests(p)
		if len(reqs) != 1 || reqs[0].method != http.MethodPost || reqs[0].body != bulkBody || reqs[0].contentType != "application/json" {
			t.Errorf("%s: the upstream saw %+v", p, reqs)
		}
		if a := g.recordedOnce("/npm" + p); a.out.Result != cache.Passthrough || a.out.Upstream != "npmjs" {
			t.Errorf("%s: recorded %+v", p, a.out)
		}
	}
	if n := len(g.ups["internal"].requests("")); n != 0 {
		t.Errorf("the upstream without services was asked %d times", n)
	}
	if keys := g.heldKeys(); len(keys) != 0 {
		t.Errorf("an audit was stored: %v", keys)
	}
}

// TestAGzippedAuditReachesTheUpstreamDecoded: npm sends the bulk advisory
// request gzipped, with Content-Encoding: gzip. The relay passes only the
// request's Content-Type on, so the body is decoded here, within the same
// 8 MiB, rather than sent as bytes the upstream cannot read.
func TestAGzippedAuditReachesTheUpstreamDecoded(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(bulkBody))
	zw.Close()
	resp, body := g.do(http.MethodPost, "/npm"+bulkPath, zb.String(), "Content-Type", "application/json", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusOK || body != bulkReply {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if reqs := g.ups["npmjs"].requests(bulkPath); len(reqs) != 1 || reqs[0].body != bulkBody || reqs[0].contentEncoding != "" {
		t.Errorf("the upstream saw %+v", reqs)
	}
	// A body that says gzip and is not is the client's error.
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, "plain", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a broken gzip body: %d", resp.StatusCode)
	}
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, "x", "Content-Encoding", "br")
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("an encoding the mirror cannot read: %d", resp.StatusCode)
	}
}

func TestAnAuditOverTheCapIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	big := strings.Repeat("x", maxServiceBody+1)
	resp, _ := g.do(http.MethodPost, "/npm"+bulkPath, big, "Content-Type", "application/json")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over 8 MiB: %d", resp.StatusCode)
	}
	// So is a small gzip body that decodes to more than the cap.
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(big))
	zw.Close()
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, zb.String(), "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a gzip body over 8 MiB decoded: %d", resp.StatusCode)
	}
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestWithoutAServicesUpstreamTheServicesAreNotFound: npm install ignores
// the 404, npm audit reports the endpoint as unavailable (npm spec §4.5).
func TestWithoutAServicesUpstreamTheServicesAreNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "nexus"})
	resp, _ := g.do(http.MethodPost, "/npm"+bulkPath, bulkBody)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("audit: %d", resp.StatusCode)
	}
	resp, _ = g.get("/npm/-/v1/search?text=lodash")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("search: %d", resp.StatusCode)
	}
	if n := len(g.ups["nexus"].requests("")); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestTheSearchIsForwardedWithItsQuery(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	g.ups["npmjs"].handle("/-/v1/search", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objects":[],"total":0}`))
	})
	resp, body := g.get("/npm/-/v1/search?text=lodash&size=20", "Accept", "application/json")
	if resp.StatusCode != http.StatusOK || body != `{"objects":[],"total":0}` || resp.Header.Get(cache.CacheHeader) != "passthrough" {
		t.Errorf("%d %s %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if reqs := g.ups["npmjs"].requests("/-/v1/search"); len(reqs) != 1 || reqs[0].query != "text=lodash&size=20" {
		t.Errorf("the upstream saw %+v", reqs)
	}
	g.get("/npm/-/v1/search?text=lodash&size=20")
	if n := g.ups["npmjs"].count("/-/v1/search"); n != 2 {
		t.Errorf("a search was answered from a cache: %d upstream requests", n)
	}
}

// TestTheClientsAuthorizationNeverReachesAnUpstream is npm spec §4.6: a
// client configured with a token for the mirror sends it; the mirror reads
// anonymously, and an upstream gets its own credentials only.
func TestTheClientsAuthorizationNeverReachesAnUpstream(t *testing.T) {
	g := newRig(t,
		upstreamSpec{name: "internal", names: []string{"@myco/*"}, auth: tokenAuth(t, "upstream-token")},
		upstreamSpec{name: "npmjs", services: true})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	auditUpstream(g.ups["npmjs"], bulkPath)
	g.ups["npmjs"].handle("/-/v1/search", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) })

	client := []string{"Authorization", "Bearer client-secret"}
	g.get("/npm/lodash", append(client, abbrevHeader...)...)
	g.get("/npm/lodash/-/lodash-4.17.21.tgz", client...)
	g.get("/npm/@myco%2flib", client...)
	g.get("/npm/@myco/lib/-/lib-1.0.0.tgz", client...)
	g.get("/npm/-/v1/search?text=x", client...)
	g.do(http.MethodPost, "/npm"+bulkPath, bulkBody, client...)
	g.settle()

	for name, u := range g.ups {
		reqs := u.requests("")
		if len(reqs) == 0 {
			t.Errorf("%s was never asked: the test proves nothing", name)
		}
		for _, s := range reqs {
			if strings.Contains(s.auth, "client-secret") {
				t.Errorf("%s received the client's Authorization on %s %s", name, s.method, s.path)
			}
			if name == "internal" && s.auth != "Bearer upstream-token" {
				t.Errorf("internal was asked %s without its own token (%q)", s.path, s.auth)
			}
			if name == "npmjs" && s.auth != "" {
				t.Errorf("npmjs was sent %q on %s", s.auth, s.path)
			}
		}
	}
}

// sameJSON reports whether two JSON texts say the same thing.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, a)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return reflect.DeepEqual(x, y)
}

func gzipped(s string) string {
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(s))
	zw.Close()
	return zb.String()
}

// TestTheBulkAuditLeavesThePinnedNamesInside is review 1 I1: npm sends the
// whole lockfile's package list to the bulk advisory endpoint on every
// install, and a name pinned to another upstream must not reach the
// services upstream that way. The pinned names are taken out; the rest goes
// as it came.
func TestTheBulkAuditLeavesThePinnedNamesInside(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	body := `{"@myco/secret-service":["3.1.0"],"lodash":["4.17.20","4.17.21"],"@types/node":["20.1.0"],"@myco/ui":["1.0.0"]}`
	want := `{"lodash":["4.17.20","4.17.21"],"@types/node":["20.1.0"]}`
	for i, c := range []struct {
		body string
		head []string
	}{
		{body, []string{"Content-Type", "application/json"}},
		{gzipped(body), []string{"Content-Type", "application/json", "Content-Encoding", "gzip"}},
	} {
		resp, got := g.do(http.MethodPost, "/npm"+bulkPath, c.body, c.head...)
		if resp.StatusCode != http.StatusOK || got != bulkReply {
			t.Fatalf("case %d: %d %s", i, resp.StatusCode, got)
		}
		reqs := g.ups["npmjs"].requests(bulkPath)
		sent := reqs[len(reqs)-1].body
		if strings.Contains(sent, "@myco") || !sameJSON(t, sent, want) {
			t.Errorf("case %d: the services upstream received %s", i, sent)
		}
		// What is left is the client's text, value for value.
		if !strings.Contains(sent, `"lodash":["4.17.20","4.17.21"]`) {
			t.Errorf("case %d: a value was rewritten: %s", i, sent)
		}
	}
	// A list of pinned names only is still an audit: an empty one.
	g.do(http.MethodPost, "/npm"+bulkPath, `{"@myco/a":["1.0.0"]}`)
	reqs := g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; !sameJSON(t, sent, `{}`) {
		t.Errorf("only pinned names: the upstream received %s", sent)
	}
	// Without a pinned name, the body goes as it came, byte for byte.
	spaced := "{ \"lodash\" : [\"4.17.20\"] }"
	g.do(http.MethodPost, "/npm"+bulkPath, spaced)
	reqs = g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; sent != spaced {
		t.Errorf("a body with nothing to take out became %q", sent)
	}
	// And what is not JSON is not a package list: it goes untouched, for the
	// upstream to refuse.
	g.do(http.MethodPost, "/npm"+bulkPath, `{"@myco/a":`)
	reqs = g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; sent != `{"@myco/a":` {
		t.Errorf("a body that is not JSON became %q", sent)
	}
	if n := len(g.ups["internal"].requests("")); n != 0 {
		t.Errorf("the pinned upstream was asked %d times", n)
	}
}

// legacyAudit is the body of npm 6's and Yarn 1's audit: the lockfile's
// tree, with the pinned scope at the top, deeper down, and as a dependency
// of a pinned package.
const legacyAudit = `{
  "name": "app", "version": "1.0.0",
  "install": ["@myco/ui", "lodash"], "remove": [],
  "metadata": {"npm_version": "6.14.18", "node_version": "v14.21.3", "platform": "linux"},
  "requires": {"@myco/ui": "^1.0.0", "express": "^4.21.2", "lodash": "4.17.20"},
  "dependencies": {
    "@myco/ui": {"version": "1.0.0", "integrity": "sha512-a", "requires": {"@myco/tokens": "^2.0.0", "react": "^18.0.0"},
      "dependencies": {"@myco/tokens": {"version": "2.1.0"}}},
    "express": {"version": "4.21.2", "requires": {"accepts": "~1.3.8", "@myco/logger": "^1.0.0"},
      "dependencies": {"@myco/logger": {"version": "1.2.0", "dev": true}, "accepts": {"version": "1.3.8", "requires": {"mime-types": "~2.1.34"}}}},
    "lodash": {"version": "4.17.20", "integrity": "sha512-b"},
    "react": {"version": "18.3.1"}
  }
}`

const legacyStripped = `{
  "name": "app", "version": "1.0.0",
  "install": ["lodash"], "remove": [],
  "metadata": {"npm_version": "6.14.18", "node_version": "v14.21.3", "platform": "linux"},
  "requires": {"express": "^4.21.2", "lodash": "4.17.20"},
  "dependencies": {
    "express": {"version": "4.21.2", "requires": {"accepts": "~1.3.8"},
      "dependencies": {"accepts": {"version": "1.3.8", "requires": {"mime-types": "~2.1.34"}}}},
    "lodash": {"version": "4.17.20", "integrity": "sha512-b"},
    "react": {"version": "18.3.1"}
  }
}`

// TestTheLegacyAuditLeavesThePinnedNamesInside is review 1 I1 for npm 6 and
// Yarn 1: the pinned names come out of requires and dependencies at every
// level, and out of the list of what the command installs.
func TestTheLegacyAuditLeavesThePinnedNamesInside(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{"/-/npm/v1/security/audits", "/-/npm/v1/security/audits/quick"} {
		auditUpstream(g.ups["npmjs"], p)
		for i, c := range []struct {
			body string
			head []string
		}{
			{legacyAudit, []string{"Content-Type", "application/json"}},
			{gzipped(legacyAudit), []string{"Content-Type", "application/json", "Content-Encoding", "gzip"}},
		} {
			resp, got := g.do(http.MethodPost, "/npm"+p, c.body, c.head...)
			if resp.StatusCode != http.StatusOK || got != bulkReply {
				t.Fatalf("%s case %d: %d %s", p, i, resp.StatusCode, got)
			}
			reqs := g.ups["npmjs"].requests(p)
			sent := reqs[len(reqs)-1].body
			if strings.Contains(sent, "@myco") || !sameJSON(t, sent, legacyStripped) {
				t.Errorf("%s case %d: the services upstream received\n%s", p, i, sent)
			}
		}
		g.do(http.MethodPost, "/npm"+p, "not json at all")
		reqs := g.ups["npmjs"].requests(p)
		if sent := reqs[len(reqs)-1].body; sent != "not json at all" {
			t.Errorf("%s: a body that is not JSON became %q", p, sent)
		}
	}
}

// legacyPath is the legacy audit endpoint of npm 6 and Yarn 1.
const legacyPath = "/-/npm/v1/security/audits"

// nested is body wrapped in {"dependencies":{"a": ... }} n times: a legacy
// audit body whose tree goes 2n objects deeper than body's.
func nested(n int, body string) string {
	return strings.Repeat(`{"dependencies":{"a":`, n) + body + strings.Repeat(`}}`, n)
}

// TestADeepLegacyAuditIsRefusedAtOnce is re-review 1 N1: the stripper
// used to rescan and recopy every dependency's subtree once per level, so
// that 7.5 KB of gzip from an anonymous client, nesting dependencies 9980
// levels around a 7 MiB string, held a core for 25 s and churned 70 GB. No
// lockfile nests anywhere near 64 levels: such a body is refused, before
// anything is copied, and the upstream never hears of it.
func TestADeepLegacyAuditIsRefusedAtOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	plain := nested(4990, `{"version":"`+strings.Repeat("x", 7<<20)+`"}`)
	if len(plain) > maxServiceBody || !json.Valid([]byte(plain)) {
		t.Fatalf("the body is not what the test means: %d bytes", len(plain))
	}
	z := gzipped(plain)
	start := time.Now()
	resp, body := g.do(http.MethodPost, "/npm"+legacyPath, z, "Content-Type", "application/json", "Content-Encoding", "gzip")
	took := time.Since(start)
	t.Logf("plain %d bytes, gzipped %d bytes: %d in %v", len(plain), len(z), resp.StatusCode, took)
	if resp.StatusCode != http.StatusBadRequest || body != `{"error":"npm: the audit body nests too deep"}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("%d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if took > 5*time.Second {
		t.Errorf("the refusal took %v", took)
	}
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the services upstream was asked %d times", n)
	}
	// And the stripper itself, behind the cap, reads such a body in one
	// pass: in time linear in its size, whatever its depth.
	h := &repoHandler{f: g.fmt, repo: g.repo}
	pinned := strings.Replace(plain, `"a"`, `"@myco/a"`, 1)
	start = time.Now()
	out := h.withoutPinned(g.upstream("npmjs"), legacyPath[1:], []byte(pinned))
	took = time.Since(start)
	t.Logf("stripped directly in %v", took)
	if string(out) != `{"dependencies":{}}` {
		t.Errorf("stripped directly: %.80s", out)
	}
	if took > 5*time.Second {
		t.Errorf("stripping directly took %v", took)
	}
}

// TestTheAuditDepthCapIs64 draws the line of re-review 1 N1 where it is:
// 64 levels of objects and arrays go, 65 do not; the bulk body, flat by
// its nature, is never refused for a value nested deep inside it.
func TestTheAuditDepthCapIs64(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	auditUpstream(g.ups["npmjs"], legacyPath+"/quick")
	auditUpstream(g.ups["npmjs"], bulkPath)
	deep := func(n int) string { return strings.Repeat(`{"x":`, n-1) + `{}` + strings.Repeat(`}`, n-1) }
	arrays := func(n int) string { return `{"x":` + strings.Repeat(`[`, n-1) + strings.Repeat(`]`, n-1) + `}` }
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{legacyPath, deep(64), http.StatusOK},
		{legacyPath, deep(65), http.StatusBadRequest},
		{legacyPath, arrays(64), http.StatusOK},
		{legacyPath, arrays(65), http.StatusBadRequest},
		{legacyPath + "/quick", deep(65), http.StatusBadRequest},
		// Not JSON: it goes as it came, whatever it looks like.
		{legacyPath, strings.Repeat("{", 100), http.StatusOK},
		{bulkPath, `{"@myco/a":["1"],"lodash":` + strings.Repeat(`[`, 5000) + strings.Repeat(`]`, 5000) + `}`, http.StatusOK},
	} {
		resp, body := g.do(http.MethodPost, "/npm"+c.path, c.body, "Content-Type", "application/json")
		if resp.StatusCode != c.want {
			t.Errorf("%s %.40s...: %d %s", c.path, c.body, resp.StatusCode, body)
		}
	}
	reqs := g.ups["npmjs"].requests(bulkPath)
	if len(reqs) != 1 || reqs[0].body != `{"lodash":`+strings.Repeat(`[`, 5000)+strings.Repeat(`]`, 5000)+`}` {
		t.Errorf("the bulk body with a nested value reached the upstream as %.80q", reqs)
	}
}

// TestALegacyAuditIsStrippedInOnePass is re-review 1 N1 at a depth a body
// may have: 30 levels of dependencies, 61 objects, each level with a
// pinned name to take out of its requires and of its dependencies, around
// a 1 MiB string. The stripper reads the body once and writes it once:
// what it allocates is a few times the body, where copying every subtree
// at every level cost about sixty.
func TestALegacyAuditIsStrippedInOnePass(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	const levels = 30
	blob := `{"version":"1.0.0","blob":"` + strings.Repeat("x", 1<<20) + `"}`
	in, want := blob, blob
	for range levels {
		in = `{"version":"1.0.0","requires":{"@myco/p":"1","lodash":"2"},"dependencies":{"@myco/p":{"version":"1"},"a":` + in + `}}`
		want = `{"version":"1.0.0","requires":{"lodash":"2"},"dependencies":{"a":` + want + `}}`
	}
	body := []byte(in)
	h := &repoHandler{f: g.fmt, repo: g.repo}
	up := g.upstream("npmjs")
	h.withoutPinned(up, "-/npm/v1/security/audits", body) // warm the name cache

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out := h.withoutPinned(up, "-/npm/v1/security/audits", body)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("body %d bytes: %d bytes allocated", len(body), allocated)
	if string(out) != want {
		t.Errorf("the stripped body is not what was expected: %d bytes, want %d", len(out), len(want))
	}
	if bound := 3 * uint64(len(body)); allocated > bound {
		t.Errorf("stripping a %d-byte body allocated %d bytes, over %d", len(body), allocated, bound)
	}
	// Through the handler, the same body is under the cap and goes stripped.
	resp, got := g.do(http.MethodPost, "/npm"+legacyPath, gzipped(in), "Content-Type", "application/json", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusOK || got != bulkReply {
		t.Fatalf("%d %s", resp.StatusCode, got)
	}
	if reqs := g.ups["npmjs"].requests(legacyPath); len(reqs) != 1 || reqs[0].body != want {
		t.Errorf("the services upstream did not receive the stripped body")
	}
}
```

Create `internal/format/npm/guides_test.go`:

```go
package npm

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of npm spec §9.1: the client matrix
// runs each of these identifiers, so a guide that loses one breaks it.
var wantSnippets = map[string][]string{
	"npm":        {"npmrc", "npm.env", "npm.check"},
	"yarn":       {"yarn.config"},
	"yarn-berry": {"yarnrc.yml"},
	"pnpm":       {"pnpm.npmrc"},
	"bun":        {"bunfig.toml"},
	"docker":     {"dockerfile.node"},
}

func guideData(host string, pinned bool) guides.Data {
	repo := &config.Repo{Name: "npm", Format: config.FormatNPM, Upstreams: []*config.Upstream{
		{Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
	}}
	if pinned {
		repo.Upstreams = append([]*config.Upstream{{Name: "nexus", URL: "https://nexus/", Names: []string{"@myco/*"}}}, repo.Upstreams...)
	}
	return guides.DataForHost(host, repo, "")
}

func renderAll(t *testing.T, d guides.Data) map[string]guides.Guide {
	t.Helper()
	out := map[string]guides.Guide{}
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = g
	}
	return out
}

func snippet(g guides.Guide, id string) string {
	for _, s := range g.Snippets {
		if s.ID == id {
			return s.Body
		}
	}
	return ""
}

func TestGuidesCoverTheSixEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range New(format.Deps{}).Guides() {
		reg.Add(config.FormatNPM, tpl)
	}
	envs := reg.Envs(config.FormatNPM)
	if strings.Join(envs, ",") != "npm,yarn,yarn-berry,pnpm,bun,docker" {
		t.Errorf("environments %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, host := range []string{"https://mirror.example:8443", "http://mirror.example:8080"} {
		for env, g := range renderAll(t, guideData(host, false)) {
			if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
				t.Errorf("%s: purpose %q, check %q, %d pitfalls", env, g.Purpose, g.Check, len(g.Pitfalls))
			}
			var ids []string
			joined := g.Purpose + g.Check
			for _, s := range g.Snippets {
				if s.Body == "" || s.Title == "" || s.Lang == "" {
					t.Errorf("%s/%s: incomplete snippet %+v", env, s.ID, s)
				}
				if strings.Contains(s.Body, "&amp;") || strings.Contains(s.Body, "&#") {
					t.Errorf("%s/%s: the body is HTML-escaped:\n%s", env, s.ID, s.Body)
				}
				ids = append(ids, s.ID)
				joined += s.Body
			}
			if strings.Join(ids, ",") != strings.Join(wantSnippets[env], ",") {
				t.Errorf("%s: snippets %v, want %v", env, ids, wantSnippets[env])
			}
			// Every guide points at the registry URL of this repo, with its
			// trailing slash: npm and yarn resolve paths against it.
			if !strings.Contains(joined, host+"/npm/") {
				t.Errorf("%s: the guide never gives %s/npm/", env, host)
			}
		}
	}
}

// TestTheSnippetsSayWhatSpec91Says checks the settings themselves: the
// matrix runs them, and a user copies them.
func TestTheSnippetsSayWhatSpec91Says(t *testing.T) {
	gs := renderAll(t, guideData("https://m.example", false))
	for _, c := range []struct{ env, id, want string }{
		{"npm", "npmrc", "registry=https://m.example/npm/"},
		{"npm", "npm.env", "export NPM_CONFIG_REGISTRY=https://m.example/npm/"},
		{"npm", "npm.check", "npm ping --registry https://m.example/npm/"},
		{"yarn", "yarn.config", "yarn config set registry https://m.example/npm/"},
		{"yarn-berry", "yarnrc.yml", `npmRegistryServer: "https://m.example/npm/"`},
		{"pnpm", "pnpm.npmrc", "registry=https://m.example/npm/"},
		{"bun", "bunfig.toml", "[install]\nregistry = \"https://m.example/npm/\""},
		{"docker", "dockerfile.node", "ARG NPM_CONFIG_REGISTRY=https://m.example/npm/"},
	} {
		if body := snippet(gs[c.env], c.id); !strings.Contains(body, c.want) {
			t.Errorf("%s/%s does not say %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	// The Dockerfile keeps the setting out of the image that ships: an ARG
	// in the build stage, never an ENV, and a final stage of its own.
	df := snippet(gs["docker"], "dockerfile.node")
	if strings.Contains(df, "ENV NPM_CONFIG_REGISTRY") || strings.Count(df, "FROM ") < 2 {
		t.Errorf("the Dockerfile leaks the registry into the image:\n%s", df)
	}
	if i, j := strings.Index(df, "ARG NPM_CONFIG_REGISTRY"), strings.Index(df, "RUN npm ci"); i < 0 || j < 0 || i > j {
		t.Errorf("the ARG must come before the install step:\n%s", df)
	}
}

// TestYarnBerryNeedsTheHostOverPlainHTTP is npm spec §9.1: yarn berry
// refuses a plain-HTTP registry unless its host is whitelisted, by name.
func TestYarnBerryNeedsTheHostOverPlainHTTP(t *testing.T) {
	insecure := snippet(renderAll(t, guideData("http://mirror.example:8080", false))["yarn-berry"], "yarnrc.yml")
	if !strings.Contains(insecure, "unsafeHttpWhitelist:\n  - \"mirror.example\"") {
		t.Errorf("yarnrc.yml over plain http:\n%s", insecure)
	}
	secure := snippet(renderAll(t, guideData("https://mirror.example", false))["yarn-berry"], "yarnrc.yml")
	if strings.Contains(secure, "unsafeHttpWhitelist") {
		t.Errorf("yarnrc.yml over TLS whitelists plain HTTP:\n%s", secure)
	}
}

func TestPinnedScopesNeedNoScopeLine(t *testing.T) {
	plain := renderAll(t, guideData("https://m.example", false))
	pinned := renderAll(t, guideData("https://m.example", true))
	for env := range wantSnippets {
		if pinned[env].Purpose == plain[env].Purpose {
			t.Errorf("%s: a repo with pinned names reads the same as one without", env)
		}
		if !strings.Contains(strings.ToLower(pinned[env].Purpose), "pin") {
			t.Errorf("%s: the purpose does not say that names are pinned: %s", env, pinned[env].Purpose)
		}
	}
}

// TestEachLockfileIsDescribedAsTheClientWritesIt: which lockfiles record
// the mirror's host is a property of each client, checked against them
// (npm and Yarn 1 and bun record tarball URLs; Yarn 2 and later and pnpm
// record none for the configured registry).
func TestEachLockfileIsDescribedAsTheClientWritesIt(t *testing.T) {
	gs := renderAll(t, guideData("http://m.example:8080", false))
	for env, want := range map[string]string{
		"yarn":       "yarn.lock` records, and rewrites none of them",
		"yarn-berry": "record no registry URL in `yarn.lock`",
		"pnpm":       "records no registry URL in `pnpm-lock.yaml`",
		"bun":        "records every tarball's URL in `bun.lock`",
	} {
		if text := strings.Join(gs[env].Pitfalls, "\n"); !strings.Contains(text, want) {
			t.Errorf("%s: the pitfalls do not say %q:\n%s", env, want, text)
		}
	}
}

// TestThePitfallsOfSpec91 are in every guide: lockfiles and their hosts,
// the scope line that is not needed, audit and services.
func TestThePitfallsOfSpec91(t *testing.T) {
	for env, g := range renderAll(t, guideData("http://m.example:8080", false)) {
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{
			"replace-registry-host", "registry.npmjs.org", "m.example:8080", "@myco:registry=", "services", "audit",
			// Review 1 I1: what an install sends by default, and how to keep it in.
			"`npm install` and `npm ci` run `npm audit` by default", "pinned to other upstreams", "`audit=false`", "`--no-audit`",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls never mention %q:\n%s", env, want, text)
			}
		}
	}
}

// TestTheNPMGuideSaysPublishingStopsAtTheClient is review 1 I2: npm publish
// and npm login fail before they reach the mirror, with npm's own message.
func TestTheNPMGuideSaysPublishingStopsAtTheClient(t *testing.T) {
	text := strings.Join(renderAll(t, guideData("https://m.example", false))["npm"].Pitfalls, "\n")
	if !strings.Contains(text, "`npm publish` and `npm login` stop on the client side") || !strings.Contains(text, "nothing to log in to") {
		t.Errorf("the npm pitfalls do not say that publishing stops at the client:\n%s", text)
	}
}

// TestTheDockerfileLooksLikeARealOne is review 1 M10: the final stage runs
// an application, with a comment that says to put the project's own there.
func TestTheDockerfileLooksLikeARealOne(t *testing.T) {
	df := snippet(renderAll(t, guideData("https://m.example", false))["docker"], "dockerfile.node")
	if !strings.Contains(df, `CMD ["node", "server.js"]`) || strings.Contains(df, "console.log") {
		t.Errorf("the final stage:\n%s", df)
	}
}

// TestTheDockerGuideNamedRepoShowsItsRegistry checks that the check block
// names the repo's own registry URL, not a hardcoded /npm/ path.
func TestTheDockerGuideNamedRepoShowsItsRegistry(t *testing.T) {
	// Create a repo with a name other than "npm" (e.g., "js")
	repo := &config.Repo{Name: "js", Format: config.FormatNPM, Upstreams: []*config.Upstream{
		{Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
	}}
	d := guides.DataForHost("https://m.example", repo, "")

	// Render the docker guide
	dockerGuide := &guideTemplate{spec: specs[5], tmpl: nil}
	for _, spec := range specs {
		if spec.env == "docker" {
			dockerGuide = newGuideTemplate(spec)
			break
		}
	}
	guide, err := dockerGuide.Render(d)
	if err != nil {
		t.Fatalf("render docker guide: %v", err)
	}

	// The check text should contain the repo's own registry URL
	check := guide.Check
	if !strings.Contains(check, "m.example/js/") {
		t.Errorf("check does not mention the repo's registry m.example/js/:\n%s", check)
	}
	if strings.Contains(check, "/npm/") {
		t.Errorf("check should not mention /npm/ for a js repo:\n%s", check)
	}
}
```

Replace `internal/server/oci_test.go`:

```go
package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// withOCI adds two oci repos, docker (the default) and ghcr, and lets the
// test change the configuration further.
func withOCI(more func(*config.Config)) func(*rigOptions) {
	return func(o *rigOptions) {
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos,
				&config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{{
					Name: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true, MaxDownloads: 4,
				}}},
				&config.Repo{Name: "ghcr", Format: config.FormatOCI, Upstreams: []*config.Upstream{{
					Name: "ghcr.io", URL: "https://ghcr.io/", MaxDownloads: 4,
				}}},
			)
			c.OCI.DefaultRepo = "docker"
			if more != nil {
				more(c)
			}
		}
	}
}

// The two rules of OCI spec §4.1: a first segment that names an enabled oci
// repo picks that repo, and its format sees /v2/ and the rest; anything else
// is the default repo's, with the path as it came.
func TestOCIRouting(t *testing.T) {
	g := newRig(t, withOCI(nil))
	for path, want := range map[string]string{
		"/v2/":                             "repo=docker path=/v2/",
		"/v2":                              "repo=docker path=/v2/",
		"/v2/library/nginx/manifests/1.27": "repo=docker path=/v2/library/nginx/manifests/1.27",
		"/v2/nginx/blobs/sha256:abc":       "repo=docker path=/v2/nginx/blobs/sha256:abc",
		"/v2/ghcr/owner/app/manifests/v1":  "repo=ghcr path=/v2/owner/app/manifests/v1",
		"/v2/ghcr/":                        "repo=ghcr path=/v2/",
		"/v2/ghcr":                         "repo=ghcr path=/v2/",
		// The default repo is exempt from rule 1 (§4.1): its name as the
		// first segment is a Docker Hub namespace, as in docker/dockerfile.
		"/v2/docker/ghcr/app/manifests/v1": "repo=docker path=/v2/docker/ghcr/app/manifests/v1",
		// A repo of another format is not an oci repo: rule 2.
		"/v2/tools/x/manifests/v1": "repo=docker path=/v2/tools/x/manifests/v1",
		"/v2/ghcrx/manifests/v1":   "repo=docker path=/v2/ghcrx/manifests/v1",
		"/v2/_catalog":             "repo=docker path=/v2/_catalog",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	// The format is told the prefix a rule-1 request came with, so that a
	// URL it writes for the client, such as a tags/list Link, keeps it.
	for path, want := range map[string]string{
		"/v2/ghcr/owner/app/tags/list": "/v2/ghcr",
		"/v2/ghcr":                     "/v2/ghcr",
		"/v2/library/nginx/tags/list":  "none",
	} {
		if resp, _ := g.get(path); resp.Header.Get("X-Test-Prefix") != want {
			t.Errorf("GET %s: prefix %q, want %q", path, resp.Header.Get("X-Test-Prefix"), want)
		}
	}
	// An oci repo is reached under /v2/ only: its name at the root is not a
	// route, and neither are the paths around /v2.
	for _, path := range []string{"/docker", "/docker/", "/docker/v2/", "/ghcr/owner/app", "/v2x/", "/v3/"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
}

// The default repo is exempt from rule 1 (OCI spec §4.1): Docker Hub keeps
// images of its own under the docker/ namespace, such as docker/dockerfile,
// the BuildKit frontend every `# syntax=` line pulls, and the built-in repo
// is called docker too. Were rule 1 applied to it, docker/dockerfile would
// reach the docker repo as the image dockerfile, which Docker Hub reads as
// library/dockerfile, and a dockerd that uses the mirror would fall back to
// Docker Hub without a word. The other repos keep rule 1.
func TestDefaultRepoIsExemptFromRule1(t *testing.T) {
	g := newRig(t, withOCI(nil))
	for path, want := range map[string]string{
		"/v2/docker/dockerfile/manifests/1":  "repo=docker path=/v2/docker/dockerfile/manifests/1",
		"/v2/docker/buildx-bin/blobs/sha256": "repo=docker path=/v2/docker/buildx-bin/blobs/sha256",
		"/v2/docker/":                        "repo=docker path=/v2/docker/",
		"/v2/ghcr/x/manifests/1":             "repo=ghcr path=/v2/x/manifests/1",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	// No prefix was taken off, so none is handed to the format.
	if resp, _ := g.get("/v2/docker/dockerfile/tags/list"); resp.Header.Get("X-Test-Prefix") != "none" {
		t.Errorf("prefix %q for an image of the default repo", resp.Header.Get("X-Test-Prefix"))
	}
	// With ghcr as the default, docker is an ordinary repo again and ghcr's
	// name is an image namespace of ghcr.
	g = newRig(t, withOCI(func(c *config.Config) { c.OCI.DefaultRepo = "ghcr" }))
	for path, want := range map[string]string{
		"/v2/docker/dockerfile/manifests/1": "repo=docker path=/v2/dockerfile/manifests/1",
		"/v2/ghcr/x/manifests/1":            "repo=ghcr path=/v2/ghcr/x/manifests/1",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("default ghcr, GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
}

// With no default repo, bare /v2/<name> has no owner (OCI spec §5.2), and
// the named repos still answer.
func TestOCIWithoutADefaultRepo(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) { c.OCI.DefaultRepo = "" }))
	for _, path := range []string{"/v2/", "/v2/library/nginx/manifests/latest"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
	if resp, body := g.get("/v2/ghcr/owner/app/manifests/v1"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "repo=ghcr ") {
		t.Errorf("GET /v2/ghcr/...: %d %q", resp.StatusCode, body)
	}
}

// A request routed to an oci repo is logged and counted like any repo's:
// with its repo, the path the client asked for, and the repo's metrics.
func TestOCIRequestsAreLoggedWithTheirRepo(t *testing.T) {
	g := newRig(t, withOCI(nil))
	g.get("/v2/ghcr/owner/app/manifests/v1")
	eventually(t, "the request line", func() bool { return g.requestLines() == 1 })
	attrs, _ := g.logs.find("request")
	if attrs["repo"] != "ghcr" || attrs["path"] != "/v2/ghcr/owner/app/manifests/v1" || attrs["status"] != int64(200) {
		t.Errorf("request line %v", attrs)
	}
	_, metrics := g.get("/_metrics")
	if !strings.Contains(metrics, `kissmirror_client_requests_total{repo="ghcr",format="oci",result="hit"} 1`) {
		t.Errorf("the request was not counted for ghcr:\n%s", metrics)
	}
}

// Aliases route a prefix to a repo exactly as if it were /<repo> (OCI spec
// §4.4), and the log keeps the path the client used.
func TestAliases(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) {
		c.Repo("tools").Aliases = []string{"/repository/tools-all", "/nexus"}
		c.Repo("ghcr").Aliases = []string{"/repository/ghcr"}
	}))
	g.serveFile("/dist/a.txt", "through the alias")
	g.serveFile("/", "the listing")
	for path, want := range map[string]string{
		"/repository/tools-all/dist/a.txt": "through the alias",
		"/nexus/dist/a.txt":                "through the alias",
		"/repository/tools-all":            "the listing",
		"/repository/tools-all/":           "the listing",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	for _, path := range []string{"/repository/tools-allx/dist/a.txt", "/repository", "/nexusx/a.txt", "/repository/ghcr/v2/"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
	for _, attrs := range g.logs.all("request") {
		if attrs["path"] == "/nexus/dist/a.txt" {
			if attrs["repo"] != "tools" {
				t.Errorf("the alias was logged as %v", attrs)
			}
			return
		}
	}
	t.Error("no request line names the path the client used")
}

// An alias's prefix goes with the request (format.WithPrefix), so that a
// format that writes absolute URLs for the client, as npm's tarball URLs
// are (npm spec §4.3), keeps it on the route it chose. Through /<repo>
// nothing is set, and the format's default is the repo's own prefix.
func TestAnAliasPassesItsPrefixToTheFormat(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Configure = func(c *config.Config) { c.Repo("stubs").Aliases = []string{"/repository/npm-group"} }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, format.Prefix(r, "none")+" "+r.URL.Path)
	})
	for path, want := range map[string]string{
		"/repository/npm-group/lodash":        "/repository/npm-group /lodash",
		"/repository/npm-group/@types%2fnode": "/repository/npm-group /@types/node",
		"/stubs/lodash":                       "none /lodash",
	} {
		if resp, body := g.get(path); resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
}

// withRepoListener gives the docker repo a listener of its own.
func withRepoListener(o *rigOptions) {
	withOCI(func(c *config.Config) {
		c.Repo("docker").Listen = "127.0.0.1:0"
		c.Repo("tools").Aliases = []string{"/repository/tools-all"}
	})(o)
}

// repoGet sends a GET to a repo's own listener.
func (g *rig) repoGet(repo, path string) (*http.Response, string) {
	g.t.Helper()
	addr := g.srv.RepoAddr(repo)
	if addr == "" {
		g.t.Fatalf("%s has no listener", repo)
	}
	scheme := "http://"
	if g.cfg.TLS.Enabled() {
		scheme = "https://"
	}
	resp, err := g.client.Get(scheme + addr + path)
	if err != nil {
		g.t.Fatalf("GET %s on %s's listener: %v", path, repo, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// On a repo's own listener the whole of /v2/ is that repo: rule 2 with the
// repo as the default, and never rule 1 (OCI spec §4.4). Nothing else is
// served there.
func TestRepoListener(t *testing.T) {
	g := newRig(t, withRepoListener)
	if g.srv.RepoAddr("docker") == "" || g.srv.RepoAddr("ghcr") != "" || g.srv.RepoAddr("tools") != "" {
		t.Fatalf("listeners: docker %q, ghcr %q", g.srv.RepoAddr("docker"), g.srv.RepoAddr("ghcr"))
	}
	for path, want := range map[string]string{
		"/v2/":                            "repo=docker path=/v2/",
		"/v2":                             "repo=docker path=/v2/",
		"/v2/library/nginx/manifests/1":   "repo=docker path=/v2/library/nginx/manifests/1",
		"/v2/ghcr/owner/app/manifests/v1": "repo=docker path=/v2/ghcr/owner/app/manifests/v1",
	} {
		resp, body := g.repoGet("docker", path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	for _, path := range []string{"/", "/_health", "/_metrics", "/_status", "/_guides/", "/tools/a.txt",
		"/repository/tools-all/a.txt", "/docker/v2/", "/ghcr/"} {
		if resp, _ := g.repoGet("docker", path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the repo listener: %d, want 404", path, resp.StatusCode)
		}
	}
	// The main listener keeps both rules.
	if _, body := g.get("/v2/ghcr/owner/app/manifests/v1"); !strings.HasPrefix(body, "repo=ghcr ") {
		t.Errorf("the main listener lost rule 1: %q", body)
	}
	// The repo listener logs like the main one, with the repo.
	g.repoGet("docker", "/v2/library/alpine/manifests/3")
	found := false
	for _, attrs := range g.logs.all("request") {
		if attrs["path"] == "/v2/library/alpine/manifests/3" && attrs["repo"] == "docker" {
			found = true
		}
	}
	if !found {
		t.Error("no request line for the repo listener's request")
	}
}

// The repo listener shares the main one's TLS (OCI spec §4.4).
func TestRepoListenerSharesTLS(t *testing.T) {
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.TLS = true })
	resp, body := g.repoGet("docker", "/v2/")
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || body != "repo=docker path=/v2/\n" {
		t.Fatalf("status %d, tls %v, body %q", resp.StatusCode, resp.TLS != nil, body)
	}
	// Plain HTTP on the TLS port is not an answer.
	plain := &http.Client{Timeout: 5 * time.Second}
	if resp, err := plain.Get("http://" + g.srv.RepoAddr("docker") + "/v2/"); err == nil && resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		t.Error("the repo listener answered plain HTTP while TLS is set")
	}
}

// Shutdown stops the repo listeners with the main one, with the same grace:
// a request in flight there finishes, and then nothing is accepted.
func TestShutdownStopsRepoListeners(t *testing.T) {
	g := newRig(t, withRepoListener)
	addr := g.srv.RepoAddr("docker")
	release := make(chan struct{})
	inFlight := make(chan struct{})
	g.setOCIStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		io.WriteString(w, "finished\n")
	})
	slow := make(chan string, 1)
	go func() {
		_, body := g.repoGet("docker", "/v2/slow/manifests/1")
		slow <- body
	}()
	<-inFlight
	done := make(chan error, 1)
	go func() { done <- g.srv.Shutdown(context.Background(), 0, 5*time.Second) }()
	// The listener closes as the shutdown begins; the request in flight is
	// still being served.
	eventually(t, "the repo listener to close", func() bool {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})
	close(release)
	if body := <-slow; body != "finished\n" {
		t.Errorf("the request in flight got %q", body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The real oci format behind a repo listener answers the probe of §4.1.
func TestRepoListenerProbe(t *testing.T) {
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.RealOCI = true })
	resp, body := g.repoGet("docker", "/v2/")
	if resp.StatusCode != http.StatusOK || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("the probe through the real format: %d %q", resp.StatusCode, body)
	}
}

// A listener that cannot be bound stops the start, like the main one, and
// names the repo.
func TestRepoListenerBindFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	cfg := &config.Config{Listen: "127.0.0.1:0", OCI: config.OCI{DefaultRepo: "docker"}, Repos: []*config.Repo{{
		Name: "docker", Format: config.FormatOCI, Listen: busy.Addr().String(),
	}}}
	srv, err := New(Options{Config: cfg, Registry: metrics.NewRegistry(),
		Formats: map[string]format.Format{config.FormatOCI: oci.New(format.Deps{})}})
	if err != nil {
		t.Fatal(err)
	}
	err = srv.Listen()
	if err == nil || !strings.Contains(err.Error(), `repo "docker"`) {
		t.Fatalf("err %v", err)
	}
	srv.Shutdown(context.Background(), 0, time.Second)
}

// The whole stack, real format included: the probe of §4.1 through the main
// listener, counted against the default repo with no cache result.
func TestProbeThroughTheStack(t *testing.T) {
	g := newRig(t, withOCI(nil), func(o *rigOptions) { o.RealOCI = true })
	resp, body := g.get("/v2/")
	if resp.StatusCode != http.StatusOK || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("status %d, body %q, headers %v", resp.StatusCode, body, resp.Header)
	}
	eventually(t, "the request line", func() bool { return g.requestLines() == 1 })
	if attrs, _ := g.logs.find("request"); attrs["repo"] != "docker" || attrs["result"] != "none" {
		t.Errorf("request line %v", attrs)
	}
	if out := g.lastOutcome(); out.Result != "" || out.Status != http.StatusOK {
		t.Errorf("outcome %+v", out)
	}
	resp, body = g.get("/v2/ghcr/owner/app/blobs/uploads/")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != string(cache.NotFound) {
		t.Errorf("an unknown route: %d %q", resp.StatusCode, body)
	}
}
```

Create `cmd/kissmirror/formats_test.go`:

```go
package main

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
)

// TestEveryFormatIsRegistered: a repo whose format the binary does not
// register is refused by server.New at start, and `client-config` lists the
// guides of the formats registered here and of no other.
func TestEveryFormatIsRegistered(t *testing.T) {
	formats := newFormats(format.Deps{})
	for _, name := range []string{config.FormatPyPI, config.FormatRaw, config.FormatOCI, config.FormatNPM} {
		f, ok := formats[name]
		if !ok || f.Name() != name {
			t.Errorf("format %q is not registered", name)
		}
	}
	// The npm guides of npm spec §9.1, in their order.
	if got := strings.Join(newGuides(formats).Envs(config.FormatNPM), ","); got != "npm,yarn,yarn-berry,pnpm,bun,docker" {
		t.Errorf("npm guides: %s", got)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/npm/ ./internal/server/ ./cmd/kissmirror/`
Expected: the handler, page, tarball, services and guides tests do not build (`Handler`, `Guides`, `maxDocument`, `maxServiceBody`, `hashOf` undefined); `formats_test.go` fails with `format "npm" is not registered`; the server's alias test gets `none /lodash` instead of the alias prefix.

- [ ] **Step 3: Write the implementation**

Replace `internal/format/format.go`:

```go
// Package format is what a repository format looks like to the server: an
// HTTP handler per repo, the package name of a key for the index, and the
// integration guides of spec §11.7. Formats never see the filesystem
// (spec §12): they talk to the cache engine only.
package format

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Lister is what a format reads from the index: the listing of a repo, and
// whether the index is there to be read. Serving a page or a file never uses
// it (spec §2).
type Lister interface {
	Names(repo string) ([]string, error)
	Ready() bool
}

// Deps is what every format is built with.
type Deps struct {
	Engine *cache.Engine
	Index  Lister // may be nil while serve has no index
	Logger *slog.Logger
	Events *metrics.Events
	Now    func() time.Time
	// Trusted says whose X-Forwarded-Proto and X-Forwarded-Host are believed
	// when a format writes an absolute URL for the client, as npm's tarball
	// URLs are (npm spec §4.3): config.Config.TrustsProxy, the rule of the
	// guides (spec §11.5). nil trusts nobody.
	Trusted guides.Trusted
}

// Format is one repository format.
type Format interface {
	// Name is the format's name in the configuration: "pypi", "raw".
	Name() string
	// Handler serves the repo under /<repo>/: the request's path has the
	// repo prefix stripped (http.StripPrefix), so it starts with "/".
	Handler(repo *config.Repo) http.Handler
	// PackageName is the package a key belongs to, for the index; "" when
	// the format has no notion of package (raw).
	PackageName(key string) string
	// Guides are the format's integration guides.
	Guides() []guides.Template
}

// prefixKey carries the path prefix a router replaced before a format saw
// the request.
type prefixKey struct{}

// WithPrefix returns r carrying prefix: what the client's path had where the
// format's path now begins. The oci router sets "/v2/<repo>" for a request
// that named its repo (OCI spec §4.1, rule 1), whose format sees "/v2"
// there. A format that writes a URL for the client to follow, such as the
// Link of a tags/list page, puts the prefix back, so that the client stays
// on the route it chose.
func WithPrefix(r *http.Request, prefix string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), prefixKey{}, prefix))
}

// Prefix returns what WithPrefix set, or def when nothing did.
func Prefix(r *http.Request, def string) string {
	if p, ok := r.Context().Value(prefixKey{}).(string); ok {
		return p
	}
	return def
}
```

Create `internal/format/npm/handler.go`:

```go
package npm

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// readOnly is the one line every write endpoint answers (npm spec §4):
// publish, unpublish, login and dist-tag writes belong to a later, hosted
// step, and a client that tries one must be told, not sent a 404 it reads
// as "no such package".
const readOnly = "this mirror is read-only; publishing is not available"

// Handler serves one repo. The repo prefix is already stripped, so every
// path starts at the registry's root.
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

// ServeHTTP routes the registry API of npm spec §4. The path is the decoded
// one, so the three spellings of a scoped name are one (§4.1). "-" as a
// first segment is the registry's own namespace, which no package name can
// be.
func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	segs := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if segs[0] == "-" {
		h.serveRegistry(w, r, segs[1:], start)
		return
	}
	if !h.readMethod(w, r, start) {
		return
	}
	name, rest, ok := splitName(segs)
	if !ok {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	if !validName(name) {
		h.badRequest(w, r, "not an npm package name", start)
		return
	}
	switch {
	case len(rest) == 0:
		h.document(w, r, name, start)
	case len(rest) == 1 && rest[0] != "" && rest[0] != "-":
		h.version(w, r, name, rest[0], start)
	case len(rest) == 2 && rest[0] == "-":
		h.tarball(w, r, name, rest[1], start)
	case len(rest) > 2 && rest[0] == "-":
		// A <file> with a slash in it, encoded or not (§4.3).
		h.badRequest(w, r, "not a tarball file name", start)
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

// serveRegistry routes the paths under /-/: the services of §4.5 and the
// dist-tags of §4.2. Everything else there is a 404, or the read-only 405
// for a write.
func (h *repoHandler) serveRegistry(w http.ResponseWriter, r *http.Request, segs []string, start time.Time) {
	path := strings.Join(segs, "/")
	switch path {
	case "npm/v1/security/advisories/bulk", "npm/v1/security/audits/quick", "npm/v1/security/audits":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST", start)
			return
		}
		h.forward(w, r, "-/"+path, false, start)
		return
	}
	if !h.readMethod(w, r, start) {
		return
	}
	switch {
	case path == "ping":
		h.writeJSON(w, r, http.StatusOK, "{}", start)
	case path == "whoami":
		h.writeJSON(w, r, http.StatusUnauthorized, `{"error":"this mirror is anonymous"}`, start)
	case path == "v1/search":
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, r, "GET", start)
			return
		}
		h.forward(w, r, "-/"+path, true, start)
	case len(segs) > 1 && segs[0] == "package":
		name, rest, ok := splitName(segs[1:])
		switch {
		case !ok || len(rest) != 1 || rest[0] != "dist-tags":
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		case !validName(name):
			h.badRequest(w, r, "not an npm package name", start)
		default:
			h.distTags(w, r, name, start)
		}
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

// readMethod answers anything but a GET or a HEAD: a write gets the
// read-only line of §4, any other method a plain 405. It reports whether
// the request goes on.
func (h *repoHandler) readMethod(w http.ResponseWriter, r *http.Request, start time.Time) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch:
		// JSON with an error field, like whoami's answer: npm parses the
		// body of a failed request and prints that field after the status,
		// and nothing of a plain-text body (review 1 I2). A refused method
		// has no result: it touches neither the hit ratio nor the error
		// rate (spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		h.writeJSON(w, r, http.StatusMethodNotAllowed, `{"error":"`+readOnly+`"}`, start)
		return false
	}
	h.methodNotAllowed(w, r, "GET, HEAD", start)
	return false
}

func (h *repoHandler) methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string, start time.Time) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
}

// writeJSON is an answer the mirror gives itself: the ping and whoami of
// §4.5, the read-only refusal of §4. It says nothing about the cache, so it
// has no result.
func (h *repoHandler) writeJSON(w http.ResponseWriter, r *http.Request, status int, body string, start time.Time) {
	head := w.Header()
	head.Set("Content-Type", "application/json")
	head.Set("Cache-Control", "no-store")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
	h.record(r, cache.Outcome{Status: status}, start)
}

// fail answers with a status and counts it once.
func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

// failUp is fail for an answer that names the upstream it came from.
func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

// badRequest answers a path that cannot name anything a registry holds:
// a 400 about the request, with no result, before any upstream is asked
// (npm spec §4.1, §4.3).
func (h *repoHandler) badRequest(w http.ResponseWriter, r *http.Request, msg string, start time.Time) {
	h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// base is what every tarball URL of an answer starts with (npm spec §4.3):
// the scheme and host the client used, as the guides compute them, and the
// prefix it came through, the repo's own or an alias. ok is false for a
// request that names no host, which only an HTTP/1.0 client can send: its
// URLs would start with "http:///" (review 1 M4).
func (h *repoHandler) base(r *http.Request) (base string, ok bool) {
	host := guides.HostFrom(r, h.f.deps.Trusted)
	if strings.HasSuffix(host, "://") {
		return "", false
	}
	return host + format.Prefix(r, "/"+h.repo.Name), true
}

// etagMatches reports whether an If-None-Match header covers etag. Weak
// validators compare equal to strong ones: the ETag is derived from the
// body, so a weak match is a match.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		v := strings.TrimSpace(part)
		if v == "*" || strings.EqualFold(strings.TrimPrefix(v, "W/"), etag) {
			return true
		}
	}
	return false
}

// send writes a rendered answer, honouring If-None-Match and HEAD: the one
// place a document leaves the process, so that each carries the same
// headers. The client's base goes in place of the sentinel as the answer is
// written, and its length and validator are computed without writing it
// anywhere else (review 1 C1).
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, a reply, base, cacheControl string, vary bool, res cache.Result, upstream string) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", "application/json")
	if vary {
		// The variant depends on Accept (§4.2): a cache in front of the
		// mirror must not give an installer the full document.
		head.Set("Vary", "Accept")
	}
	tag := etag(a.sum, base)
	head.Set("Cache-Control", cacheControl)
	head.Set(cache.CacheHeader, string(res))
	head.Set("ETag", tag)
	if etagMatches(r.Header.Get("If-None-Match"), tag) {
		// A 304 is still a hit, a miss or a stale answer: what the client
		// was spared is the body, not the lookup (spec §6.8).
		w.WriteHeader(http.StatusNotModified)
		return cache.Outcome{Result: res, Status: http.StatusNotModified, Upstream: upstream}
	}
	text := baseText(base)
	head.Set("Content-Length", strconv.Itoa(expandedLen(len(a.body), a.bases, text)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream}
	}
	n, _ := writeExpanded(w, a.body, text)
	return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream, Bytes: int64(n)}
}
```

Create `internal/format/npm/page.go`:

```go
package npm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// maxDocument caps a rendered document (npm spec §4.2): a client that
// installs from a larger one would time out on it anyway, and the mirror
// must not hold it in memory. The engine caps what it stores at the same
// size. Tests lower it.
var maxDocument = upstream.MaxPage

// maxDocumentAge caps what a client may cache a document for: PyPI's ten
// minutes (step-1 spec §8.3). The mirror revalidates on its own ttl; a
// client that kept a document for a day would not see a release for a day.
const maxDocumentAge = 600 * time.Second

// errTooLarge is a rendered document over maxDocument.
var errTooLarge = errors.New("npm: the document is too large")

// document answers GET and HEAD /<name> (npm spec §4.2), in the variant
// the request's Accept asks for.
func (h *repoHandler) document(w http.ResponseWriter, r *http.Request, name string, start time.Time) {
	h.serveDocument(w, r, name, wantsAbbrev(r.Header.Get("Accept")), "", start)
}

// version answers GET /<name>/<version>, from the full document (§4.2).
func (h *repoHandler) version(w http.ResponseWriter, r *http.Request, name, v string, start time.Time) {
	h.serveDocument(w, r, name, false, "v:"+v, start)
}

// distTags answers GET /-/package/<name>/dist-tags, from the full document.
func (h *repoHandler) distTags(w http.ResponseWriter, r *http.Request, name string, start time.Time) {
	h.serveDocument(w, r, name, false, "dist-tags", start)
}

// serveDocument answers a document or what is derived from it: sub is ""
// for the document itself, "v:<version>" or "dist-tags".
func (h *repoHandler) serveDocument(w http.ResponseWriter, r *http.Request, name string, abbrev bool, sub string, start time.Time) {
	if !validKey(docKey(name, abbrev)) {
		h.badRequest(w, r, "not an npm package name", start)
		return
	}
	base, ok := h.base(r)
	if !ok {
		h.badRequest(w, r, "npm: the request names no host", start)
		return
	}
	// Two rounds at most: a copy replaced between the lookup that described
	// it and the read of its bytes is looked up once more (cache.ErrReplaced).
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), h.docRequest(name, abbrev), docHeader(abbrev))
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		// The page is not used past the render: its bytes, the stored
		// document, can go while the answer is written (review 1 C1).
		up, res := pg.Upstream, pg.Result
		var a reply
		d, err := h.render(r.Context(), pg, name, abbrev)
		if err == nil {
			a, err = derive(d, sub)
		}
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil && r.Context().Err() != nil:
			// The client left while it waited for a render (spec §6.8).
			h.record(r, cache.Outcome{Status: 499}, start)
			return
		case errors.Is(err, errNoVersion):
			h.failUp(w, r, http.StatusNotFound, cache.NotFound, up.Name, "no such version", start)
			return
		case errors.Is(err, errTooLarge):
			h.event("warn", up.Name, "the document of %s is larger than %d MiB: it is refused, and the package cannot be installed through this mirror", name, maxDocument>>20)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, up.Name, "the document is too large to serve", start)
			return
		case err != nil:
			h.f.deps.Logger.Error("npm: document not rendered", "repo", h.repo.Name, "upstream", up.Name, "package", name, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, up.Name, "the document could not be read", start)
			return
		}
		out := h.send(w, r, a, base, cacheControl(up.TTL), sub == "", res, up.Name)
		h.record(r, out, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the document kept changing while it was read", start)
}

// docRequest describes one variant of a package's document to the engine.
// The name is what pins and the deny list match: the decoded name, scope
// included (npm spec §5.3).
func (h *repoHandler) docRequest(name string, abbrev bool) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: name, Key: docKey(name, abbrev), Kind: store.KindPage, Package: name,
		// An upstream's url is the registry's root, and always ends in "/":
		// the document is that URL and the name, spelt as npm spells it.
		URL:         func(up *config.Upstream) string { return up.URL + escapedName(name) },
		ContentType: "application/json",
	}
}

// docHeader is what a variant's page request carries upstream. It never
// varies with the client: one stored body answers every client.
func docHeader(abbrev bool) http.Header {
	return http.Header{"Accept": []string{upstreamAccept(abbrev)}}
}

// pageError maps the errors of the engine's page lookup to answers.
func (h *repoHandler) pageError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case errors.Is(err, context.Canceled) || r.Context().Err() != nil:
		// The client left before it was answered: nothing is sent, and the
		// request has no result (spec §6.8).
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the upstream failed", start)
	}
}

// reply is what a request receives: a rendered copy or a slice of one,
// with the sentinel where its base goes.
type reply struct {
	body  []byte
	sum   [sha256.Size]byte
	bases int
}

// render returns the rendered copy of a stored document: from the cache
// when it holds one, from the render in progress when there is one, and
// rendered here otherwise.
func (h *repoHandler) render(ctx context.Context, pg *cache.Page, name string, abbrev bool) (*rendered, error) {
	f := h.f
	k := renderKey{repo: h.repo.Name, upstream: pg.Upstream.Name, name: name, abbrev: abbrev, fetchedAt: pg.Meta.FetchedAt.UnixNano()}
	if v, ok := f.docs.Get(k); ok {
		return v, nil
	}
	f.mu.Lock()
	// Looked up again under the lock: a render that ended since has put
	// its copy in the cache before it left the table.
	if v, ok := f.docs.Get(k); ok {
		f.mu.Unlock()
		return v, nil
	}
	if fl := f.flights[k]; fl != nil {
		fl.waiters++
		f.mu.Unlock()
		select {
		case <-fl.done:
			return fl.v, fl.err
		case <-ctx.Done():
			f.mu.Lock()
			fl.waiters--
			f.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	fl := &renderFlight{done: make(chan struct{}), err: errors.New("npm: the render failed")}
	f.flights[k] = fl
	rewrite := f.rewrite
	f.mu.Unlock()
	defer func() {
		if fl.err == nil {
			f.docs.Put(k, fl.v)
		}
		f.mu.Lock()
		delete(f.flights, k)
		f.mu.Unlock()
		close(fl.done)
	}()
	// The render is not tied to this request: if its client leaves, the
	// others waiting for it still get it, and so does the next request.
	fl.v, fl.err = h.renderNow(pg, name, rewrite)
	return fl.v, fl.err
}

// renderNow renders a stored document. A large one waits for a slot first,
// and reads the stored bytes only once it has one, so that a burst of
// large documents holds no more than renderSlots of them at a time. The
// wait ignores the client: a render takes a second at most, and whoever
// else waits for it is served when it ends.
func (h *repoHandler) renderNow(pg *cache.Page, name string, rewrite rewriter) (*rendered, error) {
	if pg.Meta.Size > largeDocument {
		renderSlots <- struct{}{}
		defer func() { <-renderSlots }()
	}
	raw, err := pg.Body()
	if err != nil {
		return nil, err
	}
	docURL, err := url.Parse(pg.Meta.URL)
	if err != nil {
		return nil, fmt.Errorf("npm: the document's URL %q: %w", pg.Meta.URL, err)
	}
	d, err := rewrite(raw, name, docURL, h.keep(pg.Upstream, name))
	if err != nil {
		return nil, err
	}
	// The cap is on the copy; the base each client gets in place of the
	// sentinel changes its size by a few bytes per version.
	if len(d.body) > maxDocument {
		return nil, errTooLarge
	}
	return d, nil
}

// derive is the answer to what a request asks of a document: the whole
// copy, one version, or the dist-tags. What is derived is a slice of the
// copy, a few kilobytes, and is not cached: its validator is computed
// here, from the slice.
func derive(d *rendered, sub string) (reply, error) {
	if sub == "" {
		return reply{body: d.body, sum: d.sum, bases: d.bases}, nil
	}
	var b []byte
	var err error
	if v, ok := strings.CutPrefix(sub, "v:"); ok {
		b, err = versionOf(d, v)
	} else {
		b, err = distTagsOf(d)
	}
	if err != nil {
		return reply{}, err
	}
	return reply{body: b, sum: sha256.Sum256(b), bases: bytes.Count(b, []byte(sentinel))}, nil
}

// keep is the filter a document's versions go through (npm spec §6): the
// tarball must be on the upstream's own host or one of its file_hosts, and
// neither the file nor the package may be on the deny list. What it drops
// is not advertised, and a foreign host is said once to the operator.
func (h *repoHandler) keep(up *config.Upstream, name string) keepFunc {
	own, err := url.Parse(up.URL)
	if err != nil {
		// The configuration validated the URL: this is a bug, and allowing
		// no host at all is the safe way to be wrong.
		own = &url.URL{}
	}
	return func(u *url.URL, file string) bool {
		if !allowedHost(u, own, up.FileHosts) {
			h.event("warn", up.Name, "tarballs hosted on %s are not served: add it to file_hosts if it belongs to this upstream", u.Hostname())
			return false
		}
		return !cache.Denied(h.repo, name, file)
	}
}

// allowedHost is the rule the upstream client enforces again before it
// fetches anything: the upstream's own host, port included, or one of its
// file_hosts by host name.
func allowedHost(u, own *url.URL, fileHosts []string) bool {
	if own.Host != "" && strings.EqualFold(u.Host, own.Host) {
		return true
	}
	for _, h := range fileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

// event raises an event once per process, through the deduplicating ring.
func (h *repoHandler) event(level, upstream, msg string, args ...any) {
	if h.f.events == nil {
		return
	}
	h.f.events.Add(metrics.Event{Level: level, Repo: h.repo.Name, Upstream: upstream, Message: fmt.Sprintf(msg, args...)})
}

// etag is the validator of an answer (npm spec §4.2): the sha256 of the
// rendered copy's sha256 and the base the client gets, quoted (review 1
// C1). It changes when the upstream's document does and not otherwise, so a
// client that comes back with If-None-Match gets a 304 across restarts, and
// two hosts, whose bodies differ, never share one.
func etag(sum [sha256.Size]byte, base string) string {
	h := sha256.New()
	h.Write(sum[:])
	h.Write([]byte(base))
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

// cacheControl is how long a client may keep a document: the upstream's
// ttl, capped at ten minutes.
func cacheControl(ttl config.TTL) string {
	d := maxDocumentAge
	if !ttl.Forever && ttl.D < d {
		d = ttl.D
	}
	if d < 0 {
		d = 0
	}
	return "max-age=" + strconv.FormatInt(int64(d/time.Second), 10)
}
```

Create `internal/format/npm/tarball.go`:

```go
package npm

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// tarballContentType is what a tarball is served as when the upstream says
// nothing.
const tarballContentType = "application/octet-stream"

// located is where an upstream keeps a tarball, and the hash its document
// gives for it, in the engine's "<algo>:<hex>" form.
type located struct {
	up        *config.Upstream
	url, hash string
}

// tarball answers GET and HEAD /<name>/-/<file> (npm spec §4.3).
//
// The URL names no upstream, so that it has the public registry's shape,
// and the upstream is recovered from the documents. A name that one
// upstream pins, and a repo with one open upstream, have a single
// candidate, which is known before the store is asked: a hit reads no
// document. With several open upstreams, the first whose document lists the
// file is the one, and it is remembered, so that later hits read no
// document either.
func (h *repoHandler) tarball(w http.ResponseWriter, r *http.Request, name, file string, start time.Time) {
	key := tarballKey(name, file)
	if !validFile(file) || !validKey(key) {
		h.badRequest(w, r, "not a tarball file name", start)
		return
	}
	if cache.Denied(h.repo, name, file) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	cands := cache.Candidates(h.repo, name)
	if len(cands) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	var up *config.Upstream
	var loc *located
	switch {
	case len(cands) == 1:
		up = cands[0]
	default:
		if up = h.origin(name, file); up == nil {
			var err error
			if loc, err = h.locate(r.Context(), cands, name, file); err != nil {
				h.resolveError(w, r, err, start)
				return
			}
			up = loc.up
		}
	}
	// ServeFile answers and counts the request itself, the pin check and
	// the deny list of step 1 included; Resolve runs on a miss only.
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: store.KindFile, Package: name, ContentType: tarballContentType,
		Resolve: func(ctx context.Context) (string, string, error) {
			if loc == nil {
				var err error
				if loc, err = h.find(ctx, up, name, file); err != nil {
					return "", "", err
				}
			}
			return loc.url, loc.hash, nil
		},
	})
}

// resolveError answers a tarball whose upstream could not be found.
func (h *repoHandler) resolveError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the file could not be located upstream", start)
	}
}

// originKey keys the origins cache. Neither a repo name nor a package name
// holds a NUL.
func (h *repoHandler) originKey(name, file string) string {
	return h.repo.Name + "\x00" + name + "\x00" + file
}

// origin is the upstream whose document last listed the file, while it is
// still a candidate for the name, or nil.
func (h *repoHandler) origin(name, file string) *config.Upstream {
	if o, ok := h.f.origins.Get(h.originKey(name, file)); ok {
		return cache.Candidate(h.repo, o, name)
	}
	return nil
}

// locate is the search of npm spec §4.3 over several upstreams: in order,
// the first whose document lists the file. A document the upstream does not
// have, or one that does not list the file, moves on; an upstream that
// fails with nothing held stops the search, because the order is a security
// decision and the next upstream is not the one the operator put first
// (§5.3).
func (h *repoHandler) locate(ctx context.Context, cands []*config.Upstream, name, file string) (*located, error) {
	for _, up := range cands {
		loc, err := h.find(ctx, up, name, file)
		switch {
		case err == nil:
			h.f.origins.Put(h.originKey(name, file), up.Name)
			return loc, nil
		case !errors.Is(err, cache.ErrNotFound):
			return nil, err
		}
	}
	return nil, cache.ErrNotFound
}

// find looks the file up in the abbreviated document of one upstream,
// fetched if it is not held, which is the case of a lockfile install that
// asked for no document (§4.3). A file the document does not list costs
// one revalidation, in case it was published since, and then the answer is
// "not found": the engine leaves a document checked less than ten seconds
// ago alone, so a request for a file that does not exist cannot hammer an
// upstream (step-1 spec §8.4).
func (h *repoHandler) find(ctx context.Context, up *config.Upstream, name, file string) (*located, error) {
	asked := false
	for _, revalidate := range []bool{false, true} {
		if revalidate && asked {
			break
		}
		loc, pgAsked, err := h.findIn(ctx, up, name, file, revalidate)
		asked = asked || pgAsked
		if err != nil || loc != nil {
			return loc, err
		}
	}
	return nil, cache.ErrNotFound
}

// findIn reads one upstream's document once; loc is nil when the document
// does not list the file.
func (h *repoHandler) findIn(ctx context.Context, up *config.Upstream, name, file string, revalidate bool) (loc *located, asked bool, err error) {
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.PageFrom(ctx, h.docRequest(name, true), up, docHeader(true), revalidate)
		if err != nil {
			return nil, false, err
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case err != nil:
			return nil, pg.Asked, err
		}
		docURL, err := url.Parse(pg.Meta.URL)
		if err != nil {
			return nil, pg.Asked, fmt.Errorf("npm: the document's URL %q: %w", pg.Meta.URL, err)
		}
		v, ok, err := listed(body, name, file, docURL, h.keep(up, name))
		if err != nil {
			h.f.deps.Logger.Error("npm: document not read", "repo", h.repo.Name, "upstream", up.Name, "package", name, "err", err)
			return nil, pg.Asked, cache.ErrUpstream
		}
		if !ok {
			return nil, pg.Asked, nil
		}
		hash, err := hashOf(v.integrity, v.shasum)
		if err != nil {
			h.f.deps.Logger.Warn("npm: tarball not fetched", "repo", h.repo.Name, "upstream", up.Name, "package", name, "file", file, "err", err)
			return nil, pg.Asked, err
		}
		if hash == "" {
			h.event("info", up.Name, "%s has versions with neither integrity nor shasum: their tarballs are stored unverified", name)
		}
		return &located{up: up, url: v.url, hash: hash}, pg.Asked, nil
	}
	return nil, false, cache.ErrUpstream
}

// listedVersion is what the document says about the version whose tarball
// is the file.
type listedVersion struct {
	url, integrity, shasum string
}

// listed finds the version whose tarball is served as file, under the rules
// of the rewrite: the same file name, the same filter, so that the mirror
// fetches exactly what its documents advertise. Versions are read in a
// stable order, so that two versions claiming one file always resolve to
// the same one.
//
// It reads the document with the rewrite's raw scanner and its rules for
// keys (re-review 1 N2): matched exactly, escapes undone, the last of equal
// keys winning, a whole dist included. Decoding through a struct folded
// case, so that a "Versions" could be fetched while "versions" was
// advertised, and it copied the document on every tarball miss, outside
// the render slots.
func listed(doc []byte, name, file string, docURL *url.URL, keep keepFunc) (listedVersion, bool, error) {
	if !json.Valid(doc) {
		return listedVersion{}, false, fmt.Errorf("npm: the document of %s could not be read", name)
	}
	i := skipSpace(doc, 0)
	switch doc[i] {
	case '{':
	case 'n':
		return listedVersion{}, false, nil
	default:
		return listedVersion{}, false, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	all := member{start: -1}
	var err error
	eachMember(doc, i, func(m member) {
		if !keyIs(m.key, "versions") {
			return
		}
		if c := doc[m.start]; c != '{' && c != 'n' {
			err = fmt.Errorf("npm: the versions of %s are not an object", name)
		}
		all = m
	})
	switch {
	case err != nil:
		return listedVersion{}, false, err
	case all.start < 0 || doc[all.start] == 'n':
		return listedVersion{}, false, nil
	}
	last := map[string]member{}
	eachMember(doc, all.start, func(m member) { last[keyText(m.key)] = m })
	versions := make([]string, 0, len(last))
	for v := range last {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	for _, v := range versions {
		dist, ok := lastDist(doc, last[v])
		if !ok {
			continue
		}
		u, f, ok := tarballFile(name, v, dist.url, docURL)
		if !ok || f != file || (keep != nil && !keep(u, f)) {
			continue
		}
		dist.url = u.String()
		return dist, true, nil
	}
	return listedVersion{}, false, nil
}

// lastDist is what a version's last dist says, as written; ok is false
// when the version or its dist is not an object, or when its tarball, its
// integrity or its shasum is there and is not a string (a null reads as
// nothing, as for encoding/json).
func lastDist(doc []byte, v member) (d listedVersion, ok bool) {
	if doc[v.start] != '{' {
		return d, false
	}
	dist := member{start: -1}
	eachMember(doc, v.start, func(m member) {
		if keyIs(m.key, "dist") {
			dist = m
		}
	})
	if dist.start < 0 || doc[dist.start] != '{' {
		return d, false
	}
	ok = true
	eachMember(doc, dist.start, func(m member) {
		var to *string
		switch {
		case keyIs(m.key, "tarball"):
			to = &d.url
		case keyIs(m.key, "integrity"):
			to = &d.integrity
		case keyIs(m.key, "shasum"):
			to = &d.shasum
		default:
			return
		}
		if doc[m.start] == 'n' {
			*to = ""
			return
		}
		s, isString := stringText(doc[m.start:m.end])
		ok = ok && isString
		*to = s
	})
	return d, ok
}

// hashOf is the hash the fill verifies (npm spec §4.4), in the engine's
// "<algo>:<hex>" form: the sha512 of dist.integrity when it has one, else
// its sha256 (review 1 M6: a few private registries write that one alone),
// else the sha1 of dist.shasum, else "" for none. integrity is an SRI
// string, "sha512-<base64>" in practice, possibly several of them separated
// by spaces, each with "?options" after it; other algorithms are ignored
// there. A sha512, a sha256 or a shasum that does not read is an error,
// never a silent "unverified": a document that says what a file must hash
// to and says it wrong is not a document to download on.
func hashOf(integrity, shasum string) (string, error) {
	for _, want := range []struct {
		algo string
		size int
	}{{"sha512", 64}, {"sha256", 32}} {
		for _, entry := range strings.Fields(integrity) {
			algo, digest, ok := strings.Cut(entry, "-")
			if !ok || algo != want.algo {
				continue
			}
			digest, _, _ = strings.Cut(digest, "?")
			sum, err := base64.StdEncoding.DecodeString(digest)
			if err != nil {
				sum, err = base64.RawStdEncoding.DecodeString(digest)
			}
			if err != nil || len(sum) != want.size {
				return "", fmt.Errorf("npm: the integrity %.100q is not a %s", entry, want.algo)
			}
			return want.algo + ":" + hex.EncodeToString(sum), nil
		}
	}
	if shasum == "" {
		return "", nil
	}
	if b, err := hex.DecodeString(shasum); err != nil || len(b) != 20 {
		return "", fmt.Errorf("npm: the shasum %.100q is not a sha1", shasum)
	}
	return "sha1:" + strings.ToLower(shasum), nil
}
```

Create `internal/format/npm/services.go`:

```go
package npm

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

// maxServiceBody caps an audit request's body (npm spec §4.5): the package
// list of a large lockfile is a few hundred kilobytes.
const maxServiceBody = 8 << 20

// maxAuditDepth caps how deep a legacy audit body nests its objects and
// arrays (re-review 1 N1). A lockfile's tree nests a few dozen levels at
// the very most; a body nested thousands of levels deep is no lockfile,
// only a way of making the stripper work, and is refused before it is
// stripped. The bulk body is flat, name to versions, and has no such cap.
const maxAuditDepth = 64

// bulkAuditPath is the bulk advisory endpoint, relative to the registry's
// root; every other audit endpoint takes the legacy body.
const bulkAuditPath = "-/npm/v1/security/advisories/bulk"

// forward relays an audit or a search to the first upstream with services
// (npm spec §4.5), never stored. path is relative to the registry's root;
// the query goes with it for the search. Without such an upstream the
// answer is a 404, which npm install ignores and npm audit reports.
func (h *repoHandler) forward(w http.ResponseWriter, r *http.Request, path string, query bool, start time.Time) {
	up := h.servicesUpstream()
	if up == nil {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "no upstream of this repo has services: audit and search are not available", start)
		return
	}
	target := up.URL + path
	if query && r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	if r.Method == http.MethodPost {
		body, ok := h.requestBody(w, r, start)
		if !ok {
			return
		}
		// nestsDeeper reads any text, so it comes first, and the validity of
		// the rare deep body is checked alone: what is not JSON goes as it
		// came, however it looks.
		if path != bulkAuditPath && nestsDeeper(body, maxAuditDepth) && json.Valid(body) {
			h.writeJSON(w, r, http.StatusBadRequest, `{"error":"npm: the audit body nests too deep"}`, start)
			return
		}
		body = h.withoutPinned(up, path, body)
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Encoding")
	}
	// Forward answers and counts the request itself; the client's
	// Authorization never reaches the upstream (§4.6).
	h.f.deps.Engine.Forward(w, r, cache.ForwardRequest{Repo: h.repo, Upstream: up, URL: target, MaxBody: maxServiceBody})
}

// servicesUpstream is the first upstream with services set, or nil.
func (h *repoHandler) servicesUpstream() *config.Upstream {
	for _, up := range h.repo.Upstreams {
		if up.Services {
			return up
		}
	}
	return nil
}

// requestBody reads an audit request's body, decoded. npm sends the bulk
// advisory request gzipped, with Content-Encoding: gzip, and the relay
// passes the request's Content-Type on and nothing else, so the body is
// decoded here, within the same cap, rather than handed to the upstream as
// bytes it would not know how to read; and the pinned names are taken out
// of the decoded text (review 1 I1). An encoding other than gzip is
// refused. ok is false when the request was answered instead.
func (h *repoHandler) requestBody(w http.ResponseWriter, r *http.Request, start time.Time) (body []byte, ok bool) {
	tooLarge := func() ([]byte, bool) {
		h.record(r, cache.Fail(w, http.StatusRequestEntityTooLarge, "", "", "the request body is larger than "+strconv.Itoa(maxServiceBody)+" bytes"), start)
		return nil, false
	}
	unreadable := func(msg string) ([]byte, bool) {
		if r.Context().Err() != nil {
			h.record(r, cache.Outcome{Status: 499}, start)
			return nil, false
		}
		h.badRequest(w, r, msg, start)
		return nil, false
	}
	if r.ContentLength > maxServiceBody {
		return tooLarge()
	}
	var in io.Reader = io.LimitReader(r.Body, maxServiceBody+1)
	gzipped := false
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(in)
		if err != nil {
			return unreadable("the request body is not gzip")
		}
		in, gzipped = zr, true
	default:
		h.record(r, cache.Fail(w, http.StatusUnsupportedMediaType, "", "", "the request body's encoding is not gzip"), start)
		return nil, false
	}
	plain, err := io.ReadAll(io.LimitReader(in, maxServiceBody+1))
	switch {
	case err != nil && gzipped:
		return unreadable("the request body is not gzip")
	case err != nil:
		return unreadable("the request body could not be read")
	case len(plain) > maxServiceBody:
		return tooLarge()
	}
	return plain, true
}

// withoutPinned is an audit body with the names pinned to another upstream
// taken out (review 1 I1). npm runs an audit on every install and sends it
// the whole lockfile's package list, pinned scopes included; the services
// upstream is usually the public registry, which is exactly where a pinned
// name must never go (npm spec §1, §5.3). A name the services upstream is
// not a candidate for is one it has no business hearing of.
//
// The bulk advisory body is an object keyed by name; the legacy audit body
// of npm 6 and Yarn 1 is the lockfile's tree, whose requires and
// dependencies name packages at every level, and whose install and remove
// list what the command changes. Only those are touched: every other value
// goes as the client wrote it, and a body with nothing to take out, or
// that is not JSON, goes byte for byte, for the upstream to judge. The
// legacy body's own name, the project's, is left: it is no dependency, and
// the audit needs it.
//
// The body is read once and written once, into one buffer, whatever its
// depth (re-review 1 N1); forward refuses a legacy body deeper than
// maxAuditDepth before it gets here.
func (h *repoHandler) withoutPinned(up *config.Upstream, path string, body []byte) []byte {
	return withoutNames(body, path == bulkAuditPath, func(name string) bool { return cache.Candidate(h.repo, up.Name, name) == nil })
}

// withoutNames is body, a bulk advisory body or a legacy one, without the
// names drop says to take out; body itself when there are none, or when
// it is not a JSON object.
func withoutNames(body []byte, bulk bool, drop func(name string) bool) []byte {
	if !json.Valid(body) {
		return body
	}
	at := skipSpace(body, 0)
	if body[at] != '{' {
		return body
	}
	s := &stripper{b: body, out: make([]byte, 0, len(body)), drop: drop}
	if bulk {
		s.object(at, s.named)
	} else {
		s.tree(at, true)
	}
	if !s.changed {
		return body
	}
	return s.out
}

// stripper takes package names out of a JSON text, b, writing what it
// keeps to out. Each of its methods writes one value of b to out and
// returns the index just past it in b, so that no part of b is read or
// written twice (re-review 1 N1). changed says whether it took anything
// out.
type stripper struct {
	b       []byte
	out     []byte
	drop    func(name string) bool
	changed bool
}

// dropKey reports whether a member is keyed by a name to take out.
func (s *stripper) dropKey(key []byte) bool {
	if s.drop(keyText(key)) {
		s.changed = true
		return true
	}
	return false
}

// object writes the object at b[at], each member's value written by value,
// which returns where the value ends and whether the member stays. value
// writes nothing of a member it leaves out, so that leaving it out is
// taking back its key and colon.
func (s *stripper) object(at int, value func(key []byte, start int) (end int, keep bool)) int {
	s.out = append(s.out, '{')
	first := true
	end := walkMembers(s.b, at, func(key []byte, kat, start int) int {
		mark := len(s.out)
		if !first {
			s.out = append(s.out, ',')
		}
		s.out = append(s.out, s.b[kat:start]...) // the key and its colon
		end, keep := value(key, start)
		if !keep {
			s.out = s.out[:mark]
			return end
		}
		first = false
		return end
	})
	s.out = append(s.out, '}')
	return end
}

// copied writes the value at b[start] as it is written.
func (s *stripper) copied(start int) (end int, keep bool) {
	end = valueEnd(s.b, start)
	s.out = append(s.out, s.b[start:end]...)
	return end, true
}

// named is a member keyed by a package name: out when the name is to be
// taken out, as it is written otherwise.
func (s *stripper) named(key []byte, start int) (end int, keep bool) {
	if s.dropKey(key) {
		return valueEnd(s.b, start), false
	}
	return s.copied(start)
}

// dependency is a member of a dependencies object: out when the name is to
// be taken out, a tree of its own when it is an object.
func (s *stripper) dependency(key []byte, start int) (end int, keep bool) {
	switch {
	case s.dropKey(key):
		return valueEnd(s.b, start), false
	case s.b[start] == '{':
		return s.tree(start, false), true
	}
	return s.copied(start)
}

// tree is the legacy audit body, or one of its dependencies: the pinned
// names out of requires and dependencies, and out of the dependencies of
// every dependency kept; at the top, out of install and remove.
func (s *stripper) tree(at int, top bool) int {
	return s.object(at, func(key []byte, start int) (int, bool) {
		switch c := s.b[start]; {
		case c == '{' && keyIs(key, "requires"):
			return s.object(start, s.named), true
		case c == '{' && keyIs(key, "dependencies"):
			return s.object(start, s.dependency), true
		case top && c == '[' && (keyIs(key, "install") || keyIs(key, "remove")):
			return s.names(start), true
		}
		return s.copied(start)
	})
}

// names is an array of package names, or of name@spec, without the ones
// to take out.
func (s *stripper) names(at int) int {
	s.out = append(s.out, '[')
	first := true
	end := walkElements(s.b, at, func(start int) int {
		end := valueEnd(s.b, start)
		v := s.b[start:end]
		if spec, ok := stringText(v); ok && s.drop(specName(spec)) {
			s.changed = true
			return end
		}
		if !first {
			s.out = append(s.out, ',')
		}
		first = false
		s.out = append(s.out, v...)
		return end
	})
	s.out = append(s.out, ']')
	return end
}

// specName is the package a spec names: "@scope/name@1.0.0" is
// "@scope/name", "name@^1" is "name", a bare name is itself.
func specName(spec string) string {
	from := 0
	if strings.HasPrefix(spec, "@") {
		from = 1
	}
	if i := strings.IndexByte(spec[from:], '@'); i >= 0 {
		return spec[:from+i]
	}
	return spec
}
```

Create `internal/format/npm/guides.go`:

```go
package npm

import (
	"embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap
// serves its own documentation (spec §11.7). They are text/template, like
// pypi's: what they render is a file or a shell line a user copies, and
// HTML escaping belongs to the page that shows it.
//
// Every template holds the blocks "purpose", "check", "pitfalls" and one
// "snippet:<id>" per snippet, and the shared blocks of common.tmpl.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (npm spec §9.1, §9.2).
type snippetSpec struct {
	id, title, lang string
}

// guideSpec declares one environment: its template file, and the snippets
// it renders, in the order they are shown.
type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the six environments of npm spec §9.1, in the order the index
// lists them: the four installers, then the image build.
var specs = []guideSpec{
	{env: "npm", title: "npm", snippets: []snippetSpec{
		{id: "npmrc", title: ".npmrc", lang: "ini"},
		{id: "npm.env", title: "Environment variables", lang: "bash"},
		{id: "npm.check", title: "Check", lang: "bash"},
	}},
	{env: "yarn", title: "Yarn 1 (classic)", snippets: []snippetSpec{
		{id: "yarn.config", title: "Registry setting", lang: "bash"},
	}},
	{env: "yarn-berry", title: "Yarn 2 and later (berry)", snippets: []snippetSpec{
		{id: "yarnrc.yml", title: ".yarnrc.yml", lang: "yaml"},
	}},
	{env: "pnpm", title: "pnpm", snippets: []snippetSpec{
		{id: "pnpm.npmrc", title: ".npmrc", lang: "ini"},
	}},
	{env: "bun", title: "Bun", snippets: []snippetSpec{
		{id: "bunfig.toml", title: "bunfig.toml", lang: "toml"},
	}},
	{env: "docker", title: "Docker (official node image)", snippets: []snippetSpec{
		{id: "dockerfile.node", title: "Dockerfile", lang: "dockerfile"},
	}},
}

// Guides returns the npm guide templates, one per environment.
func Guides() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

// Guides are the six npm environments of npm spec §9.1.
func (f *Format) Guides() []guides.Template { return Guides() }

// guideTemplate renders one environment's guide.
type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// newGuideTemplate parses an environment's template with the shared
// blocks. A template that does not parse is a programming error caught by
// the package's tests, never at run time.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t, err := template.New(s.env).ParseFS(guideFiles, "guides/common.tmpl", "guides/"+s.env+".tmpl")
	if err != nil {
		panic(fmt.Sprintf("npm: guide %s: %v", s.env, err))
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: "npm", Env: g.spec.env, Title: g.spec.title}
	if out.Purpose, err = g.block("purpose", v); err != nil {
		return guides.Guide{}, err
	}
	if out.Check, err = g.block("check", v); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", v)
	if err != nil {
		return guides.Guide{}, err
	}
	for _, line := range strings.Split(pitfalls, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.Pitfalls = append(out.Pitfalls, line)
		}
	}
	for _, s := range g.spec.snippets {
		body, err := g.block("snippet:"+s.id, v)
		if err != nil {
			return guides.Guide{}, err
		}
		if body == "" {
			return guides.Guide{}, fmt.Errorf("npm: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("npm: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("npm: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees: the strings a user copies, built
// here so that no template assembles a URL itself.
type view struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]: what a reader recognises the instance by
	Hostname string // host alone: what yarn berry's unsafeHttpWhitelist takes
	Repo     string
	Registry string // <host>/<repo>/: the registry setting, with its slash
	Insecure bool   // plain http
	Pinned   bool   // some names are pinned to an upstream
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("npm: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	hostPort := host
	if _, rest, ok := strings.Cut(host, "://"); ok {
		hostPort = rest
	}
	hostname := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		hostname = h
	}
	return view{
		Host: host, HostPort: hostPort, Hostname: hostname, Repo: d.Repo.Name,
		Registry: host + "/" + d.Repo.Name + "/",
		Insecure: d.Insecure, Pinned: d.Pinned,
	}, nil
}
```

Create `internal/format/npm/guides/common.tmpl`:

```
{{define "pinned"}}{{if .Pinned}}This repo pins some scopes or names to an internal registry, so KissMirror must be the only registry configured: a pinned name is then never asked from the public one. {{end}}{{end}}

{{define "common-pitfalls"}}
A `package-lock.json` records every tarball's URL. npm replaces `registry.npmjs.org` in those URLs by its configured registry when it installs (`replace-registry-host`, default `npmjs`), so a lockfile committed from outside the network installs through {{.Registry}} unchanged. The other way round is not automatic: a `package-lock.json` generated behind the mirror names {{.HostPort}}, and npm outside the network installs it only after a search-and-replace of `{{.Registry}}` by `https://registry.npmjs.org/`; `--replace-registry-host` keeps the `/{{.Repo}}/` of the path, which the public registry does not have.
A `@myco:registry=` line is unnecessary, and a second registry beside this one reopens what the pins close: {{if .Pinned}}this repo already sends each pinned scope to its own registry{{else}}when a scope needs an internal registry, the operator pins it in this repo's configuration (`names: ["@myco/*"]`){{end}}, and every client keeps one registry setting.
`npm audit` and `npm search` are forwarded to the upstream that has `services: true` in the configuration, the public registry by default. Without one they answer 404: installs are unaffected, and audit reports the endpoint as unavailable.
`npm install` and `npm ci` run `npm audit` by default and send the lockfile's package names and versions to the services upstream. The mirror strips the names pinned to other upstreams before forwarding; `audit=false` in `.npmrc` (or `--no-audit`) keeps the whole list inside.
{{end}}

{{define "insecure-pitfall"}}{{if .Insecure}}This instance is served over plain HTTP. Put it behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, that CA must be in the client's trust store (`NODE_EXTRA_CA_CERTS=/path/ca.pem` for npm, yarn and pnpm), or every install fails at the first request.{{end}}{{end}}
```

Create `internal/format/npm/guides/npm.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Point npm at {{.Registry}} as its registry, so that every install, `npm view` and `npm audit` goes through the cache.
{{end}}

{{define "snippet:npmrc"}}
# ~/.npmrc (user), .npmrc next to package.json (project)
registry={{.Registry}}
{{end}}

{{define "snippet:npm.env"}}
export NPM_CONFIG_REGISTRY={{.Registry}}
{{end}}

{{define "snippet:npm.check"}}
npm ping --registry {{.Registry}}
{{end}}

{{define "check"}}
`npm config get registry` prints the registry in force, and `npm ping` answers
`PONG` from KissMirror. `curl -sI {{.Registry}}lodash | grep -i x-kissmirror-cache`
shows `hit`, `miss` or `stale` for the document KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
`npm publish` and `npm login` stop on the client side before reaching the mirror; there is nothing to log in to. A write that reaches it is refused: this mirror is read-only.
The project's `.npmrc` wins over the user's, which wins over the global one; `npm config ls -l` says where each setting comes from when an install goes somewhere unexpected.
{{template "insecure-pitfall" .}}
{{end}}
```

Create `internal/format/npm/guides/yarn.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Point Yarn 1 at {{.Registry}} as its registry, so that every install goes through the cache.
{{end}}

{{define "snippet:yarn.config"}}
yarn config set registry {{.Registry}}
# or, in .yarnrc next to package.json:
#   registry "{{.Registry}}"
{{end}}

{{define "check"}}
`yarn config get registry` prints the registry in force, and `yarn install --verbose`
names every URL it downloads from. `curl -sI {{.Registry}}lodash | grep -i x-kissmirror-cache`
shows `hit`, `miss` or `stale` for the document KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
Yarn 1 downloads every tarball from the URL its `yarn.lock` records, and rewrites none of them: a `yarn.lock` written against `registry.yarnpkg.com` or `registry.npmjs.org` downloads from there, around this mirror, and one written behind the mirror names {{.HostPort}} and installs elsewhere only after that host is replaced. Regenerate the lockfile behind the mirror, or replace the host in it.
{{template "insecure-pitfall" .}}
{{end}}
```

Create `internal/format/npm/guides/yarn-berry.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Point Yarn 2 and later at {{.Registry}} as its registry server, so that every install goes through the cache.
{{end}}

{{define "snippet:yarnrc.yml"}}
# .yarnrc.yml next to package.json
npmRegistryServer: "{{.Registry}}"
{{- if .Insecure}}
unsafeHttpWhitelist:
  - "{{.Hostname}}"
{{- end}}
{{end}}

{{define "check"}}
`yarn config get npmRegistryServer` prints the registry in force.
`curl -sI {{.Registry}}lodash | grep -i x-kissmirror-cache` shows `hit`, `miss` or
`stale` for the document KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
Yarn 2 and later record no registry URL in `yarn.lock` for a package of the configured registry, only its version and checksum: the same lockfile installs through this mirror and outside the network alike.
Do not set `npmScopes` for a scope this repo serves: a scope with a registry of its own goes there directly, around the mirror.
{{if .Insecure}}Yarn refuses a registry over plain HTTP unless its host is in `unsafeHttpWhitelist`, by name, without the port. Put the instance behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, point Yarn at it with `caFilePath` in `.yarnrc.yml`, or every install fails at the first request.{{end}}
{{end}}
```

Create `internal/format/npm/guides/pnpm.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Point pnpm at {{.Registry}} as its registry, so that every install goes through the cache.
{{end}}

{{define "snippet:pnpm.npmrc"}}
# .npmrc next to package.json, or ~/.npmrc; pnpm reads npm's files
registry={{.Registry}}
{{end}}

{{define "check"}}
`pnpm config get registry` prints the registry in force.
`curl -sI {{.Registry}}lodash | grep -i x-kissmirror-cache` shows `hit`, `miss` or
`stale` for the document KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
pnpm records no registry URL in `pnpm-lock.yaml` for a package of the configured registry, only its integrity: the same lockfile installs through this mirror and outside the network alike.
pnpm keeps a store of its own: `pnpm store prune` or a new `store-dir` forces a cold install when a warm one tells you nothing.
{{template "insecure-pitfall" .}}
{{end}}
```

Create `internal/format/npm/guides/bun.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Point bun at {{.Registry}} as its registry, so that every install goes through the cache.
{{end}}

{{define "snippet:bunfig.toml"}}
# bunfig.toml next to package.json, or ~/.bunfig.toml
[install]
registry = "{{.Registry}}"
{{end}}

{{define "check"}}
`bun install --verbose` names every URL it downloads from.
`curl -sI {{.Registry}}lodash | grep -i x-kissmirror-cache` shows `hit`, `miss` or
`stale` for the document KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
bun records every tarball's URL in `bun.lock`: a lockfile generated behind the mirror names {{.HostPort}}, and installs elsewhere only after that host is replaced.
Do not add an `[install.scopes]` entry for a scope this repo serves: a scope with a registry of its own goes there directly, around the mirror.
{{if .Insecure}}This instance is served over plain HTTP. Put it behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, give bun the CA with `NODE_EXTRA_CA_CERTS=/path/ca.pem`, or every install fails at the first request.{{end}}
{{end}}
```

Create `internal/format/npm/guides/docker.tmpl`:

```
{{define "purpose"}}
{{template "pinned" .}}Build on the official `node` image through {{.Registry}}, without the registry setting ever reaching the image you ship.
{{end}}

{{define "snippet:dockerfile.node"}}
# Build with:
#   docker build --build-arg NPM_CONFIG_REGISTRY={{.Registry}} .
FROM node:24-slim AS build
# ARG, never ENV: an ARG is not kept in the image that is shipped. npm
# reads it from the environment of the RUN below.
ARG NPM_CONFIG_REGISTRY={{.Registry}}
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --omit=dev
COPY . .

# The final stage never sees the registry setting, so nothing of it ships.
FROM node:24-slim
WORKDIR /app
COPY --from=build /app /app
# Replace with the command that starts your application.
CMD ["node", "server.js"]
{{end}}

{{define "check"}}
`docker history <image>` and `docker inspect <image>` show what shipped: neither
should mention {{.HostPort}}. To see where the install went, build with
`docker build --no-cache --progress=plain` and look at `npm ci --loglevel=http`:
every URL it fetches starts with {{.Registry}}. A faster second build proves
nothing about the mirror: Docker's layer cache skips the install step when the
lockfile has not changed.
{{end}}

{{define "pitfalls"}}
{{template "common-pitfalls" .}}
`ENV NPM_CONFIG_REGISTRY=…` ships with the image: it points at a host nobody outside your network can reach. Use `ARG` in a build stage, and keep the build multi-stage: even an `ARG` used in the last stage leaves its value in the image's build history.
{{template "insecure-pitfall" .}}
{{end}}
```

Replace `internal/server/server.go`:

```go
// Package server is the public listener of spec §11.1: the routing of
// /<repo>/… to the repo's format, the fixed endpoints (/, /_health,
// /_metrics, /_guides/, and /_admin/ when the admin UI of step 3 is on), the
// request log, and the shutdown with a drain. It
// also routes /v2/ to the oci repos, resolves path aliases, and runs the
// listeners oci repos may have of their own (OCI spec §4).
//
// It owns nothing of what it serves: the formats answer for the repos, the
// engine counts and logs what it serves, and this package only decides who
// gets the request and makes sure every answer goes through one
// ResponseWriter (spec §6.7).
//
// # HTTP/1.1 only, TLS included
//
// The TLS listener negotiates no HTTP/2: tls.NewListener with no NextProtos,
// and srv.Serve rather than srv.ServeTLS, which would add h2 of its own. That
// is a decision, not an oversight. One protocol means one deadline model —
// the rolling write deadline of ruling 3 is set on the connection, and over
// h2 a connection carries many streams whose deadlines would interact — and
// one code path for sendfile, which is what a cache of large files is for.
// What clients gain from h2 here is concurrency on one connection, which
// installers already get by opening several. Serving h2 is a later step, and
// it starts with http.ResponseController.SetWriteDeadline, which works there
// too.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Timeouts of the public listener (Plan C ruling 3). Bodies are never read,
// so ReadTimeout only bounds a client that opened a connection and stalled.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 120 * time.Second
)

// Options are what the server is built from. Logger, Health and Now can be
// nil; Formats must cover the format of every enabled repo.
type Options struct {
	Config   *config.Config
	Engine   *cache.Engine
	Formats  map[string]format.Format
	Guides   *guides.Registry
	Registry *metrics.Registry
	Logger   *slog.Logger
	// Health reports whether the store is writable. It is called on every
	// /_health request; nil means "nothing else to check".
	Health func() bool
	Now    func() time.Time

	// Dashboard and Status are the two pages of spec §11.3, mounted at / and
	// /_status when they are not nil. A nil Dashboard keeps the one-line text
	// page, which is what `dashboard: false` asks for; a nil Status answers
	// 404, which is what an instance built without one has to say.
	Dashboard http.Handler
	Status    http.Handler

	// Admin is the API of spec §11.2 and AdminListen the address it binds
	// (the configuration's admin_listen). Both are needed for the second
	// listener to exist: a handler with no address has nowhere to listen, and
	// an address with no handler would open a port that answers nothing.
	//
	// It carries no authentication, which is why binding it away from
	// loopback is warned about here, at start, where an operator sees it.
	Admin       http.Handler
	AdminListen string

	// AdminUI is the admin web UI of the step-3 spec, mounted at /_admin and
	// under /_admin/ on the main listener only when not nil; repo listeners
	// answer 404 for it, and the admin socket never carries it (§8). It is
	// given the request as the browser sent it, path and method included:
	// the UI answers every method of its own pages.
	AdminUI http.Handler

	// WriteGrace and WriteRate are the rolling write deadline: a write of n
	// bytes is given WriteGrace + n/WriteRate. WriteChunk is how much of a
	// cached file one deadline covers, so that a long transfer is given its
	// budget a piece at a time. Zero takes the defaults; a test shortens them
	// to watch a stalled client be dropped.
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
}

// Server is the public listener.
type Server struct {
	cfg      *config.Config
	log      *slog.Logger
	health   func() bool
	grace    time.Duration
	rate     int64
	chunk    int64
	handler  http.Handler
	srv      *http.Server
	tlsCfg   *tls.Config
	draining atomic.Bool

	// engine and now are what the endpoints of this package do not read: the
	// dashboard and /_status are built outside and arrive as handlers, and
	// these stay for whatever a later step mounts here.
	engine *cache.Engine
	now    func() time.Time

	// trusted decides whether a connection's X-Forwarded-* headers are
	// believed (`trusted_proxies`, spec §11.5).
	trusted func(remote string) bool
	// logRequests is `log.requests`, the selection both request lines make.
	logRequests string

	// admin is the second listener of spec §11.1. It carries no TLS and is
	// not drained: it is the operator's own socket on loopback, and an
	// operator who stops the process is not waiting for their own request to
	// be load-balanced away.
	adminAddr string
	adminSrv  *http.Server
	adminOnce sync.Once

	// repoListeners are the listeners of oci repos that have one (OCI spec
	// §4.4). They share the TLS, the logging, the metrics and the drain of
	// the public listener.
	repoListeners []*repoListener

	mu      sync.Mutex
	ln      net.Listener
	adminLn net.Listener
}

// New builds the server. It fails when a repo's format has no handler, which
// is a wiring mistake and must be seen at start, not as a 404 in production.
func New(o Options) (*Server, error) {
	if o.Config == nil || o.Registry == nil {
		return nil, errors.New("server: Config and Registry are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.WriteGrace <= 0 {
		o.WriteGrace = defaultWriteGrace
	}
	if o.WriteRate <= 0 {
		o.WriteRate = defaultWriteRate
	}
	if o.WriteChunk <= 0 {
		o.WriteChunk = defaultWriteChunk
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{
		cfg: o.Config, log: o.Logger, health: o.Health,
		grace: o.WriteGrace, rate: o.WriteRate, chunk: o.WriteChunk, engine: o.Engine, now: o.Now,
		trusted:     o.Config.TrustsProxy,
		logRequests: o.Config.Log.Requests,
	}

	rt := routes{
		repos: map[string]http.Handler{}, oci: map[string]http.Handler{},
		registry: o.Registry, dashboard: o.Dashboard, status: o.Status, adminUI: o.AdminUI,
	}
	for _, repo := range o.Config.Repos {
		f := o.Formats[repo.Format]
		if f == nil {
			return nil, fmt.Errorf("server: repo %q has format %q, which this build does not serve", repo.Name, repo.Format)
		}
		h := f.Handler(repo)
		if repo.Format != config.FormatOCI {
			rt.repos[repo.Name] = repoHandler(repo.Name, h)
			// An alias stands for /<repo>, which only the path formats
			// have: an oci repo lives under /v2/, and Nexus's Docker
			// clients are served by its listener instead (OCI spec §4.4).
			// The configuration refuses aliases on an oci repo; one given
			// to it by hand routes nothing.
			for _, alias := range repo.Aliases {
				rt.aliases = append(rt.aliases, pathAlias{prefix: alias, repo: repo.Name})
			}
			continue
		}
		rt.oci[repo.Name] = h
		if repo.Listen != "" {
			s.repoListeners = append(s.repoListeners, &repoListener{repo: repo.Name, addr: repo.Listen, handler: h})
		}
	}
	// The default repo owns bare /v2/<name> (OCI spec §4.1, rule 2). The
	// configuration has checked that it names an enabled oci repo; a Config
	// built by hand that names another simply has no default.
	rt.defaultOCI = rt.oci[o.Config.OCI.DefaultRepo]
	if rt.defaultOCI != nil {
		rt.defaultName = o.Config.OCI.DefaultRepo
	}
	if o.Guides != nil {
		rt.guides = guides.Handler(o.Guides, o.Config)
	}
	s.handler = s.instrument(s.recoverer(s.router(rt)))

	if err := s.setUpAdmin(o); err != nil {
		return nil, err
	}

	if o.Config.TLS.Enabled() {
		cert, err := tls.LoadX509KeyPair(o.Config.TLS.Cert, o.Config.TLS.Key)
		if err != nil {
			return nil, fmt.Errorf("server: tls: %w", err)
		}
		s.tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	s.srv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(o.Logger),
	}
	for _, rl := range s.repoListeners {
		// The same wrappers as the public listener: one front door, one
		// request log, one set of metrics (OCI spec §4.4).
		rl.srv = &http.Server{
			Handler:           s.instrument(s.recoverer(listenerRouter(rl.handler))),
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			IdleTimeout:       idleTimeout,
			ErrorLog:          errorLog(o.Logger),
		}
	}
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// routes is what the router dispatches to.
type routes struct {
	repos map[string]http.Handler // the repos under /<repo>/, prefix stripped
	// oci holds the oci repos, whose handlers take /v2/<name>/... (OCI spec
	// §4.1), and defaultOCI the one that owns bare /v2/<name>, named
	// defaultName; nil and "" for none.
	oci               map[string]http.Handler
	defaultOCI        http.Handler
	defaultName       string
	aliases           []pathAlias
	guides            http.Handler
	registry          *metrics.Registry
	dashboard, status http.Handler
	// adminUI serves /_admin and /_admin/ (step-3 spec §8); nil when no
	// password is configured, which leaves both a 404.
	adminUI http.Handler
}

// router dispatches a request to a repo or to a fixed endpoint. Repo names
// cannot begin with '_' (store.ValidateRepo), so the reserved paths of spec
// §8.1 collide with nothing.
func (s *Server) router(rt routes) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			if rt.dashboard != nil {
				rt.dashboard.ServeHTTP(w, r)
				return
			}
			s.serveRoot(w, r)
		case p == "/v2" || strings.HasPrefix(p, "/v2/"):
			s.routeOCI(w, r, rt)
		case strings.HasPrefix(p, "/_"):
			switch {
			case p == "/_health":
				s.serveHealth(w, r)
			case p == "/_metrics":
				serveMetrics(w, r, rt.registry)
			case p == "/_status" && rt.status != nil:
				rt.status.ServeHTTP(w, r)
			case rt.guides != nil && (p == strings.TrimSuffix(guides.Path, "/") || strings.HasPrefix(p, guides.Path)):
				rt.guides.ServeHTTP(w, r)
			case rt.adminUI != nil && (p == "/_admin" || strings.HasPrefix(p, "/_admin/")):
				// A reserved path like the others (spec §8.1, step-3 spec
				// §8): instrument logs it with neither repo nor result, and
				// no repo counts it.
				rt.adminUI.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
		default:
			if a, ok := rt.alias(p); ok {
				// The alias stands for /<repo>, exactly (OCI spec §4.4). The
				// path the client used stays in the context for the log, and
				// the alias goes with the request, for a format that writes
				// absolute URLs back to the client (npm spec §4.3).
				r = format.WithPrefix(a.rewrite(r), a.prefix)
				p = r.URL.Path
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if h := rt.repos[name]; h != nil {
				// The engine logs this one, with its repo and its cache
				// result; instrument must not log it a second time.
				dispatched(r)
				h.ServeHTTP(w, r)
				return
			}
			// An unknown or disabled repo answers 404 (spec §8.1). It is not
			// counted against any repo: there is none.
			http.NotFound(w, r)
		}
	})
}

// repoHandler strips the repo prefix, so that a format sees a path that
// starts at its own root. /<repo> without the trailing slash is the repo's
// root, not a missing page: it is rewritten rather than redirected, so that
// the format answers it and counts it like any other request.
func repoHandler(name string, h http.Handler) http.Handler {
	stripped := http.StripPrefix("/"+name, h)
	bare := "/" + name
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == bare {
			r2 := r.Clone(r.Context())
			r2.URL.Path += "/"
			if r2.URL.RawPath != "" {
				r2.URL.RawPath += "/"
			}
			r = r2
		}
		stripped.ServeHTTP(w, r)
	})
}

// serveRoot is the one-line page of Plan C: the dashboard of §11.3 is a later
// step, and an instance must still say what it is and where its guides are.
func (s *Server) serveRoot(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		fmt.Fprintf(w, "KissMirror %s — guides at %s\n", buildinfo.Version, guides.Path)
	}
}

// serveMetrics is /_metrics in the Prometheus text format (spec §11.4).
func serveMetrics(w http.ResponseWriter, r *http.Request, reg *metrics.Registry) {
	if !allowGetHead(w, r) {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	// A failure here has already written part of the body; there is nothing
	// honest left to say to the client, and the scrape simply fails.
	_ = reg.WriteText(w)
}

// Listen binds both listeners. It is separate from Serve so that the bound
// addresses are known before the first request: `listen` may name port 0, and
// the operator — or a test — reads the ports that were chosen. Binding the
// admin listener here rather than in Serve also means that a port already in
// use stops the process at start, beside the public one.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		ln, err := net.Listen("tcp", s.cfg.Listen)
		if err != nil {
			return fmt.Errorf("server: listen on %q: %w", s.cfg.Listen, err)
		}
		if s.tlsCfg != nil {
			// HTTP/1.1 only, on purpose: see the package comment. srv.Serve
			// on a TLS listener negotiates nothing else, where srv.ServeTLS
			// would add h2 and with it a second deadline model.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		s.ln = ln
	}
	if s.adminSrv != nil && s.adminLn == nil {
		ln, err := net.Listen("tcp", s.adminAddr)
		if err != nil {
			// The public listener is left bound: Shutdown closes it, and a
			// caller that gives up here exits anyway.
			return fmt.Errorf("server: admin listen on %q: %w", s.adminAddr, err)
		}
		s.adminLn = ln
	}
	for _, rl := range s.repoListeners {
		if rl.ln != nil {
			continue
		}
		ln, err := net.Listen("tcp", rl.addr)
		if err != nil {
			return fmt.Errorf("server: listen for repo %q on %q: %w", rl.repo, rl.addr, err)
		}
		if s.tlsCfg != nil {
			// The public listener's TLS, HTTP/1.1 only for the same reason.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		rl.ln = ln
	}
	return nil
}

// Addr is the bound address, empty before Listen.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// URL is how a client on this host reaches the instance: what the guides and
// the log line print.
func (s *Server) URL() string {
	addr := s.Addr()
	if addr == "" {
		return ""
	}
	scheme := "http"
	if s.tlsCfg != nil {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// Serve accepts on both listeners until Shutdown is called. A cancelled ctx
// is not an orderly stop: it closes them and drops what is in flight, which
// is what a caller that has given up wants.
//
// It returns when the public listener stops. The admin listener is closed
// then, whatever it was doing: an admin request that outlives the service it
// administers has nothing left to administer.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln, adminLn := s.ln, s.adminLn
	s.mu.Unlock()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			s.srv.Close()
			s.closeAdmin()
			s.closeRepoListeners()
		case <-done:
		}
	}()
	// The repo listeners run beside the public one and stop with it: Shutdown
	// shuts them down together, and a public listener that fails closes them.
	repoDone := make(chan error, len(s.repoListeners))
	for _, rl := range s.repoListeners {
		go func() { repoDone <- rl.srv.Serve(rl.ln) }()
	}
	defer func() {
		for range s.repoListeners {
			if err := <-repoDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("a repo listener stopped", "err", err)
			}
		}
	}()
	if adminLn != nil {
		admin := make(chan error, 1)
		go func() { admin <- s.adminSrv.Serve(adminLn) }()
		defer func() {
			s.closeAdmin()
			if err := <-admin; err != nil && !errors.Is(err, http.ErrServerClosed) {
				// Nothing can be returned from here — the public listener's
				// error is the one the caller acts on — so it is logged.
				s.log.Error("the admin listener stopped", "err", err)
			}
		}()
	}
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.closeRepoListeners()
		return fmt.Errorf("server: %w", err)
	}
	return nil
}

// Shutdown stops the server the way spec §11.1 asks: /_health answers 503
// for `drain` while requests are still served, so that a load balancer takes
// this node out of rotation; then the listener closes and the requests in
// flight are given `grace` to finish. A cancelled ctx skips the drain — that
// is the second signal — and never shortens the grace: a client in the
// middle of a download is not the reason the operator is in a hurry.
func (s *Server) Shutdown(ctx context.Context, drain, grace time.Duration) error {
	s.draining.Store(true)
	// The admin listener closes at once: it is not behind a load balancer,
	// nothing retries against it, and an operator who asked for a shutdown is
	// not waiting to be taken out of rotation.
	s.closeAdmin()
	if drain > 0 {
		t := time.NewTimer(drain)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
	stop, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// The repo listeners stop with the public one and under the same grace,
	// all at once, so that the grace is not spent on one listener after
	// another (OCI spec §4.4: they share the drain).
	servers := []*http.Server{s.srv}
	for _, rl := range s.repoListeners {
		servers = append(servers, rl.srv)
	}
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(stop); err != nil {
				// The grace period ran out: what is left is dropped, so that
				// the process can exit and the data directory's lock is
				// released.
				srv.Close()
				errs[i] = err
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("server: shutdown: %w", err)
	}
	return nil
}

// errorLog turns net/http's own messages into slog records at debug level.
// They describe broken connections, one line each, and would otherwise go
// straight to standard error, beside the structured log.
func errorLog(l *slog.Logger) *log.Logger {
	return log.New(slogWriter{l}, "", 0)
}

type slogWriter struct{ l *slog.Logger }

func (w slogWriter) Write(p []byte) (int, error) {
	w.l.Debug("http", "msg", strings.TrimSpace(string(p)))
	return len(p), nil
}
```

Replace `cmd/kissmirror/formats.go`:

```go
package main

import (
	"runtime"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// newFormats builds one handler per repository format, keyed by the name the
// configuration uses. A repo whose format is missing here is refused by
// server.New at start, not answered with a 404 in production.
//
// This is the one place a format is added to the binary.
func newFormats(deps format.Deps) map[string]format.Format {
	out := map[string]format.Format{}
	for _, f := range []format.Format{
		pypi.New(deps),
		raw.New(deps),
		oci.New(deps),
		npm.New(deps),
	} {
		out[f.Name()] = f
	}
	return out
}

// newGuides is the registry of every format's integration guides (§11.7),
// which the server serves and `client-config` prints.
func newGuides(formats map[string]format.Format) *guides.Registry {
	reg := guides.New()
	for _, f := range formats {
		for _, t := range f.Guides() {
			reg.Add(f.Name(), t)
		}
	}
	return reg
}

// registerBuildInfo publishes what this binary is (spec §11.4). It is a
// property of the process, not of the engine, so it is registered here.
func registerBuildInfo(reg *metrics.Registry) {
	reg.Func("kissmirror_build_info", "What this binary is.", "gauge", []string{"version", "goversion"},
		func() []metrics.Sample {
			return []metrics.Sample{{Labels: []string{buildinfo.Version, runtime.Version()}, Value: 1}}
		})
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/npm/ ./internal/server/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The configuration's loader does not accept `format: npm` until Task 5; these tests build their repos by hand, as pypi's do.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror cmd/kissmirror/formats.go internal/format/format.go internal/format/npm internal/format/npm/guides internal/server/oci_test.go internal/server/server.go
git commit -m "feat(npm,server,cmd): the npm handler: both document variants with ETags, canonical tarball URLs from the request's host and prefix (aliases included), the upstream chosen before the fill and remembered, sha512 and sha1 from the document, audit and search forwarded to the services upstream, the read-only refusals, six guides; the format registered"
```

---

### Task 5: Configuration: `services`, the npmjs preset and the built-in `npm` repo, the warning

npm spec §5. The raw key `services` on presets and upstreams (a pointer, so that an explicit `false` overrides a preset's `true`, as `library_prefix` does) reaches the resolved `Upstream.Services`; the preset `registry.npmjs.org` (`format: npm`, `url: https://registry.npmjs.org/`, `services: true`, `ttl: 10m`) and the built-in repo `npm` on it join `defaults.yaml`, enabled by default and off with `builtin_repos: false`, so every count of built-in repos goes from eight to nine and `config check` lists `npm`; `FormatNPM` is accepted by the format check and gets 10 minutes in the TTL table; `file_hosts` is allowed on npm as on pypi; `services: true` on a non-npm upstream fails the start with `repos.<r>.upstreams[<i>]: services only applies to npm repos` (a `false` loads, as `library_prefix: false` does); `Show` writes `services` true or false on every npm upstream and never on another format, because its output keeps `preset:` and a `false` must survive a reload. This task comes after the format's registration on purpose: the moment `defaults.yaml` names an npm repo, `serve` refuses to start unless the binary serves the format. `serve` also gains `warnNPMWithoutServices`: one WARN line and one event per npm repo with no `services` upstream (`the npm repo <name> has no upstream with services: audit and search will answer 404`), and the serve-level test starts the binary both ways; `client-config npm --env npm` prints the `.npmrc` line through the CLI.

**Files:**
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `internal/config/npm_test.go`
- Test: `internal/config/load_test.go`
- Test: `internal/config/merge_test.go`
- Test: `internal/config/oci_test.go`
- Test: `internal/config/resolve_test.go`
- Test: `cmd/kissmirror/serve_npm_test.go`
- Test: `cmd/kissmirror/config_cmd_test.go`
- Test: `cmd/kissmirror/client_config_cmd_test.go`
- Test: `cmd/kissmirror/serve_cmd_test.go`

**Interfaces:**
- Consumes: Task 4's registration (the built-in repo must be servable); the seeded `config.FormatNPM` and `Upstream.Services`; Plan F's `warnAdminUIOverPlainHTTP` shape.
- Produces: the raw key `services` on `rawPreset` and `rawUpstream`; the preset `registry.npmjs.org` and the repo `npm`; `showNPMUpstreams`; `warnNPMWithoutServices(cfg, log, events)`; the validation messages `npm_test.go` pins.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/npm_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The built-in npm repo of the npm spec §5.1: on the registry.npmjs.org
// preset, enabled by default, with services on so that audit and search
// reach the public registry.
func TestBuiltinNPMRepo(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	repo := cfg.Repo("npm")
	if repo == nil {
		t.Fatalf("npm: not enabled: %+v", cfg.Repos)
	}
	want := &Repo{Name: "npm", Format: FormatNPM, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "registry.npmjs.org", Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute), MaxDownloads: 32,
		Services: true,
	}}}
	if !reflect.DeepEqual(repo, want) {
		t.Errorf("npm repo:\n got %+v\nwant %+v", repo.Upstreams[0], want.Upstreams[0])
	}
	// builtin_repos: false turns it off with the others.
	cfg, err = loadString(t, "data: /d\nbuiltin_repos: false\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil {
		t.Error("builtin_repos: false left the npm repo enabled")
	}
	// It can be disabled alone, like any built-in repo.
	cfg, err = loadString(t, "data: /d\nrepos: { npm: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil || cfg.Repo("pypi") == nil {
		t.Errorf("repos: %+v", cfg.Repos)
	}
}

// Every key of the npm spec §5.2 and the private registry of §5.3, on the
// built-in repo and on one of the user's own.
func TestNPMKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  npm:
    aliases: ["/repository/npm-group"]
    upstreams:
      - name: nexus
        url: https://nexus.corp/repository/npm-hosted
        auth: { token_env: NPM_TOKEN }
        names: ["@myco/*"]
        file_hosts: [cdn.corp]
      - { preset: registry.npmjs.org }
  js:
    format: npm
    upstreams:
      - { name: mirror, url: "https://npm.example/", services: true, ttl: 1m, not_found_ttl: 2m }
      - { preset: registry.npmjs.org, services: false }
`, map[string]string{"NPM_TOKEN": "npm_t0ken"})
	if err != nil {
		t.Fatal(err)
	}
	npm := cfg.Repo("npm")
	if !reflect.DeepEqual(npm.Aliases, []string{"/repository/npm-group"}) {
		t.Errorf("aliases: %v", npm.Aliases)
	}
	nexus, public := npm.Upstreams[0], npm.Upstreams[1]
	if nexus.URL != "https://nexus.corp/repository/npm-hosted/" || nexus.Services ||
		!reflect.DeepEqual(nexus.Names, []string{"@myco/*"}) || !reflect.DeepEqual(nexus.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("nexus: %+v", nexus)
	}
	if nexus.Auth == nil || nexus.Auth.Token() != "npm_t0ken" {
		t.Errorf("nexus auth: %v", nexus.Auth)
	}
	// A private upstream's documents get the npm default of §5.2, not the
	// 30 seconds of a pypi page.
	if nexus.TTL != (TTL{D: 10 * time.Minute}) || nexus.NotFoundTTL != Duration(10*time.Minute) {
		t.Errorf("the defaults of a custom npm upstream: ttl %v, not_found_ttl %v", nexus.TTL, nexus.NotFoundTTL)
	}
	if !public.Services || public.Name != "registry.npmjs.org" {
		t.Errorf("the preset upstream: %+v", public)
	}
	mirror, quiet := cfg.Repo("js").Upstreams[0], cfg.Repo("js").Upstreams[1]
	if !mirror.Services || mirror.TTL != (TTL{D: time.Minute}) || mirror.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("mirror: %+v", mirror)
	}
	// An explicit false overrides the preset's true, as library_prefix does.
	if quiet.Services || quiet.Preset != "registry.npmjs.org" {
		t.Errorf("services: false on the preset: %+v", quiet)
	}
}

// services is an npm key: on an upstream of any other format the start
// fails and the message names the key (npm spec §5.2, §10 criterion 8). The
// other formats' keys are refused on an npm upstream the same way.
func TestNPMValidationFailures(t *testing.T) {
	npm := func(upstream string) string {
		return "data: /d\nrepos:\n  js:\n    format: npm\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"services on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: true } ] } }\n", "repos.pypi.upstreams[0]: services only applies to npm repos"},
		{"services on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", services: true } ] } }\n", "repos.tools.upstreams[0]: services only applies to npm repos"},
		{"services on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, services: true } ] } }\n", "repos.docker.upstreams[0]: services only applies to npm repos"},
		{"services not a boolean", npm(`{ name: a, url: "https://x/", services: sometimes }`), "sometimes"},
		{"library_prefix on npm", npm(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"blob_hosts on npm", npm(`{ name: a, url: "https://x/", blob_hosts: [cdn] }`), "blob_hosts only applies to oci repos"},
		{"forever on npm", npm(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"listen on npm", "data: /d\nrepos: { npm: { listen: \":8082\" } }\n", "repos.npm.listen: only an oci repo"},
		{"npm preset on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: registry.npmjs.org } ] } }\n", "is for format"},
		{"pypi preset on npm", npm(`{ preset: pypi.org }`), "is for format"},
		{"alias equal to the npm repo", "data: /d\nrepos: { pypi: { aliases: [\"/npm\"] } }\n", `equals the repo name "npm"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// A false says nothing a pypi, raw or oci upstream could misread, so only
// true is refused, as for library_prefix (OCI spec §5.2).
func TestServicesFalseOutsideNPM(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: false } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi").Upstreams[0].Services {
		t.Error("services is true on a pypi upstream")
	}
}

// Show writes services on every npm upstream, false included, and on no
// other: an explicit false overrides the preset's true, and a reload of
// Show's output would otherwise give the preset's value back.
func TestShowWritesServices(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  js:
    format: npm
    upstreams:
      - { name: mirror, url: "https://npm.example/" }
      - { preset: registry.npmjs.org, services: false }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	js := showSection(t, out, "js", "k8s")
	if n := strings.Count(js, "services: false"); n != 2 {
		t.Errorf("the js repo shows services: false %d times, want 2:\n%s", n, js)
	}
	builtin := showSection(t, out, "npm", "pypi")
	if !strings.Contains(builtin, "services: true") {
		t.Errorf("the built-in npm repo lacks services: true:\n%s", builtin)
	}
	rest := strings.Replace(strings.Replace(out, js, "", 1), builtin, "", 1)
	if strings.Contains(rest, "services:") {
		t.Errorf("an upstream of another format shows services:\n%s", rest)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if second := show(t, again); second != out {
		t.Fatalf("Show is not stable:\n%s\n---\n%s", out, second)
	}
	ups := again.Repo("js").Upstreams
	if ups[0].Services || ups[1].Services || !again.Repo("npm").Upstreams[0].Services {
		t.Errorf("after a reload: js %v %v, npm %v", ups[0].Services, ups[1].Services, again.Repo("npm").Upstreams[0].Services)
	}
}

// showSection returns the part of Show's output from the repo named first to
// the one named next, which follows it in name order.
func showSection(t *testing.T, out, repo, next string) string {
	t.Helper()
	start, end := strings.Index(out, "\n  "+repo+":\n"), strings.Index(out, "\n  "+next+":\n")
	if start < 0 || end < start {
		t.Fatalf("Show output lacks the repos %s and %s, in that order:\n%s", repo, next, out)
	}
	return out[start:end]
}
```

Replace `internal/config/load_test.go`:

```go
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// loadString writes text to a temporary file and loads it with a fake
// environment.
func loadString(t *testing.T, text string, env map[string]string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(Options{Path: path, Getenv: func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}})
}

func TestEmbeddedDefaultsAreStrict(t *testing.T) {
	if err := strictCheck(defaultsYAML); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultsOnly(t *testing.T) {
	cfg, err := Load(Options{Data: "/srv/kissmirror"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.AdminListen != "127.0.0.1:8081" || cfg.Data != "/srv/kissmirror" {
		t.Errorf("listeners or data: %+v", cfg)
	}
	if !cfg.Dashboard || !cfg.BuiltinRepos || cfg.TLS.Enabled() || cfg.ShutdownDrain != Duration(10*time.Second) {
		t.Errorf("flags: %+v", cfg)
	}
	if cfg.Log != (Log{Level: "info", Format: "json", Requests: LogRequestsAll}) {
		t.Errorf("log: %+v", cfg.Log)
	}
	wantCleanup := Cleanup{UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	// pypi, the seven oci repos of the OCI spec §5.1 and npm (npm spec
	// §5.1); the oci ones are checked in oci_test.go, npm in npm_test.go.
	if len(cfg.Repos) != 9 || cfg.Repo("pypi") == nil {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	want := &Repo{Name: "pypi", Format: FormatPyPI, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "pypi.org", Name: "pypi.org", URL: "https://pypi.org/simple/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute),
		FileHosts: []string{"files.pythonhosted.org"}, MaxDownloads: 32,
	}}}
	if got := cfg.Repo("pypi"); !reflect.DeepEqual(got, want) {
		t.Errorf("pypi repo:\n got %+v\nwant %+v", got.Upstreams[0], want.Upstreams[0])
	}
	if cfg.Repo("nope") != nil {
		t.Error("Repo lookup is wrong")
	}
}

// A repo takes cleanup.unused_days unless it sets its own; 0 keeps forever
// (spec §5.3 and §10, cleanup rule 1).
func TestUnusedDaysPerRepo(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
cleanup: { unused_days: 30 }
repos:
  tools:
    format: raw
    unused_days: 0
    upstreams: [ { name: a, url: "https://x/" } ]
  keep:
    format: raw
    unused_days: 7
    upstreams: [ { name: a, url: "https://x/" } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"pypi": 30, "tools": 0, "keep": 7} {
		if got := cfg.Repo(name).UnusedDays; got != want {
			t.Errorf("%s: unused_days = %d, want %d", name, got, want)
		}
	}
}

func TestDataIsRequired(t *testing.T) {
	if _, err := Load(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

const companyFile = `
data: /srv/kissmirror
cleanup: { max_size: 500GiB, unused_days: 90 }
repos:
  pypi:
    upstreams:
      - name: internal
        url: https://nexus.corp/repository/pypi-hosted/simple
        auth: { username: ci, password_env: NEXUS_PASSWORD }
        names: ["acme-*", "corp-utils"]
      - preset: pypi.org
`

func TestCompanyFile(t *testing.T) {
	cfg, err := loadString(t, companyFile, map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	wantCleanup := Cleanup{MaxSize: 500 << 30, UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	ups := cfg.Repo("pypi").Upstreams
	if len(ups) != 2 || ups[0].Name != "internal" || ups[1].Name != "pypi.org" {
		t.Fatalf("upstreams: %+v", ups)
	}
	in := ups[0]
	if in.URL != "https://nexus.corp/repository/pypi-hosted/simple/" {
		t.Errorf("url: %q (a trailing slash must be added)", in.URL)
	}
	if in.TTL != (TTL{D: 30 * time.Second}) || in.NotFoundTTL != Duration(10*time.Minute) || in.MaxDownloads != 32 {
		t.Errorf("defaults of a custom pypi upstream: %+v", in)
	}
	if !reflect.DeepEqual(in.Names, []string{"acme-*", "corp-utils"}) || in.FileHosts != nil {
		t.Errorf("names or file hosts: %+v", in)
	}
	if in.Auth == nil || in.Auth.Username != "ci" || in.Auth.Password() != "s3cret" || in.Auth.Token() != "" {
		t.Errorf("auth: %+v", in.Auth)
	}
	if ups[1].Auth != nil || ups[1].TTL != (TTL{D: 10 * time.Minute}) {
		t.Errorf("preset upstream: %+v", ups[1])
	}
}

func TestBuiltinReposFalse(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nbuiltin_repos: false\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 || cfg.BuiltinRepos {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
}

func TestDisableBuiltinRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi") != nil || len(cfg.Repos) != 8 {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
}

func TestRawRepoAndOrder(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
dashboard: false
shutdown_drain: 0s
repos:
  tools:
    format: raw
    deny: ["*.exe"]
    upstreams:
      - { name: nodejs, url: "https://nodejs.org/dist" }
      - { name: archive, url: "http://archive.example/pub/", ttl: forever, not_found_ttl: 1m, max_downloads: 4 }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard || cfg.ShutdownDrain != 0 {
		t.Errorf("dashboard %v, drain %v", cfg.Dashboard, cfg.ShutdownDrain)
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	if !slices.IsSorted(names) || !slices.Contains(names, "tools") {
		t.Fatalf("repos must be sorted by name: %v", names)
	}
	tools := cfg.Repo("tools")
	if tools.Format != FormatRaw || !reflect.DeepEqual(tools.Deny, []string{"*.exe"}) {
		t.Errorf("tools: %+v", tools)
	}
	a, b := tools.Upstreams[0], tools.Upstreams[1]
	if a.URL != "https://nodejs.org/dist/" || a.TTL != (TTL{D: 24 * time.Hour}) {
		t.Errorf("first upstream: %+v", a)
	}
	if !b.TTL.Forever || b.NotFoundTTL != Duration(time.Minute) || b.MaxDownloads != 4 {
		t.Errorf("second upstream: %+v", b)
	}
}

func TestPresetOverrides(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { preset: pypi.org, name: mirror, ttl: 1m, max_downloads: 4, file_hosts: [files.example] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := cfg.Repo("pypi").Upstreams[0]
	if u.Name != "mirror" || u.Preset != "pypi.org" || u.URL != "https://pypi.org/simple/" ||
		u.TTL != (TTL{D: time.Minute}) || u.MaxDownloads != 4 || !reflect.DeepEqual(u.FileHosts, []string{"files.example"}) {
		t.Fatalf("got %+v", u)
	}
}

func TestDataFlagOverridesFileAndBecomesAbsolute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(path, []byte("data: /from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path, Data: "relative/dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Data) || filepath.Base(cfg.Data) != "dir" {
		t.Fatalf("data = %q", cfg.Data)
	}
}

func TestSecretsFromFiles(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	tok := filepath.Join(dir, "tok")
	os.WriteFile(pw, []byte("from-file\n"), 0o600)
	os.WriteFile(tok, []byte("tok-123\r\n"), 0o600)
	cfg, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    upstreams:
      - { name: a, url: "https://a.example/", auth: { username: u, password_file: `+pw+` } }
      - { name: b, url: "https://b.example/", auth: { token_file: `+tok+` } }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	ups := cfg.Repo("tools").Upstreams
	if ups[0].Auth.Password() != "from-file" || ups[1].Auth.Token() != "tok-123" {
		t.Fatalf("secrets: %q, %q", ups[0].Auth.Password(), ups[1].Auth.Token())
	}
}

func TestMissingFile(t *testing.T) {
	if _, err := Load(Options{Path: filepath.Join(t.TempDir(), "absent.yaml")}); err == nil {
		t.Fatal("want an error")
	}
}

// A command that never opens the store — `client-config` — loads the
// configuration with DataOptional, so that the guides can be printed on a
// deployment that has no configuration file at all (spec §11.2: the command
// has no --data flag).
func TestDataOptional(t *testing.T) {
	cfg, err := Load(Options{DataOptional: true})
	if err != nil {
		t.Fatalf("with no data: %v", err)
	}
	if cfg.Data != "" {
		t.Errorf("data = %q, want it left empty", cfg.Data)
	}
	if cfg.Repo("pypi") == nil || cfg.Repo("docker") == nil {
		t.Errorf("the built-in repos are still resolved: %+v", cfg.Repos)
	}
	// `data` is still honoured when something does set it.
	cfg, err = Load(Options{DataOptional: true, Data: "relative/dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Data) || filepath.Base(cfg.Data) != "dir" {
		t.Errorf("data = %q, want the absolute path", cfg.Data)
	}
	// Nothing else is relaxed: every other error is still an error.
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("log: { level: loud }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(Options{Path: path, DataOptional: true}); err == nil {
		t.Error("a bad log level must still fail")
	}
	// Without the option, `data` is required as before.
	if _, err := Load(Options{}); err == nil || !strings.Contains(err.Error(), "data: required") {
		t.Errorf("without the option: %v", err)
	}
}
```

Replace `internal/config/merge_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustRoot(t *testing.T, s string) *yaml.Node {
	t.Helper()
	n, err := parseRoot([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func decodeMap(t *testing.T, n *yaml.Node) map[string]any {
	t.Helper()
	var m map[string]any
	if n != nil {
		if err := n.Decode(&m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestParseRoot(t *testing.T) {
	for _, in := range []string{"", "# only a comment\n", "~\n"} {
		n, err := parseRoot([]byte(in))
		if err != nil || n != nil {
			t.Errorf("parseRoot(%q) = %v, %v; want nil, nil", in, n, err)
		}
	}
	if _, err := parseRoot([]byte("- a\n- b\n")); err == nil {
		t.Error("a list at the top level: want an error")
	}
	if _, err := parseRoot([]byte("a: [unclosed")); err == nil {
		t.Error("broken YAML: want an error")
	}
}

func TestMergeNodes(t *testing.T) {
	dst := mustRoot(t, `
listen: ":8080"
cleanup: { max_size: 0, min_free: 5% }
repos:
  pypi:
    format: pypi
    upstreams: [ { preset: pypi.org } ]
`)
	src := mustRoot(t, `
data: /srv
cleanup: { max_size: 500GiB }
repos:
  pypi:
    upstreams: [ { name: internal }, { preset: pypi.org } ]
  tools:
    format: raw
`)
	got := decodeMap(t, mergeNodes(dst, src))
	want := map[string]any{
		"listen":  ":8080",
		"data":    "/srv",
		"cleanup": map[string]any{"max_size": "500GiB", "min_free": "5%"},
		"repos": map[string]any{
			"pypi": map[string]any{
				"format":    "pypi",
				"upstreams": []any{map[string]any{"name": "internal"}, map[string]any{"preset": "pypi.org"}},
			},
			"tools": map[string]any{"format": "raw"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged:\n%#v\nwant:\n%#v", got, want)
	}
}

// A null in the user's file must not erase the defaults under the key: a
// `cleanup:` whose children are all commented out is a mapping with a null
// value, and it used to switch the disk protection off in silence.
func TestNullNeverOverridesTheDefaults(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ncleanup:\nrepos:\nlisten:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cleanup.MinFree.Percent != 5 || cfg.Cleanup.At.Hour != 3 {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	if cfg.Listen != ":8080" {
		t.Errorf("listen: %q", cfg.Listen)
	}
	// The built-in repos: pypi, the seven oci ones and npm.
	if len(cfg.Repos) != 9 || cfg.Repo("pypi") == nil {
		t.Errorf("repos: %+v", cfg.Repos)
	}
	// A null for a repo the defaults define keeps the built-in repo.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~ }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 9 || cfg.Repo("pypi") == nil {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	// A null for a key the defaults do not have is still an empty definition.
	if _, err := loadString(t, "data: /d\nrepos: { tools: ~ }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "repos.tools: empty definition") {
		t.Fatalf("repos: { tools: ~ }: %v", err)
	}
}

func TestMergeNodesNil(t *testing.T) {
	a := mustRoot(t, "a: 1\n")
	if mergeNodes(a, nil) != a || mergeNodes(nil, a) != a || mergeNodes(nil, nil) != nil {
		t.Error("nil handling is wrong")
	}
}

func TestMergeScalarReplacesMap(t *testing.T) {
	got := decodeMap(t, mergeNodes(mustRoot(t, "a: {b: 1}\n"), mustRoot(t, "a: 2\n")))
	if !reflect.DeepEqual(got, map[string]any{"a": 2}) {
		t.Fatalf("got %#v", got)
	}
}

func TestMapHelpers(t *testing.T) {
	m := mustRoot(t, "a: 1\nb: 2\nc: 3\n")
	if mapIndex(m, "b") != 2 || mapIndex(m, "z") != -1 {
		t.Error("mapIndex is wrong")
	}
	if v := mapGet(m, "c"); v == nil || v.Value != "3" {
		t.Error("mapGet is wrong")
	}
	if mapGet(m, "z") != nil || mapGet(nil, "a") != nil {
		t.Error("mapGet of a missing key must be nil")
	}
	mapDelete(m, "b")
	mapDelete(m, "z")
	if got := decodeMap(t, m); !reflect.DeepEqual(got, map[string]any{"a": 1, "c": 3}) {
		t.Fatalf("after delete: %#v", got)
	}
}

// FuzzMerge checks that merging two arbitrary documents never panics and
// that merging nothing changes nothing.
func FuzzMerge(f *testing.F) {
	f.Add([]byte("a: {b: 1}\n"), []byte("a: {c: [1, 2]}\n"))
	f.Add([]byte("repos: {pypi: {enabled: false}}\n"), []byte(""))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		ra, err := parseRoot(a)
		if err != nil {
			t.Skip()
		}
		rb, err := parseRoot(b)
		if err != nil {
			t.Skip()
		}
		if ra != nil && mergeNodes(ra, nil) != ra {
			t.Fatal("merging nil changed the destination")
		}
		mergeNodes(ra, rb)
	})
}
```

Replace `internal/config/oci_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The seven built-in oci repos of the OCI spec §5.1, each on the preset that
// carries its registry, all enabled by default, with docker as the repo that
// owns bare /v2/<name>.
func TestBuiltinOCIRepos(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		preset, url   string
		libraryPrefix bool
		blobHosts     []string
	}{
		"docker":     {"docker.io", "https://registry-1.docker.io/", true, []string{"production.cloudflare.docker.com"}},
		"ghcr":       {"ghcr.io", "https://ghcr.io/", false, []string{"pkg-containers.githubusercontent.com"}},
		"quay":       {"quay.io", "https://quay.io/", false, []string{}},
		"gcr":        {"gcr.io", "https://gcr.io/", false, []string{"storage.googleapis.com"}},
		"mcr":        {"mcr.microsoft.com", "https://mcr.microsoft.com/", false, []string{}},
		"k8s":        {"registry.k8s.io", "https://registry.k8s.io/", false, []string{}},
		"ecr-public": {"public.ecr.aws", "https://public.ecr.aws/", false, []string{}},
	}
	for name, w := range want {
		repo := cfg.Repo(name)
		if repo == nil {
			t.Errorf("%s: not enabled", name)
			continue
		}
		if repo.Format != FormatOCI || len(repo.Upstreams) != 1 || repo.Listen != "" || len(repo.Aliases) != 0 {
			t.Errorf("%s: %+v", name, repo)
			continue
		}
		up := repo.Upstreams[0]
		if up.Preset != w.preset || up.Name != w.preset || up.URL != w.url {
			t.Errorf("%s: preset %q, name %q, url %q", name, up.Preset, up.Name, up.URL)
		}
		if up.LibraryPrefix != w.libraryPrefix || !reflect.DeepEqual(up.BlobHosts, w.blobHosts) {
			t.Errorf("%s: library_prefix %v, blob_hosts %#v", name, up.LibraryPrefix, up.BlobHosts)
		}
		// Tags are fresh for 30 seconds; manifests and blobs by digest never
		// change (OCI spec §5.2).
		if up.TTL != (TTL{D: 30 * time.Second}) || up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: ttl %v, not_found_ttl %v, max_downloads %d", name, up.TTL, up.NotFoundTTL, up.MaxDownloads)
		}
	}
	if len(cfg.Repos) != len(want)+2 {
		t.Errorf("repos: %d, want the seven oci repos, pypi and npm", len(cfg.Repos))
	}
	if cfg.OCI.DefaultRepo != "docker" {
		t.Errorf("oci.default_repo = %q, want docker", cfg.OCI.DefaultRepo)
	}
}

// Every key of the OCI spec §5.2 on a repo of the user's own.
func TestOCIKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
oci: { default_repo: hub }
repos:
  hub:
    format: oci
    listen: ":8082"
    upstreams:
      - { name: nexus, url: "https://nexus.corp:8083", names: ["myco/*"], blob_hosts: [cdn.corp] }
      - { preset: docker.io, library_prefix: false, blob_hosts: [], ttl: 5m, not_found_ttl: 1m }
  pypi:
    aliases: ["/repository/pypi-all", "/repository/pypi-group"]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCI.DefaultRepo != "hub" {
		t.Errorf("default_repo = %q", cfg.OCI.DefaultRepo)
	}
	hub := cfg.Repo("hub")
	if hub.Listen != ":8082" || len(hub.Aliases) != 0 {
		t.Errorf("hub: listen %q, aliases %v", hub.Listen, hub.Aliases)
	}
	nexus, hubUp := hub.Upstreams[0], hub.Upstreams[1]
	if nexus.URL != "https://nexus.corp:8083/" || nexus.LibraryPrefix || !reflect.DeepEqual(nexus.BlobHosts, []string{"cdn.corp"}) {
		t.Errorf("nexus: %+v", nexus)
	}
	if nexus.TTL != (TTL{D: 30 * time.Second}) {
		t.Errorf("the default ttl of an oci upstream: %v", nexus.TTL)
	}
	// An upstream overrides its preset's library_prefix and blob_hosts both
	// ways: an explicit false and an explicit empty list win.
	if hubUp.LibraryPrefix || hubUp.BlobHosts == nil || len(hubUp.BlobHosts) != 0 {
		t.Errorf("docker.io overrides: library_prefix %v, blob_hosts %#v", hubUp.LibraryPrefix, hubUp.BlobHosts)
	}
	if hubUp.TTL != (TTL{D: 5 * time.Minute}) || hubUp.NotFoundTTL != Duration(time.Minute) {
		t.Errorf("docker.io ttl %v, not_found_ttl %v", hubUp.TTL, hubUp.NotFoundTTL)
	}
	if got := cfg.Repo("pypi").Aliases; !reflect.DeepEqual(got, []string{"/repository/pypi-all", "/repository/pypi-group"}) {
		t.Errorf("pypi aliases: %v", got)
	}
}

// builtin_repos: false leaves no oci repo, and an instance without one needs
// no default: bare /v2/<name> then has no owner and answers 404.
func TestDefaultRepoWithoutOCIRepos(t *testing.T) {
	for name, text := range map[string]string{
		"builtin_repos false": "data: /d\nbuiltin_repos: false\n",
		"every oci repo off": "data: /d\nrepos: { docker: { enabled: false }, ghcr: { enabled: false }, quay: { enabled: false }, " +
			"gcr: { enabled: false }, mcr: { enabled: false }, k8s: { enabled: false }, ecr-public: { enabled: false } }\n",
		"explicitly empty": "data: /d\nbuiltin_repos: false\noci: { default_repo: \"\" }\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.OCI.DefaultRepo != "" {
				t.Errorf("default_repo = %q, want empty", cfg.OCI.DefaultRepo)
			}
		})
	}
	// Another enabled oci repo can be named instead of the built-in one.
	cfg, err := loadString(t, "data: /d\noci: { default_repo: ghcr }\nrepos: { docker: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCI.DefaultRepo != "ghcr" {
		t.Errorf("default_repo = %q", cfg.OCI.DefaultRepo)
	}
}

// The start fails on every case the OCI spec §5.2 lists, and on the alias
// rules of §4.4.
func TestOCIValidationFailures(t *testing.T) {
	oci := func(extra string) string {
		return "data: /d\nrepos:\n  hub:\n    format: oci\n" + extra + "    upstreams: [ { name: a, url: \"https://r.example/\" } ]\n"
	}
	// alias gives the built-in pypi repo one alias, written as YAML.
	alias := func(a string) string {
		return "data: /d\nrepos: { pypi: { aliases: [" + a + "] } }\n"
	}
	cases := []struct{ name, yaml, want string }{
		// oci.default_repo
		{"default repo unknown", "data: /d\noci: { default_repo: nope }\n", `oci.default_repo: "nope" is not an enabled oci repo`},
		{"default repo not oci", "data: /d\noci: { default_repo: pypi }\n", `oci.default_repo: "pypi" is not an enabled oci repo`},
		{"default repo disabled", "data: /d\nrepos: { docker: { enabled: false } }\n", "oci.default_repo: required while an oci repo is enabled"},
		{"default repo empty with oci repos", "data: /d\noci: { default_repo: \"\" }\n", "oci.default_repo: required"},
		{"default repo missing without builtins", "data: /d\nbuiltin_repos: false\n" + strings.TrimPrefix(oci(""), "data: /d\n"), "oci.default_repo: required while an oci repo is enabled"},
		{"default repo named and disabled", "data: /d\noci: { default_repo: docker }\nrepos: { docker: { enabled: false } }\n", `oci.default_repo: "docker" is not an enabled oci repo`},
		{"unknown oci key", "data: /d\noci: { default: docker }\n", "default"},
		// listen
		{"listen on pypi", "data: /d\nrepos: { pypi: { listen: \":8082\" } }\n", "repos.pypi.listen: only an oci repo"},
		{"listen malformed", oci("    listen: \"8082\"\n"), "repos.hub.listen"},
		{"listen equals listen", oci("    listen: \":8080\"\n"), `repos.hub.listen: ":8080" is already the address of listen`},
		{"listen equals listen on another host", oci("    listen: \"0.0.0.0:8080\"\n"), "is already the address of listen"},
		{"listen equals admin_listen", oci("    listen: \"127.0.0.1:8081\"\n"), "is already the address of admin_listen"},
		{"listen equals another repo", "data: /d\nrepos: { docker: { listen: \":8082\" }, ghcr: { listen: \":8082\" } }\n", "is already the address of repos.docker.listen"},
		// library_prefix and blob_hosts
		{"library_prefix on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", library_prefix: true } ] } }\n", "library_prefix only applies to oci repos"},
		{"library_prefix on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, library_prefix: true } ] } }\n", "library_prefix only applies to oci repos"},
		{"blob_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", blob_hosts: [cdn] } ] } }\n", "blob_hosts only applies to oci repos"},
		{"file_hosts on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, file_hosts: [cdn] } ] } }\n", "file_hosts only applies to pypi and npm repos"},
		{"forever on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"oci preset on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: docker.io } ] } }\n", "is for format"},
		// aliases (§4.4)
		{"alias on an oci repo", oci("    aliases: [\"/repository/docker-group\"]\n"), "repos.hub.aliases: an oci repo takes no alias"},
		{"alias on a built-in oci repo", "data: /d\nrepos: { docker: { aliases: [\"/repository/docker-group\"] } }\n", "repos.docker.aliases: an oci repo takes no alias"},
		{"alias without a slash", alias(`"repository/x"`), "must start with /"},
		{"alias that is the root", alias(`"/"`), "at least one segment"},
		{"alias with an empty segment", alias(`"/repository//x"`), "empty or invalid segment"},
		{"alias with a trailing slash", alias(`"/repository/x/"`), "empty or invalid segment"},
		{"alias with a dot segment", alias(`"/repository/../x"`), "empty or invalid segment"},
		{"alias with a space", alias(`"/repository/a b"`), "empty or invalid segment"},
		{"alias reserved", alias(`"/_status"`), "must not start with /_"},
		{"alias under v2", alias(`"/v2/x"`), "must not start with /v2"},
		{"alias equal to a repo", alias(`"/docker"`), `equals the repo name "docker"`},
		{"alias equal to a disabled repo", "data: /d\nrepos: { docker: { enabled: false }, pypi: { aliases: [\"/docker\"] } }\n", `equals the repo name "docker"`},
		{"alias prefix of another", "data: /d\nrepos: { pypi: { aliases: [\"/repository\"] }, tools: { format: raw, aliases: [\"/repository/tools\"], upstreams: [ { name: a, url: \"https://r.example/\" } ] } }\n", "is a prefix of"},
		{"alias twice in one repo", "data: /d\nrepos: { pypi: { aliases: [\"/repository/pypi\", \"/repository/pypi\"] } }\n", "is a prefix of"},
		{"alias in two repos", "data: /d\nrepos: { pypi: { aliases: [\"/nexus/x\"] }, tools: { format: raw, aliases: [\"/nexus/x\"], upstreams: [ { name: a, url: \"https://r.example/\" } ] } }\n", "is a prefix of"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// With builtin_repos: false and one oci repo of the user's own, the built-in
// default names a repo that does not exist. The user never wrote it, so the
// start says what is missing and names a repo that could be it, instead of
// refusing a key the file does not hold (OCI spec §5.2).
func TestDefaultRepoRequiredForOwnOCIRepos(t *testing.T) {
	_, err := loadString(t, "data: /d\nbuiltin_repos: false\nrepos:\n  hub:\n    format: oci\n    upstreams: [ { name: a, url: \"https://r.example/\" } ]\n", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if msg := err.Error(); !strings.Contains(msg, "oci.default_repo: required while an oci repo is enabled") ||
		!strings.Contains(msg, "such as hub") || strings.Contains(msg, "docker") {
		t.Fatalf("error %q", msg)
	}
}

// Aliases that only share leading characters, not a whole segment, are two
// different prefixes: /repository/pypi does not cover /repository/pypi-all.
func TestAliasesThatShareCharactersAreNotPrefixes(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { pypi: { aliases: [\"/repository/pypi\", \"/repository/pypi-all\"] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
}

// Two repos may each let the kernel choose a port: ":0" is not a collision.
func TestListenPortZeroIsNotACollision(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nlisten: \"127.0.0.1:0\"\nrepos: { docker: { listen: \"127.0.0.1:0\" }, ghcr: { listen: \"127.0.0.1:0\" } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("docker").Listen != "127.0.0.1:0" || cfg.Repo("ghcr").Listen != "127.0.0.1:0" {
		t.Errorf("listen: %q, %q", cfg.Repo("docker").Listen, cfg.Repo("ghcr").Listen)
	}
}

// A disabled repo is not validated: its listener is not opened and its
// aliases route nothing, so neither can collide.
func TestDisabledRepoKeysAreNotChecked(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { ghcr: { enabled: false, listen: \":8080\", aliases: [\"/_x\"] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
}

// Show writes every oci key, and its output loads back to the same thing:
// an explicit library_prefix: false or blob_hosts: [] must survive, or a
// reload would give the upstream its preset's values back.
func TestShowWritesTheOCIKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
oci: { default_repo: hub }
repos:
  hub:
    format: oci
    listen: ":8082"
    upstreams:
      - { preset: docker.io, library_prefix: false, blob_hosts: [] }
  pypi:
    aliases: ["/repository/pypi-all"]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, want := range []string{
		"oci:\n  default_repo: hub\n",
		"listen: :8082", "- /repository/pypi-all",
		"library_prefix: false", "blob_hosts: []",
		"library_prefix: true", "- production.cloudflare.docker.com",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
	// pypi and raw upstreams carry no oci key.
	pypiPart := out[strings.Index(out, "  pypi:"):]
	if end := strings.Index(pypiPart, "  quay:"); end > 0 {
		pypiPart = pypiPart[:end]
	}
	if strings.Contains(pypiPart, "library_prefix") || strings.Contains(pypiPart, "blob_hosts") {
		t.Errorf("a pypi upstream shows oci keys:\n%s", pypiPart)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if second := show(t, again); second != out {
		t.Fatalf("Show is not stable:\n%s\n---\n%s", out, second)
	}
	up := again.Repo("hub").Upstreams[0]
	if up.LibraryPrefix || up.BlobHosts == nil || len(up.BlobHosts) != 0 {
		t.Errorf("after a reload: library_prefix %v, blob_hosts %#v", up.LibraryPrefix, up.BlobHosts)
	}
	if again.OCI.DefaultRepo != "hub" || again.Repo("hub").Listen != ":8082" {
		t.Errorf("after a reload: %+v", again.OCI)
	}
}
```

Replace `internal/config/resolve_test.go`:

```go
package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidationFailures(t *testing.T) {
	raw := func(upstream string) string {
		return "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct {
		name, yaml, want string
	}{
		{"unknown key", "data: /d\nlisen: x\n", "lisen"},
		{"presets in a user file", "data: /d\npresets: { x: { format: raw, url: \"https://x/\" } }\n", "presets cannot be defined"},
		{"bad repo name", "data: /d\nrepos: { Bad_Name: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.Bad_Name: invalid repo name"},
		{"empty repo", "data: /d\nrepos: { tools: ~ }\n", "repos.tools: empty definition"},
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci" or "npm"`},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci" or "npm"`},
		{"no upstreams", "data: /d\nrepos: { tools: { format: raw } }\n", "at least one upstream"},
		{"empty deny glob", "data: /d\nrepos: { tools: { format: raw, deny: [\"\"], upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "empty pattern"},
		{"unknown preset", raw(`{ preset: nope }`), `unknown preset "nope"`},
		{"preset of another format", raw(`{ preset: pypi.org }`), "is for format"},
		{"no name", raw(`{ url: "https://x/" }`), "name is required"},
		{"bad upstream name", raw(`{ name: "Bad Name", url: "https://x/" }`), "invalid upstream name"},
		{"duplicate upstream", "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - { name: a, url: \"https://x/\" }\n      - { name: a, url: \"https://y/\" }\n", `duplicate upstream name "a"`},
		{"no url", raw(`{ name: a }`), "must be an absolute http or https URL"},
		{"relative url", raw(`{ name: a, url: "nexus/repo" }`), "must be an absolute http or https URL"},
		{"url with credentials", raw(`{ name: a, url: "https://u:p@x/" }`), "must be an absolute http or https URL"},
		{"url with query", raw(`{ name: a, url: "https://x/?a=1" }`), "must be an absolute http or https URL"},
		{"file_hosts on raw", raw(`{ name: a, url: "https://x/", file_hosts: [y] }`), "file_hosts"},
		{"max_downloads zero", raw(`{ name: a, url: "https://x/", max_downloads: 0 }`), "max_downloads"},
		{"empty names glob", raw(`{ name: a, url: "https://x/", names: [""] }`), "empty pattern"},
		{"forever on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"auth with both forms", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, token_env: T } }`), "auth needs"},
		{"auth with two passwords", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, password_file: /f } }`), "auth needs"},
		{"auth without a secret", raw(`{ name: a, url: "https://x/", auth: { username: u } }`), "auth needs"},
		{"auth env not set", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: NOPE } }`), "environment variable NOPE is not set"},
		{"auth env empty", raw(`{ name: a, url: "https://x/", auth: { token_env: EMPTY } }`), "is empty"},
		{"auth file unreadable", raw(`{ name: a, url: "https://x/", auth: { token_file: /no/such/file } }`), "/no/such/file"},
		{"tls half set", "data: /d\ntls: { cert: /c.pem }\n", "cert and key must be set together"},
		{"bad size", "data: /d\ncleanup: { max_size: 12XB }\n", "invalid size"},
		{"bad min_free", "data: /d\ncleanup: { min_free: 100% }\n", "invalid percentage"},
		{"bad clock", "data: /d\ncleanup: { at: \"25:00\" }\n", "invalid time"},
		{"negative unused_days", "data: /d\ncleanup: { unused_days: -1 }\n", "cleanup.unused_days"},
		{"negative repo unused_days", "data: /d\nrepos: { pypi: { unused_days: -1 } }\n", "repos.pypi.unused_days"},
		{"bad duration", raw(`{ name: a, url: "https://x/", not_found_ttl: soon }`), "invalid duration"},
		{"bad ttl", raw(`{ name: a, url: "https://x/", ttl: soon }`), "invalid ttl"},
		{"bad drain", "data: /d\nshutdown_drain: -5s\n", "invalid duration"},
		{"bad log level", "data: /d\nlog: { level: loud }\n", "log.level"},
		{"bad log format", "data: /d\nlog: { format: xml }\n", "log.format"},
		{"bad log requests", "data: /d\nlog: { requests: some }\n", "log.requests"},
		{"bad proxy", "data: /d\negress: { proxy: \"not a url\" }\n", "egress.proxy"},
		{"missing ca_file", "data: /d\negress: { ca_file: /no/such/ca.pem }\n", "egress.ca_file"},
		{"credentials in the proxy URL", "data: /d\negress: { proxy: \"http://svc:hunter2@proxy.corp:3128\" }\n", "put them in egress.proxy_auth"},
		{"proxy_auth without a proxy", "data: /d\negress: { proxy_auth: { username: svc, password_env: EMPTY } }\n", "egress.proxy_auth: set without egress.proxy"},
		{"proxy_auth with a token", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { token_env: EMPTY } }\n", "egress.proxy_auth: needs username"},
		{"proxy_auth env not set", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: NOPE } }\n", "egress.proxy_auth: environment variable NOPE is not set"},
		{"empty listen", "data: /d\nlisten: \"\"\n", "listen"},
		{"listen without a port", "data: /d\nlisten: \"0.0.0.0\"\n", "listen"},
		{"listen with an empty port", "data: /d\nlisten: \"0.0.0.0:\"\n", "listen"},
		{"listen with a bad port", "data: /d\nlisten: \"0.0.0.0:http server\"\n", "listen"},
		{"listen with a port out of range", "data: /d\nlisten: \":70000\"\n", "listen"},
		{"bad admin_listen", "data: /d\nadmin_listen: \"127.0.0.1\"\n", "admin_listen"},
		{"top level is a list", "- a\n", "mapping"},
	}
	env := map[string]string{"EMPTY": ""}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, env)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "kissmirror.yaml") {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}

// The proxy URL can hold a password, so an error about it names the field
// and says what is wrong, never the value.
func TestProxyErrorNeverEchoesTheURL(t *testing.T) {
	_, err := loadString(t, "data: /d\negress: { proxy: \"ci:hunter2@egress.internal:3128\" }\n", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "egress.internal") {
		t.Fatalf("the error echoes the proxy URL: %v", err)
	}
	if !strings.Contains(err.Error(), "egress.proxy") {
		t.Errorf("the error does not name the field: %v", err)
	}
}

// ca_file must be a PEM bundle, not merely a file that exists: a wrong path
// to a text file would otherwise be found only when a fetch fails.
func TestCAFileMustHoldACertificate(t *testing.T) {
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(junk, []byte("-----BEGIN CERTIFICATE-----\nnot base64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+junk+" }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "egress.ca_file") {
		t.Fatalf("a file that is not PEM: %v", err)
	}
	good := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(good, testCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+good+" }\n", nil); err != nil {
		t.Fatalf("a real PEM bundle: %v", err)
	}
}

// testCertPEM makes a throw-away self-signed certificate in PEM form.
func testCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestListenAddresses(t *testing.T) {
	for _, addr := range []string{":8080", "127.0.0.1:8081", "[::1]:8080", ":0", ":http", "0.0.0.0:65535"} {
		if _, err := loadString(t, "data: /d\nlisten: \""+addr+"\"\n", nil); err != nil {
			t.Errorf("listen %q: %v", addr, err)
		}
	}
}

func TestDisabledRepoIsNotResolved(t *testing.T) {
	// A disabled repo may name a secret that is not available here.
	_, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    enabled: false
    upstreams: [ { name: a, url: "https://x/", auth: { token_env: NOT_SET } } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
}
```

Create `cmd/kissmirror/serve_npm_test.go`:

```go
package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// An npm repo with no upstream that has services starts, with one warning
// line and one event each (npm spec §5.2): its audit and search requests
// have nowhere to go and answer 404, which the operator should learn at
// start rather than from a developer's failed `npm audit`. A repo with such
// an upstream, in any position, and a repo of another format say nothing.
func TestWarnNPMWithoutServices(t *testing.T) {
	npm := func(name string, services ...bool) *config.Repo {
		r := &config.Repo{Name: name, Format: config.FormatNPM}
		for i, s := range services {
			r.Upstreams = append(r.Upstreams, &config.Upstream{Name: string(rune('a' + i)), Services: s})
		}
		return r
	}
	pypi := &config.Repo{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "pypi.org"}}}
	for _, tc := range []struct {
		name   string
		repos  []*config.Repo
		warned []string // the repos named, in order
	}{
		{"services on the only upstream", []*config.Repo{npm("npm", true)}, nil},
		{"services on the second upstream", []*config.Repo{npm("npm", false, true)}, nil},
		{"no upstream with services", []*config.Repo{npm("npm", false, false)}, []string{"npm"}},
		{"one repo of two", []*config.Repo{npm("js", false), npm("npm", true), pypi}, []string{"js"}},
		{"two repos", []*config.Repo{npm("js", false), npm("npm", false)}, []string{"js", "npm"}},
		{"no npm repo", []*config.Repo{pypi}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged syncBuffer
			events := metrics.NewEvents()
			warnNPMWithoutServices(&config.Config{Repos: tc.repos}, slog.New(slog.NewJSONHandler(&logged, nil)), events)
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			if len(tc.warned) == 0 {
				if logged.String() != "" || len(events.Recent()) != 0 {
					t.Fatalf("warned: log %q, events %+v", logged.String(), events.Recent())
				}
				return
			}
			if len(lines) != len(tc.warned) {
				t.Fatalf("%d log lines, want %d: %s", len(lines), len(tc.warned), logged.String())
			}
			got := events.Recent()
			if len(got) != len(tc.warned) {
				t.Fatalf("%d events, want %d: %+v", len(got), len(tc.warned), got)
			}
			for i, name := range tc.warned {
				sentence := "the npm repo " + name + " has no upstream with services: audit and search will answer 404"
				if !strings.Contains(lines[i], `"level":"WARN"`) || !strings.Contains(lines[i], sentence) ||
					!strings.Contains(lines[i], `"repo":"`+name+`"`) {
					t.Errorf("log line %d: %s", i, lines[i])
				}
				// Recent is newest first.
				ev := got[len(got)-1-i]
				if ev.Level != "warn" || ev.Repo != name || ev.Message != sentence {
					t.Errorf("event %d: %+v", i, ev)
				}
			}
		})
	}
}

// npmServicesSentence is the warning of npm spec §5.2 for the repo named npm,
// written out here so that a change to the sentence is a change to the spec
// that this test notices.
const npmServicesSentence = "the npm repo npm has no upstream with services: audit and search will answer 404"

// A served npm repo whose only upstream turns services off (npm spec §5.2):
// the explicit false overrides the preset's true, the start logs the warning
// once and /_status carries it once, the audit endpoint answers 404 without
// a request to the upstream, and the ping, which the mirror answers itself,
// still works.
func TestServeNPMWithoutServices(t *testing.T) {
	var asked atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  npm:
    format: npm
    upstreams:
      - preset: registry.npmjs.org
        url: %q
        services: false
`, data, up.URL+"/"))

	if n := strings.Count(in.log.String(), npmServicesSentence); n != 1 {
		t.Errorf("the log has %d services warnings, want 1:\n%s", n, in.log.String())
	}
	if _, status := in.get("/_status"); strings.Count(status, npmServicesSentence) != 1 {
		t.Errorf("/_status does not carry the services warning once:\n%s", status)
	}
	resp, err := harnessClient.Post("http://"+in.addr+"/npm/-/npm/v1/security/advisories/bulk",
		"application/json", strings.NewReader(`{"lodash":["4.17.20"]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// The body tells this 404 from a path the format does not route.
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), "has services") {
		t.Errorf("the audit without a services upstream: %d %q, want 404", resp.StatusCode, b)
	}
	if resp, body := in.get("/npm/-/ping"); resp.StatusCode != http.StatusOK || body != "{}" {
		t.Errorf("the ping: %d %q", resp.StatusCode, body)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}

// The default configuration's built-in npm repo is on the npmjs preset,
// which has services (npm spec §5.1), so the start says nothing about them.
// Nothing here reaches the public registry: the ping is the mirror's own.
func TestServeBuiltinNPMHasServices(t *testing.T) {
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
`, data))
	if resp, body := in.get("/npm/-/ping"); resp.StatusCode != http.StatusOK || body != "{}" {
		t.Errorf("the ping: %d %q", resp.StatusCode, body)
	}
	if _, status := in.get("/_status"); strings.Contains(status, "has no upstream with services") {
		t.Errorf("/_status carries a services warning:\n%s", status)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	if log := in.log.String(); strings.Contains(log, "has no upstream with services") {
		t.Errorf("the log carries a services warning:\n%s", log)
	}
}
```

Replace `cmd/kissmirror/config_cmd_test.go`:

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigCheck(t *testing.T) {
	code, out, _ := runCLI("config", "check", writeConfig(t, "data: /d\n"))
	if code != 0 || out != "ok: 9 repos enabled: docker, ecr-public, gcr, ghcr, k8s, mcr, npm, pypi, quay\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", "--data", "/d")
	if code != 0 || !strings.HasPrefix(out, "ok: ") {
		t.Fatalf("defaults only: code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nbuiltin_repos: false\n"))
	if code != 0 || out != "ok: no repo enabled\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	// Two or more repos: the count and the names, in order.
	// One repo: the singular. builtin_repos: false leaves the one named here.
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nbuiltin_repos: false\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n"))
	if code != 0 || out != "ok: 1 repo enabled: tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, `
data: /d
builtin_repos: false
repos:
  tools: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  alpha: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
`))
	if code != 0 || out != "ok: 2 repos enabled: alpha, tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestConfigCheckReportsErrors(t *testing.T) {
	path := writeConfig(t, "data: /d\nlisen: x\n")
	code, _, errs := runCLI("config", "check", path)
	if code != 1 || !strings.Contains(errs, path) || !strings.Contains(errs, "lisen") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

// services is an npm key: `config check` refuses it on a pypi upstream, and
// the message names the file, the upstream and the key (npm spec §5.2, §10
// criterion 8).
func TestConfigCheckRefusesServicesOutsideNPM(t *testing.T) {
	path := writeConfig(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: true } ] } }\n")
	code, out, errs := runCLI("config", "check", path)
	if code != 1 || out != "" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !strings.Contains(errs, path) || !strings.Contains(errs, "repos.pypi.upstreams[0]: services only applies to npm repos") {
		t.Fatalf("stderr %q", errs)
	}
}

func TestConfigShow(t *testing.T) {
	t.Setenv("NEXUS_PASSWORD", "s3cret")
	path := writeConfig(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { name: internal, url: "https://nexus.corp/simple/", auth: { username: ci, password_env: NEXUS_PASSWORD } }
      - { preset: pypi.org }
`)
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "https://pypi.org/simple/") {
		t.Fatalf("out:\n%s", out)
	}
	// The built-in npm repo is listed in full, services included, so that
	// the output stands on its own (npm spec §5.1).
	if !strings.Contains(out, "  npm:\n    format: npm\n") || !strings.Contains(out, "url: https://registry.npmjs.org/") ||
		!strings.Contains(out, "services: true") {
		t.Fatalf("out:\n%s", out)
	}
}

// The admin UI's password is a secret like an upstream's: `config show`
// names where it comes from and never prints it (step-3 spec §4).
func TestConfigShowNeverPrintsTheAdminPassword(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte("s3cret-admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "data: /d\nadmin_ui: { password_file: "+pw+" }\n")
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret-admin") || !strings.Contains(out, "password_file: "+pw) {
		t.Fatalf("out:\n%s", out)
	}
}

func TestConfigUsage(t *testing.T) {
	for _, args := range [][]string{{"config"}, {"config", "frob"}, {"config", "show", "a", "b"}, {"config", "show", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
```

Replace `cmd/kissmirror/client_config_cmd_test.go`:

```go
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// rawConfigFile writes a configuration with one raw repo and returns its path.
func rawConfigFile(t *testing.T, listen string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: %q
data: %q
repos:
  tools:
    format: raw
    upstreams: [{name: up, url: "https://up.example/dist/"}]
`, listen, t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClientConfigListsEnvironments(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, errs := runCLI("client-config", "tools", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"Guides for tools (raw)", "curl", "wget", "dockerfile", "--env"} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

func TestClientConfigPrintsAGuide(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, errs := runCLI("client-config", "tools", "--env", "curl", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"curl\n====",
		"http://127.0.0.1:8080/tools/",
		"[curl]",
		"Pitfalls",
		"Check that traffic goes through KissMirror",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the guide does not contain %q:\n%s", want, out)
		}
	}
}

// --host is what a user behind a reverse proxy passes.
func TestClientConfigHost(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, _ := runCLI("client-config", "tools", "--env", "curl", "--host", "https://mirror.corp/", "--config", cfg)
	if code != 0 || !strings.Contains(out, "https://mirror.corp/tools/") {
		t.Fatalf("code %d, out %q", code, out)
	}
	// A host with no scheme is plain HTTP, like the listener.
	code, out, _ = runCLI("client-config", "tools", "--env", "curl", "--host", "mirror.corp:9000", "--config", cfg)
	if code != 0 || !strings.Contains(out, "http://mirror.corp:9000/tools/") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestClientConfigErrors(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	if code, _, errs := runCLI("client-config", "nope", "--config", cfg); code != 1 || !strings.Contains(errs, "no repo") {
		t.Errorf("unknown repo: code %d, stderr %q", code, errs)
	}
	if code, _, errs := runCLI("client-config", "tools", "--env", "nope", "--config", cfg); code != 1 || !strings.Contains(errs, "curl") {
		t.Errorf("unknown env: code %d, stderr %q", code, errs)
	}
	for _, args := range [][]string{{"client-config"}, {"client-config", "a", "b"}, {"client-config", "--nope", "x"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// A listen address that binds every interface is not a URL a user can paste.
func TestHostURL(t *testing.T) {
	for _, tc := range []struct{ listen, want string }{
		{":8080", "http://localhost:8080"},
		{"0.0.0.0:8080", "http://localhost:8080"},
		{"[::]:8080", "http://localhost:8080"},
		{"127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"mirror.corp:8080", "http://mirror.corp:8080"},
	} {
		if got := hostURL("", &config.Config{Listen: tc.listen}); got != tc.want {
			t.Errorf("listen %q: %q, want %q", tc.listen, got, tc.want)
		}
	}
	tls := &config.Config{Listen: ":443", TLS: config.TLS{Cert: "c", Key: "k"}}
	if got := hostURL("", tls); got != "https://localhost:443" {
		t.Errorf("with tls: %q", got)
	}
	if got := hostURL("mirror.corp", tls); got != "https://mirror.corp" {
		t.Errorf("--host with tls: %q", got)
	}
}

// The deployment the spec promises: no configuration file at all. The command
// never opens the store, so it must not demand a `data` directory it has no
// flag for (spec §11.2); the built-in pypi repo is what it prints, with the
// default listener turned into a URL a user can paste.
func TestClientConfigWithoutAConfigurationFile(t *testing.T) {
	code, out, errs := runCLI("client-config", "pypi", "--env", "pip")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"pip\n===", "http://localhost:8080/pypi/simple/", "index-url"} {
		if !strings.Contains(out, want) {
			t.Errorf("the pip guide does not contain %q:\n%s", want, out)
		}
	}
	code, out, errs = runCLI("client-config", "pypi")
	if code != 0 {
		t.Fatalf("listing: code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"Guides for pypi (pypi)", "pip", "uv", "poetry", "docker", "gitlab-ci", "github-actions", "jenkins",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

// The built-in npm repo needs no configuration file either (npm spec §5.1):
// its listing names the six environments of npm spec §9.1, and the npm guide
// points the registry at the repo's prefix on the default listener.
func TestClientConfigNPM(t *testing.T) {
	code, out, errs := runCLI("client-config", "npm", "--env", "npm")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"npm\n===", "registry=http://localhost:8080/npm/", "[npmrc]", "Pitfalls"} {
		if !strings.Contains(out, want) {
			t.Errorf("the npm guide does not contain %q:\n%s", want, out)
		}
	}
	code, out, errs = runCLI("client-config", "npm")
	if code != 0 {
		t.Fatalf("listing: code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"Guides for npm (npm)", "\n  npm ", "\n  yarn ", "\n  yarn-berry ", "\n  pnpm ", "\n  bun ", "\n  docker ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

// The oci guides are written for the configuration's default repo, which
// takes the bare form of a reference (OCI spec §4.1): with the built-in
// repos, docker is the default and ghcr is named.
func TestClientConfigKnowsTheDefaultRepo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf("listen: \"127.0.0.1:8080\"\ndata: %q\n", t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{
		"docker": "docker pull 127.0.0.1:8080/$IMAGE",
		"ghcr":   "docker pull 127.0.0.1:8080/ghcr/$IMAGE",
	} {
		code, out, errs := runCLI("client-config", repo, "--env", "dockerd", "--config", path)
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("%s: code %d, stderr %q, the guide lacks %q:\n%s", repo, code, errs, want, out)
		}
	}
}
```

Replace `cmd/kissmirror/serve_cmd_test.go`:

```go
package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// syncBuffer collects the log while the server writes it from its own
// goroutines.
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

// instance is a `serve` running in this process, with the signals and the
// bound address in the test's hands.
type instance struct {
	t          *testing.T
	addr       string
	adminAddr  string
	data       string
	configPath string
	signal     chan os.Signal
	code       chan int
	out        *syncBuffer
	log        *syncBuffer

	stopped bool
	exit    int
}

// startServe writes a configuration with a raw repo pointing at up, and runs
// `serve` until the test signals it.
func startServe(t *testing.T, data, upURL string, extra ...string) *instance {
	t.Helper()
	return startServeWith(t, data, upURL, "", extra...)
}

// startServeWith is startServe with extra lines added to the configuration,
// so that a test can turn the dashboard off or move the admin listener.
func startServeWith(t *testing.T, data, upURL, extraYAML string, extra ...string) *instance {
	t.Helper()
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
%s
repos:
  tools:
    format: raw
    upstreams:
      - name: up
        url: %q
`, data, extraYAML, upURL+"/")
	return startServeConfig(t, data, body, extra...)
}

// startServeConfig runs `serve` on a configuration the test writes in full,
// for a test whose repos are not the raw one startServeWith declares.
func startServeConfig(t *testing.T, data, body string, extra ...string) *instance {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	in := &instance{
		t: t, data: data, configPath: cfg, signal: make(chan os.Signal, 2), code: make(chan int, 1),
		out: &syncBuffer{}, log: &syncBuffer{},
	}
	args := append([]string{"--config", cfg, "--allow-case-insensitive-fs"}, extra...)
	type addrs struct{ public, admin string }
	ready := make(chan addrs, 1)
	go func() {
		in.code <- serveWith(args, in.out, in.log, serveHooks{
			signals: in.signal,
			ready:   func(a, admin string) { ready <- addrs{a, admin} },
		})
	}()
	select {
	case got := <-ready:
		in.addr, in.adminAddr = got.public, got.admin
	case code := <-in.code:
		t.Fatalf("serve exited with %d before listening: %s", code, in.log.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })
	return in
}

// harnessClient bounds every request the harness makes. An instance that
// stalls must fail this package's tests with a log, not hang them until the
// whole `go test` run is killed and nothing at all is known.
var harnessClient = &http.Client{Timeout: 10 * time.Second}

func (in *instance) get(path string) (*http.Response, string) {
	in.t.Helper()
	resp, err := harnessClient.Get("http://" + in.addr + path)
	if err != nil {
		in.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// stop sends one signal and waits for the exit code; a second call returns
// the code it already has, so that a test and the cleanup can both call it.
func (in *instance) stop() int {
	in.t.Helper()
	if in.stopped {
		return in.exit
	}
	in.stopped = true
	in.signal <- syscall.SIGTERM
	select {
	case in.exit = <-in.code:
	case <-time.After(20 * time.Second):
		in.t.Errorf("serve did not stop: %s", in.log.String())
		in.exit = -1
	}
	return in.exit
}

func upstreamServing(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(up.Close)
	return up
}

func TestServe(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/dist/tool.tar.gz": "the bytes"})
	in := startServe(t, t.TempDir(), up.URL)

	if resp, body := in.get("/_health"); resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("health: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/tools/dist/tool.tar.gz"); resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("raw: status %d, body %q", resp.StatusCode, body)
	}
	// The dashboard is on by default and replaces the one-line page (§11.3).
	if resp, body := in.get("/"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, `<meta http-equiv="refresh" content="30">`) || !strings.Contains(body, "tools") {
		t.Fatalf("root: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_status"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"v":1`) {
		t.Fatalf("status: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_guides/tools/curl"); resp.StatusCode != http.StatusOK || !strings.Contains(body, in.addr) {
		t.Fatalf("guides: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_metrics"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "kissmirror_build_info") {
		t.Fatalf("metrics: status %d, body %q", resp.StatusCode, body)
	}
	// The index is written while the server runs, and describes what was
	// downloaded.
	eventually(t, "the object to be indexed", func() bool {
		ix, err := index.Open(filepath.Join(in.data, index.FileName))
		if err != nil {
			return false
		}
		defer ix.Close()
		_, ok, _ := ix.Get("tools", "up", "dist/tool.tar.gz")
		return ok
	})

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d, log: %s", code, in.log.String())
	}
	log := in.log.String()
	for _, want := range []string{`"msg":"listening"`, in.addr, `"msg":"shutting down"`, `"msg":"stopped"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %q:\n%s", want, log)
		}
	}
	// One line per client request (§11.5).
	if !strings.Contains(log, `"path":"/tools/dist/tool.tar.gz"`) || !strings.Contains(log, `"result":"miss"`) {
		t.Errorf("the request log is missing:\n%s", log)
	}
	// Nothing was in flight, so the grace was never reached and the log says
	// nothing about cut requests.
	if strings.Contains(log, "cut after the grace") {
		t.Errorf("a clean shutdown warned about the grace:\n%s", log)
	}
}

// Ruling 1: serving never needs the index, so an index that cannot be opened
// must not keep the server from starting.
func TestServeStartsWithoutAnIndex(t *testing.T) {
	data := t.TempDir()
	// Format the data directory, then put a directory where the index file
	// goes: SQLite cannot open it, and no chmod is involved, so the test
	// behaves the same as root and as a plain user.
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Mkdir(filepath.Join(data, index.FileName), 0o755); err != nil {
		t.Fatal(err)
	}

	up := upstreamServing(t, map[string]string{"/a.txt": "served anyway"})
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/_health"); resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("health: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "served anyway" {
		t.Fatalf("raw: status %d, body %q", resp.StatusCode, body)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if log := in.log.String(); !strings.Contains(log, "the index could not be opened") {
		t.Errorf("the failure was not reported:\n%s", log)
	}
}

// A second signal skips the drain.
func TestServeSecondSignalSkipsTheDrain(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
data: %q
shutdown_drain: 10m
repos:
  tools:
    format: raw
    upstreams: [{name: up, url: %q}]
`, data, up.URL+"/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 2)
	code := make(chan int, 1)
	logs := &syncBuffer{}
	ready := make(chan string, 1)
	go func() {
		code <- serveWith([]string{"--config", cfg, "--allow-case-insensitive-fs"}, io.Discard, logs,
			serveHooks{signals: signals, ready: func(a, _ string) { ready <- a }})
	}()
	addr := <-ready

	signals <- syscall.SIGTERM
	// The drain is ten minutes: the server answers 503 and keeps serving.
	eventually(t, "the drain to begin", func() bool {
		resp, err := harnessClient.Get("http://" + addr + "/_health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})
	signals <- syscall.SIGINT
	select {
	case c := <-code:
		if c != 0 {
			t.Fatalf("exit code %d: %s", c, logs.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the second signal did not skip the drain: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "the drain is skipped") {
		t.Errorf("the skip was not reported:\n%s", logs.String())
	}
}

func TestServeUsage(t *testing.T) {
	for _, args := range [][]string{{"serve", "extra"}, {"serve", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	code, _, errs := runCLI("serve", "--config", filepath.Join(t.TempDir(), "absent.yaml"))
	if code != 1 || !strings.Contains(errs, "absent.yaml") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestNewLogger(t *testing.T) {
	for _, tc := range []struct {
		level, format string
		ok            bool
	}{
		{"info", "json", true}, {"debug", "text", true}, {"warn", "", true},
		{"nope", "json", false}, {"info", "xml", false},
	} {
		_, err := newLogger(config.Log{Level: tc.level, Format: tc.format}, io.Discard)
		if (err == nil) != tc.ok {
			t.Errorf("level %q format %q: %v", tc.level, tc.format, err)
		}
	}
}

// eventually waits for something another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Cutting what is still in flight when the grace runs out is the designed end
// of a shutdown (spec §11.1), so `serve` warns and exits 0: reported as a
// failure it would make systemd mark every busy restart `failed`.
func TestServeGraceTimeoutIsAWarningNotAFailure(t *testing.T) {
	// The grace is shortened before the server is started, and restored after
	// it has exited, so that only this goroutine ever touches the variable.
	saved := shutdownGrace
	t.Cleanup(func() { shutdownGrace = saved })
	shutdownGrace = 200 * time.Millisecond

	// An upstream that holds the answer back, so that one request is still in
	// flight when the listener closes. It is released by the cleanup — which
	// runs after `serve` has exited — and, as a safety valve should a shutdown
	// ever wait on the fetch, by a bound far above the grace: nothing here
	// waits on a sleep for its verdict.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
		io.WriteString(w, "too late")
	}))
	// Registered in this order so that the cleanups run the other way round:
	// `serve` is stopped, then the handler is released, and only then does
	// httptest wait for it in Close.
	t.Cleanup(up.Close)
	t.Cleanup(func() { close(release) })

	in := startServe(t, t.TempDir(), up.URL)
	go func() {
		resp, err := harnessClient.Get("http://" + in.addr + "/tools/slow.bin")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the upstream was never asked for the file")
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d, want 0; log: %s", code, in.log.String())
	}
	log := in.log.String()
	if !strings.Contains(log, "requests still in flight were cut after the grace") {
		t.Errorf("the grace timeout was not reported as a warning:\n%s", log)
	}
	if strings.Contains(log, `"level":"ERROR"`) {
		t.Errorf("a designed shutdown logged an error:\n%s", log)
	}
}

// `dashboard: false` replaces the page with the one-line text page. /_status
// is not a page: it is what `admin status` and any monitoring read, so it
// stays (spec §11.1, §11.3).
func TestServeWithoutTheDashboard(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServeWith(t, t.TempDir(), up.URL, "dashboard: false")
	resp, body := in.get("/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") || strings.Count(body, "\n") != 1 {
		t.Fatalf("root: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_status"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"v":1`) {
		t.Fatalf("status: status %d, body %q", resp.StatusCode, body)
	}
}

// The admin API answers on its own listener and nowhere else (spec §11.1).
func TestServeAdminListenerIsSeparate(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	if in.adminAddr == "" || in.adminAddr == in.addr {
		t.Fatalf("admin %q, public %q", in.adminAddr, in.addr)
	}
	resp, err := harnessClient.Get("http://" + in.adminAddr + "/status")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"v":1`) {
		t.Fatalf("admin status: %d, %s", resp.StatusCode, b)
	}
	if resp, _ := in.get("/status"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the admin API answers on the public listener: %d", resp.StatusCode)
	}
}

// Requests that name no repo are logged too, which they were not before
// (spec §11.5).
func TestServeLogsNonRepoRequests(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	in.get("/_status")
	in.get("/nope/x")
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	log := in.log.String()
	for _, want := range []string{`"path":"/_status"`, `"path":"/nope/x"`, `"status":404`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %s:\n%s", want, log)
		}
	}
}

// A restart over a healthy index shows the store's figures at once: the index
// is opened before the workers start, so their first aggregates pass (which
// runs before the first tick) reads it instead of finding it absent for a
// whole period.
func TestServeRestartShowsTheStoreFiguresAtOnce(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/dist/tool.tar.gz": "the bytes"})
	data := t.TempDir()
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/tools/dist/tool.tar.gz"); resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("raw: status %d, body %q", resp.StatusCode, body)
	}
	eventually(t, "the object to be indexed", func() bool {
		ix, err := index.Open(filepath.Join(data, index.FileName))
		if err != nil {
			return false
		}
		defer ix.Close()
		n, err := ix.TotalSize()
		return err == nil && n > 0
	})
	if code := in.stop(); code != 0 {
		t.Fatalf("first stop: exit %d", code)
	}

	in = startServe(t, data, up.URL)
	// The first pass runs in the workers' goroutine, so the figures are there
	// within moments of the port binding — the poll's ten seconds are far
	// under the thirty of the first tick, which is what this pins.
	var last string
	eventually(t, "the store's figures after a restart", func() bool {
		resp, body := in.get("/_status")
		last = body
		return resp.StatusCode == http.StatusOK && strings.Contains(body, `"index_ready":true`) && strings.Contains(body, `"store":{"bytes":9,`)
	})
	if strings.Contains(last, `"disk_free_bytes":0,`) {
		t.Fatalf("the disk figures must be in with the store's:\n%s", last)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `npm_test.go` fails on every case (the loader refuses `format: npm`, no built-in `npm` repo, `services` unknown), the count tests expect nine repos, and `serve_npm_test.go` does not build (`warnNPMWithoutServices` undefined).

- [ ] **Step 3: Write the implementation**

Replace `internal/config/raw.go`:

```go
package config

// The raw types are what the YAML decodes into. Pointers mean "not set", so
// that presets and defaults can fill the gaps in resolve.go.

type rawConfig struct {
	Listen        string   `yaml:"listen"`
	AdminListen   string   `yaml:"admin_listen"`
	Data          string   `yaml:"data"`
	TLS           TLS      `yaml:"tls"`
	Dashboard     bool     `yaml:"dashboard"`
	ShutdownDrain Duration `yaml:"shutdown_drain"`
	BuiltinRepos  bool     `yaml:"builtin_repos"`
	// TrustedProxies replaces whole, like every list: an operator who names
	// one proxy is not adding to a default set, because there is none.
	TrustedProxies []string             `yaml:"trusted_proxies"`
	Log            Log                  `yaml:"log"`
	Egress         rawEgress            `yaml:"egress"`
	Cleanup        Cleanup              `yaml:"cleanup"`
	Presets        map[string]rawPreset `yaml:"presets"`
	Repos          map[string]*rawRepo  `yaml:"repos"`
	OCI            rawOCI               `yaml:"oci"`
	AdminUI        rawAdminUI           `yaml:"admin_ui"`

	// userDefaultRepo says whether the user's own file sets
	// oci.default_repo. The built-in value names the built-in docker repo,
	// and an instance whose oci repos are all off must not fail on a default
	// it never wrote (OCI spec §5.2); a value the user wrote is always
	// checked. load sets it, from the user's text before the merge.
	userDefaultRepo bool
}

// rawAdminUI is the `admin_ui` block of the step-3 spec §4. Only the names
// of the secret's sources are decoded here; the secret itself is read in
// resolveAdminUI.
type rawAdminUI struct {
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	SessionHours int    `yaml:"session_hours"`
}

type rawOCI struct {
	DefaultRepo string `yaml:"default_repo"`
}

type rawEgress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *rawAuth `yaml:"proxy_auth"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type rawPreset struct {
	Format        string    `yaml:"format"`
	URL           string    `yaml:"url"`
	FileHosts     []string  `yaml:"file_hosts"`
	TTL           *TTL      `yaml:"ttl"`
	NotFoundTTL   *Duration `yaml:"not_found_ttl"`
	MaxDownloads  *int      `yaml:"max_downloads"`
	LibraryPrefix *bool     `yaml:"library_prefix"`
	BlobHosts     []string  `yaml:"blob_hosts"`
	Services      *bool     `yaml:"services"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
	Aliases    []string      `yaml:"aliases"`
	Listen     string        `yaml:"listen"`
	Upstreams  []rawUpstream `yaml:"upstreams"`
}

type rawUpstream struct {
	Preset       string    `yaml:"preset"`
	Name         string    `yaml:"name"`
	URL          string    `yaml:"url"`
	Auth         *rawAuth  `yaml:"auth"`
	Names        []string  `yaml:"names"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	FileHosts    []string  `yaml:"file_hosts"`
	MaxDownloads *int      `yaml:"max_downloads"`
	// LibraryPrefix is a pointer so that an explicit false overrides a
	// preset's true, and BlobHosts a list whose explicit [] narrows a
	// preset's, as file_hosts does.
	LibraryPrefix *bool    `yaml:"library_prefix"`
	BlobHosts     []string `yaml:"blob_hosts"`
	// Services (npm) is a pointer for the same reason as LibraryPrefix: an
	// upstream on the registry.npmjs.org preset can keep its lockfiles'
	// package lists to itself with an explicit false (npm spec §5.2).
	Services *bool `yaml:"services"`
}

type rawAuth struct {
	Username     string `yaml:"username"`
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	TokenEnv     string `yaml:"token_env"`
	TokenFile    string `yaml:"token_file"`
}
```

Replace `internal/config/resolve.go`:

```go
package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	defaultNotFoundTTL  = Duration(10 * time.Minute)
	defaultMaxDownloads = 32
)

// defaultTTL is the freshness of pages (pypi), files (raw), tags (oci) or
// documents (npm) when neither the upstream entry nor its preset sets one
// (spec §5.3, OCI spec §5.2, npm spec §5.2). An oci tag gets the same 30
// seconds as a pypi page, for the same reason: a CI job pulls what the
// previous job has just pushed. An npm document gets the public registry's
// 10 minutes on every upstream: a private registry's documents are no
// fresher a thing to ask for, and the not-found default is the same 10
// minutes for every format (defaultNotFoundTTL).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
	FormatOCI:  {D: 30 * time.Second},
	FormatNPM:  {D: 10 * time.Minute},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain, BuiltinRepos: raw.BuiltinRepos,
		Log: raw.Log, Cleanup: raw.Cleanup,
		Egress: Egress{Proxy: raw.Egress.Proxy, NoProxy: raw.Egress.NoProxy, CAFile: raw.Egress.CAFile},
	}
	switch {
	case cfg.Data == "" && !opts.DataOptional:
		return nil, errors.New("data: required (set `data` in the configuration file, or pass --data)")
	case (cfg.TLS.Cert == "") != (cfg.TLS.Key == ""):
		return nil, errors.New("tls: cert and key must be set together")
	case !slices.Contains([]string{"debug", "info", "warn", "error"}, cfg.Log.Level):
		return nil, fmt.Errorf("log.level: %q is not one of debug, info, warn, error", cfg.Log.Level)
	case !slices.Contains([]string{"json", "text"}, cfg.Log.Format):
		return nil, fmt.Errorf("log.format: %q is not one of json, text", cfg.Log.Format)
	case !slices.Contains([]string{LogRequestsAll, LogRequestsErrors, LogRequestsNone}, cfg.Log.Requests):
		return nil, fmt.Errorf("log.requests: %q is not one of all, errors, none", cfg.Log.Requests)
	case cfg.Cleanup.UnusedDays < 0:
		return nil, errors.New("cleanup.unused_days: must not be negative")
	}
	for _, l := range []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}} {
		if err := checkListen(l.field, l.addr); err != nil {
			return nil, err
		}
	}
	// Parsed at load, not per request: a malformed network must stop the
	// process, not silently widen or narrow what the log believes.
	if err := cfg.SetTrustedProxies(raw.TrustedProxies); err != nil {
		return nil, err
	}
	// With DataOptional and nothing naming a directory there is no path to
	// make absolute; Data stays empty and no caller of such a Config opens a
	// store.
	if cfg.Data != "" {
		abs, err := filepath.Abs(cfg.Data)
		if err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		cfg.Data = abs
	}
	if err := checkEgress(cfg.Egress); err != nil {
		return nil, err
	}
	var err error
	if cfg.Egress.ProxyAuth, err = resolveProxyAuth(cfg.Egress.Proxy, raw.Egress.ProxyAuth, getenv); err != nil {
		return nil, err
	}
	if cfg.AdminUI, err = resolveAdminUI(raw.AdminUI, getenv); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w", name, err)
		}
		if rr == nil {
			return nil, fmt.Errorf("repos.%s: empty definition", name)
		}
		if rr.Enabled != nil && !*rr.Enabled {
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		cfg.Repos = append(cfg.Repos, repo)
	}
	if err := checkAliases(cfg.Repos, names); err != nil {
		return nil, err
	}
	if err := checkRepoListeners(cfg); err != nil {
		return nil, err
	}
	if cfg.OCI.DefaultRepo, err = resolveDefaultRepo(cfg.Repos, raw.OCI.DefaultRepo, raw.userDefaultRepo); err != nil {
		return nil, err
	}
	return cfg, nil
}

// serviceRE matches a port given as a service name, as /etc/services spells
// it.
var serviceRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// checkListen accepts a "host:port" listen address. An empty host means
// every interface; the port is a number or a service name.
func checkListen(field, addr string) error {
	bad := fmt.Errorf("%s: %q is not a listen address (want host:port, such as \":8080\" or \"127.0.0.1:8081\")", field, addr)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err == nil {
		if n < 0 || n > 65535 {
			return bad
		}
		return nil
	}
	if !serviceRE.MatchString(port) {
		return bad
	}
	return nil
}

func checkEgress(e Egress) error {
	// The proxy URL can hold a password, so the error names the field and
	// says what is wrong; it never echoes the value.
	if e.Proxy != "" {
		u, err := url.Parse(e.Proxy)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("egress.proxy: must be an absolute URL with a scheme and a host, such as http://proxy.corp:3128")
		}
		if u.User != nil {
			return errors.New("egress.proxy: must not contain credentials; put them in egress.proxy_auth")
		}
	}
	// A bundle that holds no certificate would be found only when a fetch
	// fails, so it is read and parsed here.
	if e.CAFile != "" {
		b, err := os.ReadFile(e.CAFile)
		if err != nil {
			return fmt.Errorf("egress.ca_file: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(b) {
			return fmt.Errorf("egress.ca_file: %s holds no PEM certificate", e.CAFile)
		}
	}
	return nil
}

// resolveProxyAuth reads the proxy's credentials. A proxy takes a user name
// and a password; a bearer token makes no sense there.
func resolveProxyAuth(proxy string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	if proxy == "" {
		return nil, errors.New("egress.proxy_auth: set without egress.proxy")
	}
	if ra.TokenEnv != "" || ra.TokenFile != "" {
		return nil, errors.New("egress.proxy_auth: needs username with one of password_env or password_file")
	}
	return resolveAuth("egress.proxy_auth", ra, getenv)
}

func resolveRepo(name string, rr *rawRepo, unusedDays int, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Repo, error) {
	where := "repos." + name
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, rr.Format)
	}
	if len(rr.Upstreams) == 0 {
		return nil, fmt.Errorf("%s: at least one upstream is required", where)
	}
	if err := checkGlobs(where+".deny", rr.Deny); err != nil {
		return nil, err
	}
	// The repo's own unused_days wins over cleanup.unused_days; 0 keeps
	// its objects forever.
	if rr.UnusedDays != nil {
		if *rr.UnusedDays < 0 {
			return nil, fmt.Errorf("%s.unused_days: must not be negative", where)
		}
		unusedDays = *rr.UnusedDays
	}
	// A repo's own listener exists for Docker clients, which need /v2/ at the
	// root of a host (OCI spec §4.4); no other format has a use for one.
	if rr.Listen != "" {
		if rr.Format != FormatOCI {
			return nil, fmt.Errorf("%s.listen: only an oci repo can have a listener of its own", where)
		}
		if err := checkListen(where+".listen", rr.Listen); err != nil {
			return nil, err
		}
	}
	if err := checkRepoAliases(where+".aliases", rr.Format, rr.Aliases); err != nil {
		return nil, err
	}
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny, Aliases: rr.Aliases, Listen: rr.Listen}
	seen := map[string]bool{}
	for i := range rr.Upstreams {
		u, err := resolveUpstream(fmt.Sprintf("%s.upstreams[%d]", where, i), &rr.Upstreams[i], rr.Format, presets, getenv)
		if err != nil {
			return nil, err
		}
		if seen[u.Name] {
			return nil, fmt.Errorf("%s: duplicate upstream name %q", where, u.Name)
		}
		seen[u.Name] = true
		repo.Upstreams = append(repo.Upstreams, u)
	}
	return repo, nil
}

func resolveUpstream(where string, ru *rawUpstream, format string, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Upstream, error) {
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts, BlobHosts: ru.BlobHosts}
	ttl, notFound, maxDownloads, libraryPrefix, services := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads, ru.LibraryPrefix, ru.Services
	if ru.Preset != "" {
		p, ok := presets[ru.Preset]
		if !ok {
			return nil, fmt.Errorf("%s: unknown preset %q", where, ru.Preset)
		}
		if p.Format != format {
			return nil, fmt.Errorf("%s: preset %q is for format %q, the repo is %q", where, ru.Preset, p.Format, format)
		}
		if u.Name == "" {
			u.Name = ru.Preset
		}
		if u.URL == "" {
			u.URL = p.URL
		}
		if u.FileHosts == nil {
			u.FileHosts = p.FileHosts
		}
		if ttl == nil {
			ttl = p.TTL
		}
		if notFound == nil {
			notFound = p.NotFoundTTL
		}
		if maxDownloads == nil {
			maxDownloads = p.MaxDownloads
		}
		if libraryPrefix == nil {
			libraryPrefix = p.LibraryPrefix
		}
		if u.BlobHosts == nil {
			u.BlobHosts = p.BlobHosts
		}
		if services == nil {
			services = p.Services
		}
	}
	if u.Name == "" {
		return nil, fmt.Errorf("%s: name is required (or use a preset)", where)
	}
	if err := store.ValidateUpstream(u.Name); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	normalised, err := normaliseURL(u.URL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	u.URL = normalised

	u.TTL = defaultTTL[format]
	if ttl != nil {
		u.TTL = *ttl
	}
	if u.TTL.Forever && format != FormatRaw {
		return nil, fmt.Errorf("%s: ttl \"forever\" is only allowed for raw repos", where)
	}
	u.NotFoundTTL = defaultNotFoundTTL
	if notFound != nil {
		u.NotFoundTTL = *notFound
	}
	u.MaxDownloads = defaultMaxDownloads
	if maxDownloads != nil {
		u.MaxDownloads = *maxDownloads
	}
	if u.MaxDownloads < 1 {
		return nil, fmt.Errorf("%s: max_downloads must be at least 1", where)
	}
	// An npm document names its tarballs by absolute URL, like a pypi page,
	// and a private registry may serve them from another host (npm spec
	// §5.2); the egress fence needs the list for both.
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi and npm repos", where)
	}
	// Only true is refused elsewhere: Show writes library_prefix and
	// blob_hosts for oci upstreams alone, services for npm upstreams alone,
	// and a false or an empty list says nothing an upstream of another
	// format could misread (OCI spec §5.2, npm spec §5.2).
	u.LibraryPrefix = libraryPrefix != nil && *libraryPrefix
	if u.LibraryPrefix && format != FormatOCI {
		return nil, fmt.Errorf("%s: library_prefix only applies to oci repos", where)
	}
	if len(u.BlobHosts) > 0 && format != FormatOCI {
		return nil, fmt.Errorf("%s: blob_hosts only applies to oci repos", where)
	}
	u.Services = services != nil && *services
	if u.Services && format != FormatNPM {
		return nil, fmt.Errorf("%s: services only applies to npm repos", where)
	}
	if err := checkGlobs(where+".names", u.Names); err != nil {
		return nil, err
	}
	if u.Auth, err = resolveAuth(where+".auth", ru.Auth, getenv); err != nil {
		return nil, err
	}
	return u, nil
}

// normaliseURL checks an upstream URL and makes it end in "/".
func normaliseURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url %q must be an absolute http or https URL, without credentials, query or fragment", s)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String(), nil
}

func checkGlobs(where string, globs []string) error {
	for _, g := range globs {
		if g == "" {
			return fmt.Errorf("%s: empty pattern", where)
		}
	}
	return nil
}

// resolveAuth checks that exactly one form of credentials is given and reads
// the secret.
func resolveAuth(where string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	a := &Auth{
		Username: ra.Username, PasswordEnv: ra.PasswordEnv, PasswordFile: ra.PasswordFile,
		TokenEnv: ra.TokenEnv, TokenFile: ra.TokenFile,
	}
	passwords := count(a.PasswordEnv, a.PasswordFile)
	tokens := count(a.TokenEnv, a.TokenFile)
	var err error
	switch {
	case a.Username != "" && passwords == 1 && tokens == 0:
		a.password, err = readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	case a.Username == "" && passwords == 0 && tokens == 1:
		a.token, err = readSecret(a.TokenEnv, a.TokenFile, getenv)
	default:
		err = errors.New("auth needs either username with one of password_env or password_file, or one of token_env or token_file")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return a, nil
}

func count(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// readSecret reads a secret from an environment variable or from a file.
// The error never contains the secret.
func readSecret(env, file string, getenv func(string) (string, bool)) (string, error) {
	var secret string
	if env != "" {
		v, ok := getenv(env)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", env)
		}
		secret = v
	} else {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		secret = strings.TrimRight(string(b), "\r\n")
	}
	if secret == "" {
		return "", fmt.Errorf("the secret from %s%s is empty", env, file)
	}
	return secret, nil
}
```

Replace `internal/config/show.go`:

```go
package config

import (
	"errors"
	"io"

	"gopkg.in/yaml.v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string   `yaml:"listen"`
	AdminListen   string   `yaml:"admin_listen"`
	Data          string   `yaml:"data"`
	TLS           TLS      `yaml:"tls"`
	Dashboard     bool     `yaml:"dashboard"`
	ShutdownDrain Duration `yaml:"shutdown_drain"`
	BuiltinRepos  bool     `yaml:"builtin_repos"`
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string `yaml:"trusted_proxies"`
	Log            Log      `yaml:"log"`
	Egress         Egress   `yaml:"egress"`
	Cleanup        Cleanup  `yaml:"cleanup"`
	// OCI is written even when its default is empty, so that a reload of
	// Show's own output never falls back to the built-in docker repo.
	OCI OCI `yaml:"oci"`
	// AdminUI is written even when the UI is off, for the same reason: the
	// idle limit a reload gets must be this one, not a later default. Its
	// password is an unexported field, which YAML never sees; only the name
	// of the file or of the variable is written (step-3 spec §4).
	AdminUI AdminUI    `yaml:"admin_ui"`
	Repos   *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth and AdminUI keep them in unexported fields, and the
// proxy URL cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		switch r.Format {
		case FormatOCI:
			if err := showOCIUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		case FormatNPM:
			if err := showNPMUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, OCI: c.OCI, AdminUI: c.AdminUI, Repos: repos,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}

// showOCIUpstreams writes library_prefix and blob_hosts on every upstream of
// an oci repo, false and empty included. The Upstream fields omit them when
// empty, so that pypi and raw upstreams do not carry keys of another format;
// an oci upstream must carry them, because an explicit false or [] overrides
// its preset, and a reload of Show's output would otherwise give the preset's
// values back (OCI spec §5.2).
func showOCIUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an oci repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that every oci upstream shows the
		// two keys in the same order whether or not they were empty.
		mapDelete(node, "library_prefix")
		mapDelete(node, "blob_hosts")
		var prefix yaml.Node
		if err := prefix.Encode(up.LibraryPrefix); err != nil {
			return err
		}
		hosts := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if len(up.BlobHosts) == 0 {
			hosts.Style = yaml.FlowStyle // "[]", as file_hosts shows it
		}
		for _, h := range up.BlobHosts {
			hosts.Content = append(hosts.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: h})
		}
		node.Content = append(node.Content, scalarKey("library_prefix"), &prefix, scalarKey("blob_hosts"), hosts)
	}
	return nil
}

// showNPMUpstreams writes services on every upstream of an npm repo, false
// included, for the reason showOCIUpstreams gives: the Upstream field omits a
// false, so that no other format carries the key, and an explicit false on
// the registry.npmjs.org preset would come back true from a reload of Show's
// output (npm spec §5.2).
func showNPMUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an npm repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that the key is in the same place
		// on every npm upstream whether it was true or false.
		mapDelete(node, "services")
		var services yaml.Node
		if err := services.Encode(up.Services); err != nil {
			return err
		}
		node.Content = append(node.Content, scalarKey("services"), &services)
	}
	return nil
}

func scalarKey(k string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k} }
```

Replace `internal/config/defaults.yaml`:

```yaml
# KissMirror built-in defaults. The user's file is merged over this one:
# maps merge key by key, scalars replace, lists replace whole.
listen: ":8080"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 10s
builtin_repos: true
# Networks whose X-Forwarded-For and X-Forwarded-Host are believed. Empty
# trusts nobody: the listener is anonymous, so a header from an untrusted
# peer must never decide what the log or a guide says.
trusted_proxies: []
log: { level: info, format: json, requests: all }
cleanup: { max_size: 0, unused_days: 90, min_free: 5%, at: "03:00" }
# The admin web UI (step-3 spec §4) exists only once a password is set with
# password_file or password_env; session_hours is the idle limit of a
# signed-in session.
admin_ui: { session_hours: 12 }

# Upstream presets: what the project tests against. A preset carries the URL
# and everything learned in testing. Names are frozen once released.
presets:
  pypi.org:
    format: pypi
    url: https://pypi.org/simple/
    file_hosts: [files.pythonhosted.org]
    ttl: 10m
  # Container registries (OCI spec §5.1). A preset's name is the registry's
  # name in image references, which is what the guides print. blob_hosts
  # lists where blob downloads are known to redirect; it is informational,
  # because blob redirects follow any HTTPS host (OCI spec §7.2).
  docker.io:
    format: oci
    url: https://registry-1.docker.io/
    # Docker Hub's official images are library/<name>: dockerd sends that,
    # and a client that names nginx alone must reach the same object.
    library_prefix: true
    blob_hosts: [production.cloudflare.docker.com]
  ghcr.io:
    format: oci
    url: https://ghcr.io/
    blob_hosts: [pkg-containers.githubusercontent.com]
  quay.io:
    format: oci
    url: https://quay.io/
    blob_hosts: []
  gcr.io:
    format: oci
    url: https://gcr.io/
    blob_hosts: [storage.googleapis.com]
  mcr.microsoft.com:
    format: oci
    url: https://mcr.microsoft.com/
    blob_hosts: []
  registry.k8s.io:
    format: oci
    url: https://registry.k8s.io/
    blob_hosts: []
  public.ecr.aws:
    format: oci
    url: https://public.ecr.aws/
    blob_hosts: []
  # The public npm registry (npm spec §5.1). It serves its tarballs from its
  # own host, so it needs no file_hosts. services sends audit and search here
  # (§4.5): the package list of a lockfile goes to the public registry, which
  # is where npm itself would send it.
  registry.npmjs.org:
    format: npm
    url: https://registry.npmjs.org/
    services: true
    ttl: 10m

# Built-in repos, enabled by default. Names are frozen once released, because
# they appear in client URLs.
repos:
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
  docker:
    format: oci
    upstreams:
      - preset: docker.io
  ghcr:
    format: oci
    upstreams:
      - preset: ghcr.io
  quay:
    format: oci
    upstreams:
      - preset: quay.io
  gcr:
    format: oci
    upstreams:
      - preset: gcr.io
  mcr:
    format: oci
    upstreams:
      - preset: mcr.microsoft.com
  k8s:
    format: oci
    upstreams:
      - preset: registry.k8s.io
  ecr-public:
    format: oci
    upstreams:
      - preset: public.ecr.aws
  npm:
    format: npm
    upstreams:
      - preset: registry.npmjs.org

# The oci repo that owns bare /v2/<name>, which is what dockerd's
# registry-mirrors sends (OCI spec §4.1, rule 2).
oci:
  default_repo: docker
```

Replace `cmd/kissmirror/serve_cmd.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/adminui"
	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/server"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/workers"
)

// shutdownGrace is what requests in flight are given once the listener has
// closed (spec §11.1). The drain before it comes from the configuration. It
// is a variable so that a test can shorten it; nothing else writes it.
var shutdownGrace = 30 * time.Second

// adminLimiterWait replaces the admin UI's wait after five failed sign-ins
// (step-3 spec §6) when it is not zero. The integration test shortens it so
// that it does not wait ten seconds (§10); nothing else writes it, and no flag
// or environment variable reaches it, so a real run always has the ten
// seconds.
var adminLimiterWait time.Duration

func init() {
	register("serve", "serve the configured repositories", runServe)
}

// serveHooks are what a test replaces: the signals that stop the server, and
// a callback once it is listening, which is how a test finds the port when
// `listen` names port 0. A real run leaves both nil.
type serveHooks struct {
	signals <-chan os.Signal
	// ready is called with the public and the admin addresses, in that
	// order; the admin one is empty when there is no admin listener.
	ready func(addr, adminAddr string)
}

func runServe(args []string, stdout, stderr io.Writer) int {
	return serveWith(args, stdout, stderr, serveHooks{})
}

func serveWith(args []string, _ io.Writer, stderr io.Writer, hooks serveHooks) int {
	const usage = "Usage: kissmirror serve [--config file] [--data dir] [--allow-case-insensitive-fs]"
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "configuration file")
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: *path, Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	log, err := newLogger(cfg.Log, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if err := serve(cfg, log, *allow, hooks); err != nil {
		log.Error("kissmirror stopped", "err", err)
		return 1
	}
	return 0
}

// newLogger builds the process logger from `log` (spec §11.5): JSON by
// default, text for a terminal.
func newLogger(c config.Log, w io.Writer) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(c.Level)); err != nil {
		return nil, fmt.Errorf("log.level: %q is not a level (debug, info, warn, error)", c.Level)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(c.Format) {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "", "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("log.format: %q is not a format (json, text)", c.Format)
}

// serve runs the instance until a signal stops it. Everything it opens is
// closed in the reverse order, so that the data directory's lock is the last
// thing to go — and the workers stop before the index and the store, because
// their last flush writes to both.
func serve(cfg *config.Config, log *slog.Logger, allowCaseInsensitive bool, hooks serveHooks) error {
	st, err := store.OpenFS(cfg.Data, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()

	reg, tallies, events := metrics.NewRegistry(), metrics.NewTallies(), metrics.NewEvents()
	registerBuildInfo(reg)

	ix := index.NewLate(filepath.Join(st.Root(), index.FileName), st, log, events, reg, time.Now)
	defer ix.Close()

	eng, err := cache.New(cache.Options{
		Config: cfg, Store: st, Index: ix, Registry: reg, Tallies: tallies, Events: events,
		Logger: log, OnRequest: server.RequestLog(log, cfg.TrustsProxy, cfg.Log.Requests),
	})
	if err != nil {
		return err
	}
	defer eng.Close()

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now, Trusted: cfg.TrustsProxy})
	guideReg := newGuides(formats)

	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()

	// The index is opened before the workers start, so that their first
	// aggregates pass — which runs before the first tick — sees the store's
	// figures instead of an index that is not there yet; the rebuild, when one
	// is needed, stays in the index's own goroutine. The workers are stopped
	// before the index and the store, which their last flush writes to.
	ix.Start(background)
	work, err := workers.Start(background, workers.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Registry: reg, Tallies: tallies, Events: events, Logger: log,
	})
	if err != nil {
		return err
	}
	// "stopped" comes after this, so it is registered first: the last line of
	// a run must be the one that says the process is down, not an error from
	// the close that happened before it.
	defer log.Info("stopped")
	defer func() {
		if err := work.Close(); err != nil {
			// What is lost is the last period's counters — the stamps and the
			// tallies the final flush could not write, most often because the
			// index was never opened. The process cannot help it and nothing
			// is wrong with the data it served, so it is a warning that names
			// what went, not an error that makes systemd mark the unit failed.
			log.Warn("the last figures could not be written; this period's counters are lost", "err", err)
		}
	}()

	deps := dashboard.Deps{
		Config: cfg, Source: work, Engine: eng, Events: events, Tallies: tallies, Guides: guideReg,
		IndexReady: ix.Ready, Trusted: cfg.TrustsProxy, Started: time.Now(), Now: time.Now,
	}

	// One service under the admin API and the admin UI (step-3 spec §7): a
	// purge from the browser and a purge from the CLI are the same call.
	svc := admin.NewService(admin.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Cleanup: func(ctx context.Context, reason string) (any, error) {
			rep, err := work.RunCleanup(ctx, reason)
			if errors.Is(err, workers.ErrIndexNotReady) {
				// The workers' sentinel is theirs; the status the operator
				// sees is the admin API's, so that every endpoint answers the
				// same 503 and the same sentence.
				err = admin.ErrIndexNotReady
			}
			return rep, err
		},
		Logger: log,
	})

	// The admin UI exists only with a password (§4). Without one, neither the
	// dashboard nor the server hears of it: a non-nil Operator is what makes
	// the signed-out dashboard offer "Sign in", and step 2's page has no such
	// link (acceptance criterion 1).
	var uiHandler http.Handler
	if cfg.AdminUI.Enabled() {
		// The UI reads the dashboard's document for the events and the
		// upstreams' health, built from the same Deps as / and /_status so
		// that the three always agree. The closure reads deps when a page is
		// rendered, after the Operator below has been set.
		ui := adminui.New(adminui.Deps{
			Config:  cfg,
			Service: svc,
			Status:  func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Guides:  guideReg,
			Trusted: cfg.TrustsProxy,
			// The limiter counts failures by the address the request log
			// writes, `trusted_proxies` honoured (§6).
			ClientAddr: func(r *http.Request) string { return server.ClientAddr(r, cfg.TrustsProxy) },
			// A sign-in that sent the password in clear is recorded in the
			// ring /_status and the events pages read (§4).
			Events:      events,
			Logger:      log,
			LimiterWait: adminLimiterWait,
		})
		deps.Operator = ui
		uiHandler = ui.Handler()
	}

	statusHandler := dashboard.StatusHandler(deps)
	// `dashboard: false` replaces the page with the server's one-line text
	// page; /_status is not a page and stays either way, because it is what
	// `admin status` and any monitoring read (spec §11.1, §11.3).
	var pageHandler http.Handler
	if cfg.Dashboard {
		pageHandler = dashboard.Handler(deps)
	}
	adminHandler := admin.APIHandler(svc, cfg, statusHandler)

	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: guideReg,
		Registry: reg, Logger: log,
		Health:    func() bool { return writable(st) },
		Now:       time.Now,
		Dashboard: pageHandler,
		Status:    statusHandler,
		Admin:     adminHandler,
		AdminUI:   uiHandler,
	})
	if err != nil {
		return err
	}
	// The listeners are bound before anything is served, so that the
	// addresses they really took — `listen` may name port 0 — are in the
	// first log line, and so that a port in use stops the process at start.
	if err := srv.Listen(); err != nil {
		return err
	}
	log.Info("listening", "addr", srv.Addr(), "url", srv.URL(), "admin", srv.AdminAddr(),
		"version", buildinfo.Version, "repos", len(cfg.Repos), "data", st.Root(),
		"tls", cfg.TLS.Enabled(), "dashboard", cfg.Dashboard)
	// One more line per repo with a listener of its own (OCI spec §4.4), so
	// that the port each one took is in the log beside the public one's.
	for _, repo := range cfg.Repos {
		if addr := srv.RepoAddr(repo.Name); addr != "" {
			log.Info("listening", "repo", repo.Name, "addr", addr, "tls", cfg.TLS.Enabled())
		}
	}
	if !server.IsLoopback(cfg.AdminListen) {
		// The log line above says where it is; this one is what the dashboard
		// shows, because an admin API reachable from the network is the one
		// configuration mistake that hands the cache to anyone (spec §11.1).
		// The sentence is the server's own, word for word: two of them for one
		// condition would eventually disagree.
		events.Add(metrics.Event{Level: "warn", Message: server.AdminNotLoopback})
	}
	warnAdminUIOverPlainHTTP(cfg, log)
	warnNPMWithoutServices(cfg, log, events)
	if hooks.ready != nil {
		hooks.ready(srv.Addr(), srv.AdminAddr())
	}

	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background()) }()

	signals := hooks.signals
	if signals == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(ch)
		signals = ch
	}
	select {
	case err := <-served:
		return err
	case sig := <-signals:
		log.Info("shutting down", "signal", sig.String(), "drain", time.Duration(cfg.ShutdownDrain).String())
	}

	// A second signal skips the drain (spec §11.1); it never shortens the
	// grace period, so a download in progress still ends cleanly.
	skip, stopWatching := context.WithCancel(context.Background())
	defer stopWatching()
	go func() {
		select {
		case sig := <-signals:
			log.Warn("the drain is skipped", "signal", sig.String())
			stopWatching()
		case <-skip.Done():
		}
	}()
	err = srv.Shutdown(skip, time.Duration(cfg.ShutdownDrain), shutdownGrace)
	<-served
	stopBackground()
	if errors.Is(err, context.DeadlineExceeded) {
		// The grace ran out and what was still in flight was cut: that is the
		// designed end of a shutdown (spec §11.1), not a failure of the
		// process. Reporting it as one makes systemd mark every busy restart
		// `failed` and an orchestrator count it as a crash.
		log.Warn("requests still in flight were cut after the grace", "grace", shutdownGrace.String())
		err = nil
	}
	return err
}

// adminUIPlainHTTPStart is the start-up warning of step-3 spec §4.
const adminUIPlainHTTPStart = "the admin UI is enabled over plain HTTP: every sign-in will send the password in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// warnAdminUIOverPlainHTTP logs the start-up warning of step-3 spec §4 when
// the admin UI is enabled with neither TLS on the listener nor a trusted
// proxy: no sign-in can then arrive protected, and the trusted network is the
// only protection the password has (§9). With a trusted proxy the instance
// may well sit behind one that terminates TLS, which the configuration cannot
// tell, so it says nothing; the UI itself records the event when a sign-in
// does arrive in clear, which is the finding, rather than at every start. The
// log line names neither the password nor its file.
func warnAdminUIOverPlainHTTP(cfg *config.Config, log *slog.Logger) {
	if !cfg.AdminUI.Enabled() || cfg.TLS.Enabled() || len(cfg.TrustedProxies) > 0 {
		return
	}
	log.Warn(adminUIPlainHTTPStart)
}

// warnNPMWithoutServices logs one warning line and records one event for
// each npm repo that has no upstream with services (npm spec §5.2). Such a
// repo installs normally, but its audit and search requests have nowhere to
// be forwarded and answer 404 (§4.5); the operator who turned services off,
// or listed only private registries, learns it at start rather than from a
// developer's `npm audit`. It is a warning and not a refusal, because keeping
// a lockfile's package list inside the network is a legitimate choice.
func warnNPMWithoutServices(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatNPM {
			continue
		}
		if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Services }) {
			continue
		}
		msg := "the npm repo " + repo.Name + " has no upstream with services: audit and search will answer 404"
		log.Warn(msg, "repo", repo.Name)
		events.Add(metrics.Event{Level: "warn", Repo: repo.Name, Message: msg})
	}
}

// writable probes the store the way /_health promises: a temporary file that
// is created and removed. A read-only mount or a full disk fails here, which
// is what takes the node out of a load balancer's rotation (spec §11.5).
func writable(st store.Store) bool {
	f, err := st.TempFile()
	if err != nil {
		return false
	}
	store.Discard(f)
	return true
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror cmd/kissmirror/client_config_cmd_test.go cmd/kissmirror/config_cmd_test.go cmd/kissmirror/serve_cmd.go cmd/kissmirror/serve_cmd_test.go internal/config internal/config/defaults.yaml internal/config/load_test.go internal/config/merge_test.go internal/config/oci_test.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/show.go
git commit -m "feat(config,cmd): the services key, the registry.npmjs.org preset and the built-in npm repo, npm in the format check and TTL table, show writing services on npm upstreams, config check refusing services elsewhere; serve warns once per npm repo without a services upstream"
```

---

### Task 6: The fixture registry, the matrix rows, the harness, the live test

npm spec §9.2 and §10. `fixture.NPMRegistry` is a small registry: per family an app in two versions, a lib, a core and a scoped util as deterministic tarballs (`package/package.json` and `index.js`, integrity computed), both document variants with ETags and 304, a bearer token for the pinned instance, audit and search answers, counts per path and per requester (`ClientRequests` counts what did not come from the mirror's user agent), a `package.json` and a lockfile v3 whose `resolved` URLs name `https://registry.npmjs.org`. The harness starts two of them (public and pinned) beside the existing fixtures, exposes their values to the rows and knows the npm guides. Thirteen rows: npm from `node:24` (quick) and `node:22`, from Debian stable, Ubuntu 24.04 and 26.04 and RHEL 9's `nodejs:22` (Node 20 is past its end of life, so no `node:20` row), the pinned scope, the Nexus-shaped alias (quick), yarn classic and yarn berry through corepack, pnpm, bun as an edge row (`edge: true`, run only with `KISSMIRROR_E2E_EDGE=1`) and a Dockerfile build. The npm rows and the Dockerfile row install from the lockfile naming the public registry, which proves the canonical-URL rule; the yarn, pnpm and bun rows install and then do a frozen install from their own lockfile into an empty cache; every row asserts that no tarball request came from the client and that the second run was hits. The live test installs `express@4.21.2` from the real registry, runs `npm view` and `npm audit`, then a warm `npm ci` from the written lockfile.

**Files:**
- Create: `test/e2e/fixture/npm.go`
- Replace: `test/e2e/matrix.yaml`
- Replace: `Makefile`
- Test: `test/e2e/fixture/npm_test.go`
- Test: `test/e2e/npm_test.go`
- Test: `test/e2e/e2e_test.go`
- Test: `test/e2e/instance_test.go`
- Test: `test/e2e/rows_test.go`
- Test: `test/e2e/matrix_test.go`
- Test: `test/e2e/oci_test.go`
- Test: `test/live/live_test.go`
- Test: `test/live/npm_test.go`

**Interfaces:**
- Consumes: Tasks 3 to 5; the e2e harness of Plan C and E (`e2e_test.go`, `instance_test.go`, `rows_test.go`, `matrix_test.go`), `test/live`.
- Produces: `fixture.NPMRegistry`, `NewNPM`, `StartNPM`, `NPMOptions{Families, Scope, Token}`, `NPMFamily`, `NPMTarballPath`, `IsNPMTarball`, `(*NPMRegistry).Snapshot/ClientRequests/PackageJSON/Lockfile`; the row fields `edge`, `lockfile`, `tarballs_first_min`, `tarballs_last`, `documents_min`, `documents_last`, `upstream: public|internal`; the template values `.Registry .NPMApp .NPMLib .NPMCore .NPMUtil .NPMAppVersion .PackageJSON .Lockfile`; `assertNPM`, `assertNPMPinsHeld`; `TestLiveNPM`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/npm_test.go`:

```go
package fixture_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The npm registry fixture is what every npm row of the matrix believes: a
// tarball that npm cannot unpack, or a lockfile whose integrity is wrong,
// would read as a client failure, so both are checked here.

func npmGet(t *testing.T, u *fixture.NPMRegistry, path string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// untar reads the members of a .tgz.
func untar(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("not tar: %v", err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

func TestNPMTarballIsAPackage(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	v := u.Package(n.Lib).Latest()
	files := untar(t, v.Tarball)
	var pj struct {
		Name         string
		Version      string
		Main         string
		Dependencies map[string]string
	}
	if err := json.Unmarshal([]byte(files["package/package.json"]), &pj); err != nil {
		t.Fatalf("package/package.json: %v (%v)", err, files)
	}
	if pj.Name != n.Lib || pj.Version != "1.0.0" || pj.Dependencies[n.Core] != "^1.0.0" || pj.Dependencies[n.Util] != "^1.0.0" {
		t.Errorf("package.json %+v", pj)
	}
	if !strings.Contains(files["package/index.js"], "require(") {
		t.Errorf("index.js does not use its dependencies:\n%s", files["package/index.js"])
	}
	// Byte-identical from one build to the next, so that the lockfile a
	// row writes and the tarball the fixture serves always agree.
	again := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	if !bytes.Equal(again.Package(n.Lib).Latest().Tarball, v.Tarball) {
		t.Error("two builds of the fixture make different tarballs")
	}
}

func TestNPMFamilyShapes(t *testing.T) {
	pub := fixture.NPMFamily("", "f")
	if pub.App != "f-app" || pub.Lib != "f-lib" || pub.Core != "f-core" || pub.Util != "@kmpub/f-util" {
		t.Errorf("public family %+v", pub)
	}
	pinned := fixture.NPMFamily("@km-internal", "f")
	if pinned.App != "@km-internal/f-app" || pinned.Util != "@km-internal/f-util" {
		t.Errorf("pinned family %+v", pinned)
	}
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"f"}})
	app := u.Package(pub.App)
	if len(app.Versions) != 2 || app.Latest().Version != "1.1.0" || app.Latest().Dependencies[pub.Lib] == "" {
		t.Errorf("app %+v", app)
	}
	if u.Package(pub.Util) == nil || u.Package(pub.Core) == nil {
		t.Error("a package of the tree is missing")
	}
}

func TestNPMIntegrityMatchesTheTarball(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	v := u.Package(fixture.NPMFamily("", "demo").Core).Latest()
	s512 := sha512.Sum512(v.Tarball)
	s1 := sha1.Sum(v.Tarball)
	if v.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]) || v.Shasum != hex.EncodeToString(s1[:]) {
		t.Errorf("integrity %q, shasum %q", v.Integrity, v.Shasum)
	}
}

func TestNPMDocumentsAndTarballs(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	for _, p := range []string{"/" + n.Util, "/@kmpub%2fdemo-util", "/@kmpub%2Fdemo-util"} {
		resp, body := npmGet(t, u, p, "Accept", "application/json")
		var doc struct {
			Name     string
			DistTags map[string]string `json:"dist-tags"`
			Versions map[string]struct {
				Dist struct{ Tarball, Integrity, Shasum string }
			}
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &doc) != nil || doc.Name != n.Util {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
		d := doc.Versions["1.0.0"].Dist
		if d.Tarball != u.URL()+fixture.NPMTarballPath(n.Util, "1.0.0") || d.Integrity == "" || d.Shasum == "" || doc.DistTags["latest"] != "1.0.0" {
			t.Errorf("%s: %+v", p, doc)
		}
	}
	// The abbreviated document is what installs read.
	resp, body := npmGet(t, u, "/"+n.App, "Accept", "application/vnd.npm.install-v1+json; q=1.0, */*")
	if resp.Header.Get("Content-Type") != "application/vnd.npm.install-v1+json" || !strings.Contains(string(body), `"modified"`) {
		t.Errorf("abbreviated: %q %s", resp.Header.Get("Content-Type"), body)
	}
	etag := resp.Header.Get("ETag")
	if resp, _ := npmGet(t, u, "/"+n.App, "Accept", "application/vnd.npm.install-v1+json", "If-None-Match", etag); resp.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}
	resp, body = npmGet(t, u, fixture.NPMTarballPath(n.App, "1.1.0"))
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, u.Package(n.App).Latest().Tarball) {
		t.Errorf("tarball: %d, %d bytes", resp.StatusCode, len(body))
	}
	if resp, _ := npmGet(t, u, "/nobody"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown package: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, fixture.NPMTarballPath(n.App, "9.9.9")); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown tarball: %d", resp.StatusCode)
	}
}

// TestNPMCountsTellTheMirrorFromAClient is what acceptance criterion 2
// reads: every tarball request came from the mirror, none from a client.
func TestNPMCountsTellTheMirrorFromAClient(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	path := fixture.NPMTarballPath(n.Core, "1.0.0")
	npmGet(t, u, path, "User-Agent", "kissmirror/dev")
	npmGet(t, u, path, "User-Agent", "npm/11.0.0 node/v24.0.0")
	if got := u.Snapshot()[path]; got != 2 {
		t.Errorf("counted %d requests", got)
	}
	if got := u.ClientRequests(); len(got) != 1 || got[path] != 1 {
		t.Errorf("client requests %v", got)
	}
	if !fixture.IsNPMTarball(path) || fixture.IsNPMTarball("/"+n.Core) {
		t.Error("IsNPMTarball")
	}
}

func TestNPMTokenIsRequired(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}, Scope: "@km-internal", Token: "t0k"})
	n := fixture.NPMFamily("@km-internal", "demo")
	if resp, _ := npmGet(t, u, "/"+n.App); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without the token: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, "/"+n.App, "Authorization", "Bearer wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("with a wrong token: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, "/"+n.App, "Authorization", "Bearer t0k"); resp.StatusCode != http.StatusOK {
		t.Errorf("with the token: %d", resp.StatusCode)
	}
}

// TestNPMLockfileNamesThePublicRegistry is the lockfile of npm spec §9.2:
// its resolved URLs name registry.npmjs.org, with the fixture's own paths
// and integrity, and it closes over the whole tree.
func TestNPMLockfileNamesThePublicRegistry(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	var lock struct {
		Name            string
		LockfileVersion int
		Packages        map[string]struct {
			Version, Resolved, Integrity string
			Dependencies                 map[string]string
		}
	}
	if err := json.Unmarshal([]byte(u.Lockfile("demo")), &lock); err != nil {
		t.Fatal(err)
	}
	var root struct{ Name string }
	if err := json.Unmarshal([]byte(u.PackageJSON("demo")), &root); err != nil || root.Name != lock.Name {
		t.Fatalf("package.json names %q, the lockfile %q (%v)", root.Name, lock.Name, err)
	}
	if lock.LockfileVersion != 3 || lock.Packages[""].Dependencies[n.App] == "" {
		t.Fatalf("lockfile %+v", lock)
	}
	for _, name := range []string{n.App, n.Lib, n.Core, n.Util} {
		p, ok := lock.Packages["node_modules/"+name]
		v := u.Package(name).Latest()
		if !ok || p.Version != v.Version || p.Integrity != v.Integrity ||
			p.Resolved != "https://registry.npmjs.org"+fixture.NPMTarballPath(name, v.Version) {
			t.Errorf("%s: %+v", name, p)
		}
		for dep := range p.Dependencies {
			if _, ok := lock.Packages["node_modules/"+dep]; !ok {
				t.Errorf("%s depends on %s, which the lockfile does not hold", name, dep)
			}
		}
	}
}

// TestNPMServicesAnswer: the audit and the search the mirror forwards to
// the public fixture (npm spec §4.5) get an answer npm can read.
func TestNPMServicesAnswer(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	for _, p := range []string{"/-/npm/v1/security/advisories/bulk", "/-/npm/v1/security/audits/quick"} {
		resp, err := http.Post(u.URL()+p, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !json.Valid(b) {
			t.Errorf("POST %s: %d %s", p, resp.StatusCode, b)
		}
	}
	resp, body := npmGet(t, u, "/-/v1/search?text=demo")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"objects"`) {
		t.Errorf("search: %d %s", resp.StatusCode, body)
	}
	if got := u.Snapshot()["POST /-/npm/v1/security/advisories/bulk"]; got != 1 {
		t.Errorf("the audit was counted %d times", got)
	}
}
```

Create `test/e2e/npm_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The npm rows of npm spec §9.2. Two fixture registries stand behind the
// npm repo: the public one, which the registry.npmjs.org preset points at,
// and a private one that holds the @km-internal scope, behind a token, and
// is pinned to it. What a client made the mirror ask is counted over the
// row's own packages, so that rows running at the same time do not see
// each other's traffic.

// npmInternalScope is the scope the npm repo pins to the private registry.
const npmInternalScope = "@km-internal"

// The private npm registry's bearer token reaches the binary through the
// environment, like the other fixtures' credentials.
const (
	npmToken    = "e2e-npm-not-a-real-secret"
	npmTokenEnv = "KM_E2E_NPM_TOKEN"
)

// npmAlias is the Nexus-shaped URL of the npm repo (OCI spec §4.4): an
// existing client configuration that names it keeps working.
const npmAlias = "/repository/npm-group"

// npmRepoConfig is the npm repo of the instance: the pinned registry first,
// the public registry's preset pointed at the public fixture second, so
// that audit and search go where the preset's services say (npm spec §5).
func (in *instance) npmRepoConfig() string {
	return fmt.Sprintf(`  npm:
    format: npm
    aliases: [%q]
    upstreams:
      - name: internal-npm
        url: %q
        names: [%q]
        ttl: 10m
        auth:
          token_env: %s
      - preset: registry.npmjs.org
        url: %q
        ttl: 10m
`, npmAlias, in.npmInternal.URL()+"/", npmInternalScope+"/*", npmTokenEnv, in.npmPublic.URL()+"/")
}

// npmFor is the registry a row's packages live on.
func (in *instance) npmFor(r *Row) *fixture.NPMRegistry {
	if r.Upstream == "internal" {
		return in.npmInternal
	}
	return in.npmPublic
}

// npmNames are a row's packages.
func npmNames(r *Row) fixture.NPMNames {
	if r.Upstream == "internal" {
		return fixture.NPMFamily(npmInternalScope, r.Family)
	}
	return fixture.NPMFamily("", r.Family)
}

// npmOwns reports whether a counted path is about one of the row's
// packages: its document, or one of its tarballs, however requested.
func (v vars) npmOwns(path string) bool {
	path = strings.TrimPrefix(path, fixture.HeadKey(""))
	for _, name := range []string{v.NPMApp, v.NPMLib, v.NPMCore, v.NPMUtil} {
		if path == "/"+name || strings.HasPrefix(path, "/"+name+"/-/") {
			return true
		}
	}
	return false
}

func (v vars) npmTarballs(c fixture.Counts) int {
	return c.Matching(func(p string) bool { return v.npmOwns(p) && fixture.IsNPMTarball(p) })
}

func (v vars) npmDocuments(c fixture.Counts) int {
	return c.Matching(func(p string) bool { return v.npmOwns(p) && !strings.Contains(p, "/-/") })
}

// assertNPM checks what an npm row made the mirror ask the registry: a cold
// install downloads, a warm one downloads no tarball (acceptance criterion
// 1), and no client ever reached the registry around the mirror
// (criterion 2): every request the registry saw for the row's packages
// carried the mirror's User-Agent.
func assertNPM(t *testing.T, r *Row, v vars, first, last, total, clients fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture
	if n := v.npmTarballs(first); n < f.TarballsFirstMin {
		t.Errorf("the first run made the registry serve %d tarballs, want at least %d (%v)", n, f.TarballsFirstMin, first.Paths())
	}
	if f.TarballsLast != nil {
		if n := v.npmTarballs(last); n != *f.TarballsLast {
			t.Errorf("the last run made the registry serve %d tarballs, want %d (%v)", n, *f.TarballsLast, last.Paths())
		}
	}
	if n := v.npmDocuments(total); n < f.DocumentsMin {
		t.Errorf("the registry served %d documents, want at least %d (%v)", n, f.DocumentsMin, total.Paths())
	}
	if f.DocumentsLast != nil {
		if n := v.npmDocuments(last); n != *f.DocumentsLast {
			t.Errorf("the last run made the registry serve %d documents, want %d (%v)", n, *f.DocumentsLast, last.Paths())
		}
	}
	if n := clients.Matching(v.npmOwns); n != 0 {
		t.Errorf("a client reached the registry %d times without the mirror (%v)", n, clients.Paths())
	}
}

// assertNPMPinsHeld is acceptance criterion 3: the pinned scope never
// reaches the public registry, and the public names never reach the pinned
// one.
func assertNPMPinsHeld(t *testing.T, in *instance) {
	t.Helper()
	for _, p := range in.npmPublic.Snapshot().Paths() {
		if strings.Contains(p, npmInternalScope) {
			t.Errorf("the public npm registry was asked for the pinned scope: %s", p)
		}
	}
	for _, p := range in.npmInternal.Snapshot().Paths() {
		if !strings.Contains(p, npmInternalScope+"/") {
			t.Errorf("the pinned npm registry was asked for a name outside its scope: %s", p)
		}
	}
}
```

Replace `test/e2e/e2e_test.go`:

```go
//go:build e2e

// Package e2e is the offline end-to-end suite of spec §13.1: the real binary,
// a fixture upstream that never reaches the network, and one container per
// row of test/e2e/matrix.yaml running the integration guides' own snippets,
// rendered for this instance exactly as a user reads them (spec §2).
//
// It is skipped when docker is absent, unless KISSMIRROR_E2E_REQUIRE=1 says
// that a machine without docker is a failure. KISSMIRROR_E2E_TIER=quick runs
// the pull-request subset (`make e2e-quick`).
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

func matrixPath(t *testing.T) string { return filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml") }

// TestMatrixRunsEverySnippet is the rule of spec §13.1: a guide snippet that
// no row runs is documentation nothing tests, which §2 refuses to ship. It
// needs neither docker nor a running instance, so a machine without docker
// still catches a guide that grew a snippet.
func TestMatrixRunsEverySnippet(t *testing.T) {
	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	run := map[string]bool{}
	for _, r := range m.Rows {
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			run[r.Format+"/"+env+"/"+id] = true
		}
	}
	reg, repos := referenceRegistry()
	for format, repo := range repos {
		for _, env := range reg.Envs(format) {
			g, err := reg.Render(format, env, guides.DataForHost("http://mirror.example:8080", repo, "docker"))
			if err != nil {
				t.Fatalf("%s/%s: %v", format, env, err)
			}
			if len(g.Snippets) == 0 {
				t.Errorf("%s/%s has no snippet", format, env)
			}
			for _, s := range g.Snippets {
				if !run[format+"/"+env+"/"+s.ID] {
					t.Errorf("no row runs snippet %s of guide %s/%s", s.ID, format, env)
				}
			}
		}
	}
	// And the other way round: a row that names a snippet no guide has.
	for _, r := range m.Rows {
		repo := repos[r.Format]
		if repo == nil {
			t.Errorf("row %s has format %q", r.ID, r.Format)
			continue
		}
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			if _, err := reg.Snippet(env, id, guides.DataForHost("http://mirror.example:8080", repo, "docker")); err != nil {
				t.Errorf("row %s: %v", r.ID, err)
			}
		}
	}
}

// referenceRegistry is the guides of this build, with a repo shaped like the
// test instance's: plain HTTP and a pinned upstream, so that the variants of
// §11.7 are the ones the matrix runs. The oci repo has a listener of its own,
// so that the connector-port snippet of OCI spec §4.4 is one to run.
func referenceRegistry() (*guides.Registry, map[string]*config.Repo) {
	reg := newGuides()
	pinned := []*config.Upstream{{Name: "internal", Names: []string{"internal-*"}}, {Name: "public"}}
	return reg, map[string]*config.Repo{
		"pypi": {Name: "pypi", Format: "pypi", Upstreams: pinned},
		"raw":  {Name: "raw", Format: "raw", Upstreams: []*config.Upstream{{Name: "files"}}},
		"oci": {Name: "docker", Format: "oci", Listen: ":8082", Upstreams: []*config.Upstream{
			{Name: "docker.io", Preset: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true},
		}},
		"npm": {Name: "npm", Format: "npm", Upstreams: []*config.Upstream{
			{Name: "internal-npm", Names: []string{npmInternalScope + "/*"}},
			{Name: "registry.npmjs.org", Preset: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
		}},
	}
}

// newGuides is every format's guides, as the binary registers them.
func newGuides() *guides.Registry {
	reg := guides.New()
	for _, tpl := range pypi.Guides() {
		reg.Add("pypi", tpl)
	}
	for _, tpl := range raw.Templates() {
		reg.Add("raw", tpl)
	}
	for _, tpl := range oci.Guides() {
		reg.Add("oci", tpl)
	}
	for _, tpl := range npm.Guides() {
		reg.Add("npm", tpl)
	}
	return reg
}

func TestE2E(t *testing.T) {
	ok, why := dockerAvailable()
	if !ok {
		if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
			t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
		}
		t.Skipf("skipping the client matrix: %s", why)
	}
	t.Logf("docker server %s", why)

	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	quick := os.Getenv("KISSMIRROR_E2E_TIER") == "quick"
	// The edge column runs where it is asked for, the nightly job, and
	// never blocks anything else (npm spec §9.2).
	edge := os.Getenv("KISSMIRROR_E2E_EDGE") == "1"
	in := start(t, m)

	// Rows that take a fixture down run last and on their own; everything
	// else runs at the same time, which is what makes the matrix bearable.
	var last []*Row
	t.Run("rows", func(t *testing.T) {
		for _, r := range m.Rows {
			if quick && r.Tier != "quick" {
				continue
			}
			if r.Edge && !edge {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is the edge column: KISSMIRROR_E2E_EDGE=1 runs it", r.Image)
				})
				continue
			}
			if r.Arch != "" && r.Arch != runtime.GOARCH {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is published for linux/%s only, and this host is %s", r.Image, r.Arch, runtime.GOARCH)
				})
				continue
			}
			if r.StopInternal {
				last = append(last, r)
				continue
			}
			t.Run(r.ID, func(t *testing.T) {
				t.Parallel()
				runRow(t, in, r)
			})
		}
	})
	for _, r := range last {
		t.Run(r.ID, func(t *testing.T) { runRow(t, in, r) })
	}

	assertPinsHeld(t, in)
	assertNPMPinsHeld(t, in)
}

// assertPinsHeld is acceptance criterion 5: a pinned name never reaches
// another upstream, and the outage row makes sure that holds while its own
// upstream is down.
func assertPinsHeld(t *testing.T, in *instance) {
	t.Helper()
	seen := in.public.Snapshot()
	if n := seen.Containing("internal-"); n != 0 {
		var offending []string
		for _, p := range seen.Paths() {
			if strings.Contains(p, "internal-") {
				offending = append(offending, p)
			}
		}
		t.Errorf("the public upstream was asked for a pinned name %d times: %v", n, offending)
	}
}

// runRow renders the row's snippets for this instance and executes them.
func runRow(t *testing.T, in *instance, r *Row) {
	v := in.varsFor(r)
	snips := in.snippets(t, r)
	bodies := make([]string, 0, len(snips))
	for _, id := range r.Snippets {
		bodies = append(bodies, snips[id].Body)
	}
	checkBases(t, r, bodies)
	pull(t, r.ID, r.Ref())

	switch r.Kind {
	case "run":
		in.runShell(t, r, v, snips, render(t, r.ID+".script", r.Script, v))
	case "ci":
		in.runCI(t, r, v, snips)
	case "build":
		in.runBuild(t, r, v, snips)
	}
}

// runShell is the common row: the snippets are written where the guide says
// they belong, and the row's script uses them.
func (in *instance) runShell(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet, body string) {
	script := in.prelude(t, r, v, snips) + body
	u := in.countsFor(r)
	start := u.Snapshot()
	var otherStart, clientStart fixture.Counts
	switch r.Format {
	case "oci":
		otherStart = in.otherRegistry(r).Snapshot()
	case "npm":
		clientStart = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		if i > 0 && r.StopInternal {
			in.stopInternalUpstream(t)
		}
		if i == 1 && r.MoveTag != nil {
			in.moveTag(t, r)
		}
		before := u.Snapshot()
		out, code := docker(t, fmt.Sprintf("%s#%d", r.ID, i+1), script, in.runArgs(r)...)
		assertOutput(t, r, v, out, code, i+1)
		if i == r.Runs-1 {
			assertLast(t, r, v, out)
		}
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	total := u.Snapshot().Since(start)
	switch r.Format {
	case "oci":
		in.assertRegistry(t, r, first, last, total, in.otherRegistry(r).Snapshot().Since(otherStart))
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientStart))
	default:
		assertFixture(t, r, v, first, last, total)
	}
	in.assertMetrics(t, r)
}

// runCI parses the CI snippet, checks that it says what the instance needs,
// and then runs its own variables and commands in the image it names
// (spec §11.7).
func (in *instance) runCI(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	if len(r.Snippets) != 1 {
		t.Fatalf("a ci row runs exactly one snippet, %s runs %d", r.ID, len(r.Snippets))
	}
	c := parseCI(t, r.CI.Flavour, snips[r.Snippets[0]].Body)
	if got := c.Env["PIP_INDEX_URL"]; got != v.Index {
		t.Errorf("the snippet sets PIP_INDEX_URL=%q, the instance is at %q", got, v.Index)
	}
	// The instance is plain HTTP, so every pypi guide must carry pip's
	// trusted-host variant (§11.7).
	// pip's trusted-host is a host name, never host:port: pip 9.0.3 refuses
	// the second spelling outright.
	if got := c.Env["PIP_TRUSTED_HOST"]; got != v.Hostname {
		t.Errorf("the snippet sets PIP_TRUSTED_HOST=%q, want %q", got, v.Hostname)
	}
	if r.CI.Image != "" && c.Image != r.CI.Image {
		t.Errorf("the snippet names image %q, the matrix pins %q", c.Image, r.CI.Image)
	}
	in.runShell(t, r, v, snips, ciScript(c)+render(t, r.ID+".script", r.Script, v))
}

// runBuild is a Dockerfile snippet: the snippet is the Dockerfile, the row
// supplies the rest of the build context, and nothing of the instance may
// survive into the image that ships.
func (in *instance) runBuild(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	dockerfile, ok := snips[r.Build.Dockerfile]
	if !ok {
		t.Fatalf("row %s builds snippet %q, which it does not run", r.ID, r.Build.Dockerfile)
	}
	args := map[string]string{}
	for name, body := range r.Build.Args {
		args[name] = render(t, r.ID+".arg."+name, body, v)
	}
	checkBuildArgs(t, r, dockerfile.Body, args)
	files := map[string]string{}
	for name, body := range r.Build.Context {
		files[name] = render(t, r.ID+".context."+name, body, v)
	}
	dir := t.TempDir()
	writeContext(t, dir, dockerfile.Body, files)

	image := "kissmirror-e2e-" + r.ID + ":test"
	t.Cleanup(func() { docker(t, r.ID, "", "image", "rm", "-f", image) })

	u := in.countsFor(r)
	before := u.Snapshot()
	var clientsBefore fixture.Counts
	if r.Format == "npm" {
		clientsBefore = in.npmFor(r).ClientRequests()
	}
	out, code := docker(t, r.ID, "", buildCommand(r, args, dir, image)...)
	if r.Build.RunAfter != "" && code == 0 {
		after, rc := docker(t, r.ID+"#run", "",
			"run", "--rm", "--entrypoint", "/bin/sh", image, "-c", render(t, r.ID+".run_after", r.Build.RunAfter, v))
		out += after
		if rc != 0 {
			code = rc
		}
	}
	assertOutput(t, r, v, out, code, 1)
	assertLast(t, r, v, out)
	delta := u.Snapshot().Since(before)
	if r.Format == "npm" {
		assertNPM(t, r, v, delta, delta, delta, in.npmFor(r).ClientRequests().Since(clientsBefore))
		return
	}
	assertFixture(t, r, v, delta, delta, delta)
}
```

Replace `test/e2e/instance_test.go`:

```go
//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// internalPassword is the credential of the Nexus-like fixture. It reaches
// the binary through the environment, the way §5.3 says a secret does, so
// that the configuration file the suite writes holds no secret either.
//
// The private registry behind the ghcr repo is reached the same way, with a
// credential of its own.
const (
	internalUser     = "kissmirror"
	internalPassword = "e2e-not-a-real-secret"
	passwordEnv      = "KM_E2E_INTERNAL_PASSWORD"
	registryUser     = "kissmirror"
	registryPassword = "e2e-registry-not-a-real-secret"
	registryEnv      = "KM_E2E_REGISTRY_PASSWORD"
)

// instance is one running KissMirror with its fixture upstreams, and
// everything a row needs to be rendered and executed against it.
type instance struct {
	public   *fixture.Upstream // the JSON index, unpinned
	internal *fixture.Upstream // the HTML-only, basic-auth, relative-link index, pinned to internal-*

	// npmPublic stands for registry.npmjs.org behind the npm repo, and
	// npmInternal for a company registry, behind a token, pinned to
	// @km-internal (npm spec §9.2).
	npmPublic, npmInternal *fixture.NPMRegistry

	// registries are the two fixture registries of the oci rows, by the name
	// a row gives them: "1" behind the docker repo, "2" behind ghcr.
	registries map[string]*fixture.Registry

	cfg    *config.Config
	reg    *guides.Registry
	repo   map[string]*config.Repo // by format name, for pypi and raw
	byName map[string]*config.Repo // by repo name, for the oci repos

	addr     string // 127.0.0.1:port, as the harness reaches it
	host     string // scheme://host:port, as a container reaches it
	netArgs  []string
	admin    string // the admin listener, 127.0.0.1:port
	data     string // the data directory, where blobs/ is
	repoPort string // the port of the docker repo's own listener (OCI spec §4.4)

	stopInternal sync.Once
}

// registryRepos pairs each fixture registry with the repo it stands behind.
var registryRepos = map[string]string{"1": "docker", "2": "ghcr"}

// start brings the whole instance up for the duration of the test.
func start(t *testing.T, m *Matrix) *instance {
	t.Helper()
	in := &instance{repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{}}

	// Every row owns a project family, so that two rows running at the same
	// time never see each other's downloads in the fixture's counters.
	var public, internalFamilies, images, npmPublic, npmInternal []string
	for _, r := range m.Rows {
		switch {
		case r.Format == "oci":
			images = append(images, r.Family)
		case r.Format == "npm" && r.Upstream == "internal":
			npmInternal = append(npmInternal, r.Family)
		case r.Format == "npm":
			npmPublic = append(npmPublic, r.Family)
		case r.Format != "pypi":
		case r.Upstream == "internal":
			internalFamilies = append(internalFamilies, r.Family)
		default:
			public = append(public, r.Family)
		}
	}
	in.public = fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: public, Raw: true})
	in.internal = fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: internalFamilies,
		Username: internalUser, Password: internalPassword,
	})
	in.npmPublic = fixture.StartNPM(t, fixture.NPMOptions{Families: npmPublic})
	in.npmInternal = fixture.StartNPM(t, fixture.NPMOptions{Families: npmInternal, Scope: npmInternalScope, Token: npmToken})
	// Registry 1 is Docker Hub as a mirror meets it: the library/ namespace,
	// the Docker media types, anonymous Bearer tokens from a realm, blobs
	// redirected to a CDN on another host, and the pull budget in headers.
	// Registry 2 is a private registry, the company's Nexus say: OCI media
	// types and Basic credentials on every request. Both serve every family,
	// so that one image can be pulled through two repos (OCI spec §6.1).
	in.registries = map[string]*fixture.Registry{
		"1": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, LibraryPrefix: true, DockerMediaTypes: true,
			Bearer: true, BlobRedirect: true, RateLimit: &fixture.RateLimit{Limit: 100, Remaining: 90},
		}),
		"2": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, Username: registryUser, Password: registryPassword,
		}),
	}

	dir := t.TempDir()
	in.data = filepath.Join(dir, "data")
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(cfgPath, []byte(in.configFile(in.data)), 0o644); err != nil {
		t.Fatal(err)
	}
	// The harness reads the same file the binary does, for the repos the
	// guides are rendered with. The credentials are handed over explicitly
	// rather than put in this process's environment: only the child needs
	// them.
	cfg, err := config.Load(config.Options{Path: cfgPath, Getenv: func(name string) (string, bool) {
		switch name {
		case passwordEnv:
			return internalPassword, true
		case registryEnv:
			return registryPassword, true
		case npmTokenEnv:
			return npmToken, true
		}
		return os.LookupEnv(name)
	}})
	if err != nil {
		t.Fatalf("the generated configuration is not valid: %v", err)
	}
	in.cfg = cfg
	for _, r := range cfg.Repos {
		in.byName[r.Name] = r
		if r.Format != "oci" {
			in.repo[r.Format] = r
		}
	}

	in.reg = newGuides()

	in.serve(t, cfgPath)
	// The docker repo's listener is on port 0, like the main one; the guide
	// is rendered for the port it took, as a user's own file would name it.
	in.byName["docker"].Listen = net.JoinHostPort("0.0.0.0", in.repoPort)

	// Ruling 7: on Linux the containers share the host's network stack; on
	// macOS they reach the host by name, and the listener is on 0.0.0.0 for
	// exactly that.
	if runtime.GOOS == "linux" {
		in.netArgs = []string{"--network", "host"}
		in.host = "http://" + in.addr
	} else {
		in.netArgs = []string{"--add-host=host.docker.internal:host-gateway"}
		_, port, _ := net.SplitHostPort(in.addr)
		in.host = "http://host.docker.internal:" + port
	}
	t.Logf("KissMirror on %s; containers reach it at %s", in.addr, in.host)
	return in
}

// configFile is the instance of spec §13.1: one pypi repo whose pinned,
// Nexus-like upstream comes first and whose public upstream comes second, and
// one raw repo. builtin_repos is off, so nothing here can reach the real
// pypi.org.
//
// The oci repos of OCI spec §5.1 keep their names and presets, with the
// presets' URLs pointed at the fixture registries: the guides are then
// rendered for docker.io and ghcr.io, as users read them, and a client that
// fell back to the real registry would find none of the fixture's images.
// The docker repo has a listener of its own and the pypi repo an alias, which
// are the two Nexus shapes of §4.4. The npm repo of npm spec §9.2 follows.
func (in *instance) configFile(data string) string {
	return fmt.Sprintf(`# Generated by test/e2e. Nothing here reaches the internet.
listen: "0.0.0.0:0"
# Port 0, like the public listener: the default 8081 would collide with
# whatever is already running on the machine, and with a second suite.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
builtin_repos: false
shutdown_drain: 0s
log: { level: info, format: json }
oci: { default_repo: docker }
repos:
  pypi:
    format: pypi
    # The URL an existing Nexus client configuration points at.
    aliases: ["/repository/pypi-all"]
    upstreams:
      # The pinned upstream is first, so that a pinned name never reaches the
      # public one (spec §6.1). Its short ttl is what makes the outage row a
      # real stale-serve.
      - name: internal
        url: %q
        names: ["internal-*"]
        ttl: 1s
        auth:
          username: %q
          password_env: %s
      - name: public
        url: %q
        ttl: 10m
  raw:
    format: raw
    upstreams:
      - name: files
        url: %q
        ttl: 10m
  docker:
    format: oci
    # Nexus's connector port for this repo: port 0 here, like the main
    # listener.
    listen: "0.0.0.0:0"
    upstreams:
      # Tags stay fresh for the length of a row, so that a warm pull asks
      # nothing; the tag row invalidates through the admin API instead.
      - preset: docker.io
        url: %q
        ttl: 10m
  ghcr:
    format: oci
    upstreams:
      - preset: ghcr.io
        url: %q
        ttl: 10m
        auth:
          username: %q
          password_env: %s
`, data, in.internal.SimpleURL(), internalUser, passwordEnv, in.public.SimpleURL(), in.public.RawURL(),
		in.registries["1"].URL(), in.registries["2"].URL(), registryUser, registryEnv) + in.npmRepoConfig()
}

// serve runs the real binary and waits for its health endpoint. The port is
// read from the first log line, because `listen` names port 0.
func (in *instance) serve(t *testing.T, cfgPath string) {
	t.Helper()
	bin := binary(t)
	ctx, cancel := context.WithCancel(context.Background())
	// The suite's data directory is a temporary directory on the machine that
	// runs it, which on macOS is case-insensitive. That is a development
	// machine, which is exactly what the flag is for; the store's own tests
	// are what guard the rule.
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	cmd.Env = append(os.Environ(), passwordEnv+"="+internalPassword, registryEnv+"="+registryPassword, npmTokenEnv+"="+npmToken)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}

	// The first `listening` line is the main listener's, with the admin
	// one's address; one more follows per repo with a listener of its own.
	type listening struct{ Msg, Addr, Admin, Repo string }
	var (
		mu       sync.Mutex
		log      strings.Builder
		done     = make(chan struct{})
		listened = make(chan listening, 1)
		repoLn   = make(chan listening, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			log.WriteString(line)
			log.WriteByte('\n')
			mu.Unlock()
			var rec listening
			if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "listening" {
				continue
			}
			ch := listened
			if rec.Repo != "" {
				ch = repoLn
			}
			select {
			case ch <- rec:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		mu.Lock()
		defer mu.Unlock()
		t.Logf("kissmirror serve log:\n%s", log.String())
	})

	select {
	case rec := <-listened:
		// The wildcard address is where it listens ("[::]:54321" on a
		// dual-stack machine); the harness itself talks to it on loopback.
		_, port, err := net.SplitHostPort(rec.Addr)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", rec.Addr, err)
		}
		in.addr = "127.0.0.1:" + port
		if _, adminPort, err := net.SplitHostPort(rec.Admin); err == nil {
			in.admin = "127.0.0.1:" + adminPort
		} else {
			t.Fatalf("the listening line names no admin listener (%q): the oci rows read `admin blobs`", rec.Admin)
		}
	case <-done:
		// stderr closed before a listening line: the binary refused to start,
		// and the log the cleanup prints says why.
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}
	select {
	case rec := <-repoLn:
		_, port, err := net.SplitHostPort(rec.Addr)
		if err != nil || rec.Repo != "docker" {
			t.Fatalf("the repo listener line %+v is not the docker repo's host:port", rec)
		}
		in.repoPort = port
	case <-done:
		t.Fatal("kissmirror serve exited before the docker repo's own listener was up")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged the docker repo's own listener")
	}
	in.waitHealthy(t)
}

func (in *instance) waitHealthy(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + in.addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// binary is the real binary the matrix runs against: what `make build`
// produced, or KISSMIRROR_BIN.
func binary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	p := filepath.Join(repoRoot(t), "bin", "kissmirror")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is missing: run `make build` first (or set KISSMIRROR_BIN)", p)
	}
	return p
}

// repoRoot walks up from the package directory to the module root, so that
// the suite finds bin/kissmirror and matrix.yaml wherever it is run from.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// fixtureFor is the upstream a row's family lives on.
func (in *instance) fixtureFor(r *Row) *fixture.Upstream {
	if r.Upstream == "internal" {
		return in.internal
	}
	return in.public
}

// stopInternalUpstream takes the pinned upstream down, once, for the outage
// row of spec §13.1.
func (in *instance) stopInternalUpstream(t *testing.T) {
	in.stopInternal.Do(func() {
		t.Log("stopping the internal fixture: what follows must be answered from the cache")
		in.internal.Stop()
	})
}

// dockerAvailable reports whether this machine can run the matrix. Without
// docker the suite is skipped, unless KISSMIRROR_E2E_REQUIRE says that a
// machine without docker is a failure (spec §13.1).
func dockerAvailable() (bool, string) {
	if _, err := exec.LookPath("docker"); err != nil {
		return false, "docker is not on PATH"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return false, fmt.Sprintf("docker info failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return true, strings.TrimSpace(string(out))
}
```

Replace `test/e2e/rows_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// workDir is where a row's snippets, its requirements files and its downloads
// live inside the container. It is under /tmp because several of the images
// run as a user who owns nothing else.
const workDir = "/tmp/km"

// vars is what a row's script and build arguments are rendered with: the
// instance as the container sees it, and the row's own projects.
type vars struct {
	Host     string // scheme://host:port
	HostPort string // host:port
	Hostname string // host, without the port: what pip trusts
	Index    string // the pypi index-url
	RawBase  string // scheme://host:port/raw
	Example  string // the path every raw guide downloads
	Large    string // the raw path with a few megabytes behind it
	LargeLen int

	Family                  string
	App, Lib, Core          string
	AppMod, LibMod, CoreMod string
	AppVersion              string
	Work                    string

	// The oci rows' images, as their registry names them: <family>/app,
	// <family>/base, the one-segment <family> and docker/<family>, with
	// the latter's index digest; the digest app:latest has when the row
	// starts and the one a moved tag points at; the host's own platform and
	// the other one of the two every image carries.
	Image, BaseImage, SingleImage   string
	NamespaceImage, NamespaceDigest string
	IndexDigest, MovedDigest        string
	Platform, OtherPlatform         string

	// The npm rows' registry, the repo's URL with its slash as the guides
	// write it, and the row's packages (npm spec §9.2): the app, the
	// library it depends on, the core and the scoped util below that, the
	// app's newest version, and the project a row installs them into.
	Registry                         string
	NPMApp, NPMLib, NPMCore, NPMUtil string
	NPMAppVersion                    string
	PackageJSON, Lockfile            string
}

func (in *instance) varsFor(r *Row) vars {
	host, _ := in.hostFor(r)
	hostPort := strings.TrimPrefix(host, "http://")
	app, lib, core := r.Family+"-app", r.Family+"-lib", r.Family+"-core"
	hostname, _, _ := net.SplitHostPort(hostPort)
	v := vars{
		Host: host, HostPort: hostPort, Hostname: hostname,
		Index:    in.host + "/pypi/simple/",
		RawBase:  in.host + "/raw",
		Example:  fixture.RawExamplePath,
		Large:    fixture.RawLargePath,
		LargeLen: len(in.public.Blob(fixture.RawLargePath)),
		Family:   r.Family,
		App:      app, Lib: lib, Core: core,
		AppMod: mod(app), LibMod: mod(lib), CoreMod: mod(core),
		Work: workDir,
	}
	if r.Format == "npm" {
		reg, n := in.npmFor(r), npmNames(r)
		v.Registry = host + "/npm/"
		v.NPMApp, v.NPMLib, v.NPMCore, v.NPMUtil = n.App, n.Lib, n.Core, n.Util
		v.NPMAppVersion = reg.Package(n.App).Latest().Version
		v.PackageJSON, v.Lockfile = reg.PackageJSON(r.Family), reg.Lockfile(r.Family)
		return v
	}
	if r.Format == "oci" {
		reg := in.registries[r.Registry]
		v.Image, v.BaseImage, v.SingleImage = fixture.AppName(r.Family), fixture.BaseName(r.Family), r.Family
		v.NamespaceImage = fixture.DockerNamespaceName(r.Family)
		v.NamespaceDigest = reg.Image(v.NamespaceImage, "latest").Index.Digest
		v.IndexDigest = reg.Image(v.Image, "latest").Index.Digest
		if r.MoveTag != nil {
			v.MovedDigest = reg.Image(r.Family+"/"+r.MoveTag.Image, r.MoveTag.To).Index.Digest
		}
		v.Platform, v.OtherPlatform = nativePlatform(), otherPlatform()
		return v
	}
	if p := in.fixtureFor(r).Project(app); p != nil {
		v.AppVersion = p.Dists[len(p.Dists)-1].Version
	}
	return v
}

func mod(project string) string { return strings.ReplaceAll(project, "-", "_") }

// render is how a row's own text reaches the container: the same templating
// the guides use, with the instance's values.
func render(t *testing.T, what, body string, v vars) string {
	t.Helper()
	tmpl, err := template.New(what).Option("missingkey=error").Parse(body)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, v); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return b.String()
}

// snippets renders the row's snippets exactly as the instance publishes them
// (spec §2: what is documented is what is tested).
func (in *instance) snippets(t *testing.T, r *Row) map[string]guides.Snippet {
	t.Helper()
	host, _ := in.hostFor(r)
	out := map[string]guides.Snippet{}
	for _, s := range r.Snippets {
		env, id := r.snippetEnv(s)
		snip, err := in.reg.Snippet(env, id, guides.DataForHost(host, in.repoFor(t, r, s), "docker"))
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", env, id, err)
		}
		out[s] = snip
	}
	return out
}

// repoFor is the repo a snippet of a row is rendered for: the one of its
// format, or for an oci row the one it names.
func (in *instance) repoFor(t *testing.T, r *Row, snippet string) *config.Repo {
	t.Helper()
	repo := in.repo[r.Format]
	if r.Format == "oci" {
		repo = in.byName[r.snippetRepo(snippet)]
	}
	if repo == nil {
		t.Fatalf("row %s: no repo for snippet %q in the configuration", r.ID, snippet)
	}
	return repo
}

// checkBlock is the guide's "how to check that traffic goes through
// KissMirror" (§11.7). The raw guides write it as shell, so a row can run it.
func (in *instance) checkBlock(t *testing.T, r *Row) string {
	t.Helper()
	host, _ := in.hostFor(r)
	g, err := in.reg.Render(r.Format, r.GuideEnv, guides.DataForHost(host, in.repoFor(t, r, ""), "docker"))
	if err != nil {
		t.Fatalf("guide %s/%s: %v", r.Format, r.GuideEnv, err)
	}
	return g.Check
}

// prelude writes into the container everything the row's script expects: the
// snippet bodies under their identifiers, a requirements file, and the
// hash-pinned requirements of the --require-hashes case. Snippets go in
// through a quoted here-document, so the shell never expands a $ that belongs
// to the snippet.
func (in *instance) prelude(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "mkdir -p %s/snippets\ncd %s\n", workDir, workDir)
	for _, s := range r.Snippets {
		heredoc(&b, workDir+"/snippets/"+snippetFile(r, s), snips[s].Body+"\n")
	}
	if r.Check {
		heredoc(&b, workDir+"/snippets/check.sh", in.checkBlock(t, r)+"\n")
	}
	if r.Format == "pypi" {
		heredoc(&b, workDir+"/requirements.txt", v.App+"\n")
		heredoc(&b, workDir+"/requirements-hashes.txt", in.hashedRequirements(t, r, v))
	}
	if r.Format == "npm" {
		heredoc(&b, workDir+"/package.json", v.PackageJSON)
		if r.Lockfile {
			heredoc(&b, workDir+"/package-lock.json", v.Lockfile)
		}
	}
	for s, where := range r.Place {
		if _, ok := snips[s]; !ok {
			t.Fatalf("row %s places snippet %q, which it does not run", r.ID, s)
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\ncp %s/snippets/%s %s\n", where, workDir, snippetFile(r, s), where)
	}
	if r.Setup != "" {
		b.WriteString(render(t, r.ID+".setup", r.Setup, v) + "\n")
	}
	return b.String()
}

// snippetFile is the name a snippet's body is written under in the
// container: its identifier, without the environment a row may prefix it
// with.
func snippetFile(r *Row, s string) string {
	_, id := r.snippetEnv(s)
	return id
}

// hashedRequirements pins every project of the row's family to a version and
// a sha256, which is what `pip install --require-hashes` demands: the whole
// graph, transitively, or it refuses to install anything.
func (in *instance) hashedRequirements(t *testing.T, r *Row, v vars) string {
	t.Helper()
	u := in.fixtureFor(r)
	var b strings.Builder
	for _, name := range []string{v.App, v.Lib, v.Core} {
		p := u.Project(name)
		if p == nil {
			t.Fatalf("the fixture has no project %q", name)
		}
		d := p.Dists[len(p.Dists)-1]
		fmt.Fprintf(&b, "%s==%s \\\n    --hash=sha256:%s\n", d.Project, d.Version, d.SHA256)
	}
	return b.String()
}

// heredoc writes a file whose content is taken literally.
func heredoc(b *strings.Builder, path, body string) {
	fmt.Fprintf(b, "cat > %s <<'KM_EOF_%d'\n%sKM_EOF_%d\n", path, len(body), body, len(body))
}

// projects are the fixture paths a row's assertions are counted over: its own
// three projects and nothing else, so that rows can run in parallel.
func (v vars) pagePaths() []string {
	return []string{fixture.PagePath(v.App), fixture.PagePath(v.Lib), fixture.PagePath(v.Core)}
}

func (v vars) packagePrefixes() []string {
	return []string{fixture.PackagePrefix(v.App), fixture.PackagePrefix(v.Lib), fixture.PackagePrefix(v.Core)}
}

func (v vars) wheels(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && !strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) metadata(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) pages(c fixture.Counts) int {
	n := 0
	for _, p := range v.pagePaths() {
		n += c[p]
	}
	return n
}

func (v vars) underPackages(p string) bool {
	for _, prefix := range v.packagePrefixes() {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// assertFixture checks what the client made KissMirror ask the upstream: a
// cold install downloads, a warm one does not (acceptance criterion 1), and
// PEP 658 metadata is used where it is advertised.
func assertFixture(t *testing.T, r *Row, v vars, first, last, total fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture
	if n := v.wheels(first); n < f.WheelsFirstMin {
		t.Errorf("the first run made the fixture serve %d distribution files, want at least %d (%v)",
			n, f.WheelsFirstMin, first.Paths())
	}
	if f.WheelsLast != nil {
		if n := v.wheels(last); n != *f.WheelsLast {
			t.Errorf("the last run made the fixture serve %d distribution files, want %d (%v)",
				n, *f.WheelsLast, last.Paths())
		}
	}
	if n := v.metadata(total); n < f.MetadataMin {
		t.Errorf("the fixture served %d PEP 658 .metadata documents, want at least %d (%v)",
			n, f.MetadataMin, total.Paths())
	}
	if n := v.pages(total); n < f.PagesMin {
		t.Errorf("the fixture served %d project pages, want at least %d (%v)", n, f.PagesMin, total.Paths())
	}
}
```

Replace `test/e2e/matrix_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// The matrix is data (spec §13.1): a row names an image pinned by digest, the
// guide snippets it runs, the shell that runs them and what must be true
// afterwards. Nothing about a client lives in Go; adding a distribution
// release is a row.

// Matrix is test/e2e/matrix.yaml.
type Matrix struct {
	Rows []*Row `yaml:"rows"`
}

// Row is one client.
type Row struct {
	ID    string `yaml:"id"`
	Title string `yaml:"title"`
	// Kind is how the row is executed: "run" (docker run, the common case),
	// "build" (docker build, for the Dockerfile snippets) or "ci" (a CI
	// snippet: parsed, then its variables and commands run in the image).
	Kind  string `yaml:"kind"`
	Tier  string `yaml:"tier"` // "quick" or "full"
	Image string `yaml:"image"`
	Tag   string `yaml:"tag"`
	// Digest pins the image. It is the manifest-list digest, so that the row
	// is the same image on every architecture. The tag and the date it was
	// taken are in the comment next to it.
	Digest string `yaml:"digest"`
	// Network, when not empty, says why this row needs the network at run
	// time (a package installed from a distribution repository). Such a row
	// never belongs to the quick tier.
	Network string `yaml:"network"`

	Entrypoint string   `yaml:"entrypoint"` // the shell, overriding the image's entrypoint
	User       string   `yaml:"user"`       // docker run --user
	Env        []string `yaml:"env"`        // docker run -e

	// Privileged is docker run --privileged: the rows that start a daemon of
	// their own inside the container (dockerd, containerd, podman, BuildKit).
	Privileged bool `yaml:"privileged"`
	// Edge marks the edge column (npm spec §9.2): a client's nightly build,
	// which runs only when KISSMIRROR_E2E_EDGE=1 says so and never blocks
	// anything else. It is never quick.
	Edge bool `yaml:"edge"`
	// Arch, when set, is the only architecture the row runs on ("amd64" or
	// "arm64"): a client published for one architecture only. Elsewhere the
	// harness skips it and says why, rather than the row being deleted.
	Arch string `yaml:"arch"`

	Format   string `yaml:"format"` // "pypi", "raw", "oci" or "npm"
	GuideEnv string `yaml:"guide"`  // the guide environment
	// Snippets are the snippet identifiers this row runs, from the row's
	// guide, or "<env>/<id>" for a snippet of another guide of the same
	// format: a Dockerfile built by BuildKit needs BuildKit's configuration
	// as well as the Dockerfile.
	Snippets []string          `yaml:"snippets"`
	Place    map[string]string `yaml:"place"` // snippet -> where its body belongs in the container
	Check    bool              `yaml:"check"` // also run the guide's "how to check" block

	// Repo is the oci repo the row's snippets are rendered for (default
	// docker); SnippetRepos names another for one snippet, since a row may
	// configure Docker Hub through one repo and pull through another.
	Repo         string            `yaml:"repo"`
	SnippetRepos map[string]string `yaml:"snippet_repos"`
	// Registry is which fixture registry of an oci row the assertions read:
	// "1" (the default), the Docker-Hub-like one behind the docker repo, or
	// "2", the private one behind the ghcr repo. Both serve every family.
	Registry string `yaml:"registry"`
	// MoveTag moves a tag of the row's family on its registry after the first
	// run, and invalidates the mirror's copy of it through the admin API:
	// the tag-freshness row of OCI spec §6.3.
	MoveTag *MoveTag `yaml:"move_tag"`

	// Family is the fixture project family this row installs; it defaults to
	// the row's id, so that rows can run in parallel and still assert what
	// their own client made the fixture serve.
	Family string `yaml:"family"`
	// Upstream is which fixture holds the family: "public" (the default) or
	// "internal" (the pinned, Nexus-like one; for npm, the registry pinned to
	// the @km-internal scope).
	Upstream string `yaml:"upstream"`
	// Lockfile (npm) writes the family's package-lock.json beside its
	// package.json, with every resolved URL on registry.npmjs.org: the
	// lockfile a developer outside the network commits (npm spec §4.3).
	Lockfile bool `yaml:"lockfile"`
	// StopInternal stops the internal fixture after the first run: the
	// pinning test of spec §13.1 asserts that a warm install still succeeds
	// and that the public fixture is never asked for a pinned name.
	StopInternal bool `yaml:"stop_internal"`

	Runs   int     `yaml:"runs"` // how many times the script runs; default 1
	Setup  string  `yaml:"setup"`
	Script string  `yaml:"script"`
	Bases  []*Base `yaml:"bases"` // images a snippet names itself (FROM, a CI image)

	Build  Build  `yaml:"build"`
	CI     CI     `yaml:"ci"`
	Assert Assert `yaml:"assert"`
}

// Base is an image a snippet names in its own text. The matrix records its
// digest so that the bot that bumps digests sees it, and the harness checks
// that the snippet still names it: a guide whose image tag drifts away from
// the matrix is exactly what spec §2 refuses.
type Base struct {
	Ref    string `yaml:"ref"`
	Digest string `yaml:"digest"`
}

// MoveTag points <image>:<tag> of the row's family at what <to>, another tag
// of the same image, points at.
type MoveTag struct {
	Image string `yaml:"image"` // "app" or "base"
	Tag   string `yaml:"tag"`
	To    string `yaml:"to"`
}

// Build describes a "docker build" row.
type Build struct {
	Dockerfile string            `yaml:"dockerfile"` // the snippet id whose body is the Dockerfile
	Args       map[string]string `yaml:"args"`       // --build-arg, templated
	Context    map[string]string `yaml:"context"`    // extra files in the build context, templated
	RunAfter   string            `yaml:"run_after"`  // a command run in the built image
}

// CI describes a CI snippet row.
type CI struct {
	Flavour string `yaml:"flavour"` // gitlab, github, jenkins
	Image   string `yaml:"image"`   // the image the snippet itself names
}

// Assert is what must hold after the row ran.
type Assert struct {
	Exit           int      `yaml:"exit"`
	StdoutContains []string `yaml:"stdout_contains"`
	StdoutAbsent   []string `yaml:"stdout_absent"`
	// LastContains is what the last run alone must print: after a tag moved,
	// the new digest.
	LastContains []string       `yaml:"last_stdout_contains"`
	Fixture      Fixture        `yaml:"fixture"`
	Registry     RegistryAssert `yaml:"registry"`
	// Metrics are series of /_metrics that must hold a value once the row
	// ran: the rate-limit gauges of OCI spec §7.3.
	Metrics []MetricAssert `yaml:"metrics"`
}

// RegistryAssert is what an oci row made the fixture registries serve,
// counted over the row's own family only (its app, base and one-segment
// images), so that rows do not see each other's traffic.
type RegistryAssert struct {
	// RequestsFirstMin is the least number of requests the first run made the
	// row's registry answer: a cold pull really went upstream.
	RequestsFirstMin int `yaml:"requests_first_min"`
	// RequestsLast is how many the last run may make it answer, HEADs
	// included. Zero is the warm pull of acceptance criterion 1.
	RequestsLast *int `yaml:"requests_last"`
	// BlobRequestsPerLayer is how many times every blob the row's registry
	// served was downloaded from it, over the whole row: 1 is "one upstream
	// download per blob" (criteria 1 and 3).
	BlobRequestsPerLayer int `yaml:"blob_requests_per_layer"`
	// Platforms are the platform manifests the registry served, exactly:
	// "native" is the host's own. The mirror never picks a platform
	// (OCI spec §8), so no other one may have been asked for.
	Platforms []string `yaml:"platforms"`
	// IndexRequests is how many times an index of the family was downloaded,
	// by tag or by digest (criterion 5: once).
	IndexRequests *int `yaml:"index_requests"`
	// HeadRevalidations is how many HEADs of a tag the registry answered
	// (criterion 6: one per moved tag).
	HeadRevalidations *int `yaml:"head_revalidations"`
	// TokenRequests is how many tokens were issued per scope the row used
	// (OCI spec §7.1: one, then the cache).
	TokenRequests *int `yaml:"token_requests"`
	// CDNSawAuth is whether the blob CDN of registry 1 was ever sent an
	// Authorization header (OCI spec §7.2: never).
	CDNSawAuth *bool `yaml:"cdn_saw_auth"`
	// References is how many references `admin blobs` must report for every
	// blob the row's registry served, each stored once under blobs/
	// (criterion 4: two, through two repos).
	References int `yaml:"references"`
	// OtherRegistryBlobs is how many blobs of the family the other registry
	// served: zero when the store already held them (dedup, OCI spec §6.1).
	OtherRegistryBlobs *int `yaml:"other_registry_blobs"`
}

// MetricAssert is one series of /_metrics: the family and label fragments
// it must carry, and its value.
type MetricAssert struct {
	Name   string   `yaml:"name"`
	Labels []string `yaml:"labels"`
	Value  float64  `yaml:"value"`
}

// Fixture is what the upstream must have been asked, counted over the row's
// own projects only, so that rows do not see each other's traffic.
type Fixture struct {
	// WheelsFirstMin is the least number of distribution files the first run
	// must have made the fixture serve: a cold install really downloaded.
	WheelsFirstMin int `yaml:"wheels_first_min"`
	// WheelsLast is how many the last run may make it serve. Zero is the warm
	// install of acceptance criterion 1.
	WheelsLast *int `yaml:"wheels_last"`
	// MetadataMin is the least number of PEP 658 .metadata documents the
	// fixture must have served: the client used them.
	MetadataMin int `yaml:"metadata_min"`
	PagesMin    int `yaml:"pages_min"`

	// The npm rows' counterparts, over the row's own packages (npm spec
	// §9.2): the tarballs the first run made the registry serve, the
	// tarballs the last run may make it serve (zero is "hits only"), the
	// documents it served in all, and the documents the last run may make
	// it serve (zero is criterion 4: npm view and dist-tag ls answered from
	// the cache).
	TarballsFirstMin int  `yaml:"tarballs_first_min"`
	TarballsLast     *int `yaml:"tarballs_last"`
	DocumentsMin     int  `yaml:"documents_min"`
	DocumentsLast    *int `yaml:"documents_last"`
}

func loadMatrix(path string) (*Matrix, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	var m Matrix
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, r := range m.Rows {
		if err := r.normalise(); err != nil {
			return nil, fmt.Errorf("%s: row %q: %w", path, r.ID, err)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("%s: duplicate row id %q", path, r.ID)
		}
		seen[r.ID] = true
	}
	return &m, nil
}

func (r *Row) normalise() error {
	if r.ID == "" || r.Image == "" || r.Digest == "" {
		return fmt.Errorf("id, image and digest are required")
	}
	if !strings.HasPrefix(r.Digest, "sha256:") {
		return fmt.Errorf("digest %q is not a sha256 digest", r.Digest)
	}
	if r.Kind == "" {
		r.Kind = "run"
	}
	if r.Tier == "" {
		r.Tier = "full"
	}
	if r.Runs == 0 {
		r.Runs = 1
	}
	if r.Family == "" {
		r.Family = r.ID
	}
	if r.Upstream == "" {
		r.Upstream = "public"
	}
	if r.Entrypoint == "" {
		r.Entrypoint = "/bin/sh"
	}
	switch r.Kind {
	case "run", "build", "ci":
	default:
		return fmt.Errorf("kind %q is not run, build or ci", r.Kind)
	}
	if r.Tier == "quick" && r.Network != "" {
		return fmt.Errorf("a row that needs the network at run time cannot be quick")
	}
	if r.Tier == "quick" && r.Edge {
		return fmt.Errorf("the edge column cannot be quick")
	}
	if r.Lockfile && r.Format != "npm" {
		return fmt.Errorf("lockfile is for npm rows")
	}
	switch r.Upstream {
	case "public", "internal":
	default:
		return fmt.Errorf("upstream %q is not public or internal", r.Upstream)
	}
	switch r.Arch {
	case "", "amd64", "arm64":
	default:
		return fmt.Errorf("arch %q is not amd64 or arm64", r.Arch)
	}
	if r.Format != "oci" {
		if r.Repo != "" || r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
			return fmt.Errorf("repo, registry, snippet_repos and move_tag are for oci rows")
		}
		return nil
	}
	// The family is an image name's first segment on both registries.
	if !familyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not an image name segment", r.Family)
	}
	if r.Repo == "" {
		r.Repo = "docker"
	}
	if r.Registry == "" {
		r.Registry = "1"
	}
	if r.Registry != "1" && r.Registry != "2" {
		return fmt.Errorf("registry %q is not 1 or 2", r.Registry)
	}
	for s := range r.SnippetRepos {
		if !slices.Contains(r.Snippets, s) {
			return fmt.Errorf("snippet_repos names %q, which the row does not run", s)
		}
	}
	return nil
}

// familyRE is one segment of an image name (OCI spec §4.2).
var familyRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// snippetEnv splits a snippet of the row into its guide environment and its
// identifier: "<env>/<id>" names another guide, a bare id the row's own.
func (r *Row) snippetEnv(s string) (env, id string) {
	if env, id, ok := strings.Cut(s, "/"); ok {
		return env, id
	}
	return r.GuideEnv, s
}

// snippetRepo is the repo a snippet of an oci row is rendered for.
func (r *Row) snippetRepo(s string) string {
	if repo := r.SnippetRepos[s]; repo != "" {
		return repo
	}
	return r.Repo
}

// Ref is the image as docker must be asked for it: pinned by digest, with the
// tag kept in the matrix's comment for the humans and the bot.
func (r *Row) Ref() string { return r.Image + "@" + r.Digest }

// TagRef is the image as its tag names it, which is what a snippet writes in
// a FROM line.
func (r *Row) TagRef() string { return r.Image + ":" + r.Tag }
```

Replace `test/e2e/oci_test.go`:

```go
//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The oci rows of OCI spec §10. What a client made KissMirror ask the fixture
// registries is counted over the row's own family (its app, base and
// one-segment images), and what the store holds is read through the admin
// API, the way an operator reads it with `kissmirror admin blobs`.

// hostFor is how a row's container reaches the instance, and the arguments
// that make it so (ruling 7). A row that starts a daemon of its own inside
// its container is never on the host's network, even on Linux: a dockerd
// that shares the host's network namespace would take over the host's own
// bridge and firewall rules. It reaches the instance through the host
// gateway instead, which is what every row does on macOS.
func (in *instance) hostFor(r *Row) (string, []string) {
	if runtime.GOOS == "linux" && r.Privileged {
		_, port, _ := net.SplitHostPort(in.addr)
		return "http://host.docker.internal:" + port, []string{"--add-host=host.docker.internal:host-gateway"}
	}
	return in.host, in.netArgs
}

// nativePlatform is the host's own platform, which is what a client pulls
// when it is not told otherwise; otherPlatform is the other one every
// fixture image carries.
func nativePlatform() string { return "linux/" + runtime.GOARCH }

func otherPlatform() string {
	for _, p := range fixture.Platforms {
		if p != nativePlatform() {
			return p
		}
	}
	return ""
}

// snapshotter is a fixture whose requests a row counts.
type snapshotter interface{ Snapshot() fixture.Counts }

// countsFor is the fixture a row's assertions are counted on.
func (in *instance) countsFor(r *Row) snapshotter {
	switch r.Format {
	case "oci":
		return in.registries[r.Registry]
	case "npm":
		return in.npmFor(r)
	}
	return in.fixtureFor(r)
}

// otherRegistry is the registry an oci row's assertions are not about.
func (in *instance) otherRegistry(r *Row) *fixture.Registry {
	if r.Registry == "1" {
		return in.registries["2"]
	}
	return in.registries["1"]
}

// moveTag is the tag-freshness step of OCI spec §6.3: the registry points
// the tag at another index, and the mirror's copy of the tag is invalidated
// through the admin API so that the next pull revalidates it now rather than
// at the end of its ttl.
func (in *instance) moveTag(t *testing.T, r *Row) {
	t.Helper()
	reg := in.registries[r.Registry]
	name := r.Family + "/" + r.MoveTag.Image
	to := reg.Image(name, r.MoveTag.To)
	if to == nil {
		t.Fatalf("row %s: the registry has no %s:%s to move %s to", r.ID, name, r.MoveTag.To, r.MoveTag.Tag)
	}
	if err := reg.MoveTag(name, r.MoveTag.Tag, to.Index.Digest); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The tag object's key: tags/<name>/-/<tag>, the "-" keeping a longer
	// image name from ever colliding with a tag's file (OCI spec §6.3, as
	// the Plan E fix wave amends it).
	res, err := admin.New(in.admin).Invalidate(ctx, admin.InvalidateRequest{
		Repo: registryRepos[r.Registry], Glob: "tags/" + name + "/-/" + r.MoveTag.Tag,
	}, true)
	if err != nil {
		t.Fatalf("invalidating %s:%s: %v", name, r.MoveTag.Tag, err)
	}
	if res.Invalidated != 1 {
		t.Fatalf("invalidating %s:%s touched %d objects, want the one tag", name, r.MoveTag.Tag, res.Invalidated)
	}
	t.Logf("moved %s:%s to %s and invalidated the mirror's tag", name, r.MoveTag.Tag, to.Index.Digest)
}

// family is what one registry serves of a row's family, indexed for the
// assertions.
type family struct {
	names     []string          // app, base, the one-segment and the docker/ images, as served
	platforms map[string]string // platform manifest digest -> os/arch
	indexes   map[string]bool   // index digests
	sizes     map[string]int    // blob digest -> size
}

func familyOf(reg *fixture.Registry, f string) family {
	fam := family{
		names:     []string{fixture.AppName(f), fixture.BaseName(f), reg.SingleName(f), fixture.DockerNamespaceName(f)},
		platforms: map[string]string{}, indexes: map[string]bool{}, sizes: map[string]int{},
	}
	for _, name := range fam.names {
		for _, tag := range []string{"latest", "1.0", "2.0"} {
			im := reg.Image(name, tag)
			if im == nil {
				continue
			}
			fam.indexes[im.Index.Digest] = true
			for _, p := range im.Platforms {
				fam.platforms[p.Manifest.Digest] = p.Platform
				for _, b := range p.Blobs() {
					fam.sizes[b.Digest] = len(b.Bytes)
				}
			}
		}
	}
	return fam
}

// route splits a count's key into its method and the name, kind and
// reference of a distribution path of the family; ok is false for a key
// that is not one (a refusal, a token, another family).
func (fam family) route(key string) (method, name, kind, ref string, ok bool) {
	method = http.MethodGet
	if rest, found := strings.CutPrefix(key, "HEAD "); found {
		method, key = http.MethodHead, rest
	}
	for _, n := range fam.names {
		rest, found := strings.CutPrefix(key, "/v2/"+n+"/")
		if !found {
			continue
		}
		kind, ref, _ = strings.Cut(rest, "/")
		// The one-segment name is a prefix of two others ("f/" of
		// "f/app/…"): the kind is what tells them apart.
		switch kind {
		case "manifests", "blobs", "tags":
			return method, n, kind, ref, true
		}
	}
	return "", "", "", "", false
}

// requests is how many requests of the family a registry answered, HEADs
// included and refusals for want of a token not.
func (fam family) requests(c fixture.Counts) int {
	n := 0
	for k, v := range c {
		if _, _, _, _, ok := fam.route(k); ok {
			n += v
		}
	}
	return n
}

// blobGets is how many times each blob of the family was downloaded.
func (fam family) blobGets(c fixture.Counts) map[string]int {
	out := map[string]int{}
	for k, v := range c {
		if method, _, kind, ref, ok := fam.route(k); ok && method == http.MethodGet && kind == "blobs" {
			out[ref] += v
		}
	}
	return out
}

// usedNames are the family's names the registry answered anything for.
func (fam family) usedNames(c fixture.Counts) []string {
	seen := map[string]bool{}
	for k := range c {
		if _, name, _, _, ok := fam.route(k); ok {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// assertRegistry checks what an oci row made the fixture registries serve
// and what the store holds afterwards.
func (in *instance) assertRegistry(t *testing.T, r *Row, first, last, total, otherTotal fixture.Counts) {
	t.Helper()
	a := r.Assert.Registry
	reg := in.registries[r.Registry]
	fam := familyOf(reg, r.Family)

	if n := fam.requests(first); n < a.RequestsFirstMin {
		t.Errorf("the first run made registry %s answer %d requests of the family, want at least %d (%v)",
			r.Registry, n, a.RequestsFirstMin, first.Paths())
	}
	if a.RequestsLast != nil {
		if n := fam.requests(last); n != *a.RequestsLast {
			t.Errorf("the last run made registry %s answer %d requests of the family, want %d (%v)",
				r.Registry, n, *a.RequestsLast, last.Paths())
		}
	}
	gets := fam.blobGets(total)
	if a.BlobRequestsPerLayer > 0 {
		if len(gets) == 0 {
			t.Errorf("registry %s served no blob of the family at all (%v)", r.Registry, total.Paths())
		}
		for d, n := range gets {
			if n != a.BlobRequestsPerLayer {
				t.Errorf("blob %s was downloaded %d times from registry %s, want %d", d, n, r.Registry, a.BlobRequestsPerLayer)
			}
		}
	}

	// Platform manifests are counted per name: the same bytes under two
	// names are two objects of the mirror, each downloaded once.
	type manifestRef struct{ name, digest string }
	manifests, indexes, heads := map[manifestRef]int{}, 0, 0
	for k, v := range total {
		method, name, kind, ref, ok := fam.route(k)
		if !ok || kind != "manifests" {
			continue
		}
		byDigest := strings.HasPrefix(ref, "sha256:")
		switch {
		case method == http.MethodHead && !byDigest:
			heads += v
		case method != http.MethodGet:
		case !byDigest || fam.indexes[ref]:
			indexes += v
		default:
			manifests[manifestRef{name, ref}] += v
		}
	}
	if len(a.Platforms) > 0 {
		want := make([]string, 0, len(a.Platforms))
		for _, p := range a.Platforms {
			switch p {
			case "native":
				p = nativePlatform()
			case "other":
				p = otherPlatform()
			}
			want = append(want, p)
		}
		var got []string
		for m, n := range manifests {
			p := fam.platforms[m.digest]
			if !slices.Contains(got, p) {
				got = append(got, p)
			}
			if n != 1 {
				t.Errorf("the %s manifest %s@%s was downloaded %d times, want once: it is immutable", p, m.name, m.digest, n)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("registry %s served the platform manifests of %v, want exactly %v: the mirror never picks a platform",
				r.Registry, got, want)
		}
	}
	if a.IndexRequests != nil && indexes != *a.IndexRequests {
		t.Errorf("an index of the family was downloaded %d times, want %d (%v)", indexes, *a.IndexRequests, total.Paths())
	}
	if a.HeadRevalidations != nil && heads != *a.HeadRevalidations {
		t.Errorf("registry %s answered %d HEADs of a tag, want %d (%v)", r.Registry, heads, *a.HeadRevalidations, total.Paths())
	}
	if a.TokenRequests != nil {
		for _, name := range fam.usedNames(total) {
			if n := total[fixture.TokenKey(fixture.Scope(name))]; n != *a.TokenRequests {
				t.Errorf("the token realm issued %d tokens for %s, want %d: tokens are cached per scope",
					n, fixture.Scope(name), *a.TokenRequests)
			}
		}
	}
	if a.CDNSawAuth != nil {
		if got := in.registries["1"].CDNSawAuth(); got != *a.CDNSawAuth {
			t.Errorf("the blob CDN saw an Authorization header: %v, want %v", got, *a.CDNSawAuth)
		}
	}
	if a.OtherRegistryBlobs != nil {
		other := familyOf(in.otherRegistry(r), r.Family)
		n := 0
		for _, v := range other.blobGets(otherTotal) {
			n += v
		}
		if n != *a.OtherRegistryBlobs {
			t.Errorf("the other registry served %d blobs of the family, want %d (%v)", n, *a.OtherRegistryBlobs, otherTotal.Paths())
		}
	}
	if a.References > 0 {
		in.assertReferences(t, gets, fam.sizes, a.References)
	}
}

// assertReferences reads `admin blobs` until every blob the row downloaded
// has the references it should: the index is written behind the requests,
// so the answer is waited for rather than read once. Each blob is also one
// file of the shared tree, of its own size (OCI spec §6.1).
func (in *instance) assertReferences(t *testing.T, downloaded map[string]int, sizes map[string]int, want int) {
	t.Helper()
	var got map[string]admin.Blob
	deadline := time.Now().Add(30 * time.Second)
	for {
		got = in.adminBlobs(t)
		ready := true
		for d := range downloaded {
			if got[strings.TrimPrefix(d, "sha256:")].References != int64(want) {
				ready = false
			}
		}
		if ready || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for d := range downloaded {
		hex := strings.TrimPrefix(d, "sha256:")
		b, ok := got[hex]
		switch {
		case !ok:
			t.Errorf("admin blobs does not list %s", hex)
		case b.References != int64(want):
			t.Errorf("admin blobs gives %s %d references, want %d", hex, b.References, want)
		}
		fi, err := os.Stat(filepath.Join(in.data, "blobs", "sha256", hex))
		switch {
		case err != nil:
			t.Errorf("blob %s is not in the shared tree: %v", hex, err)
		case fi.Size() != int64(sizes[d]):
			t.Errorf("blob %s is %d bytes in the shared tree, the registry served %d", hex, fi.Size(), sizes[d])
		}
	}
}

// adminBlobs is every page of `admin blobs`, by digest.
func (in *instance) adminBlobs(t *testing.T) map[string]admin.Blob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := admin.New(in.admin)
	out := map[string]admin.Blob{}
	after := ""
	for {
		res, err := c.Blobs(ctx, after, 1000, false)
		var ae *admin.Error
		if errors.As(err, &ae) && ae.NotReady() {
			// The index is still being filled; the walk answers meanwhile.
			res, err = c.Blobs(ctx, after, 1000, true)
		}
		if err != nil {
			t.Fatalf("admin blobs: %v", err)
		}
		for _, b := range res.Blobs {
			out[b.Hex] = b
			after = b.Hex
		}
		if len(res.Blobs) < 1000 {
			return out
		}
	}
}

// assertMetrics checks the /_metrics series a row names.
func (in *instance) assertMetrics(t *testing.T, r *Row) {
	t.Helper()
	if len(r.Assert.Metrics) == 0 {
		return
	}
	resp, err := http.Get("http://" + in.addr + "/_metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range r.Assert.Metrics {
		var matched []string
		sum := 0.0
		for _, line := range strings.Split(string(body), "\n") {
			series, value, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok || strings.HasPrefix(series, "#") ||
				(series != want.Name && !strings.HasPrefix(series, want.Name+"{")) {
				continue
			}
			if !containsAll(series, want.Labels) {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil {
				continue
			}
			matched = append(matched, series)
			sum += v
		}
		if len(matched) == 0 {
			t.Errorf("/_metrics has no series %s with %v", want.Name, want.Labels)
			continue
		}
		if sum != want.Value {
			t.Errorf("%v = %g, want %g", matched, sum, want.Value)
		}
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
```

Replace `test/live/live_test.go`:

```go
//go:build live

// Package live is the live end-to-end suite of spec §13.1: the real binary,
// with no configuration file, against the real pypi.org, with pip, uv and
// poetry in containers.
//
//	make e2e-live
//
// It is the acceptance criterion of §13.2 item 1 run as a test: "with no
// configuration file, pip, uv and poetry install a real project of 50 or more
// dependencies, one large wheel included. A second run downloads no file from
// the upstream."
//
// "Downloads no file" is read as bytes: the warm run is allowed the few
// hundred kilobytes of a `simple/` page whose ttl ran out and that changed on
// pypi.org in the meantime, and nothing of the size of a distribution. See
// maxWarmUpstreamBytes.
//
// No configuration file is the point, so the binary is started with `--data`
// alone: the built-in pypi repo and its pypi.org preset are what answer, and
// the listener is the default `:8080` of internal/config/defaults.yaml. On a
// machine where a default port is taken, the binary is given a configuration
// file that moves the two listeners to free ports, as the e2e harness does,
// and sets nothing else: the built-in repos and their presets still answer,
// and the log says which of the two ways the run went.
//
// The clients run the environment variables the guides publish (§11.7,
// internal/format/pypi/guides): PIP_INDEX_URL and PIP_TRUSTED_HOST, and
// UV_DEFAULT_INDEX and UV_INSECURE_HOST, and for Poetry `poetry source add
// --priority=primary`. The images are the offline matrix's own rows, read from
// test/e2e/matrix.yaml by id and pinned by digest, so the dependency bot that
// bumps them bumps this suite too.
//
// It is skipped without the network or without Docker, unless
// KISSMIRROR_E2E_REQUIRE=1 says that such a machine is a failure. It runs
// nightly in CI and never blocks a release (§13.1).
package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// defaultProject is what the suite installs. jupyterlab because:
//   - its dependency graph is 50 to 60 distributions, which is what §13.2
//     item 1 asks for, and they are ordinary packages, not a curated list;
//   - every one of them publishes a wheel for every supported Python, so no
//     container needs a compiler and a failure is the mirror's, not gcc's;
//   - it carries a large wheel of its own (about 11 MiB) plus debugpy and
//     pyzmq, so the run exercises a big download as well as many small ones;
//   - it is a stable, long-lived project on pypi.org: a nightly suite that
//     depends on something fashionable ends up testing the fashion.
//
// KISSMIRROR_LIVE_PROJECT overrides it (a pinned version, or a project whose
// resolution your own upstream is known to serve).
const defaultProject = "jupyterlab"

// minDependencies is the floor of §13.2 item 1.
const minDependencies = 50

// perStep is the timeout of one container. A cold install of jupyterlab
// through a cold mirror pulls tens of megabytes from pypi.org.
const perStep = 20 * time.Minute

// defaultListen and defaultAdminListen are what internal/config/defaults.yaml
// listens on when there is no configuration file. They are repeated here rather
// than imported because the point of the suite is that nothing configures the
// binary.
const (
	defaultListen      = ":8080"
	defaultAdminListen = "127.0.0.1:8081"
)

func TestLive(t *testing.T) {
	requireDocker(t)
	requireNetwork(t)
	in := start(t)

	project := os.Getenv("KISSMIRROR_LIVE_PROJECT")
	if project == "" {
		project = defaultProject
	}
	t.Logf("installing %q through %s", project, in.index())

	for _, c := range clients(t) {
		t.Run(c.name, func(t *testing.T) {
			pull(t, c.name, c.ref)
			// Cold: the mirror has nothing, so it fetches from pypi.org.
			cold := in.metrics(t)
			out := in.run(t, c, project)
			deps := dependencies(t, out)
			if deps < minDependencies {
				t.Errorf("%s installed %d distributions, and §13.2 item 1 wants at least %d: pick a "+
					"bigger KISSMIRROR_LIVE_PROJECT", c.name, deps, minDependencies)
			}
			afterCold := in.metrics(t)
			fetched := upstreamBytes(afterCold) - upstreamBytes(cold)
			if fetched == 0 {
				t.Errorf("the cold run fetched nothing from the upstream: the cache was already warm, "+
					"so the warm assertion below would prove nothing (%s)", c.name)
			}
			t.Logf("%s cold: %d distributions, %s fetched from the upstream in %.0f 2xx answers",
				c.name, deps, humanBytes(fetched), upstream2xx(afterCold)-upstream2xx(cold))

			// Warm: a second, identical container. Every distribution it asks
			// for is in the store, so the mirror must download no file.
			//
			// What is counted is BYTES, not 2xx answers: between the cold run
			// and this one, the ten-minute ttl of a `simple/` page can run out,
			// and a page that changed on pypi.org since (any of the project's
			// ~60 dependencies releasing anything is enough) answers 200 rather
			// than 304. That is metadata being refreshed, which the criterion
			// allows; a nightly that failed on it would be failing on somebody
			// else's release. A distribution is another matter: the smallest
			// wheel in the graph is bigger than the pages put together, so a
			// single file downloaded again lands far above the threshold.
			before := in.metrics(t)
			in.run(t, c, project)
			after := in.metrics(t)
			if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
				t.Errorf("the warm run pulled %s from the upstream, and §13.2 item 1 wants no file downloaded "+
					"(pages are allowed, up to %s).\nupstream requests by class, before: %v\nafter: %v",
					humanBytes(got), humanBytes(maxWarmUpstreamBytes), byClass(before), byClass(after))
			}
			if got := hits(after) - hits(before); got == 0 {
				t.Errorf("the warm run produced no cache hit at all: it did not go through the mirror")
			}
			t.Logf("%s warm: %.0f hits, %s from the upstream, %.0f 2xx and %.0f 304s", c.name,
				hits(after)-hits(before), humanBytes(upstreamBytes(after)-upstreamBytes(before)),
				upstream2xx(after)-upstream2xx(before),
				upstreamClass(after, "304")-upstreamClass(before, "304"))
		})
	}
}

// client is one row of the matrix, reduced to what this suite runs.
type client struct {
	name       string
	ref        string // image@digest
	entrypoint string
	env        []string
	script     string // rendered with the index and the host name
}

// clients reads test/e2e/matrix.yaml and takes the three rows this suite
// drives: the latest pip, uv and poetry. The digests are the matrix's, so the
// bot that bumps them (spec §13.1) bumps the live suite with it.
func clients(t *testing.T) []client {
	t.Helper()
	type row struct {
		ID         string   `yaml:"id"`
		Image      string   `yaml:"image"`
		Digest     string   `yaml:"digest"`
		Entrypoint string   `yaml:"entrypoint"`
		Env        []string `yaml:"env"`
	}
	var m struct {
		Rows []row `yaml:"rows"`
	}
	path := filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	byID := map[string]row{}
	for _, r := range m.Rows {
		byID[r.ID] = r
	}
	want := []struct {
		id, name, script string
	}{
		{"pip-latest", "pip", pipScript},
		{"uv", "uv", uvScript},
		{"poetry", "poetry", poetryScript},
	}
	var out []client
	for _, w := range want {
		r, ok := byID[w.id]
		if !ok {
			t.Fatalf("%s has no row %q: the live suite reuses the matrix's images by digest", path, w.id)
		}
		if r.Digest == "" {
			t.Fatalf("row %q has no digest", w.id)
		}
		entry := r.Entrypoint
		if entry == "" {
			entry = "/bin/sh"
		}
		out = append(out, client{
			name: w.name, ref: r.Image + "@" + r.Digest, entrypoint: entry,
			env: r.Env, script: w.script,
		})
	}
	return out
}

// The scripts. Each one configures the client exactly as the guide of §11.7
// publishes it, installs the project and prints the number of distributions
// that ended up installed, which is what the 50-dependency criterion counts.
const (
	pipScript = `set -e
export PIP_INDEX_URL={{INDEX}}
export PIP_TRUSTED_HOST={{HOSTNAME}}
python3 -m pip --version
python3 -m pip install --no-cache-dir --disable-pip-version-check {{PROJECT}}
echo "KM-DEPS=$(python3 -m pip list --format=freeze | wc -l)"
echo KM-OK
`

	uvScript = `set -e
export UV_DEFAULT_INDEX={{INDEX}}
export UV_INSECURE_HOST={{HOSTNAME}}
uv --version
uv venv /tmp/venv
uv pip install --python /tmp/venv/bin/python --no-cache {{PROJECT}}
echo "KM-DEPS=$(uv pip list --python /tmp/venv/bin/python | tail -n +1 | wc -l)"
echo KM-OK
`

	// Poetry itself is installed through the mirror, which is the honest
	// order: a machine that has no PyPI access has no other way to get it.
	poetryScript = `set -e
export PIP_INDEX_URL={{INDEX}}
export PIP_TRUSTED_HOST={{HOSTNAME}}
python3 -m pip install --quiet --no-cache-dir --disable-pip-version-check poetry
poetry --version
mkdir -p /tmp/proj && cd /tmp/proj
poetry init -n --name km-live --python ">=3.10,<4.0"
poetry source add --priority=primary kissmirror {{INDEX}}
poetry add {{PROJECT}}
echo "KM-DEPS=$(/tmp/proj/.venv/bin/python -m pip list --format=freeze | wc -l)"
echo KM-OK
`
)

var depsRE = regexp.MustCompile(`KM-DEPS=(\d+)`)

func dependencies(t *testing.T, out string) int {
	t.Helper()
	m := depsRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("the container never printed KM-DEPS:\n%s", tail(out, 40))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// instance is the running binary and how a container reaches it.
type instance struct {
	addr    string // 127.0.0.1:8080, as the test reaches it
	host    string // scheme://host:port, as a container reaches it
	netArgs []string
}

func (in *instance) index() string { return in.host + "/pypi/simple/" }

// hostname is what pip's trusted-host and uv's insecure-host take: the name
// alone, never host:port (the pip guide's own pitfall).
func (in *instance) hostname() string {
	h, _, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(in.host, "http://"), "https://"))
	if err != nil {
		return strings.TrimPrefix(in.host, "http://")
	}
	return h
}

// movedListeners is the whole configuration file of a run on a machine where
// a default listener is taken: the listeners of the e2e harness, on ports the
// system picks, and nothing else, so that the built-in repos and their
// presets are still what answer.
const movedListeners = `listen: "0.0.0.0:0"
admin_listen: "127.0.0.1:0"
`

// start runs the real binary with no configuration file, on the default
// listener, and waits for /_health. When a default listener is taken, the
// binary is given movedListeners instead; the port it took is read from its
// log either way.
func start(t *testing.T) *instance {
	t.Helper()
	bin := binary(t)
	data := t.TempDir()
	args := []string{"serve", "--data", data, "--allow-case-insensitive-fs"}
	// The binary refuses to start when a listener is taken, and with no
	// configuration file neither can be moved.
	for _, addr := range []string{defaultListen, defaultAdminListen} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Logf("%s is taken (%v): the listeners move to free ports through a configuration file "+
				"that sets nothing else", addr, err)
			cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
			if err := os.WriteFile(cfg, []byte(movedListeners), 0o600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--config", cfg)
			break
		}
		ln.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}
	var (
		mu       sync.Mutex
		logged   strings.Builder
		done     = make(chan struct{})
		listened = make(chan string, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			logged.WriteString(line + "\n")
			mu.Unlock()
			var rec struct{ Msg, Addr string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				select {
				case listened <- rec.Addr:
				default:
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		mu.Lock()
		defer mu.Unlock()
		t.Logf("kissmirror serve log (tail):\n%s", tail(logged.String(), 40))
	})

	in := &instance{}
	select {
	case addr := <-listened:
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", addr, err)
		}
		in.addr = "127.0.0.1:" + port
		if runtime.GOOS == "linux" {
			in.netArgs = []string{"--network", "host"}
			in.host = "http://" + in.addr
		} else {
			in.netArgs = []string{"--add-host=host.docker.internal:host-gateway"}
			in.host = "http://host.docker.internal:" + port
		}
	case <-done:
		t.Fatal("kissmirror serve exited before it listened (its log is above)")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + in.addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	how := "with no configuration file"
	if slices.Contains(args, "--config") {
		how = "with its listeners moved"
	}
	t.Logf("kissmirror on %s %s; containers reach it at %s", in.addr, how, in.host)
	return in
}

// run executes one client's script in a fresh container. A fresh container per
// run is what makes the warm run real: the second one downloads everything
// again, and only the mirror stands between it and pypi.org.
func (in *instance) run(t *testing.T, c client, project string) string {
	t.Helper()
	script := strings.NewReplacer(
		"{{INDEX}}", in.index(),
		"{{HOSTNAME}}", in.hostname(),
		"{{PROJECT}}", project,
	).Replace(c.script)

	args := []string{"run", "--rm", "-i"}
	args = append(args, in.netArgs...)
	for _, e := range c.env {
		args = append(args, "-e", e)
	}
	args = append(args, "--entrypoint", c.entrypoint, c.ref, "-s")

	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s: timed out after %s:\n%s", c.name, perStep, tail(out.String(), 40))
	}
	if err != nil {
		t.Fatalf("%s: %v:\n%s", c.name, err, tail(out.String(), 60))
	}
	if !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%s: the script did not reach its end:\n%s", c.name, tail(out.String(), 40))
	}
	return out.String()
}

// metrics is one /_metrics scrape, parsed into series → value.
func (in *instance) metrics(t *testing.T) map[string]float64 {
	t.Helper()
	resp, err := http.Get("http://" + in.addr + "/_metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexAny(line, " \t")
		if i < 0 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64)
		if err != nil {
			continue
		}
		out[strings.TrimSpace(line[:i])] = v
	}
	return out
}

// maxWarmUpstreamBytes is what a warm run may still pull from pypi.org: the
// `simple/` pages whose ten-minute ttl ran out AND changed since the cold run.
// A project page is a few hundred KiB at most and only a handful can change in
// the minutes between the two runs; the project's own wheel is ~11 MiB and the
// smallest wheel in its graph is bigger than every page together. So the
// threshold separates "metadata was refreshed" from "a file was downloaded",
// which is what §13.2 item 1 asks about.
const maxWarmUpstreamBytes = 4 << 20

// upstreamBytes totals kissmirror_upstream_bytes_total: what the mirror really
// pulled over the network, whatever the answer's status. This is the honest
// reading of "downloads no file" — a 304 carries no body, a revalidated page
// that changed carries a small one, and a distribution carries a large one.
func upstreamBytes(m map[string]float64) float64 {
	var sum float64
	for series, v := range m {
		if series == "kissmirror_upstream_bytes_total" ||
			strings.HasPrefix(series, "kissmirror_upstream_bytes_total{") {
			sum += v
		}
	}
	return sum
}

// humanBytes is a byte count as a reader of the test log expects it.
func humanBytes(n float64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", n/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MiB", n/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.2f KiB", n/(1<<10))
	}
	return fmt.Sprintf("%.0f B", n)
}

// upstream2xx totals kissmirror_upstream_requests_total{code_class="2xx"}:
// every answer with a body the mirror took. It is reported in the logs beside
// the byte figure; the assertions are on the bytes.
func upstream2xx(m map[string]float64) float64 { return upstreamClass(m, "2xx") }

func upstreamClass(m map[string]float64, class string) float64 {
	var sum float64
	for series, v := range m {
		if strings.HasPrefix(series, "kissmirror_upstream_requests_total{") &&
			strings.Contains(series, `code_class="`+class+`"`) {
			sum += v
		}
	}
	return sum
}

// byClass is the upstream counter broken down, for an error message.
func byClass(m map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for _, class := range []string{"2xx", "304", "404", "4xx", "5xx", "error"} {
		if v := upstreamClass(m, class); v != 0 {
			out[class] = v
		}
	}
	return out
}

func hits(m map[string]float64) float64 {
	var sum float64
	for series, v := range m {
		if strings.HasPrefix(series, "kissmirror_client_requests_total{") && strings.Contains(series, `result="hit"`) {
			sum += v
		}
	}
	return sum
}

// requireDocker and requireNetwork: without either, the suite is skipped —
// unless KISSMIRROR_E2E_REQUIRE=1 says that such a machine is a failure
// (spec §13.1).
func requireDocker(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		skipOrFail(t, "docker is not on PATH")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		skipOrFail(t, fmt.Sprintf("docker info failed: %v: %s", err, strings.TrimSpace(string(out))))
	}
}

func requireNetwork(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(http.MethodHead, "https://pypi.org/simple/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		skipOrFail(t, fmt.Sprintf("pypi.org is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		skipOrFail(t, fmt.Sprintf("pypi.org answered %d", resp.StatusCode))
	}
}

func skipOrFail(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
		t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
	}
	t.Skip(why + " (set KISSMIRROR_E2E_REQUIRE=1 to make this a failure)")
}

func pull(t *testing.T, name, ref string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "pull", "--quiet", ref).CombinedOutput(); err != nil {
		t.Fatalf("docker pull %s (%s): %v: %s", ref, name, err, strings.TrimSpace(string(out)))
	}
}

// binary is what `make build` produced, or KISSMIRROR_BIN.
func binary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	p := filepath.Join(repoRoot(t), "bin", "kissmirror")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is missing: run `make build` first (or set KISSMIRROR_BIN)", p)
	}
	return p
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// tail keeps the last n lines of a long container log, which is where the
// failure is.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return "…\n" + strings.Join(lines[len(lines)-n:], "\n")
}
```

Create `test/live/npm_test.go`:

```go
//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The npm case of the live suite (npm spec §10): the binary with no
// configuration file, so that the built-in npm repo and its
// registry.npmjs.org preset answer; npm in the matrix's own node image
// installs a small real tree through it, then `npm view` and `npm audit`
// ask about it, and a second, fresh container installs the same tree from
// the lockfile the first one wrote without the mirror downloading a
// tarball again.

// npmRow is the matrix row whose image this case runs.
const npmRow = "npm-node24"

// npmProject is the tree: express 4 is some sixty packages, all of them
// plain JavaScript, on the public registry for a decade, and it has had
// advisories, which is what npm audit is asked about. The version is
// pinned, so that the warm run asks for exactly what the cold one fetched.
const npmProject = "express@4.21.2"

func TestLiveNPM(t *testing.T) {
	requireDocker(t)
	requireNPMRegistry(t)
	in := start(t)
	node := matrixImage(t, npmRow)
	pull(t, "node", node)
	registry := in.host + "/npm/"
	t.Logf("installing %s through %s", npmProject, registry)

	cold := in.metrics(t)
	out := in.npm(t, node, fmt.Sprintf(`set -e
cd /tmp && mkdir proj && cd proj
echo "registry=%s" > /root/.npmrc
npm init -y >/dev/null
npm install --no-fund --no-audit %s
echo "KM-DEPS=$(ls node_modules | wc -l)"
echo "KM-VIEW=$(npm view express@4.21.2 version)"
npm audit --json > audit.json || true
grep -q '"auditReportVersion"' audit.json && echo KM-AUDIT-OK
grep -o '"resolved": "[^"]*"' package-lock.json | head -1
echo "KM-PKG=$(base64 -w0 package.json)"
echo "KM-LOCK=$(base64 -w0 package-lock.json)"
echo KM-OK
`, registry, npmProject))
	for _, want := range []string{"KM-VIEW=4.21.2", "KM-AUDIT-OK", `"resolved": "` + registry} {
		if !strings.Contains(out, want) {
			t.Errorf("the cold run did not print %q:\n%s", want, tail(out, 40))
		}
	}
	if deps := dependencies(t, out); deps < 30 {
		t.Errorf("the tree has %d packages: express 4 has about sixty", deps)
	}
	afterCold := in.metrics(t)
	if fetched := upstreamBytes(afterCold) - upstreamBytes(cold); fetched == 0 {
		t.Errorf("the cold run fetched nothing from registry.npmjs.org: it did not go through the mirror")
	}
	pkg, lock := printed(t, out, "KM-PKG="), printed(t, out, "KM-LOCK=")

	// Warm: a fresh container installs from the package.json and the
	// lockfile the cold one wrote, whose resolved URLs name the mirror.
	// Every tarball is in the store. The package.json comes along because
	// npm ci installs what it and the lockfile agree on: beside a
	// package.json without dependencies, it installs nothing at all.
	before := in.metrics(t)
	out = in.npm(t, node, fmt.Sprintf(`set -e
cd /tmp && mkdir proj && cd proj
echo "registry=%s" > /root/.npmrc
echo %s | base64 -d > package.json
echo %s | base64 -d > package-lock.json
npm ci --no-fund --no-audit
echo "KM-DEPS=$(ls node_modules | wc -l)"
echo KM-OK
`, registry, pkg, lock))
	if deps := dependencies(t, out); deps < 30 {
		t.Errorf("the warm install has %d packages: it did not install the cold run's tree", deps)
	}
	after := in.metrics(t)
	if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
		t.Errorf("the warm install pulled %s from registry.npmjs.org, and every tarball was in the store "+
			"(documents are allowed, up to %s).\nupstream requests by class, before: %v\nafter: %v",
			humanBytes(got), humanBytes(maxWarmUpstreamBytes), byClass(before), byClass(after))
	}
	if got := hits(after) - hits(before); got < 30 {
		t.Errorf("the warm install produced %.0f hits: it did not go through the mirror", got)
	}
	t.Logf("warm: %.0f hits, %s from the upstream", hits(after)-hits(before), humanBytes(upstreamBytes(after)-upstreamBytes(before)))
}

// npm runs one script in a fresh container of the node image.
func (in *instance) npm(t *testing.T, image, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", image, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("npm: timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("npm through the mirror: %v:\n%s", err, tail(out.String(), 60))
	}
	return out.String()
}

// printed reads back a file the cold run printed after prefix,
// base64-encoded so that it survives the container's output as one line.
func printed(t *testing.T, out, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if b, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok && b != "" {
			return b
		}
	}
	t.Fatalf("the cold run printed no %s line:\n%s", strings.TrimSuffix(prefix, "="), tail(out, 40))
	return ""
}

// requireNPMRegistry skips the case when registry.npmjs.org cannot be
// reached.
func requireNPMRegistry(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get("https://registry.npmjs.org/-/ping")
	if err != nil {
		skipOrFail(t, fmt.Sprintf("registry.npmjs.org is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		skipOrFail(t, fmt.Sprintf("registry.npmjs.org answered %d", resp.StatusCode))
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: `fixture/npm_test.go` does not build (`NPMRegistry` undefined); with the rows absent, `TestMatrixRunsEverySnippet` fails with `no row runs snippet dockerfile.node of guide npm/docker`.

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/npm.go`:

```go
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The npm registry fixture of npm spec §10: a few generated packages per
// family, one of them scoped, with a dependency tree between them, served
// as both document variants and as tarballs in the public registry's shape.
// Like the other fixtures it never reaches the network and it counts every
// request; it also counts, apart, every request that did not come from the
// mirror, which is how a row shows that a client never went around it.

// NPMOptions configures a registry.
type NPMOptions struct {
	// Families each become five packages: <p>-app (1.0.0 and 1.1.0, the
	// newer depending on <p>-lib), <p>-lib (depending on <p>-core and on the
	// scoped util), <p>-core, and the scoped util. p is the family, or
	// <Scope>/<family> when Scope is set.
	Families []string
	// Scope, when set, puts every package under it: what a company's own
	// registry holds, and what the mirror pins to it ("@km-internal").
	Scope string
	// Token, when set, is required as a bearer token on every request.
	Token string
}

// NPMNames are the packages of one family.
type NPMNames struct {
	App, Lib, Core, Util string
}

// publicUtilScope is the scope of the public registry's scoped package.
const publicUtilScope = "@kmpub"

// NPMFamily names the packages of a family on a registry with that scope ("" for
// the public registry).
func NPMFamily(scope, family string) NPMNames {
	p, util := family, publicUtilScope+"/"+family+"-util"
	if scope != "" {
		p, util = scope+"/"+family, scope+"/"+family+"-util"
	}
	return NPMNames{App: p + "-app", Lib: p + "-lib", Core: p + "-core", Util: util}
}

// NPMVersion is one published version.
type NPMVersion struct {
	Name, Version string
	File          string // <unscoped name>-<version>.tgz
	Tarball       []byte
	Integrity     string // sha512 SRI, as dist.integrity carries it
	Shasum        string // hex sha1, as dist.shasum carries it
	Dependencies  map[string]string
}

// NPMPackage is one package, oldest version first.
type NPMPackage struct {
	Name     string
	Versions []*NPMVersion
}

// Latest is the newest version, the one dist-tags.latest names.
func (p *NPMPackage) Latest() *NPMVersion { return p.Versions[len(p.Versions)-1] }

// NPMRegistry is a running, or ready to run, npm registry.
type NPMRegistry struct {
	opts     NPMOptions
	packages map[string]*NPMPackage // by name
	tarballs map[string]*NPMVersion // by tarball path

	mu      sync.Mutex
	counts  map[string]int
	clients map[string]int

	srv *httptest.Server
}

// NPMTarballPath is where a registry keeps a version's tarball: the public
// registry's shape, /<name>/-/<unscoped name>-<version>.tgz.
func NPMTarballPath(name, version string) string {
	return "/" + name + "/-/" + unscopedName(name) + "-" + version + ".tgz"
}

// IsNPMTarball reports whether a counted path is a tarball's.
func IsNPMTarball(path string) bool {
	return strings.Contains(path, "/-/") && strings.HasSuffix(path, ".tgz") && !strings.HasPrefix(path, "HEAD ")
}

func unscopedName(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// NewNPM builds a registry and its packages without starting a listener.
func NewNPM(o NPMOptions) *NPMRegistry {
	u := &NPMRegistry{
		opts: o, packages: map[string]*NPMPackage{}, tarballs: map[string]*NPMVersion{},
		counts: map[string]int{}, clients: map[string]int{},
	}
	for _, f := range o.Families {
		n := NPMFamily(o.Scope, f)
		u.add(n.Core, "1.0.0", nil)
		u.add(n.Util, "1.0.0", nil)
		u.add(n.Lib, "1.0.0", map[string]string{n.Core: "^1.0.0", n.Util: "^1.0.0"})
		u.add(n.App, "1.0.0", nil)
		u.add(n.App, "1.1.0", map[string]string{n.Lib: "^1.0.0"})
	}
	return u
}

// StartNPM runs a registry on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartNPM(t testing.TB, o NPMOptions) *NPMRegistry {
	t.Helper()
	u := NewNPM(o)
	u.srv = httptest.NewServer(u.Handler())
	t.Cleanup(u.Stop)
	return u
}

// URL is the base URL of a started registry, without a trailing slash.
func (u *NPMRegistry) URL() string {
	if u.srv == nil {
		return ""
	}
	return u.srv.URL
}

// Stop closes the listener; the counters stay readable.
func (u *NPMRegistry) Stop() {
	if u.srv != nil {
		u.srv.Close()
		u.srv = nil
	}
}

// Package returns one package by name, nil when there is none.
func (u *NPMRegistry) Package(name string) *NPMPackage { return u.packages[name] }

// Snapshot is the request counter as it stands, keyed by path; a HEAD is
// keyed by HeadKey and a POST by "POST <path>".
func (u *NPMRegistry) Snapshot() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.counts))
}

// ClientRequests counts, by path, the requests whose User-Agent is not the
// mirror's: a client that fetched from the registry directly, around the
// mirror.
func (u *NPMRegistry) ClientRequests() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.clients))
}

// add publishes one version: its tarball, a gzip'd tar holding
// package/package.json and package/index.js, built byte for byte the same
// every time, and its two hashes.
func (u *NPMRegistry) add(name, version string, deps map[string]string) {
	pj := map[string]any{"name": name, "version": version, "main": "index.js", "license": "MIT"}
	var js strings.Builder
	js.WriteString("module.exports = {name: " + jsString(name) + ", version: " + jsString(version))
	if len(deps) > 0 {
		pj["dependencies"] = deps
		js.WriteString(", deps: [")
		for i, d := range sortedKeys(deps) {
			if i > 0 {
				js.WriteString(", ")
			}
			js.WriteString("require(" + jsString(d) + ").name")
		}
		js.WriteString("]")
	}
	js.WriteString("};\n")
	pjb, err := json.MarshalIndent(pj, "", "  ")
	if err != nil {
		panic("fixture: " + err.Error())
	}
	tgz := npmTarball(map[string][]byte{"package/package.json": pjb, "package/index.js": []byte(js.String())})
	s512, s1 := sha512.Sum512(tgz), sha1.Sum(tgz)
	v := &NPMVersion{
		Name: name, Version: version, File: unscopedName(name) + "-" + version + ".tgz", Tarball: tgz,
		Integrity:    "sha512-" + base64.StdEncoding.EncodeToString(s512[:]),
		Shasum:       hex.EncodeToString(s1[:]),
		Dependencies: deps,
	}
	p := u.packages[name]
	if p == nil {
		p = &NPMPackage{Name: name}
		u.packages[name] = p
	}
	p.Versions = append(p.Versions, v)
	u.tarballs[NPMTarballPath(name, version)] = v
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// npmTarball is a .tgz of the given members, in name order, with every
// timestamp fixed, so that two builds of the fixture agree on its hashes.
func npmTarball(members map[string][]byte) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	gz.ModTime = wheelEpoch
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(members))
	for n := range members {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		hdr := &tar.Header{Name: n, Mode: 0o644, Size: int64(len(members[n])), ModTime: wheelEpoch, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			panic("fixture: " + err.Error())
		}
		if _, err := tw.Write(members[n]); err != nil {
			panic("fixture: " + err.Error())
		}
	}
	if err := tw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := gz.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	return b.Bytes()
}

// Handler is the registry as an http.Handler.
func (u *NPMRegistry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		switch r.Method {
		case http.MethodHead:
			key = HeadKey(key)
		case http.MethodPost:
			key = "POST " + key
		}
		u.mu.Lock()
		u.counts[key]++
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "kissmirror/") {
			u.clients[key]++
		}
		u.mu.Unlock()
		if !u.authorised(w, r) {
			return
		}
		u.serve(w, r)
	})
}

// authorised is the bearer token of a private registry, on every path, so
// that a mirror whose credentials only work for documents is caught.
func (u *NPMRegistry) authorised(w http.ResponseWriter, r *http.Request) bool {
	if u.opts.Token == "" {
		return true
	}
	want := "Bearer " + u.opts.Token
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="fixture"`)
	http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	return false
}

func (u *NPMRegistry) serve(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case p == "/-/npm/v1/security/advisories/bulk" && r.Method == http.MethodPost:
		writeNPMJSON(w, "application/json", []byte("{}"))
	case (p == "/-/npm/v1/security/audits/quick" || p == "/-/npm/v1/security/audits") && r.Method == http.MethodPost:
		// The report of npm 6 and yarn 1, with nothing to report.
		writeNPMJSON(w, "application/json", []byte(`{"actions":[],"advisories":{},"muted":[],"metadata":{"vulnerabilities":{"info":0,"low":0,"moderate":0,"high":0,"critical":0},"dependencies":0,"devDependencies":0,"optionalDependencies":0,"totalDependencies":0}}`))
	case p == "/-/v1/search":
		writeNPMJSON(w, "application/json", []byte(`{"objects":[],"total":0,"time":"Thu, 01 Jan 2026 00:00:00 GMT"}`))
	case p == "/-/ping":
		writeNPMJSON(w, "application/json", []byte("{}"))
	case strings.Contains(p, "/-/"):
		v := u.tarballs[p]
		if v == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", wheelEpoch, bytes.NewReader(v.Tarball))
	default:
		pkg := u.packages[strings.TrimPrefix(p, "/")]
		if pkg == nil {
			http.NotFound(w, r)
			return
		}
		u.serveDocument(w, r, pkg)
	}
}

func writeNPMJSON(w http.ResponseWriter, ctype string, body []byte) {
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(body)
}

// serveDocument answers a package's document in the variant Accept asks
// for, with an ETag that a conditional request is answered 304 against.
// Tarball URLs are absolute and on the registry's own host, which is what
// the mirror's egress fence accepts.
func (u *NPMRegistry) serveDocument(w http.ResponseWriter, r *http.Request, pkg *NPMPackage) {
	abbrev := strings.Contains(r.Header.Get("Accept"), "application/vnd.npm.install-v1+json")
	body, ctype := u.document(r, pkg, abbrev), "application/json"
	if abbrev {
		ctype = "application/vnd.npm.install-v1+json"
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// document is a package's full or abbreviated document, as the public
// registry writes them: the abbreviated one keeps what an install needs
// and adds "modified".
func (u *NPMRegistry) document(r *http.Request, pkg *NPMPackage, abbrev bool) []byte {
	base := "http://" + r.Host
	versions := map[string]any{}
	times := map[string]any{"created": wheelEpoch.Format(time.RFC3339)}
	for _, v := range pkg.Versions {
		dist := map[string]any{
			"tarball":   base + NPMTarballPath(v.Name, v.Version),
			"integrity": v.Integrity, "shasum": v.Shasum, "fileCount": 2,
		}
		entry := map[string]any{"name": v.Name, "version": v.Version, "dist": dist}
		if len(v.Dependencies) > 0 {
			entry["dependencies"] = v.Dependencies
		}
		if !abbrev {
			entry["description"] = "KissMirror npm fixture " + v.Name
			entry["license"] = "MIT"
			entry["_id"] = v.Name + "@" + v.Version
		}
		versions[v.Version] = entry
		times[v.Version] = wheelEpoch.Format(time.RFC3339)
	}
	doc := map[string]any{
		"name":      pkg.Name,
		"dist-tags": map[string]string{"latest": pkg.Latest().Version},
		"versions":  versions,
	}
	if abbrev {
		doc["modified"] = wheelEpoch.Format(time.RFC3339)
	} else {
		doc["_id"], doc["time"], doc["description"] = pkg.Name, times, "KissMirror npm fixture"
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// PackageJSON is the root package.json of a row's project: one dependency,
// the family's app, whose tree is the whole family.
func (u *NPMRegistry) PackageJSON(family string) string {
	n := NPMFamily(u.opts.Scope, family)
	b, _ := json.MarshalIndent(map[string]any{
		"name": "km-e2e-" + family, "version": "1.0.0", "private": true,
		"dependencies": map[string]string{n.App: "^1.1.0"},
	}, "", "  ")
	return string(b) + "\n"
}

// Lockfile is the package-lock.json (lockfileVersion 3) of PackageJSON as a
// developer outside the network commits it: every resolved URL names
// https://registry.npmjs.org/ with the registry's own path, which npm
// rewrites to its configured registry at install time (npm spec §4.3).
func (u *NPMRegistry) Lockfile(family string) string {
	n := NPMFamily(u.opts.Scope, family)
	type entry struct {
		Version      string            `json:"version,omitempty"`
		Resolved     string            `json:"resolved,omitempty"`
		Integrity    string            `json:"integrity,omitempty"`
		License      string            `json:"license,omitempty"`
		Name         string            `json:"name,omitempty"`
		Dependencies map[string]string `json:"dependencies,omitempty"`
	}
	pkgs := map[string]entry{
		"": {Name: "km-e2e-" + family, Version: "1.0.0", Dependencies: map[string]string{n.App: "^1.1.0"}},
	}
	for _, name := range []string{n.App, n.Lib, n.Core, n.Util} {
		v := u.packages[name].Latest()
		pkgs["node_modules/"+name] = entry{
			Version: v.Version, Resolved: "https://registry.npmjs.org" + NPMTarballPath(name, v.Version),
			Integrity: v.Integrity, License: "MIT", Dependencies: v.Dependencies,
		}
	}
	b, err := json.MarshalIndent(map[string]any{
		"name": "km-e2e-" + family, "version": "1.0.0", "lockfileVersion": 3, "requires": true, "packages": pkgs,
	}, "", "  ")
	if err != nil {
		panic(fmt.Sprintf("fixture: %v", err))
	}
	return string(b) + "\n"
}
```

Replace `test/e2e/matrix.yaml`:

```yaml
# KissMirror offline client matrix (spec §13.1).
#
# A row is a container image pinned by digest, the guide snippets it runs —
# rendered for the test instance exactly as users read them (§2, §11.7) — the
# shell that runs them, and what must be true afterwards. The harness
# (e2e_test.go) starts the real binary, two fixture upstreams and two fixture
# registries, then runs one `docker run` (or `docker build`) per row, in
# parallel.
#
# Digests are the manifest-list digests, so a row is the same image on every
# architecture. They were taken with
#   docker buildx imagetools inspect <image>:<tag> --format '{{.Manifest.Digest}}'
# on 2026-09-23; an automated dependency bot bumps them (§13.1).
#
# `network:` says why a row needs the network at run time (a package installed
# from a distribution repository). Such a row is never `tier: quick`: the quick
# tier is what every pull request runs, and it must not depend on a
# distribution mirror.
#
# Every row owns a project family in the fixture (`family:`, the row id by
# default), so that rows running at the same time never see each other's
# downloads in the fixture's counters.
#
# Template values usable in `script`, `setup`, `build.args`, `build.context`
# and `build.run_after`:
#   .Host .HostPort .Hostname .Index .RawBase .Example .Large .LargeLen .Work
#   .Family .App .Lib .Core .AppMod .LibMod .CoreMod .AppVersion
# and, for the npm rows (npm spec §9.2):
#   .Registry .NPMApp .NPMLib .NPMCore .NPMUtil .NPMAppVersion .PackageJSON .Lockfile

rows:
  # ---------------------------------------------------------------- pip, distributions

  - id: pip-rhel8
    title: "RHEL 8 python3-pip — pip 9.0.3 on Python 3.6.8, the oldest client under standard support"
    image: registry.access.redhat.com/ubi8/ubi
    tag: "8.10"
    digest: sha256:e73df389c1e6d3fd591e31e46cb8d23c070fd7c6703b1f6f552ffca9ed2dcaa9
    tier: full
    network: "dnf install python3-pip needs the RHEL 8 repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel9
    title: "RHEL 9 python3-pip — pip 21.3.1 on Python 3.9.21"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "9.6"
    digest: sha256:dec374e05cc13ebbc0975c9f521f3db6942d27f8ccdf06b180160490eef8bdbc
    tier: full
    network: "dnf install python3-pip needs the RHEL 9 repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      . {{.Work}}/snippets/pip.env
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel8-s2i
    title: "RHEL 8 ubi8/python-38 — pip 22.2.2, offline after the pull, the oldest quick row"
    image: registry.access.redhat.com/ubi8/python-38
    tag: latest
    digest: sha256:74e5b2d063d424cb06f8e41ef1983a94b1cb890e62ec656c52e81074be21c15e
    tier: quick
    user: "0"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    runs: 2
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  - id: pip-debian-oldstable
    title: "Debian 12 (bookworm, oldstable) python3-pip — pip 23.0.1 on Python 3.11.2"
    image: debian
    tag: "12"
    digest: sha256:f37a335e82bca302e955fa39f9dfe28f1be618f016f8a2b56318e5a5111afc26
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Debian repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-debian-stable
    title: "Debian 13 (trixie, stable) python3-pip — pip 25.1.1 on Python 3.13.5"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Debian repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      . {{.Work}}/snippets/pip.env
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-ubuntu-2404
    title: "Ubuntu 24.04 LTS python3-pip — pip 24.0 on Python 3.12.3"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Ubuntu repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-ubuntu-2604
    title: "Ubuntu 26.04 LTS python3-pip — pip 25.1.1 on Python 3.14.4"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Ubuntu repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      . {{.Work}}/snippets/pip.env
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  # ---------------------------------------------------------------- pip, latest

  - id: pip-latest
    title: "latest pip — pip 26.2.1 on the official python:3.14-slim image; cold then warm, PEP 658"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: quick
    format: pypi
    guide: pip
    snippets: [pip.conf, pip.env]
    place:
      pip.conf: /etc/pip.conf
    runs: 2
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # The environment-variable form of the same guide must reach the same
      # index, with no pip.conf left anywhere.
      rm -f /etc/pip.conf
      . {{.Work}}/snippets/pip.env
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-PIPENV-OK
      python3 - <<'PYEOF'
      import urllib.request
      r = urllib.request.urlopen("{{.Index}}{{.App}}/")
      print("KM-CACHE=" + (r.headers.get("X-KissMirror-Cache") or "none"))
      PYEOF
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-PIPENV-OK", "KM-CACHE=hit", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        metadata_min: 1
        pages_min: 1

  - id: pip-require-hashes
    title: "pip install --require-hashes on the latest pip — every file pinned to a sha256"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.env]
    script: |
      . {{.Work}}/snippets/pip.env
      cat {{.Work}}/requirements-hashes.txt
      python3 -m pip install --no-cache-dir --require-hashes -r {{.Work}}/requirements-hashes.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      # A wrong hash must fail: the mirror serves the bytes the page promised.
      sed 's/--hash=sha256:.*/--hash=sha256:0000000000000000000000000000000000000000000000000000000000000000/' {{.Work}}/requirements-hashes.txt > {{.Work}}/bad.txt
      if python3 -m pip install --no-cache-dir --force-reinstall --require-hashes -r {{.Work}}/bad.txt; then
        echo KM-BAD-HASH-ACCEPTED
        exit 1
      fi
      echo KM-BAD-HASH-REFUSED
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-BAD-HASH-REFUSED", "KM-OK"]
      stdout_absent: ["KM-BAD-HASH-ACCEPTED"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  # ---------------------------------------------------------------- uv and poetry

  - id: uv
    title: "uv 0.9.30 on the astral-sh uv image (Python 3.13) — uv.toml then the environment variables"
    image: ghcr.io/astral-sh/uv
    tag: python3.13-bookworm-slim
    digest: sha256:531f855bda2c73cd6ef67d56b733b357cea384185b3022bd09f05e002cd144ca
    tier: full
    format: pypi
    guide: uv
    snippets: [uv.toml, uv.env]
    place:
      uv.toml: /tmp/km/uv.toml
    env:
      - UV_NO_PROGRESS=1
    runs: 2
    script: |
      uv --version
      uv venv --python "$(command -v python3)" {{.Work}}/venv
      uv pip install --python {{.Work}}/venv/bin/python --reinstall -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # Now without the file, with the environment variables the same guide
      # publishes: they must reach the same index on their own.
      rm -f {{.Work}}/uv.toml
      . {{.Work}}/snippets/uv.env
      uv pip install --python {{.Work}}/venv/bin/python --reinstall -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}; print('KM-UVENV-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-UVENV-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  - id: poetry
    title: "Poetry on python:3.13-slim — poetry source add --priority=primary"
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    network: "poetry itself is installed from the real PyPI before the guide is applied"
    format: pypi
    guide: poetry
    snippets: [poetry.config]
    env:
      - POETRY_NO_INTERACTION=1
      - PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring
      - POETRY_VIRTUALENVS_IN_PROJECT=true
    setup: |
      python3 -m pip install --quiet --no-cache-dir poetry
      poetry --version
    runs: 2
    script: |
      rm -rf {{.Work}}/proj
      mkdir -p {{.Work}}/proj
      cd {{.Work}}/proj
      poetry init -n --name km-e2e --python ">=3.9"
      sh -e {{.Work}}/snippets/poetry.config
      poetry source show
      poetry add {{.App}}
      poetry run python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- Dockerfile and CI

  - id: docker-python
    title: "the Dockerfile guide on the official python image — docker build, multi-stage, ARG never ENV"
    kind: build
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: docker
    snippets: [dockerfile.python]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    build:
      dockerfile: dockerfile.python
      args:
        PIP_INDEX_URL: "{{.Index}}"
        # The host name alone: pip refuses a trusted-host that carries a port.
        PIP_TRUSTED_HOST: "{{.Hostname}}"
      context:
        requirements.txt: "{{.App}}\n"
      run_after: |
        python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
        if env | grep -qi PIP_INDEX_URL; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]
      fixture:
        wheels_first_min: 3

  - id: gitlab-ci
    title: "the GitLab CI guide — the snippet's YAML parsed, then its variables and script run in its own image"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: gitlab-ci
    snippets: [gitlab-ci]
    ci:
      flavour: gitlab
      image: python:3.13-slim
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: github-actions
    title: "the GitHub Actions guide — the workflow parsed, then its env and run steps executed"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: github-actions
    snippets: [github-actions]
    ci:
      flavour: github
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: jenkins
    title: "the Jenkins guide — the pipeline's braces checked, then its environment block and sh steps run"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: jenkins
    snippets: [jenkins]
    ci:
      flavour: jenkins
      image: python:3.13-slim
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  # ---------------------------------------------------------------- the pinned, Nexus-like upstream

  - id: pip-nexus
    title: "the HTML-only, basic-auth, relative-link upstream — a pinned name resolved through it"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    family: internal-nexus
    upstream: internal
    script: |
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-pinned-outage
    title: "the pinning test — a warm install of a pinned name while its own upstream is down (criterion 5)"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    family: internal-pin
    upstream: internal
    stop_internal: true
    runs: 2
    script: |
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- raw

  - id: raw-curl
    title: "curl 8.22 on curlimages/curl — the download, the check block, Range and HEAD"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: quick
    format: raw
    guide: curl
    snippets: [curl]
    check: true
    script: |
      sh -e {{.Work}}/snippets/curl
      test -s example-1.0.tar.gz
      test -s example-resumed.tar.gz
      cmp example-1.0.tar.gz example-resumed.tar.gz && echo KM-SAME-BYTES
      # The guide's own "how to check" block must print the cache header.
      sh {{.Work}}/snippets/check.sh > {{.Work}}/hdr.txt
      cat {{.Work}}/hdr.txt
      grep -qi 'x-kissmirror-cache' {{.Work}}/hdr.txt && echo KM-CACHE-HEADER-OK
      # Range and HEAD on a file that is not cached yet are proxied (§8.5).
      curl -fsS -r 0-1023 -o {{.Work}}/part.bin {{.RawBase}}/{{.Large}}
      test $(wc -c < {{.Work}}/part.bin) -eq 1024 && echo KM-RANGE-OK
      curl -fsSI {{.RawBase}}/{{.Large}} | tr -d '\r' | grep -qi '^content-length: {{.LargeLen}}$' && echo KM-HEAD-OK
      # The first plain GET is what fills the cache; the second is a hit.
      curl -fsS -o {{.Work}}/full.bin {{.RawBase}}/{{.Large}}
      test $(wc -c < {{.Work}}/full.bin) -eq {{.LargeLen}} && echo KM-FULL-OK
      # The fill is committed after the last byte reaches the client, so the
      # next GET is asked for until it is a hit rather than once at a moment
      # that is nobody's business.
      i=0
      while [ $i -lt 50 ]; do
        curl -fsS -D {{.Work}}/h2.txt -o {{.Work}}/full2.bin {{.RawBase}}/{{.Large}}
        if tr -d '\r' < {{.Work}}/h2.txt | grep -qi '^x-kissmirror-cache: hit$'; then break; fi
        i=$((i+1)); sleep 0.1
      done
      cmp {{.Work}}/full.bin {{.Work}}/full2.bin && echo KM-LARGE-SAME
      tr -d '\r' < {{.Work}}/h2.txt | grep -qi '^x-kissmirror-cache: hit$' && echo KM-HIT-OK
      echo KM-OK
    assert:
      stdout_contains:
        - KM-SAME-BYTES
        - KM-CACHE-HEADER-OK
        - KM-RANGE-OK
        - KM-HEAD-OK
        - KM-FULL-OK
        - KM-LARGE-SAME
        - KM-HIT-OK
        - KM-OK

  - id: raw-wget
    title: "BusyBox wget on alpine:3 — the wget guide, offline after the pull"
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    format: raw
    guide: wget
    snippets: [wget]
    check: true
    script: |
      wget --help 2>&1 | head -1
      sh -e {{.Work}}/snippets/wget
      test -s example-1.0.tar.gz
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      sh {{.Work}}/snippets/check.sh > {{.Work}}/hdr.txt 2>&1
      cat {{.Work}}/hdr.txt
      grep -qi 'x-kissmirror-cache' {{.Work}}/hdr.txt && echo KM-CACHE-HEADER-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-CACHE-HEADER-OK", "KM-OK"]

  - id: raw-dockerfile
    title: "the raw Dockerfile download step — docker build on alpine:3, the mirror an ARG and not an ENV"
    kind: build
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    format: raw
    guide: dockerfile
    snippets: [dockerfile.download]
    bases:
      - ref: alpine:3 # 2026-09-23
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.download
      args:
        MIRROR: "{{.RawBase}}"
      run_after: |
        test -s /opt/example-1.0.tar.gz && echo KM-ARTIFACT-OK
        tar tzf /opt/example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
        if env | grep -qi MIRROR; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-ARTIFACT-OK", "KM-TARBALL-OK", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]

  # ---------------------------------------------------------------- oci (OCI spec §10)
  #
  # The oci rows pull the fixture registries' generated images through the
  # docker repo (registry 1: Docker Hub's shapes, Bearer tokens, a blob CDN,
  # library/) and the ghcr repo (registry 2: a private registry behind Basic
  # credentials). `family:` names the images: <family>/app, <family>/base,
  # <family> and docker/<family>. The docker repo is the default oci repo,
  # reached by the bare /v2/<name>: /v2/docker/<name> is Docker Hub's own
  # docker/ namespace, so no row names the docker repo in a path. Template
  # values of the oci rows, besides .Host, .HostPort and .Work:
  #   .Image .BaseImage .SingleImage .NamespaceImage .NamespaceDigest
  #   .IndexDigest .MovedDigest .Platform .OtherPlatform
  # The clients' digests were taken on 2026-09-24, the same way as above.
  # Every image is published for linux/amd64 and linux/arm64, so no row
  # needs `arch:`.
  # A daemon started by a row writes its log under /tmp and prints it when it
  # does not come up; the loops wait for it, they never time anything.

  - id: dockerd-mirror
    title: "Docker Engine 27.5.1 in Docker-in-Docker: registry-mirrors for Docker Hub, cold then warm, library/ added by the mirror"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    tier: quick
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: &dockerd |
      # dind mounts an empty tmpfs over /tmp unless /tmp is a mount point
      # already, which would hide this row's files: mount one first, with
      # the files in it.
      cp -a /tmp /tmp.row
      mount -t tmpfs tmpfs /tmp
      cp -a /tmp.row/. /tmp/
      dind dockerd --host=unix:///var/run/docker.sock >/tmp/dockerd.log 2>&1 &
      i=0
      until docker info >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/dockerd.log; exit 1; fi
        sleep 0.1
      done
      docker version --format 'dockerd {{"{{"}}.Server.Version{{"}}"}}'
    runs: 2
    script: |
      docker pull {{.Image}}
      docker image inspect {{.Image}} >/dev/null && echo KM-INSPECT-OK
      # Pull the image twice (the guide's own check): the second pull takes
      # every layer from the mirror again.
      docker rmi {{.Image}}
      docker pull {{.Image}}
      # dockerd sends library/<name> for a one-segment name itself; a
      # reference that names the mirror sends the bare name, which reaches
      # the default repo and which the mirror normalises to the same object
      # (OCI spec §4.1 rule 2, §4.2).
      docker pull {{.SingleImage}}
      docker pull {{.HostPort}}/{{.SingleImage}}
      docker image inspect {{.HostPort}}/{{.SingleImage}} >/dev/null && echo KM-LIBRARY-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-LIBRARY-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        token_requests: 1
        cdn_saw_auth: false
        references: 1

  - id: dockerd-docker-namespace
    title: "Docker Engine 27.5.1: registry-mirrors and an image of Docker Hub's own docker/ namespace, the default repo's name"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      # dockerd sends /v2/docker/<family>/…: the default repo, image
      # docker/<family>, and never the one-segment <family>.
      docker pull {{.NamespaceImage}}
      echo KM-OK
    assert:
      stdout_contains: ["Digest: {{.NamespaceDigest}}", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerd-rewritten
    title: "Docker Engine 27.5.1: a reference rewritten through the ghcr repo, plain HTTP by insecure-registries"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.pull]
    snippet_repos:
      docker.pull: ghcr
    registry: "2"
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    script: |
      export IMAGE={{.Image}}:latest
      sh -e {{.Work}}/snippets/docker.pull
      docker image inspect {{.HostPort}}/ghcr/{{.Image}}:latest >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        references: 1

  - id: dockerd-port
    title: "Docker Engine 27.5.1: registry-mirrors on the docker repo's own port, the Nexus connector-port form"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json.port]
    place:
      daemon.json.port: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    script: |
      cat /etc/docker/daemon.json
      docker pull {{.Image}}
      docker image inspect {{.Image}} >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: containerd
    title: "containerd 1.7.25 and ctr from the docker:27-dind image: hosts.toml for Docker Hub and for ghcr.io"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: containerd
    snippets: [hosts.toml.hub, hosts.toml.registry]
    snippet_repos:
      hosts.toml.registry: ghcr
    place:
      hosts.toml.hub: /etc/containerd/certs.d/docker.io/hosts.toml
      hosts.toml.registry: /etc/containerd/certs.d/ghcr.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
      ctr version | grep -m1 Version
    runs: 2
    script: |
      ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest
      ctr image ls -q | grep -qx docker.io/{{.Image}}:latest && echo KM-HUB-OK
      # The same image through the ghcr repo, with containerd's own copy
      # gone: its layers are in the mirror's store already, so registry 2
      # serves the manifests and no blob, and each layer gains a reference.
      ctr image rm --sync docker.io/{{.Image}}:latest
      ctr image pull --hosts-dir /etc/containerd/certs.d ghcr.io/{{.Image}}:latest
      ctr image ls -q | grep -qx ghcr.io/{{.Image}}:latest && echo KM-GHCR-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-HUB-OK", "KM-GHCR-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        references: 2
        other_registry_blobs: 0

  - id: podman
    title: "podman 5.8.7 on quay.io/podman/stable: registries.conf with a mirror for docker.io, pulled twice"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    format: oci
    guide: podman
    snippets: [registries.conf]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    runs: 2
    script: |
      podman --version
      podman pull docker.io/{{.Image}}:latest
      podman rmi docker.io/{{.Image}}:latest
      podman pull docker.io/{{.Image}}:latest
      podman image exists docker.io/{{.Image}}:latest && echo KM-IMAGE-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMAGE-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: skopeo
    title: "skopeo 1.22.3 on quay.io/skopeo/stable: copy --all of a whole index through the ghcr repo, then inspect --raw"
    image: quay.io/skopeo/stable
    tag: v1.22.3
    digest: sha256:6cc6b5002dc40f2adf2b3b32e775c9d50c3cf63e15100f15581be6971ab0c9e5
    format: oci
    guide: podman
    snippets: [registries.conf]
    repo: ghcr
    registry: "2"
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-ghcr.conf
    runs: 2
    script: |
      skopeo --version
      rm -rf {{.Work}}/out
      skopeo copy --all docker://ghcr.io/{{.Image}}:latest dir:{{.Work}}/out
      ls {{.Work}}/out
      skopeo inspect --raw docker://ghcr.io/{{.Image}}:latest > {{.Work}}/index.json
      cat {{.Work}}/index.json; echo
      grep -q '"architecture":"amd64"' {{.Work}}/index.json && grep -q '"architecture":"arm64"' {{.Work}}/index.json && echo KM-INDEX-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INDEX-OK", "KM-OK"]
      registry:
        requests_first_min: 10
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]
        index_requests: 1
        references: 1

  - id: buildkit
    title: "BuildKit v0.33.0 on moby/buildkit: buildkitd.toml mirrors for docker.io, a FROM of a Docker Hub image"
    image: moby/buildkit
    tag: v0.33.0
    digest: sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
    privileged: true
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: &buildkitd |
      buildkitd --config /etc/buildkit/buildkitd.toml >/tmp/buildkitd.log 2>&1 &
      i=0
      until buildctl debug workers >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/buildkitd.log; exit 1; fi
        sleep 0.1
      done
      buildctl --version
    runs: 2
    script: |
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      buildctl build --frontend dockerfile.v0 --local context={{.Work}}/ctx --local dockerfile={{.Work}}/ctx \
        --output type=local,dest={{.Work}}/rootfs
      test -s {{.Work}}/rootfs/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s {{.Work}}/rootfs/hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: buildx
    title: "docker buildx in Docker-in-Docker: a builder created with the guide's buildkitd.toml, a two-platform build"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml, buildx.create]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: *dockerd
    script: |
      docker buildx version
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      # A multi-platform build pulls every platform of its base image
      # through the mirror (OCI spec §8).
      docker buildx build --platform linux/amd64,linux/arm64 --output type=local,dest={{.Work}}/out {{.Work}}/ctx
      test -s {{.Work}}/out/linux_amd64/km/{{.Family}}/base-amd64.txt && echo KM-AMD64-OK
      test -s {{.Work}}/out/linux_arm64/km/{{.Family}}/base-arm64.txt && echo KM-ARM64-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-AMD64-OK", "KM-ARM64-OK", "KM-OK"]
      registry:
        requests_first_min: 6
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]

  - id: kaniko
    title: "kaniko 1.28.5, the osscontainertools fork's debug executor: --registry-map and --insecure-pull, a FROM of Docker Hub"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    format: oci
    guide: kaniko
    snippets: [kaniko.args]
    runs: 2
    script: |
      mkdir -p /workspace
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > /workspace/Dockerfile
      echo hello > /workspace/hello.txt
      cd /workspace
      sh -e {{.Work}}/snippets/kaniko.args
      # kaniko builds in its own root: the base image's layers and the COPY
      # are there once it is done.
      test -s /km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s /hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerfile
    title: "the Dockerfile guide's FROM with a rewritten reference, built by BuildKit v0.33.0 (buildctl), plain HTTP by buildkitd.toml"
    image: moby/buildkit
    tag: v0.33.0
    digest: sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
    privileged: true
    format: oci
    guide: dockerfile
    snippets: [buildkit/buildkitd.toml, dockerfile.from]
    place:
      buildkit/buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: *buildkitd
    runs: 2
    script: |
      mkdir -p {{.Work}}/ctx
      cp {{.Work}}/snippets/dockerfile.from {{.Work}}/ctx/Dockerfile
      # The build argument is the one the snippet tells the reader to pass,
      # and it names this instance.
      REGISTRY=$(sed -n 's/.*--build-arg REGISTRY=\([^ ]*\).*/\1/p' {{.Work}}/snippets/dockerfile.from)
      echo "REGISTRY=$REGISTRY"
      case "$REGISTRY" in {{.HostPort}}|{{.HostPort}}/*) ;; *) echo "KM-REGISTRY-NOT-THIS-INSTANCE"; exit 1;; esac
      buildctl build --frontend dockerfile.v0 --local context={{.Work}}/ctx --local dockerfile={{.Work}}/ctx \
        --opt build-arg:REGISTRY="$REGISTRY" --opt build-arg:IMAGE={{.BaseImage}}:latest \
        --output type=local,dest={{.Work}}/rootfs
      test -s {{.Work}}/rootfs/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: multiarch-pull
    title: "Docker Engine 27.5.1: docker pull --platform of both platforms of one tag, one index, two manifests, layer 1 once"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      docker pull --platform {{.OtherPlatform}} {{.Image}}
      docker image inspect {{.Image}} | grep -q '"Architecture": "{{slice .OtherPlatform 6}}"' && echo KM-OTHER-OK
      docker pull --platform {{.Platform}} {{.Image}}
      docker image inspect {{.Image}} | grep -q '"Architecture": "{{slice .Platform 6}}"' && echo KM-NATIVE-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-OTHER-OK", "KM-NATIVE-OK", "KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]
        index_requests: 1
        references: 1

  - id: dedup-two-registries
    title: "Docker Engine 27.5.1: one image through the docker repo and the ghcr repo, one blob per layer, two references"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.pull]
    snippet_repos:
      docker.pull: ghcr
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      docker pull {{.Image}}
      # dockerd's own copy goes, so that the second pull asks the mirror for
      # every layer again, through the other repo.
      docker rmi {{.Image}}
      export IMAGE={{.Image}}:latest
      sh -e {{.Work}}/snippets/docker.pull
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        references: 2
        other_registry_blobs: 0

  - id: tag-moves
    title: "Docker Engine 27.5.1: a tag moved on the registry is served at its new digest after one HEAD"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    move_tag: { image: app, tag: latest, to: "2.0" }
    script: |
      docker pull {{.Image}}:latest
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      last_stdout_contains: ["Digest: {{.MovedDigest}}"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        head_revalidations: 1

  - id: bearer-and-redirect
    title: "skopeo 1.22.3 through the docker repo: Bearer tokens once per scope, blobs from a CDN that never sees a credential"
    image: quay.io/skopeo/stable
    tag: v1.22.3
    digest: sha256:6cc6b5002dc40f2adf2b3b32e775c9d50c3cf63e15100f15581be6971ab0c9e5
    format: oci
    guide: podman
    snippets: [registries.conf]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      skopeo copy docker://docker.io/{{.Image}}:latest dir:{{.Work}}/out
      skopeo copy docker://docker.io/{{.BaseImage}}:latest dir:{{.Work}}/base
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        token_requests: 1
        cdn_saw_auth: false
      metrics:
        - name: kissmirror_upstream_ratelimit_limit
          labels: ['repo="docker"', 'upstream="docker.io"']
          value: 100
        - name: kissmirror_upstream_ratelimit_remaining
          labels: ['repo="docker"', 'upstream="docker.io"']
          value: 90

  - id: nexus-pypi-alias
    title: "pip through the Nexus-shaped URL /repository/pypi-all/simple/: an existing client configuration, unchanged"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: quick
    format: pypi
    guide: pip
    runs: 2
    setup: |
      # What a machine configured for Nexus already has (OCI spec §4.4).
      cat > /etc/pip.conf <<'KM_PIP'
      [global]
      index-url = {{.Host}}/repository/pypi-all/simple/
      trusted-host = {{.Hostname}}
      KM_PIP
    script: |
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- npm (npm spec §9.2)
  #
  # Every npm row installs its family's app, whose tree is a library, a core
  # package and a scoped util. The rows with `lockfile: true` install from a
  # package-lock.json whose resolved URLs name https://registry.npmjs.org/,
  # as a developer outside the network commits it: npm replaces that host by
  # its configured registry, and the harness asserts that no request reached
  # the fixture registry but through the mirror. Every row runs twice, in a
  # fresh container: the second run is served from the mirror's store
  # alone.
  #
  # Node 20 reached its end of life on 2026-04-30 and is not a row (step-1
  # spec §11.7); RHEL 9's oldest supported stream is nodejs:22.

  - id: npm-node24
    title: "npm 11.19 on node:24-slim: the npmjs lockfile through the mirror, npm view, dist-tag ls, audit; the three npm snippets"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: quick
    format: npm
    guide: npm
    snippets: [npmrc, npm.env, npm.check]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    script: |
      npm --version
      sh -e {{.Work}}/snippets/npm.check
      grep -q '"resolved": "https://registry.npmjs.org/' package-lock.json
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMApp}} version --cache {{.Work}}/npm-cache --prefer-online)"
      npm dist-tag ls {{.NPMApp}} --cache {{.Work}}/npm-cache
      npm audit --cache {{.Work}}/npm-cache && echo KM-AUDIT-OK
      # The environment-variable form reaches the same registry, with no
      # .npmrc left anywhere.
      rm -rf /root/.npmrc node_modules {{.Work}}/npm-cache
      . {{.Work}}/snippets/npm.env
      echo "KM-REGISTRY=$(npm config get registry)"
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-ENV-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains:
        - PONG
        - "KM-REQUIRE-OK {{.NPMAppVersion}}"
        - "KM-VIEW={{.NPMAppVersion}}"
        - "latest: {{.NPMAppVersion}}"
        - KM-AUDIT-OK
        - "KM-REGISTRY={{.Registry}}"
        - "KM-ENV-OK {{.NPMAppVersion}}"
        - KM-OK
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4
        documents_last: 0

  - id: npm-node22
    title: "npm 10.9 on node:22-slim: the npmjs lockfile through the mirror, cold then warm"
    image: node
    tag: 22-slim
    digest: sha256:43ac6c60b8f89723f746e8a92ce91abd5017e627ce1ddfe4238355d3a30b772c
    tier: full
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    script: &npm-ci-script |
      npm --version
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert: &npm-ci-assert
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: npm-debian-stable
    title: "Debian 13 (trixie, stable) npm: npm 9.2.0 on Node.js 20.19"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    tier: full
    network: "apt-get install npm needs the Debian repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: &npm-apt |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y npm >/dev/null 2>&1
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-ubuntu-2404
    title: "Ubuntu 24.04 LTS npm: npm 9.2.0 on Node.js 18.19"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    tier: full
    network: "apt-get install npm needs the Ubuntu repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: *npm-apt
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-ubuntu-2604
    title: "Ubuntu 26.04 LTS npm: npm 9.2.0 on Node.js 22.22"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: full
    network: "apt-get install npm needs the Ubuntu repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: *npm-apt
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-rhel9
    title: "RHEL 9 nodejs:22 module: npm 10.9.8, the oldest stream under standard support"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "9.6"
    digest: sha256:dec374e05cc13ebbc0975c9f521f3db6942d27f8ccdf06b180160490eef8bdbc
    tier: full
    network: "dnf module install nodejs:22 needs the RHEL 9 repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: |
      dnf -y -q module enable nodejs:22 >/dev/null 2>&1
      dnf -y -q install nodejs npm >/dev/null 2>&1
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-pinned
    title: "the pinned scope, @km-internal from the private registry, behind its token, from an npmjs lockfile"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    family: pinned
    upstream: internal
    lockfile: true
    runs: 2
    script: |
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMUtil}} version --cache {{.Work}}/npm-cache)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-VIEW=1.0.0", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: npm-nexus-alias
    title: "npm through the Nexus-shaped URL /repository/npm-group/: an existing client configuration, unchanged, and tarball URLs that keep it"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: quick
    format: npm
    guide: npm
    lockfile: true
    runs: 2
    setup: |
      # What a machine configured for Nexus already has (OCI spec §4.4).
      echo "registry={{.Host}}/repository/npm-group/" > /root/.npmrc
    script: |
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-TARBALL=$(npm view {{.NPMApp}} dist.tarball --cache {{.Work}}/npm-cache)"
      echo KM-OK
    assert:
      stdout_contains:
        - "KM-REQUIRE-OK {{.NPMAppVersion}}"
        - "KM-TARBALL={{.Host}}/repository/npm-group/{{.NPMApp}}/-/{{.NPMApp}}-{{.NPMAppVersion}}.tgz"
        - KM-OK
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0

  - id: yarn-classic
    title: "Yarn 1.22.22 through corepack on node:24-slim: a yarn.lock made behind the mirror, then a frozen install from it"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: &corepack-env ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0"]
    format: npm
    guide: yarn
    snippets: [yarn.config]
    runs: 2
    setup: |
      corepack enable
      corepack prepare yarn@1.22.22 --activate >/dev/null
    script: |
      yarn --version
      sh -e {{.Work}}/snippets/yarn.config
      yarn install --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      grep -q '{{.Registry}}' yarn.lock && echo KM-LOCK-NAMES-THE-MIRROR
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules {{.Work}}/yarn-cache
      yarn install --frozen-lockfile --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-LOCK-NAMES-THE-MIRROR", "KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: yarn-berry
    title: "Yarn 4.18.1 through corepack on node:24-slim: .yarnrc.yml with the plain-HTTP whitelist, then an immutable install"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0", "YARN_ENABLE_GLOBAL_CACHE=false", "YARN_ENABLE_TELEMETRY=0"]
    format: npm
    guide: yarn-berry
    snippets: [yarnrc.yml]
    place:
      yarnrc.yml: /tmp/km/.yarnrc.yml
    runs: 2
    setup: |
      corepack enable
      corepack prepare yarn@4.18.1 --activate >/dev/null
    script: |
      yarn --version
      yarn install
      yarn node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf .yarn/cache .pnp.cjs .pnp.loader.mjs
      yarn install --immutable
      yarn node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: pnpm
    title: "pnpm 12.6.0 through corepack on node:24-slim: a lockfile made behind the mirror, then a frozen install into an empty store"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads pnpm itself from registry.npmjs.org"
    env: *corepack-env
    format: npm
    guide: pnpm
    snippets: [pnpm.npmrc]
    place:
      pnpm.npmrc: /tmp/km/.npmrc
    runs: 2
    setup: |
      corepack enable
      corepack prepare pnpm@12.6.0 --activate >/dev/null
    script: |
      pnpm --version
      pnpm install --reporter=append-only --store-dir {{.Work}}/store-1
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules
      pnpm install --frozen-lockfile --reporter=append-only --store-dir {{.Work}}/store-2
      node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: bun
    title: "bun canary (nightly), the edge column: bunfig.toml, then a frozen install into an empty cache; never blocking"
    image: oven/bun
    tag: canary
    digest: sha256:dc9c512cd22ab5ff20ff7db32c7b3d19ce212873442d176ef7f43352993d310a
    tier: full
    edge: true
    format: npm
    guide: bun
    snippets: [bunfig.toml]
    place:
      bunfig.toml: /tmp/km/bunfig.toml
    runs: 2
    script: |
      bun --version
      bun install --cache-dir {{.Work}}/bun-cache-1
      bun -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules
      bun install --frozen-lockfile --cache-dir {{.Work}}/bun-cache-2
      bun -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0

  - id: npm-dockerfile
    title: "the Dockerfile guide on node:24-slim: docker build, npm ci from the npmjs lockfile, ARG never ENV"
    kind: build
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    format: npm
    guide: docker
    snippets: [dockerfile.node]
    bases:
      - ref: node:24-slim # 2026-09-25
        digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    build:
      dockerfile: dockerfile.node
      args:
        NPM_CONFIG_REGISTRY: "{{.Registry}}"
      context:
        package.json: "{{.PackageJSON}}"
        package-lock.json: "{{.Lockfile}}"
      run_after: |
        node -e "console.log('KM-REQUIRE-OK ' + require('/app/node_modules/{{.NPMApp}}').version)"
        if env | grep -qi NPM_CONFIG_REGISTRY; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]
      fixture:
        tarballs_first_min: 4
```

Replace `Makefile`:

```makefile
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live demo e2e-demo crash bench loadgen \
	bench-cloud bench-cloud-up bench-cloud-down

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	$(GO) vet -tags live ./test/...
	$(GO) vet -tags crash ./test/...
	$(GO) vet -tags bench ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate \
	./internal/format/npm:FuzzRewrite ./internal/format/npm:FuzzName ./internal/format/npm:FuzzStripLegacy
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs (the rows
# marked `tier: quick`): the oldest and the newest pip rows, one raw row, since
# step 2 the dockerd mirror row and the Nexus-shaped pypi alias row, and since
# step 4 npm on the newest Node LTS (npm-node24) and the Nexus-shaped npm alias
# row (npm-nexus-alias). Both need docker; without it the suite skips, unless
# KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for the image pulls, which
# are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

# The live suite (spec §13.1, acceptance §13.2 item 1): the real binary with no
# configuration file against pypi.org, with pip, uv and poetry in the matrix's
# own images, and against registry.npmjs.org with npm (npm spec §10). Nightly
# in CI, never blocking; skipped without the network or docker unless
# KISSMIRROR_E2E_REQUIRE=1. It listens on the default :8080, because "no
# configuration file" is the thing being tested; where that port is taken, a
# configuration file moves the two listeners and sets nothing else.
e2e-live: build
	$(GO) test -tags live -count=1 -v ./test/live/ -timeout $(LIVE_TIMEOUT)

# The demo (demo/README.md): real builds through KissMirror cold, warm and cut
# off from the internet, and a scoreboard. It builds its own images from this
# checkout, so it does not depend on `build`. e2e-demo is its live acceptance:
# the quick run, then the assertions of demo spec §10 on summary.json.
# Nightly with e2e-live, never blocking; KISSMIRROR_DEMO_FULL=1 makes it the
# full run.
DEMO_TIMEOUT ?= 70m

demo:
	demo/run.sh

e2e-demo:
	$(GO) test -tags live -count=1 -v -run '^TestDemo$$' ./test/live/ -timeout $(DEMO_TIMEOUT)

# The crash suite and the figures test (spec §13.1): kill -9 during fills, a
# deleted index, and the three places that count hits, misses and bytes agreeing
# with each other. No docker and no network: the upstream is the e2e fixture.
crash: build
	CGO_ENABLED=1 $(GO) test -tags crash -race -count=1 -v ./test/crash/ -timeout $(CRASH_TIMEOUT)

loadgen:
	$(GO) build -o bin/loadgen ./test/bench/loadgen

# `make bench` is the local smoke run: the load generator against a loopback
# instance for 30 seconds, printing its table. The figure that is published per
# release comes from bench-cloud — a laptop is not the reference node of HA
# design §8, and this target records nothing.
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
bench: build loadgen
	DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

# The Scaleway benchmark (bench/scaleway/README.md). bench-cloud is the
# ephemeral run: it creates the two machines, measures, reports and destroys
# them. bench-cloud-up leaves them up for manual work — and then they are
# billed until bench-cloud-down. Credentials come from .env's SCW_ lines.
bench-cloud:
	YES=1 bench/scaleway/run.sh all
	YES=1 bench/scaleway/run.sh down

bench-cloud-up:
	bench/scaleway/run.sh all
	@echo "the machines are still up; 'make bench-cloud-down' destroys them"

bench-cloud-down:
	YES=1 bench/scaleway/run.sh down
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet -tags e2e,live ./test/... && go test -count=1 ./test/e2e/fixture/ && make build && go test -tags e2e -count=1 -run 'TestMatrixRunsEverySnippet' ./test/e2e/ && KISSMIRROR_E2E_EDGE=1 go test -tags e2e -count=1 -timeout 30m -run 'TestE2E/rows/(npm-.*|yarn-.*|pnpm|bun)$' ./test/e2e/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The thirteen rows pull their images once (about five minutes warm); the live test is opt-in (`go test -tags live -run TestLiveNPM ./test/live/`) and needs the network.

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e test/e2e/e2e_test.go test/e2e/fixture test/e2e/instance_test.go test/e2e/matrix.yaml test/e2e/matrix_test.go test/e2e/oci_test.go test/e2e/rows_test.go test/live test/live/live_test.go
git commit -m "test(e2e,live): the npm fixture registry, thirteen matrix rows for npm, yarn, pnpm, bun and a Dockerfile build with the lockfile and pin assertions, the harness starting two registries, the live install from registry.npmjs.org"
```

---

## Amendments, rulings and deferred minors

| Topic | What the plan does, and why |
|---|---|
| Amendments after the drafting and the review (already in the code above, and written into spec §14) | The lanes' rulings: names follow npm's rule for existing packages (capitals accepted, `-`, `node_modules`, `favicon.ico` and leading dots refused); the rewriter splices tarball URLs into the upstream's bytes and drops a version whose tarball cannot be served; npm does not rewrite mirror URLs back (probed), so the guides give a search-and-replace; the upstream of a tarball is chosen before the engine's file request, from the abbreviated document, and remembered in an origins cache; no separate not-found entry for an unlisted file; a tarball URL without `.tgz` is named `<name>-<version>.tgz`; gzip audit bodies are decoded in the format; `services: false` loads everywhere and `show` writes it on npm upstreams; the Dockerfile guide is env `docker`; `client-config npm --env`; each guide's pitfalls say what its client does with lockfiles; only the npm rows install from an npmjs-named lockfile; Node 20 rows removed (end of life); the `edge` row field; the live harness moves its listeners when the default ports are taken. The review's (Fable, live probe with a fake pinned registry, the public registry and npm 11 in `node:24`) findings, fixed in one wave and re-reviewed: **Critical**, a document render cost ten times the document, once per host, undeduplicated and unbounded (2.2 GB for 24 concurrent requests) → one sentinel-based copy per document, singleflight, four large renders at a time, a splicing rewrite at 1.2 times the document, 60 MB for the same burst; **Important**, audit bodies sent the pinned scopes' names to the public registry → stripped from both body shapes, `audit=false` in the pitfalls; the read-only 405 body was plain text, which npm never shows → JSON; the operator memory note. **Minor**, fixed: no invented `Content-Type` on relayed answers, a request without `Host` answers 400, SRI `sha256-` verified, the Dockerfile guide's `CMD`. The scoped re-review of that wave found one **Important** of its own: the legacy audit-body stripper cost depth times size (a hostile 7.5 KB gzipped request nested ten thousand levels took 25 s of CPU and 70 GB of allocation) → rewritten as a single pass and capped at 64 levels of nesting (400 beyond); `listed` reads a tarball's `dist` with the same raw scanner instead of decoding the whole document. |
| Re-based before the execution | The draft was made against main af2c632; by the time execution started, main was at 16c2be3 with other sessions' code (an HTTP/2 health check and an idle-connection close in `internal/upstream/client.go`, a cuttable network in the cache test harness, the demo's Makefile targets and live test). The three files this plan replaces whole that had changed there (`client.go` in Task 1, `internal/cache/harness_test.go` in Task 2, the `Makefile` in Task 6) were merged, every task replayed again on a clean checkout of 16c2be3 (red before its code, green after, end state equal to the draft), and the blocks above are the merged files. |
| The execution's final review (already in the code above) | The six tasks were transcribed by fresh implementers, byte-identical to the verified draft, each reviewed clean; the final whole-branch review (a live probe of the built binary against registry.npmjs.org, a pinned fake registry and npm 11 in `node:24`, and of the three merged files under an upstream outage) found no Critical or Important issue. Two of its minors were fixed before merge: `make fuzz` now runs `FuzzStripLegacy`, and the Dockerfile guide's check points at the install's own fetched URLs under `docker build --no-cache` instead of at a faster second build, which is Docker's layer cache. |
| Deferred minors (none blocking) | An upstream document over 64 MiB reaches the format as a plain upstream error with no event naming the package (the engine would have to carry `ErrPageTooLarge`); a repo with several upstreams reads one document per package after a restart until the origins cache warms; the legacy audit body's root `name` is still sent, and a lockfile v1 alias written as a value (`npm:@myco/x@1.0.0`) is not stripped; a hash mismatch found after the headers went out is an aborted transfer, re-fetched on the next request (step-1 engine; a remembered mismatch would spare the upstream); `admin purge` takes a key glob (`'<name>/*'`), a bare package name deletes nothing and could expand; the nightly job must set `KISSMIRROR_E2E_EDGE=1` (no CI exists yet); with two or more open upstreams and a cold origins cache, an outage of an earlier one makes a tarball held under a later one answer 502 (ask the engine whether the key is held under any candidate first, or persist the origins cache); documents are served uncompressed (typescript's full document is 15.7 MB per request); an early 413 on a declared oversized audit body may reach the client as a reset; no concurrency bound on audit forwards; a 3xx answer to a relayed POST loses its Location; `validFile` allows 255-byte names while a store segment holds 250; two client answers carry the `npm:` error prefix; a version whose last `dist` carries a non-string `integrity` or `shasum` is advertised by the document but refused by the tarball lookup (fail closed, a 404; the rewrite could drop it); a flat audit body of about 8 KB costs about 115 ms and 140 MB of short-lived allocation per request with no concurrency bound on the audit endpoints (linear, a memo of the pin check per name would halve it); the depth cap counts JSON levels, not dependency levels (about 31 nested `node_modules`); one `listed` test case named "escapes are read" carries no escape. |
| Rulings on the review's declined list | The thirteen rows, the fuzzers, the race runs and the live install are the evidence; Artifactory and GitHub Packages stay untested upstreams (§3); the stricter pypi sha256 form is safer than the mismatch-after-download it replaces and is covered by the engine's `parseHash` tests. |
