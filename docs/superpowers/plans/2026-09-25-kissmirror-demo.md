# KissMirror Demo — Three Acts Through One Mirror, and a Live Acceptance Run — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `./demo/run.sh` starts KissMirror, BuildKit on a network with no way out, and a runner, then builds real workloads (container images from five registries, Python wheels with pip and uv, the Go toolchain tarball) three times: cold, warm, and with KissMirror cut off from the internet; a scoreboard shows per format and per act the time, the bytes fetched from the internet and the hit rate; `summary.json` feeds a live acceptance test. Task 1 first fixes the product defect the demo's first live run exposed: a dead pooled HTTP/2 connection held a stale answer for 30–91 s.

**Architecture:** `demo/compose.yaml` declares the topology with fixed names: `kissmirror` (built from the checkout) on `builders` (`internal: true`) and `egress`; `buildkit` on `builders` only, its `RUN` steps sharing its network namespace, its registries mirrored to KissMirror; `front`, a socat relay that publishes the dashboard and forwards only to KissMirror, so the dashboard survives the cut; `demo`, the runner, with the Docker socket. The runner (`demo/runner`, package main, standard library and yaml.v3) discovers the served formats from `/_status` and the workloads from `demo/workloads/<format>/`, empties BuildKit's state before every act, runs the builds in parallel with `buildctl`, measures per format from `/_metrics` deltas, disconnects KissMirror from `egress` and invalidates every repo for Act 3, reconnects on every exit path, and prints an ANSI or plain UI and the scoreboard. `run.sh` wraps compose, the port check, signal forwarding and `down`.

**Tech Stack:** Go 1.26 (standard library, `gopkg.in/yaml.v3`, already required), bash 3.2+, Docker Compose v2, `moby/buildkit` v0.33.0, `docker:29.8.1-cli`, `alpine/socat` 1.8.1.3, all images pinned by manifest-list digest (2026-09-25). No new Go dependency.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-demo-design.md` (amended after the drafting, §13), and for Task 1 the step-1 spec `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` §7.1 and §13.2, which Task 1 amends.

**How this plan was made:** as Plans B to E: the code was written and tested first in a scratch copy by two drafting agents in parallel (the runner's offline core; the orchestration, the stack and the live runs), merged, run for real on an arm64 laptop against the real registries (quick, full, a TTY run, SIGINT in Act 3, the live test in both modes); the first live run exposed the product defect Task 1 fixes, fixed by a third agent test first; the whole draft was reviewed by the strongest model, fixed in one wave (verified live again: full run in 84 s, Act 3 from 2m47s to 15 s, the dashboard answering through Act 3, a rerun after a killed run), re-reviewed, then replayed task by task on a clean checkout (each task's tests fail before its code and pass after; the end state equals the draft) and only then assembled: every code block below is a tested file, byte for byte.

## Global Constraints

- Go `1.26`, module `github.com/jonhicks/kissmirror`. **No new dependency; `go.mod` and `go.sum` do not change.** The runner imports the standard library and `gopkg.in/yaml.v3` only.
- `gofmt -l .` prints nothing; `go vet ./...` is silent, and so are `go vet -tags e2e ./test/...`, `-tags live` and `-tags crash`.
- **No product change except Task 1** (`internal/upstream/client.go`). Nothing under `internal/` or `cmd/` changes in Tasks 2–5.
- **Nothing is built into the repository root and no binary is committed.** A local build of the runner goes to `bin/` (`go build -o bin/demo-runner ./demo/runner`); `demo/out/` is ignored.
- Every image is pinned by manifest-list digest with its tag in a comment; every package the workloads install is pinned by version, the Go tarball by sha256.
- Fixed names: containers `kissmirror-demo`, `kissmirror-demo-front`, `kissmirror-demo-buildkit`, `kissmirror-demo-runner`, `kissmirror-demo-reset`; networks `kissmirror-demo-builders` (internal), `kissmirror-demo-egress`, `kissmirror-demo-front`; volumes `kissmirror-demo-data`, `kissmirror-demo-buildkit-state`.
- The builders never have a route to the internet: BuildKit and the runner are on `builders` only; the only containers with another network are KissMirror (`egress`) and the relay (`front`, which forwards to `kissmirror:8080` only, IP forwarding off).
- Runner exit codes: 0 every job passed and the honesty check held; 1 a job failed or the honesty check failed; 2 preflight; 128 + signal on SIGINT/SIGTERM. KissMirror is reconnected to `egress` on every exit path.
- `demo/run.sh`, `demo/runner/testdata/bin/docker` and `demo/runner/testdata/bin/buildctl` are executable (`chmod +x`; `TestFakesAreExecutable` checks the fakes).
- Comments say why, in full sentences, with spec references; English. (Em-dashes are fine: the repository's Go comments use them; an earlier version of this plan said otherwise by mistake.)
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given, byte for byte (goldens and captures included: no trailing spaces are added or removed); a replaced file is overwritten whole. Edits to existing documents (the step-1 spec, the Makefile) are given as exact before/after text.

## Review Focus

1. **Ctrl-C or SIGTERM in the middle of Act 3.** A person who interrupts the demo expects KissMirror back on the internet, a partial scoreboard and a clean exit, not a stack left disconnected. Pinned by Task 4's `TestReconnectOnEveryExitPath`, `TestSignalDuringCutReconnects`, `TestSignalDuringResetSaysInterrupted`, `TestSignalDuringPreflightSaysInterrupted` and `TestSignalDuringColdAct`, and by Task 5's `TestRunShForwardsSignalsToTheRunner` (a signal that arrives before the runner's container exists is still forwarded).
2. **BuildKit keeping state between acts.** The warm figures would then measure BuildKit, not KissMirror. Pinned by Task 3's `TestSummaryHonest` and `TestRenderScoreboardDishonest`, Task 4's `TestHonestyViolationFails` (exit 1), and Task 5's live assertion 5.
3. **KissMirror's figures pass lagging behind the builds.** The dedup figure would read 0 after Act 1. Pinned by Task 4's `TestDedupAfterASlowFiguresPass` (a 12 s lag).
4. **The network dying under a pooled connection, and a slow but healthy upstream.** The first must be answered stale within seconds, the second must not be mistaken for the first. Pinned by Task 1's `TestARequestOnADeadHTTP2ConnectionFailsFast`, `TestAPageOnADeadHTTP2ConnectionFailsFast`, `TestASlowHTTP2UpstreamIsNotADeadOne`, `TestAFailureClosesTheIdleConnections` and `TestACutNetworkIsAnsweredStaleWithoutWaitingTheHeaderTimeout`.
5. **A mistake in a workload file** (an unknown key such as the old `repos:`, two workloads of one format, a template typo, a missing Dockerfile). It must stop the run in preflight with a message naming the file, not fail a build in Act 1. Pinned by Task 2's `TestLoadWorkloadsErrors` and Task 4's `TestPreflightFailures`.

## File Structure

```
internal/upstream/liveness_test.go                   new       Task 1
internal/cache/harness_test.go                       replaced  Task 1
internal/cache/lookup_test.go                        replaced  Task 1
internal/upstream/client.go                          replaced  Task 1
demo/runner/metrics_test.go                          new       Task 2
demo/runner/status_test.go                           new       Task 2
demo/runner/workload_test.go                         new       Task 2
demo/runner/measure_test.go                          new       Task 2
demo/runner/testdata/metrics-before.txt              new       Task 2
demo/runner/testdata/metrics-after.txt               new       Task 2
demo/runner/testdata/status.json                     new       Task 2
demo/runner/main.go                                  new       Task 2
demo/runner/metrics.go                               new       Task 2
demo/runner/status.go                                new       Task 2
demo/runner/workload.go                              new       Task 2
demo/runner/measure.go                               new       Task 2
demo/runner/golden_test.go                           new       Task 3
demo/runner/summary_test.go                          new       Task 3
demo/runner/scoreboard_test.go                       new       Task 3
demo/runner/ui_test.go                               new       Task 3
demo/runner/testdata/summary.golden.json             new       Task 3
demo/runner/testdata/scoreboard-full.golden          new       Task 3
demo/runner/testdata/scoreboard-partial.golden       new       Task 3
demo/runner/testdata/ui-plain.golden                 new       Task 3
demo/runner/testdata/ui-tty.golden                   new       Task 3
demo/runner/summary.go                               new       Task 3
demo/runner/scoreboard.go                            new       Task 3
demo/runner/ui.go                                    new       Task 3
demo/runner/harness_test.go                          new       Task 4
demo/runner/mirror_test.go                           new       Task 4
demo/runner/docker_test.go                           new       Task 4
demo/runner/preflight_test.go                        new       Task 4
demo/runner/acts_test.go                             new       Task 4
demo/runner/main_test.go                             new       Task 4
demo/runner/testdata/bin/docker                      new       Task 4
demo/runner/testdata/bin/buildctl                    new       Task 4
demo/runner/testdata/runsh/docker                    new       Task 4
demo/workloads/oci/workload.yaml                     new       Task 4
demo/workloads/oci/Dockerfile                        new       Task 4
demo/workloads/pypi/workload.yaml                    new       Task 4
demo/workloads/pypi/Dockerfile                       new       Task 4
demo/workloads/pypi/requirements.txt                 new       Task 4
demo/workloads/pypi/requirements-quick.txt           new       Task 4
demo/workloads/raw/workload.yaml                     new       Task 4
demo/workloads/raw/Dockerfile                        new       Task 4
demo/runner/mirror.go                                new       Task 4
demo/runner/docker.go                                new       Task 4
demo/runner/preflight.go                             new       Task 4
demo/runner/acts.go                                  new       Task 4
demo/runner/main.go                                  replaced  Task 4
demo/runner/runsh_test.go                            new       Task 5
test/live/demo_test.go                               new       Task 5
contrib/docker/Dockerfile.dockerignore               new       Task 5
demo/runner/Dockerfile.dockerignore                  new       Task 5
demo/compose.yaml                                    new       Task 5
demo/kissmirror.yaml                                 new       Task 5
demo/buildkitd.toml                                  new       Task 5
demo/runner/Dockerfile                               new       Task 5
demo/run.sh                                          new       Task 5
demo/.gitignore                                      new       Task 5
demo/README.md                                       new       Task 5
demo/demo.tape                                       new       Task 5
```

Edited, not replaced: `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` (Task 1), `Makefile` (Task 5).

---

### Task 1: The upstream client finds a dead connection in seconds (product fix)

The demo's first live run showed Act 3 taking 2m47s: when the route to an upstream disappears, a pooled HTTP/2 connection receives no FIN and no RST and stays in the pool; a response-header timeout cancels only the stream, so every attempt of a revalidation reuses the dead connection and waits the full 30 s (a page makes three attempts: 91 s). New dials would fail at once, but nothing forced one. The fix is two lines of transport policy: an HTTP/2 health check (Go 1.26's `http.HTTP2Config`: a PING after `pingAfter` = 5 s with no frame received, the connection closed if no answer comes within `pingTimeout` = 15 s (Go's default; a shorter wait would close healthy connections on slow links, where the PING's answer queues behind a large body), which fails the requests waiting on it with an error our retry and the engine's stale answer take over), and, after any transport error, `CloseIdleConnections` so that the next request dials afresh (this is what helps HTTP/1.1, which has no ping). A slow but healthy upstream still answers PINGs at the HTTP/2 layer, so the §7.1 timeouts keep deciding about it; data flowing resets the ping timer, so an active download is never pinged.

The tests freeze connections without closing them (`cuttable` listener: accepted connections go silent both ways, new ones are dropped at accept, as ENETUNREACH would). `internal/cache`'s fake upstreams gain the same listener (the `cuttable` types are intentionally identical in both test packages: test code cannot be shared across packages without an exported helper, and neither package should export one), a `cut()` method and an `h2` switch, so the engine-level test fills over HTTP/2, advances the clock, cuts and expects a stale answer within the real bound (about 20 s with the real durations, so this one test is slow on purpose) and the next one within 1 s.

**Files:**
- Replace: `internal/upstream/client.go`
- Test: `internal/upstream/liveness_test.go`
- Test: `internal/cache/harness_test.go` (replace)
- Test: `internal/cache/lookup_test.go` (replace)
- Modify: `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` (§7.1, §13.2)

**Interfaces:**
- Consumes: `internal/upstream` as it is (`New`, `Client.Fetch`, `send`), `internal/cache`'s test harness.
- Produces: package variables `pingAfter`, `pingTimeout` (`time.Duration`, tests shorten them); `http.Transport.HTTP2` set in `New`; `send` closes idle connections after a transport error. In `internal/cache/harness_test.go`: `upstreamSpec.h2 bool`, `newFakeUpstream(t, spec)`, `(*fakeUpstream).cut()`. No exported API changes.

- [ ] **Step 1: Write the failing tests**

Create `internal/upstream/liveness_test.go`:

```go
package upstream

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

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

// cuttableServer starts an upstream over TLS whose network the test can cut,
// speaking HTTP/2 when h2 is set and HTTP/1.1 otherwise, and a client that
// trusts it.
func cuttableServer(t *testing.T, h2 bool, h http.Handler) (*Client, *cuttable, string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = h2
	l := newCuttable(srv.Listener)
	srv.Listener = l
	srv.StartTLS()
	t.Cleanup(srv.Close)
	// Registered after srv.Close, so run before it: the handlers and the
	// connections blocked by the cut are let go first.
	t.Cleanup(l.release)

	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return newClient(t, newDeps(), srv.URL, nil, config.Egress{CAFile: ca}), l, srv.URL
}

// shortPings shortens the health check of HTTP/2 connections for one test.
func shortPings(t *testing.T) {
	t.Helper()
	after, timeout := pingAfter, pingTimeout
	pingAfter, pingTimeout = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { pingAfter, pingTimeout = after, timeout })
}

// patience bounds a request after the cut, so that a test that fails says so
// in seconds rather than after the header timeout.
func patience(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// get fetches path and reads its body, and says which protocol answered.
func get(t *testing.T, c *Client, url string) (string, string) {
	t.Helper()
	resp, err := c.Fetch(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return body(t, resp), resp.Proto
}

// P1: the network dies under a pooled HTTP/2 connection. The next request
// goes down that connection, which nothing has closed, and used to wait the
// whole response header timeout (30 s, and 90 s over the three attempts of a
// page) before the engine could answer stale. The health check of the
// connection finds it dead within pingAfter + pingTimeout; the request fails
// then, and the one after it dials, which fails at once.
func TestARequestOnADeadHTTP2ConnectionFailsFast(t *testing.T) {
	shortPings(t)
	c, l, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	if b, proto := get(t, c, url+"/a"); b != "ok" || proto != "HTTP/2.0" {
		t.Fatalf("the first fetch: %q over %s", b, proto)
	}

	l.cut()
	start := time.Now()
	_, err := c.Fetch(patience(t), http.MethodGet, url+"/a", nil)
	if err == nil {
		t.Fatal("a request after the cut must fail")
	}
	// Ten times the health check's bound, and a fraction of the 30 s the
	// request waited before.
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the request failed after %s: the dead connection was not detected (%v)", took, err)
	}

	// The dead connection is gone: the next request dials, and a dial that
	// cannot reach the upstream fails at once.
	start = time.Now()
	if _, err := c.Fetch(patience(t), http.MethodGet, url+"/a", nil); err == nil {
		t.Fatal("a request after the cut must fail")
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("the request after the first failure took %s", took)
	}
}

// The same through Page, whose three attempts each used to wait the header
// timeout on the same dead connection.
func TestAPageOnADeadHTTP2ConnectionFailsFast(t *testing.T) {
	shortPings(t)
	c, l, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>page</html>")
	}))
	if p, err := c.Page(ctx, url+"/simple/x/", nil); err != nil || p.Status != http.StatusOK {
		t.Fatalf("the first page: %+v %v", p, err)
	}
	l.cut()
	start := time.Now()
	if _, err := c.Page(patience(t), url+"/simple/x/", nil); err == nil {
		t.Fatal("a page after the cut must fail")
	}
	// The health check's bound plus the two retry delays (1.2 s), with room.
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the page failed after %s", took)
	}
}

// The health check tells a dead connection from a slow upstream: a server
// that takes its time before its headers, or between the bytes of a body,
// still answers the pings, and its answer arrives whole. The waits are many
// times the health check's bound.
func TestASlowHTTP2UpstreamIsNotADeadOne(t *testing.T) {
	shortPings(t)
	wait := 5 * (pingAfter + pingTimeout)
	c, _, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(wait) // a slow registry token realm, a busy repository manager
		w.Header().Set("Content-Length", "6")
		io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		time.Sleep(wait) // a body that trickles
		io.WriteString(w, "def")
	}))
	if b, proto := get(t, c, url+"/slow"); b != "abcdef" || proto != "HTTP/2.0" {
		t.Fatalf("a slow upstream: %q over %s", b, proto)
	}
	if c.BreakerOpen() {
		t.Error("a slow upstream is not a failing one")
	}
}

// HTTP/1.1 has no ping: a request on a dead pooled connection waits the
// header timeout, which is the documented limit. What the client does ensure
// is that it waits once: the failure closes the other idle connections of
// the upstream, which died with the network, so the next request dials —
// and fails at once — instead of taking the next dead one from the pool.
func TestAFailureClosesTheIdleConnections(t *testing.T) {
	c, l, url := cuttableServer(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			// Holds two requests together, so that the pool ends with two
			// connections.
			time.Sleep(100 * time.Millisecond)
		}
		io.WriteString(w, "ok")
	}))
	c.http.Transport.(*http.Transport).ResponseHeaderTimeout = 200 * time.Millisecond
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if b, proto := get(t, c, url+"/wait"); b != "ok" || proto != "HTTP/1.1" {
				t.Errorf("the first fetches: %q over %s", b, proto)
			}
		})
	}
	wg.Wait()

	l.cut()
	_, err := c.Fetch(ctx, http.MethodGet, url+"/a", nil)
	if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("the first request after the cut waits the header timeout: %v", err)
	}
	_, err = c.Fetch(ctx, http.MethodGet, url+"/a", nil)
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("the second request must dial and fail at once, not wait on the other dead connection: %v", err)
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
	tls   bool // served over https, with a certificate the rig trusts
	h2    bool // and over HTTP/2, which needs tls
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
				Name: s.name, URL: u.URL + "/", Names: s.names,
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

Replace `internal/cache/lookup_test.go`:

```go
package cache

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// /raw/<path> is a raw file, looked up over the candidates of the repo;
// /list/<path> is a directory listing, which is only ever proxied.
func init() {
	testRoutes["/raw/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeRevalidated(w, r, rawRequest(g, rest))
	}
	testRoutes["/list/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServePassthrough(w, r, rawRequest(g, rest))
	}
}

func rawRequest(g *rig, path string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: path, Key: path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + path },
	}
}

func TestRevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/dist/node.tar.gz", "version one")

	resp, body := g.prime("/raw/dist/node.tar.gz", rawID("up", "dist/node.tar.gz"))
	if body != "version one" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	resp, _ = g.mustGet("/raw/dist/node.tar.gz")
	if resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" || resp.Header.Get("Cache-Control") != "" {
		t.Fatalf("a raw hit carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}
	if up.hitsOf("/dist/node.tar.gz") != 1 {
		t.Fatal("a fresh object is served without asking the upstream")
	}

	// Past the ttl the upstream is asked with the stored validators; a 304
	// confirms the copy.
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version one" || resp.Header.Get(CacheHeader) != "hit" || up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Fatalf("%q %s, %d requests", body, resp.Header.Get(CacheHeader), up.hitsOf("/dist/node.tar.gz"))
	}
	if up.lastRequest().Header.Get("If-None-Match") == "" || up.lastRequest().Header.Get("If-Modified-Since") == "" {
		t.Errorf("the revalidation must be conditional: %v", up.lastRequest().Header)
	}
	if m, _ := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz")); !m.CheckedAt.Equal(g.clock.now()) {
		t.Errorf("a 304 bumps checked_at: %v", m.CheckedAt)
	}
	g.mustGet("/raw/dist/node.tar.gz")
	if up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Error("the confirmed copy is fresh again")
	}

	// The upstream has a new version: a 200 replaces the object.
	up.serve("/dist/node.tar.gz", "version two, longer")
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version two, longer" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the replacement", func() bool {
		m, err := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz"))
		return err == nil && m.Size == int64(len("version two, longer"))
	})
	if resp, body = g.mustGet("/raw/dist/node.tar.gz"); body != "version two, longer" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the replacement: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An upstream 404 is an answer, not an outage: the copy goes, and the answer
// is remembered for not_found_ttl.
func TestNotFoundIsAnAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/removed.tar.gz", "malware")
	g.prime("/raw/removed.tar.gz", rawID("up", "removed.tar.gz"))

	up.remove("/removed.tar.gz")
	g.advance(2 * time.Hour)
	resp, _ := g.mustGet("/raw/removed.tar.gz")
	if resp.StatusCode != http.StatusNotFound || g.held(rawID("up", "removed.tar.gz")) {
		t.Fatalf("%d, held=%v", resp.StatusCode, g.held(rawID("up", "removed.tar.gz")))
	}
	if _, ok, _ := g.ix.Get("tools", "up", "removed.tar.gz"); ok {
		t.Error("the index row must go with the object")
	}

	g.settle() // so that the next requests cannot join the fill that answered
	before := up.hitsOf("/removed.tar.gz")
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	g.advance(11 * time.Minute)
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before+1 {
		t.Error("after not_found_ttl the upstream is asked again")
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_negative_cache_hits_total{repo="tools"} 1`) ||
		!strings.Contains(text.String(), "kissmirror_negative_cache_entries 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// Only a clean 404 moves to the next upstream; an error never does, unless
// the last known answer of that upstream was "not found".
func TestFallThroughAndLastKnownAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	first, second := g.ups["first"], g.ups["second"]
	second.serve("/tool.tar.gz", "from second")

	resp, body := g.mustGet("/raw/tool.tar.gz")
	if body != "from second" || first.hitsOf("/tool.tar.gz") != 1 {
		t.Fatalf("a 404 of the first upstream moves on: %q %v", body, resp.Header)
	}
	// The last byte reaches the client just before the commit.
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "tool.tar.gz")) })

	// The first upstream goes down and its negative entry expires: its last
	// known answer is still "not found", so the lookup moves on.
	first.setDown(true)
	g.advance(30 * time.Minute)
	if _, body = g.mustGet("/raw/tool.tar.gz"); body != "from second" {
		t.Fatalf("the last known answer of the first upstream was a 404: %q", body)
	}

	// A name nobody asked for while the first upstream was up: no answer is
	// known, the lookup stops, and the second upstream is never asked.
	second.serve("/other.tar.gz", "must not be served")
	resp, _ = g.mustGet("/raw/other.tar.gz")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if second.hitsOf("/other.tar.gz") != 0 {
		t.Fatal("an outage must never change which upstream answers")
	}
}

// A pinned name never reaches another upstream, including while its own
// upstream is down.
func TestPinsUnderOutage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"acme/*"}}, upstreamSpec{name: "public"})
	internal, public := g.ups["internal"], g.ups["public"]
	internal.serve("/acme/tool.tar.gz", "internal build")
	public.serve("/acme/tool.tar.gz", "a squatter's build")
	public.serve("/open/tool.tar.gz", "public build")

	if _, body := g.prime("/raw/acme/tool.tar.gz", rawID("internal", "acme/tool.tar.gz")); body != "internal build" {
		t.Fatalf("%q", body)
	}
	if _, body := g.mustGet("/raw/open/tool.tar.gz"); body != "public build" || internal.hitsOf("/open/tool.tar.gz") != 0 {
		t.Fatalf("an upstream with names is asked for nothing else: %q", body)
	}
	internal.setDown(true)
	resp, _ := g.mustGet("/raw/acme/new.tar.gz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a pinned name with its upstream down: %d", resp.StatusCode)
	}
	g.advance(2 * time.Hour)
	if resp, body := g.mustGet("/raw/acme/tool.tar.gz"); body != "internal build" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	if public.hitsOf("/acme/tool.tar.gz")+public.hitsOf("/acme/new.tar.gz") != 0 {
		t.Fatal("a pinned name reached the public upstream")
	}
}

// With the upstream down, held copies are served stale, and once the breaker
// is open the network is not even tried.
func TestStaleAndBreaker(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/a.tar.gz", "held copy")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.advance(2 * time.Hour)
	up.setDown(true)

	for i := 0; i < 5; i++ {
		resp, body := g.mustGet("/raw/a.tar.gz")
		if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
			t.Fatalf("request %d: %q %s", i, body, resp.Header.Get(CacheHeader))
		}
	}
	hits := up.hitsOf("/a.tar.gz")
	resp, body := g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" || up.hitsOf("/a.tar.gz") != hits {
		t.Fatalf("with the breaker open the upstream is not asked: %d then %d requests", hits, up.hitsOf("/a.tar.gz"))
	}
	if c := g.counts(7); c.Stale != 6 || c.UpstreamErrors != 5 {
		t.Errorf("tallies %+v", c)
	}

	// 30 seconds later one probe goes through; the upstream is back.
	up.setDown(false)
	g.advance(31 * time.Second)
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the probe: %s", resp.Header.Get(CacheHeader))
	}
	// The failures are announced once, then the breaker opening, then its
	// closing. Newest first. The breaker closes at the headers of the probe,
	// so that the requests behind it are not held for the length of its body;
	// the fill is settled all the same, so that nothing is still running.
	g.settle()
	ev := g.events.Recent()
	if len(ev) != 3 || ev[0].Level != "info" || ev[1].Level != "warn" || ev[2].Level != "warn" {
		t.Errorf("one run of failures, one opening and one closing: %+v", ev)
	}
}

// P1, found by the demo's Act 3: the network dies under a pooled HTTP/2
// connection, and a held object that must be revalidated is asked for. The
// revalidation used to go down the dead connection and wait the whole header
// timeout, 30 s, before the stale answer (and once per attempt of the page).
// The client's health check finds the connection dead within 20 s of its
// last frame (upstream.pingAfter + pingTimeout, 5 s + 15 s), the retries dial
// and fail at once, and the stale answer follows; the request after it
// dials, fails at once, and is answered stale well under a second. The test
// runs on the real durations, which it is about: it takes up to 20 s, so
// `go test -short` skips it.
func TestACutNetworkIsAnsweredStaleWithoutWaitingTheHeaderTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("runs on the client's real health-check durations, up to 20 s")
	}
	g := newRig(t, upstreamSpec{name: "up", tls: true, h2: true})
	up := g.ups["up"]
	up.serve("/a.tar.gz", "held copy")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	if r := up.lastRequest(); r.ProtoMajor != 2 {
		t.Fatalf("the fill went over %s, want HTTP/2", r.Proto)
	}
	g.advance(2 * time.Hour)
	up.cut()

	start := time.Now()
	resp, body := g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	// 20 s, and room for a loaded machine; the header timeout alone is 30 s.
	if took := time.Since(start); took > 25*time.Second {
		t.Fatalf("the stale answer came after %s", took)
	}

	start = time.Now()
	resp, body = g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the second stale answer came after %s", took)
	}
}

// An open breaker must not queue for a download slot: the answer is known
// before the queue, and a held copy is served at once even while every slot
// is taken by a long download.
func TestAnOpenBreakerDoesNotWaitForASlot(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 1)
	up := g.ups["up"]
	up.serve("/held.bin", "held copy")
	g.prime("/raw/held.bin", rawID("up", "held.bin"))
	g.advance(2 * time.Hour)

	release := make(chan struct{})
	defer close(release)
	up.handle("/big.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	// The download takes the only slot and keeps it. Its first bytes reaching
	// this client prove that its own request was counted: what follows cannot
	// have its successes and its failures the wrong way round.
	long, err := http.Get(g.front.URL + "/raw/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer long.Body.Close()
	if _, err := io.ReadFull(long.Body, make([]byte, len("start"))); err != nil {
		t.Fatalf("the long download must have started: %v", err)
	}

	// Five failures through a path that needs no slot open the breaker.
	up.setDown(true)
	for i := 0; i < 5; i++ {
		g.do(http.MethodHead, "/raw/nothing"+formatInt(int64(i)))
	}
	if !g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Fatal("the breaker must be open")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/raw/held.bin", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the held copy must be served without waiting for the slot: %v", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("answered %s", resp.Header.Get(CacheHeader))
	}
}

func TestDenyList(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/setup.exe", "binary")
	resp, _ := g.mustGet("/raw/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" || g.ups["up"].hitsOf("/setup.exe") != 0 {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if g.counts(1).Denied != 1 {
		t.Error("a refusal is counted")
	}
}

// A Range on something that is not held passes through; on a stale copy the
// revalidation happens first and the range is answered from the store.
func TestRawRangeAndHead(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "0123" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "f.bin")) {
		t.Fatal("a pass-through caches nothing")
	}
	g.prime("/raw/f.bin", rawID("second", "f.bin"))
	g.ups["second"].serve("/f.bin", "abcdefghij")
	g.advance(2 * time.Hour)
	// The refresh runs for everybody else; this request is answered by the
	// upstream itself, at once.
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("a range on a stale copy sees the new version: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the refresh", func() bool {
		m, err := g.st.Stat(ctx, rawID("second", "f.bin"))
		return err == nil && m.SHA256 == sum("abcdefghij")
	})
	// When the upstream cannot be reached, the held copy answers instead.
	g.ups["second"].setDown(true)
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy answers: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
}

// A path that is both a file and a directory cannot be stored: it is served
// without caching, with one warning, and the next requests are proxied
// instead of being downloaded again (spec §4.3).
func TestAPathThatCannotBeStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a", "file a")
	g.ups["up"].serve("/a/b", "file a/b")
	g.prime("/raw/a", rawID("up", "a"))
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the warning", func() bool { return len(g.events.Recent()) > 0 })
	for i := 0; i < 3; i++ {
		if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "passthrough" {
			t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
		}
	}
	if g.held(rawID("up", "a/b")) || !g.held(rawID("up", "a")) || !strings.Contains(g.events.Recent()[0].Message, "cannot be stored") {
		t.Fatalf("events %+v", g.events.Recent())
	}
	if n := len(g.events.Recent()); n != 1 {
		t.Errorf("one warning per key, got %d events: %+v", n, g.events.Recent())
	}
	if !g.tmpIsEmpty() {
		t.Error("a commit that conflicts leaves nothing in tmp/")
	}
	// The object it conflicted with may well be cleaned up: after an hour the
	// path is tried once more.
	g.advance(unstorableFor + time.Minute)
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An invalidated object is asked about again on the next request, and is
// kept meanwhile.
func TestInvalidateForcesARevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "bytes")
	id := rawID("up", "a.tar.gz")
	g.prime("/raw/a.tar.gz", id)
	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/a.tar.gz") != 2 {
		t.Fatalf("%s after %d upstream requests", resp.Header.Get(CacheHeader), g.ups["up"].hitsOf("/a.tar.gz"))
	}
}

// failingIndex fails every write.
type failingIndex struct{}

func (failingIndex) Upsert(index.Row) error      { return errors.New("disk I/O error") }
func (failingIndex) Delete(_, _, _ string) error { return errors.New("disk I/O error") }

// An index write error is logged and counted; it never fails a request.
func TestIndexErrorsNeverFailARequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.index = failingIndex{}
	g.ups["up"].serve("/a.tar.gz", "bytes")
	if resp, body := g.mustGet("/raw/a.tar.gz"); resp.StatusCode != 200 || body != "bytes" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "a.tar.gz")) })
	// The index write comes after the commit, and the fill outlives the
	// response: a reader is finished as soon as every declared byte is out.
	g.settle()
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), "kissmirror_index_write_errors_total 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// One set of counters: the metrics endpoint reports what the tallies hold.
func TestMetricsComeFromTheTallies(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "12345")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.mustGet("/raw/a.tar.gz")
	g.mustGet("/raw/absent")
	// A page that a format rendered.
	g.eng.Record(httptest.NewRequest(http.MethodGet, "/x", nil), "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, time.Millisecond)
	g.counts(4)
	eventually(t, "the download to be over", func() bool { return g.eng.m.inFlight.Value("tools") == 0 })

	var b strings.Builder
	g.reg.WriteText(&b)
	text := b.String()
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 2`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="miss"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="notfound"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 12`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="hit"} 2`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="2xx"} 1`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="404"} 1`,
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	c := g.tallies.Snapshot()["tools"]
	if c.ClientRequests != 4 || c.Hits != 2 || c.Misses != 1 || c.NotFound != 1 || c.BytesFromCache != 12 {
		t.Errorf("tallies %+v", c)
	}
}

// A 410 is an answer like a 404: the lookup moves to the next candidate.
func TestGoneMovesToTheNextUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["first"].handle("/z.bin", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	g.ups["second"].serve("/z.bin", "from second")
	resp, body := g.mustGet("/raw/z.bin")
	if resp.StatusCode != 200 || body != "from second" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	// The 410 is remembered like a 404: the first upstream is not asked again.
	before := g.ups["first"].hitsOf("/z.bin")
	g.mustGet("/raw/z.bin")
	if g.ups["first"].hitsOf("/z.bin") != before {
		t.Error("a 410 fills the negative cache")
	}
}

// Every reader of one shared "not found" gets the same answer, and the
// consequences are drawn once, by the fill.
func TestEveryReaderSharesOne404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	ci := &countingIndex{Indexer: g.eng.index}
	g.eng.index = ci
	up := g.ups["up"]
	up.serve("/gone.bin", "bytes")
	g.prime("/raw/gone.bin", rawID("up", "gone.bin"))
	g.advance(2 * time.Hour)
	release := make(chan struct{})
	up.handle("/gone.bin", func(w http.ResponseWriter, r *http.Request) {
		<-release
		http.NotFound(w, r)
	})
	const readers = 20
	var wg sync.WaitGroup
	statuses := make(chan int, readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := g.get("/raw/gone.bin")
			if err != nil {
				statuses <- 0
				return
			}
			statuses <- resp.StatusCode
		}()
	}
	eventually(t, "the readers to join the fill", func() bool { return g.eng.m.coalesced.Value("tools") == readers-1 })
	close(release)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusNotFound {
			t.Fatalf("a reader was answered %d", status)
		}
	}
	if n := up.hitsOf("/gone.bin"); n != 2 { // the first fetch, then the shared 404
		t.Errorf("%d upstream requests", n)
	}
	if n := ci.deletes.Load(); n != 1 {
		t.Errorf("the index row was deleted %d times, want once", n)
	}
	if g.held(rawID("up", "gone.bin")) {
		t.Error("an upstream 404 removes the copy")
	}
}

// countingIndex counts the deletes it receives.
type countingIndex struct {
	Indexer
	deletes atomic.Int32
}

func (c *countingIndex) Delete(repo, up, key string) error {
	c.deletes.Add(1)
	return c.Indexer.Delete(repo, up, key)
}

// hookStore parks the return of one Open, so that a caller can be
// descheduled just after it looked at the store.
type hookStore struct {
	store.Store
	mu    sync.Mutex
	armed bool
	gate  chan struct{}
}

func (h *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := h.Store.Open(ctx, id)
	h.mu.Lock()
	block := h.armed
	h.armed = false
	h.mu.Unlock()
	if block {
		<-h.gate
	}
	return obj, m, err
}

func (h *hookStore) arm() {
	h.mu.Lock()
	h.armed = true
	h.mu.Unlock()
}

func (h *hookStore) fired() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.armed
}

// A caller whose copy was replaced while it was descheduled must look at the
// store again instead of downloading the same version twice.
func TestAStaleRequesterDoesNotDownloadTwice(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	hs := &hookStore{Store: g.eng.store, gate: make(chan struct{})}
	g.eng.store = hs
	up := g.ups["up"]
	up.serve("/v.bin", "version one")
	id := rawID("up", "v.bin")
	g.prime("/raw/v.bin", id)
	g.advance(2 * time.Hour)
	up.serve("/v.bin", "version two!")
	var fulls atomic.Int32
	up.handle("/v.bin", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != `"`+sum("version two!")[:16]+`"` {
			fulls.Add(1)
		}
		w.Header().Set("ETag", `"`+sum("version two!")[:16]+`"`)
		w.Header().Set("Last-Modified", "Wed, 29 May 2024 15:37:47 GMT")
		if r.Header.Get("If-None-Match") == `"`+sum("version two!")[:16]+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, "version two!")
	})

	hs.arm()
	bDone := make(chan string, 1)
	go func() { // B: its Stat sees the stale copy, then it is parked
		resp, _, _ := g.get("/raw/v.bin")
		bDone <- resp.Header.Get(CacheHeader)
	}()
	eventually(t, "B to be parked after its Stat", hs.fired)
	g.mustGet("/raw/v.bin") // A: revalidates, downloads version two, commits
	eventually(t, "A's commit", func() bool { m, err := g.st.Stat(ctx, id); return err == nil && m.Size == 12 })
	eventually(t, "A's fill to leave the table", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return len(g.eng.fills) == 0
	})
	close(hs.gate)
	if res := <-bDone; res != "hit" {
		t.Errorf("B was answered %q, want the copy A had just stored", res)
	}
	if n := fulls.Load(); n != 1 {
		t.Errorf("version two was downloaded %d times, want once", n)
	}
}

// A sidecar that cannot be rewritten on a 304 does not fail the request: the
// object is still good, it will only be asked about again sooner.
type noPutMeta struct{ store.Store }

func (noPutMeta) PutMeta(context.Context, store.ID, *store.Meta) error {
	return errors.New("read-only file system")
}

func TestAPutMetaThatFailsOnA304StillServes(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "bytes")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	resp, body := g.mustGet("/raw/a.bin")
	if resp.StatusCode != 200 || body != "bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	// The copy was not confirmed, so the next request asks again — once the
	// fill that answered has left the table, or the request would join it.
	g.settle()
	before := g.ups["up"].hitsOf("/a.bin")
	g.mustGet("/raw/a.bin")
	if g.ups["up"].hitsOf("/a.bin") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

// A fill asks for identity, so nothing decodes its body: an upstream that
// answers with Content-Encoding all the same is sending bytes that are not
// the object, and the store has no field to say so. They are refused rather
// than cached under a sidecar that describes the object. A pass-through hands
// the client the upstream's own bytes, so it relays the header with them.
func TestAnEncodedBodyIsRefusedAndNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	io.WriteString(zw, "the plain text")
	zw.Close()
	g.ups["up"].handle("/notes.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(gz.Bytes()))
	})
	id := rawID("up", "notes.txt")
	resp, body := g.mustGet("/raw/notes.txt")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != string(Failed) {
		t.Fatalf("%d %s %q", resp.StatusCode, resp.Header.Get(CacheHeader), body)
	}
	g.settle()
	if g.held(id) {
		t.Error("encoded bytes must not be stored as the object")
	}
	if !g.tmpIsEmpty() {
		t.Error("nothing is written: the answer is refused before the first byte")
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "Content-Encoding") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings about the encoding, want one", warnings)
	}
	// The same object through a pass-through: the bytes are relayed as they
	// came, and so is what the client needs to decode them.
	resp, body = g.mustGet("/raw/notes.txt", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d, Content-Encoding %q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	if body != string(gz.Bytes()[:4]) {
		t.Errorf("a pass-through relays the encoded bytes as they were sent: %q", body)
	}
	if g.held(id) {
		t.Error("a pass-through caches nothing")
	}
}

// A full disk is a failure of this side: the lookup must not move to the
// next upstream because of it (spec §13.1).
func TestAFullDiskDoesNotChangeWhichUpstreamAnswers(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/y.bin", "from second")
	g.mustGet("/raw/y.bin") // first says 404, second serves
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "y.bin")) })

	g.ups["first"].serve("/y.bin", "from first")
	g.advance(11 * time.Minute) // first's negative entry expired; second's copy is still fresh
	g.eng.store = fullStore{g.eng.store}
	resp, body := g.mustGet("/raw/y.bin")
	if resp.StatusCode != 200 || body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["second"].hitsOf("/y.bin"); n != 1 {
		t.Errorf("the second upstream was asked %d times: a local failure must not fall through", n)
	}
	// From now on the engine knows the disk is full and proxies straight away.
	if resp, body := g.mustGet("/raw/y.bin"); body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Under low disk a stale copy is not replaced: the request is proxied, and
// the held copy answers when the upstream cannot be reached.
func TestLowDiskDoesNotReplaceAStaleCopy(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "version one")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.advance(2 * time.Hour)
	g.ups["up"].serve("/a.bin", "version two")
	g.eng.SetLowDisk(true)

	resp, body := g.mustGet("/raw/a.bin")
	if body != "version two" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if m, _ := g.st.Stat(ctx, id); m.Size != int64(len("version one")) {
		t.Error("the stale copy must not be replaced while the disk is full")
	}
	g.ups["up"].setDown(true)
	resp, body = g.mustGet("/raw/a.bin")
	if body != "version one" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("with the upstream down the held copy answers: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Answers nobody reads must not cost a connection each: the body is drained
// to its end before it is closed, and Go's transport puts the connection back
// in the pool before it hands the reader EOF, so one connection serves them
// all. settle() makes sure the drain of each answer is over before the next
// request. Without the drain it is one connection per request.
func TestAnswersThatAreNotReadKeepTheConnection(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	const requests = 10
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/absent" + formatInt(int64(i)))
		if resp, _ := g.mustGet("/raw/absent" + formatInt(int64(i))); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
		g.settle()
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d 404s used %d connections", requests, n)
	}
	// A listing that is proxied and answers 404 relays nothing either.
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/listing" + formatInt(int64(i)) + "/")
		if resp, _ := g.mustGet("/list/listing" + formatInt(int64(i)) + "/"); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d more 404s through the pass-through used %d connections in all", requests, n)
	}
}

// Anything but a GET or a HEAD is refused, on both raw entry points.
func TestRawRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/x.bin", "0123456789")
	g.eng.SetLowDisk(true) // the pass-through path must refuse it too
	for _, path := range []string{"/raw/x.bin", "/list/x.bin"} {
		for _, method := range []string{http.MethodDelete, http.MethodPost} {
			resp, _, _ := g.do(method, path)
			if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
				t.Fatalf("%s %s: %d, Allow %q", method, path, resp.StatusCode, resp.Header.Get("Allow"))
			}
		}
	}
	// Not even with a Range, which would otherwise be proxied as it is.
	resp, _, _ := g.do(http.MethodPost, "/raw/x.bin", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("%d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// A directory listing is proxied over the same candidates as a lookup and
// cached nowhere (spec §8.5).
func TestServePassthroughOverTheCandidates(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/dist/", "<html>a listing</html>")

	resp, body := g.mustGet("/list/dist/")
	if resp.StatusCode != 200 || body != "<html>a listing</html>" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "dist/")) || g.held(rawID("first", "dist/")) {
		t.Error("a listing is never cached")
	}
	// The 404 of the first upstream is remembered: it is not asked again.
	before := g.ups["first"].hitsOf("/dist/")
	g.mustGet("/list/dist/")
	if g.ups["first"].hitsOf("/dist/") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	// Nothing anywhere: a 404.
	if resp, _ := g.mustGet("/list/absent/"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("%d", resp.StatusCode)
	}
	// An upstream that cannot be reached, with no answer known: a 502, and
	// the next candidate is never asked.
	g.ups["first"].setDown(true)
	g.ups["second"].serve("/other/", "must not be served")
	resp, _ = g.mustGet("/list/other/")
	if resp.StatusCode != http.StatusBadGateway || g.ups["second"].hitsOf("/other/") != 0 {
		t.Fatalf("%d, second asked %d times", resp.StatusCode, g.ups["second"].hitsOf("/other/"))
	}
	if g.repo.Deny = []string{"secret/*"}; true {
		if resp, _ := g.mustGet("/list/secret/"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("the deny list applies to listings too: %d", resp.StatusCode)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/upstream/ ./internal/cache/`
Expected: FAIL: the liveness tests time out at their deadlines; `TestASlowHTTP2UpstreamIsNotADeadOne` passes already.

- [ ] **Step 3: Write the implementation**

Replace `internal/upstream/client.go`:

```go
package upstream

import (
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
// A blob download (FetchBlob) has a rule of its own, in blobRedirect.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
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
	return c.do(ctx, method, rawurl, header, true)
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
func (c *Client) do(ctx context.Context, method, rawurl string, header http.Header, identity bool) (*http.Response, error) {
	if err := c.checkURL(rawurl); err != nil {
		return nil, err
	}
	scope := scopeOf(rawurl)
	bearer := c.tokens.get(scope, c.now())
	resp, err := c.send(ctx, method, rawurl, header, identity, bearer)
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
	return c.send(ctx, method, rawurl, header, identity, token)
}

// send sends one request through the breaker, counts it, and wraps the body
// so that it is counted and fails when it stays idle. bearer is a registry
// token to send instead of the credentials of auth, "" for none.
func (c *Client) send(ctx context.Context, method, rawurl string, header http.Header, identity bool, bearer string) (*http.Response, error) {
	allowed, probe := c.breaker.Allow()
	if !allowed {
		return nil, ErrBreakerOpen
	}
	caller := ctx
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, method, rawurl, nil)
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

- [ ] **Step 4: Amend the step-1 spec**

In `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md`, §7.1, after the line

```
- Timeouts: connect 10 s, TLS handshake 10 s, response headers 30 s, body idle 60 s. No overall limit on a body.
```

insert this line:

```
- A pooled HTTP/2 connection that has received nothing for 5 s is sent a PING; if no answer comes within 15 s it is closed and the requests waiting on it fail. A dead connection, one whose route disappeared with no FIN or RST, is therefore found within 20 s instead of costing the 30 s header timeout on every attempt. A slow upstream still answers PINGs, so the timeouts above still decide about it; 15 s (Go's own default) leaves room for a PING's answer queued behind a large body on a slow link, where a shorter wait would close a healthy connection and fail every download on it. After a transport error the upstream's idle connections are closed, so that the next request dials again instead of waiting on another dead connection. Known limits: HTTP/1.1 has no ping, so a request on a dead pooled HTTP/1.1 connection waits the header timeout, once; a partition that drops packets silently makes new dials wait the connect timeout until the breaker opens. *(Amended 2026-09-25 after the demo's first live run, where a cut network held a page's stale answer for 91 s.)*
```

and in §13.2 replace item 3

```
3. With the upstream unreachable, warm installs succeed; once the breaker is open, requests answer in under a second.
```

with

```
3. With the upstream unreachable, warm installs succeed. When the network dies under a pooled HTTP/2 connection, the first request that must revalidate answers `stale` within 20 s (about 21 s for a page with its retries); the requests after it, and every request once the breaker is open, answer in under a second.
```

If the working copy of that file carries someone else's uncommitted edits, make only these two changes and stage only them.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go vet -tags e2e ./test/... && go vet -tags live ./test/... && go vet -tags crash ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/upstream/ ./internal/cache/`
Expected: `gofmt` prints nothing, every `vet` is silent, PASS. `internal/cache` takes about 30 s (one test uses the real 20 s bound; it is skipped under `go test -short`). Run `CGO_ENABLED=1 go test -race -count=5 ./internal/upstream/` once: the liveness tests must not flake. Then `make build && CGO_ENABLED=1 go test -tags crash -race -count=1 ./test/crash/ -timeout 15m`: PASS.

- [ ] **Step 6: Commit**

```bash
git add docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md internal/cache/harness_test.go internal/cache/lookup_test.go internal/upstream/client.go internal/upstream/liveness_test.go
git commit -m "fix(upstream): a dead pooled connection no longer holds the stale answer for the header timeout: HTTP/2 health check (PING after 5 s of silence, 15 s to answer), and a transport failure closes the upstream's idle connections" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: Runner core: metrics, status, workloads, measurement

The runner's offline core, pure and unit-tested against real captures from the binary (a `serve` with a raw `golang` repo, real requests to pypi, Docker Hub, ECR Public and dl.google.com, `/_metrics` scraped before and after, `/_status` once). `ParseMetrics` reads the Prometheus text format with a real label parser (escaped quotes, `,` and `}` inside values, NaN, ±Inf, timestamps). `Status` is the subset of the product's `/_status` the runner needs, with the product's JSON tags; `Formats()` maps each format to its configured repos. `LoadWorkloads` reads `demo/workloads/*/workload.yaml` with yaml.v3 and unknown keys refused, one workload per format, templates (`{{.Mirror}}`, `{{.MirrorHost}}`) checked at load. `Discover` splits workloads into those to run and the "coming next" line. `Measure` computes a row's figures from two snapshots over a format's repos (a series born during the act counts from 0; a counter that went down counts as its new value); `DockerHubPulls` reads the drop of Docker Hub's budget gauge.

The package is `main`, and its `main.go` belongs to Task 4; this task creates a stub `main.go` so that the package builds and its tests run.

**Files:**
- Create: `demo/runner/main.go`
- Create: `demo/runner/metrics.go`
- Create: `demo/runner/status.go`
- Create: `demo/runner/workload.go`
- Create: `demo/runner/measure.go`
- Test: `demo/runner/metrics_test.go`
- Test: `demo/runner/status_test.go`
- Test: `demo/runner/workload_test.go`
- Test: `demo/runner/measure_test.go`
- Test: `demo/runner/testdata/metrics-before.txt`
- Test: `demo/runner/testdata/metrics-after.txt`
- Test: `demo/runner/testdata/status.json`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (package main, `demo/runner`):
  - `type Series struct { Name string; Labels map[string]string; Value float64 }`; `type Snapshot []Series`; `func ParseMetrics(text string) Snapshot`; `func (s Snapshot) Sum(name string, where func(labels map[string]string) bool) float64`.
  - `type Status struct { Version string; Store StatusStore; Repos []StatusRepo }`, `StatusStore{DiskFreeBytes uint64; BlobSavedBytes int64}`, `StatusRepo{Name, Format string; Configured bool; Upstreams []StatusUpstream}`, `StatusUpstream{Name string; BreakerOpen bool; LastError string; LastErrorAt *time.Time; RateLimitRemaining *int64}`; `func (s Status) Formats() map[string][]string`.
  - `type Workload struct { Name, Dir, Format, Title string; Full, Quick map[string]string }`; `type MirrorRef struct { URL, Host string }`; `func LoadWorkloads(root string) ([]Workload, error)`; `func (w Workload) BuildArgs(quick bool, m MirrorRef) (map[string]string, error)`; `var PlannedFormats = []string{"npm", "apt", "rpm", "apk", "maven"}`; `func Discover(st Status, ws []Workload) (run []Workload, coming []string)`.
  - `type Results map[string]int64` (keys hit, miss, stale, notfound, passthrough, denied, error, always present); `type Figures struct { UpstreamBytes int64; Results Results; Requests int64 }`; `func Measure(before, after Snapshot, repos []string) Figures`; `func DockerHubPulls(before, after Snapshot) int64`; `func (r Results) HitRate() float64`.
  - Unexported helpers later tasks must not redeclare: `resultKeys`, `dockerHubUpstream`, `metricUpstreamBytes`, `metricClientRequests`, `metricRateRemaining`, `counterDelta`, `seriesKey`, `gauge`, `expand`, `loadWorkload`, `workloadFile`, `workloadMode`, `parseLine`, `parseLabels`, `unquote`, `isNameByte`; test helpers `readTestdata`, `decodeStatus`, `writeWorkload`, `pypiYAML`.

- [ ] **Step 1: Write the failing tests**

Create `demo/runner/metrics_test.go`:

```go
package main

import (
	"math"
	"os"
	"testing"
)

// readTestdata returns a file of testdata/ as a string, or stops the test.
func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The samples of testdata/ were scraped from a real KissMirror on 2026-09-25
// (`serve` with the built-in repos and a raw repo `golang` on
// https://dl.google.com/go/; a few pypi pages and wheels, two image indexes
// from Docker Hub, the same alpine blobs through the docker and ecr-public
// repos so that dedup has something to report, two raw files and a 404),
// then trimmed to the families the runner reads plus one histogram as noise.
// metrics-before.txt was taken, then the requests of the second batch were
// made, then metrics-after.txt, from the same process. status.json is
// /_status at the second scrape, with its hourly series cut to one point.
//
// So this is the parser against what the product really writes: HELP and
// TYPE lines, a histogram, gauges in exponent notation.
func TestParseMetricsRealSample(t *testing.T) {
	s := ParseMetrics(readTestdata(t, "metrics-after.txt"))

	if got := s.Sum("kissmirror_blob_dedup_saved_bytes", nil); got != 4092947 {
		t.Errorf("dedup gauge = %v, want 4092947 (written as 4.092947e+06)", got)
	}
	if got := s.Sum("kissmirror_disk_free_bytes", nil); got != 519757791232 {
		t.Errorf("disk free = %v, want 519757791232", got)
	}
	pypi := func(l map[string]string) bool { return l["repo"] == "pypi" }
	if got := s.Sum("kissmirror_upstream_bytes_total", pypi); got != 109244 {
		t.Errorf("pypi upstream bytes = %v, want 109244", got)
	}
	// Seven results for each of the nine repos of the sample.
	n := 0
	for _, x := range s {
		if x.Name == "kissmirror_client_requests_total" {
			n++
			if x.Labels["repo"] == "" || x.Labels["format"] == "" || x.Labels["result"] == "" {
				t.Errorf("a requests series lost a label: %+v", x)
			}
		}
	}
	if n != 63 {
		t.Errorf("%d requests series, want 63", n)
	}
	// A histogram's series keep their suffixes: they are other names, and
	// nothing the runner sums can pick them up by accident.
	if got := s.Sum("kissmirror_client_request_duration_seconds", nil); got != 0 {
		t.Errorf("the bare histogram name matched %v", got)
	}
	if got := s.Sum("kissmirror_client_request_duration_seconds_count", nil); got != 2 {
		t.Errorf("histogram count = %v, want 2", got)
	}
	for _, x := range s {
		if x.Name == "" || x.Name[0] == '#' {
			t.Errorf("a comment became a series: %+v", x)
		}
	}
}

// The corners of the text format that a naive split gets wrong. The product
// writes none of them today; a later label value (a repo name, an upstream
// error) could, and the runner must not misread its figures because of it.
func TestParseMetricsCorners(t *testing.T) {
	text := `# HELP odd_total A help text with {braces} and "quotes" and a value 12.
# TYPE odd_total counter
odd_total{a="x\"y",b="1,2",c="}{",d="back\\slash",e="new\nline"} 7
spaced_total { a = "1" , b="2", } 3
nan_gauge NaN
inf_gauge +Inf
neg_inf_gauge -Inf
stamped_total{a="b"} 5 1700000000000
bare 1e3
   indented 2
no_value{a="b"}
unterminated{a="b 4
bad_float{a="b"} twelve
missing_quote{a=b} 1
{a="b"} 9
`
	s := ParseMetrics(text)
	byName := map[string]Series{}
	for _, x := range s {
		byName[x.Name] = x
	}
	if len(s) != 8 {
		t.Errorf("%d series, want 8: %+v", len(s), s)
	}

	odd, ok := byName["odd_total"]
	if !ok {
		t.Fatal("odd_total was not parsed")
	}
	want := map[string]string{"a": `x"y`, "b": "1,2", "c": "}{", "d": `back\slash`, "e": "new\nline"}
	for k, v := range want {
		if odd.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, odd.Labels[k], v)
		}
	}
	if odd.Value != 7 {
		t.Errorf("odd_total = %v, want 7", odd.Value)
	}
	if sp := byName["spaced_total"]; sp.Value != 3 || sp.Labels["a"] != "1" || sp.Labels["b"] != "2" {
		t.Errorf("spaced_total = %+v", sp)
	}
	if !math.IsNaN(byName["nan_gauge"].Value) {
		t.Errorf("NaN = %v", byName["nan_gauge"].Value)
	}
	if !math.IsInf(byName["inf_gauge"].Value, 1) || !math.IsInf(byName["neg_inf_gauge"].Value, -1) {
		t.Errorf("Inf = %v, %v", byName["inf_gauge"].Value, byName["neg_inf_gauge"].Value)
	}
	if st := byName["stamped_total"]; st.Value != 5 {
		t.Errorf("a timestamp was read as the value: %v", st.Value)
	}
	if byName["bare"].Value != 1000 || byName["bare"].Labels == nil {
		t.Errorf("bare = %+v; want 1000 and an empty, non-nil label map", byName["bare"])
	}
	if byName["indented"].Value != 2 {
		t.Errorf("indented = %v", byName["indented"].Value)
	}
	for _, name := range []string{"no_value", "unterminated", "bad_float", "missing_quote", ""} {
		if _, ok := byName[name]; ok {
			t.Errorf("the unparsable line of %q became a series", name)
		}
	}
}

func TestSnapshotSum(t *testing.T) {
	s := ParseMetrics(`x_total{repo="a",result="hit"} 1
x_total{repo="a",result="miss"} 2
x_total{repo="b",result="hit"} 4
y_total{repo="a"} 100
`)
	if got := s.Sum("x_total", nil); got != 7 {
		t.Errorf("Sum(nil) = %v, want 7", got)
	}
	if got := s.Sum("x_total", func(l map[string]string) bool { return l["result"] == "hit" }); got != 5 {
		t.Errorf("Sum(hit) = %v, want 5", got)
	}
	if got := s.Sum("absent_total", nil); got != 0 {
		t.Errorf("Sum of an absent name = %v, want 0", got)
	}
	if got := Snapshot(nil).Sum("x_total", nil); got != 0 {
		t.Errorf("Sum over a nil snapshot = %v", got)
	}
}
```

Create `demo/runner/status_test.go`:

```go
package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

// decodeStatus reads a /_status document as the runner does.
func decodeStatus(t *testing.T, text string) Status {
	t.Helper()
	var st Status
	if err := json.Unmarshal([]byte(text), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// The real document decodes into the subset: the fields the runner reads
// have the names the product writes (internal/dashboard/status.go).
func TestStatusDecodesTheRealDocument(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json"))
	if st.Version != "dev" {
		t.Errorf("version = %q", st.Version)
	}
	if st.Store.DiskFreeBytes != 519757791232 || st.Store.BlobSavedBytes != 4092947 {
		t.Errorf("store = %+v", st.Store)
	}
	if len(st.Repos) != 9 {
		t.Fatalf("%d repos, want 9", len(st.Repos))
	}
	var docker StatusRepo
	for _, r := range st.Repos {
		if !r.Configured {
			t.Errorf("repo %s decoded as not configured", r.Name)
		}
		if r.Name == "docker" {
			docker = r
		}
	}
	if docker.Format != "oci" || len(docker.Upstreams) != 1 {
		t.Fatalf("docker = %+v", docker)
	}
	up := docker.Upstreams[0]
	if up.Name != "docker.io" || up.BreakerOpen || up.LastError != "" {
		t.Errorf("docker upstream = %+v", up)
	}
	if up.RateLimitRemaining == nil || *up.RateLimitRemaining != 98 {
		t.Errorf("docker ratelimit_remaining = %v, want 98", up.RateLimitRemaining)
	}
}

func TestStatusFormats(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json"))
	want := map[string][]string{
		"oci":  {"docker", "ecr-public", "gcr", "ghcr", "k8s", "mcr", "quay"},
		"pypi": {"pypi"},
		"raw":  {"golang"},
	}
	if got := st.Formats(); !reflect.DeepEqual(got, want) {
		t.Errorf("Formats() = %v, want %v", got, want)
	}
}

// A repo that has left the configuration still appears while its files are
// in the store, and a format only it had is not served: the runner must not
// plan a build against it.
func TestStatusFormatsSkipsUnconfiguredRepos(t *testing.T) {
	st := decodeStatus(t, `{"repos": [
		{"name": "b", "format": "raw", "configured": true, "upstreams": []},
		{"name": "old-npm", "format": "npm", "configured": false, "upstreams": []},
		{"name": "a", "format": "raw", "configured": true, "upstreams": [
			{"name": "up", "breaker_open": true, "last_error": "dial tcp: connection refused"}]}
	]}`)
	want := map[string][]string{"raw": {"a", "b"}}
	if got := st.Formats(); !reflect.DeepEqual(got, want) {
		t.Errorf("Formats() = %v, want %v", got, want)
	}
	up := st.Repos[2].Upstreams[0]
	if !up.BreakerOpen || up.LastError != "dial tcp: connection refused" || up.RateLimitRemaining != nil {
		t.Errorf("upstream = %+v", up)
	}
}
```

Create `demo/runner/workload_test.go`:

```go
package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeWorkload makes root/name with a Dockerfile and the given
// workload.yaml; an empty yaml leaves the file out.
func writeWorkload(t *testing.T, root, name, yaml string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if yaml != "" {
		if err := os.WriteFile(filepath.Join(dir, "workload.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const pypiYAML = `format: pypi
title: "numpy pandas scipy pyarrow (pip + uv)"
full:
  args: { REQUIREMENTS: requirements.txt, INDEX: "{{.Mirror}}/pypi/simple/", HOST: "{{.MirrorHost}}" }
quick:
  args: { REQUIREMENTS: requirements-quick.txt, INDEX: "{{.Mirror}}/pypi/simple/", HOST: "{{.MirrorHost}}" }
`

func TestLoadWorkloads(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "raw", "format: raw\ntitle: the Go toolchain\nfull:\n  args: { BASE: \"{{.Mirror}}/golang/\" }\n")
	writeWorkload(t, root, "pypi", pypiYAML)
	// A file next to the workloads and a hidden directory are not workloads.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}

	ws, err := LoadWorkloads(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 || ws[0].Name != "pypi" || ws[1].Name != "raw" {
		t.Fatalf("workloads = %+v; want pypi then raw", ws)
	}
	p := ws[0]
	if p.Format != "pypi" || p.Title != "numpy pandas scipy pyarrow (pip + uv)" {
		t.Errorf("pypi = %+v", p)
	}
	if !filepath.IsAbs(p.Dir) || filepath.Base(p.Dir) != "pypi" {
		t.Errorf("Dir = %q, want an absolute path ending in pypi", p.Dir)
	}
	if p.Full["REQUIREMENTS"] != "requirements.txt" || p.Quick["REQUIREMENTS"] != "requirements-quick.txt" {
		t.Errorf("args = %v / %v", p.Full, p.Quick)
	}
	// The templates are kept as written; BuildArgs expands them.
	if p.Full["INDEX"] != "{{.Mirror}}/pypi/simple/" {
		t.Errorf("INDEX = %q, want the template unexpanded", p.Full["INDEX"])
	}
	// A workload without quick: builds the same thing in both modes.
	if !reflect.DeepEqual(ws[1].Quick, ws[1].Full) {
		t.Errorf("raw quick = %v, want full's %v", ws[1].Quick, ws[1].Full)
	}
}

// A relative root still gives absolute directories: the runner hands them to
// buildctl, whose working directory is not the runner's business.
func TestLoadWorkloadsRelativeRoot(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "raw", "format: raw\n")
	t.Chdir(root)
	ws, err := LoadWorkloads(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || !filepath.IsAbs(ws[0].Dir) {
		t.Fatalf("workloads = %+v", ws)
	}
	// A title is optional; the name stands in.
	if ws[0].Title != "raw" || ws[0].Full == nil || ws[0].Quick == nil {
		t.Errorf("raw = %+v; want title raw and empty, non-nil args", ws[0])
	}
}

// Every mistake a workload can hold is found when the workloads are loaded,
// in the preflight, and never half-way through Act 1.
func TestLoadWorkloadsErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string
	}{
		{"duplicate format", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\n")
			writeWorkload(t, root, "pypi-uv", "format: pypi\n")
		}, `"pypi-uv" and "pypi" are both format pypi`},
		{"no Dockerfile", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\n")
			if err := os.Remove(filepath.Join(root, "raw", "Dockerfile")); err != nil {
				t.Fatal(err)
			}
		}, "raw: no Dockerfile"},
		{"no workload.yaml", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "")
		}, "raw: no workload.yaml"},
		{"bad yaml", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: [raw\n")
		}, "raw/workload.yaml"},
		// R2: a row's figures are per format, so a list of repos would be a
		// promise the runner cannot keep. It is refused like any unknown key.
		{"unknown key", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\nrepos: [pypi]\n")
		}, "field repos not found"},
		{"unknown key under a mode", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\nfull:\n  arg: { A: b }\n")
		}, "field arg not found"},
		{"no format", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "title: x\n")
		}, "raw/workload.yaml: no format"},
		{"bad template", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\nfull:\n  args: { A: \"{{.Mirror\" }\n")
		}, "raw/workload.yaml: full: A"},
		{"unknown template field", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\nquick:\n  args: { A: \"{{.Registry}}\" }\n")
		}, "raw/workload.yaml: quick: A"},
		{"no workloads", func(t *testing.T, root string) {}, "no workload"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			c.setup(t, root)
			_, err := LoadWorkloads(root)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
	if _, err := LoadWorkloads(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("an absent root loaded")
	}
}

func TestBuildArgs(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "pypi", pypiYAML)
	ws, err := LoadWorkloads(root)
	if err != nil {
		t.Fatal(err)
	}
	m := MirrorRef{URL: "http://kissmirror:8080", Host: "kissmirror:8080"}

	full, err := ws[0].BuildArgs(false, m)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"REQUIREMENTS": "requirements.txt",
		"INDEX":        "http://kissmirror:8080/pypi/simple/",
		"HOST":         "kissmirror:8080",
	}
	if !reflect.DeepEqual(full, want) {
		t.Errorf("full = %v, want %v", full, want)
	}
	quick, err := ws[0].BuildArgs(true, m)
	if err != nil {
		t.Fatal(err)
	}
	if quick["REQUIREMENTS"] != "requirements-quick.txt" || quick["INDEX"] != want["INDEX"] {
		t.Errorf("quick = %v", quick)
	}
	// Expanding must not write into the workload's own maps: the next act
	// expands them again.
	if ws[0].Full["INDEX"] != "{{.Mirror}}/pypi/simple/" {
		t.Errorf("BuildArgs changed the workload: %v", ws[0].Full)
	}

	bad := Workload{Name: "x", Full: map[string]string{"A": "{{.Nope}}"}}
	if _, err := bad.BuildArgs(false, m); err == nil {
		t.Error("an unknown template field expanded")
	}
}

func TestDiscover(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json")) // oci, pypi, raw
	ws := []Workload{
		{Name: "apt", Format: "apt"},     // planned, its workload written before the format landed
		{Name: "oci", Format: "oci"},     // served
		{Name: "pypi", Format: "pypi"},   // served
		{Name: "zig", Format: "zigpkg"},  // neither planned nor served
		{Name: "cargo", Format: "cargo"}, // idem, and first by name
	}
	run, coming := Discover(st, ws)
	var names []string
	for _, w := range run {
		names = append(names, w.Name)
	}
	if !reflect.DeepEqual(names, []string{"oci", "pypi"}) {
		t.Errorf("run = %v, want [oci pypi]", names)
	}
	// raw is served with no workload, so it is on neither list; the
	// planned formats come first in their order, then the rest by name.
	wantComing := []string{"npm", "apt", "rpm", "apk", "maven", "cargo", "zigpkg"}
	if !reflect.DeepEqual(coming, wantComing) {
		t.Errorf("coming = %v, want %v", coming, wantComing)
	}

	// The day npm is served and has its workload, it leaves the line.
	st.Repos = append(st.Repos, StatusRepo{Name: "npm", Format: "npm", Configured: true})
	run, coming = Discover(st, append(ws, Workload{Name: "npm", Format: "npm"}))
	if len(run) != 3 || run[2].Name != "npm" {
		t.Errorf("run = %+v, want oci, pypi, npm", run)
	}
	if !reflect.DeepEqual(coming, []string{"apt", "rpm", "apk", "maven", "cargo", "zigpkg"}) {
		t.Errorf("coming = %v", coming)
	}
}
```

Create `demo/runner/measure_test.go`:

```go
package main

import (
	"reflect"
	"testing"
)

// The before/after pair of testdata/ is one process scraped twice around a
// handful of real requests, so the expected deltas below are what those
// requests did: two pypi pages and a wheel; a raw file fetched, and a 404; an
// image index fetched from Docker Hub and asked for again.
func TestMeasureRealSample(t *testing.T) {
	before := ParseMetrics(readTestdata(t, "metrics-before.txt"))
	after := ParseMetrics(readTestdata(t, "metrics-after.txt"))
	formats := decodeStatus(t, readTestdata(t, "status.json")).Formats()

	cases := []struct {
		format string
		want   Figures
	}{
		// The docker series of upstream bytes only exists in the second
		// scrape: a counter created between the two counts from zero.
		{"oci", Figures{UpstreamBytes: 9693, Requests: 2,
			Results: Results{"hit": 1, "miss": 1, "stale": 0, "notfound": 0, "passthrough": 0, "denied": 0, "error": 0}}},
		{"pypi", Figures{UpstreamBytes: 109244, Requests: 4,
			Results: Results{"hit": 2, "miss": 2, "stale": 0, "notfound": 0, "passthrough": 0, "denied": 0, "error": 0}}},
		{"raw", Figures{UpstreamBytes: 1577 - 64, Requests: 2,
			Results: Results{"hit": 0, "miss": 1, "stale": 0, "notfound": 1, "passthrough": 0, "denied": 0, "error": 0}}},
	}
	for _, c := range cases {
		got := Measure(before, after, formats[c.format])
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Measure = %+v, want %+v", c.format, got, c.want)
		}
	}
	if got := DockerHubPulls(before, after); got != 1 {
		t.Errorf("DockerHubPulls = %d, want 1 (99 → 98)", got)
	}
}

func TestMeasureSynthetic(t *testing.T) {
	before := ParseMetrics(`kissmirror_upstream_bytes_total{repo="a",upstream="u1"} 100
kissmirror_upstream_bytes_total{repo="a",upstream="u2"} 50
kissmirror_upstream_bytes_total{repo="other",upstream="u1"} 7
kissmirror_client_requests_total{repo="a",format="raw",result="hit"} 10
kissmirror_client_requests_total{repo="a",format="raw",result="stale"} 1
kissmirror_client_requests_total{repo="b",format="raw",result="miss"} 500
`)
	after := ParseMetrics(`kissmirror_upstream_bytes_total{repo="a",upstream="u1"} 1100
kissmirror_upstream_bytes_total{repo="a",upstream="u2"} 50
kissmirror_upstream_bytes_total{repo="other",upstream="u1"} 999
kissmirror_client_requests_total{repo="a",format="raw",result="hit"} 15
kissmirror_client_requests_total{repo="a",format="raw",result="stale"} 4
kissmirror_client_requests_total{repo="a",format="raw",result="error"} 2
kissmirror_client_requests_total{repo="b",format="raw",result="miss"} 3
`)
	got := Measure(before, after, []string{"a", "b"})
	want := Figures{
		UpstreamBytes: 1000,
		// b went from 500 to 3: the counter was reset (a restart), and a
		// reset counter's delta is its new value, as Prometheus reads it.
		Results:  Results{"hit": 5, "miss": 3, "stale": 3, "notfound": 0, "passthrough": 0, "denied": 0, "error": 2},
		Requests: 13,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Measure = %+v, want %+v", got, want)
	}

	// No repos, or nothing moved: every result is present, at zero.
	empty := Measure(before, before, nil)
	if len(empty.Results) != 7 || empty.Requests != 0 || empty.UpstreamBytes != 0 {
		t.Errorf("empty Measure = %+v", empty)
	}
	for _, k := range resultKeys {
		if v, ok := empty.Results[k]; !ok || v != 0 {
			t.Errorf("result %s = %d, %v", k, v, ok)
		}
	}
}

func TestDockerHubPulls(t *testing.T) {
	hub := func(n string) Snapshot {
		return ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="docker",upstream="docker.io"} ` + n + `
kissmirror_upstream_ratelimit_remaining{repo="elsewhere",upstream="other.registry"} 5
`)
	}
	cases := []struct {
		name          string
		before, after Snapshot
		want          int64
	}{
		{"a drop", hub("100"), hub("94"), 6},
		{"no pull", hub("94"), hub("94"), 0},
		// The six-hour window reset during the act: the budget rose, and
		// what was used is not knowable. 0, not a negative number.
		{"window reset", hub("3"), hub("100"), 0},
		// Docker Hub has not announced a budget yet; nothing to compare.
		{"absent before", nil, hub("94"), 0},
		{"absent after", hub("94"), nil, 0},
		{"another upstream only", ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="x",upstream="other.registry"} 9`),
			ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="x",upstream="other.registry"} 1`), 0},
	}
	for _, c := range cases {
		if got := DockerHubPulls(c.before, c.after); got != c.want {
			t.Errorf("%s: DockerHubPulls = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestHitRate(t *testing.T) {
	cases := []struct {
		r    Results
		want float64
	}{
		{Results{"hit": 3, "stale": 1}, 1},
		{Results{"hit": 1, "miss": 3}, 0.25},
		// All means all (spec §7.4): a 404 counts against the rate. The
		// dashboard's own ratio leaves it out; the demo's builds ask for
		// nothing that does not exist, so one showing up is worth seeing.
		{Results{"hit": 1, "notfound": 1}, 0.5},
		{Results{}, 0},
		{nil, 0},
	}
	for _, c := range cases {
		if got := c.r.HitRate(); got != c.want {
			t.Errorf("%v.HitRate() = %v, want %v", c.r, got, c.want)
		}
	}
}
```

Create `demo/runner/testdata/metrics-before.txt`:

```text
# HELP kissmirror_blob_dedup_saved_bytes Bytes the shared blob tree saves: the sum over blobs of (references - 1) * size.
# TYPE kissmirror_blob_dedup_saved_bytes gauge
kissmirror_blob_dedup_saved_bytes 4.092947e+06
# HELP kissmirror_build_info What this binary is.
# TYPE kissmirror_build_info gauge
kissmirror_build_info{version="dev",goversion="go1.26.0"} 1
# HELP kissmirror_client_request_duration_seconds Time to answer client requests.
# TYPE kissmirror_client_request_duration_seconds histogram
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.005"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.01"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.025"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.05"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.1"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.25"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.5"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="1"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="2.5"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="5"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="10"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="30"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="60"} 1
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="+Inf"} 1
kissmirror_client_request_duration_seconds_sum{repo="golang",result="miss"} 0.134517333
kissmirror_client_request_duration_seconds_count{repo="golang",result="miss"} 1
# HELP kissmirror_client_requests_total Client requests, by result.
# TYPE kissmirror_client_requests_total counter
kissmirror_client_requests_total{repo="docker",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="hit"} 1
kissmirror_client_requests_total{repo="docker",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="denied"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="error"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="hit"} 1
kissmirror_client_requests_total{repo="golang",format="raw",result="miss"} 1
kissmirror_client_requests_total{repo="golang",format="raw",result="notfound"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="passthrough"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="stale"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="denied"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="error"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 1
kissmirror_client_requests_total{repo="pypi",format="pypi",result="miss"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="notfound"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="passthrough"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="stale"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="stale"} 0
# HELP kissmirror_disk_free_bytes Free bytes on the filesystem that holds the data directory.
# TYPE kissmirror_disk_free_bytes gauge
kissmirror_disk_free_bytes 5.19777345536e+11
# HELP kissmirror_upstream_bytes_total Body bytes received from upstreams.
# TYPE kissmirror_upstream_bytes_total counter
kissmirror_upstream_bytes_total{repo="golang",upstream="dl.google.com"} 64
# HELP kissmirror_upstream_ratelimit_limit The pull limit an upstream last announced (Docker Hub's ratelimit-limit).
# TYPE kissmirror_upstream_ratelimit_limit gauge
kissmirror_upstream_ratelimit_limit{repo="docker",upstream="docker.io"} 100
# HELP kissmirror_upstream_ratelimit_remaining The pulls an upstream last said were left (Docker Hub's ratelimit-remaining).
# TYPE kissmirror_upstream_ratelimit_remaining gauge
kissmirror_upstream_ratelimit_remaining{repo="docker",upstream="docker.io"} 99
```

Create `demo/runner/testdata/metrics-after.txt`:

```text
# HELP kissmirror_blob_dedup_saved_bytes Bytes the shared blob tree saves: the sum over blobs of (references - 1) * size.
# TYPE kissmirror_blob_dedup_saved_bytes gauge
kissmirror_blob_dedup_saved_bytes 4.092947e+06
# HELP kissmirror_build_info What this binary is.
# TYPE kissmirror_build_info gauge
kissmirror_build_info{version="dev",goversion="go1.26.0"} 1
# HELP kissmirror_client_request_duration_seconds Time to answer client requests.
# TYPE kissmirror_client_request_duration_seconds histogram
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.005"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.01"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.025"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.05"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.1"} 0
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.25"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="0.5"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="1"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="2.5"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="5"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="10"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="30"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="60"} 2
kissmirror_client_request_duration_seconds_bucket{repo="golang",result="miss",le="+Inf"} 2
kissmirror_client_request_duration_seconds_sum{repo="golang",result="miss"} 0.33813325
kissmirror_client_request_duration_seconds_count{repo="golang",result="miss"} 2
# HELP kissmirror_client_requests_total Client requests, by result.
# TYPE kissmirror_client_requests_total counter
kissmirror_client_requests_total{repo="docker",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="hit"} 2
kissmirror_client_requests_total{repo="docker",format="oci",result="miss"} 1
kissmirror_client_requests_total{repo="docker",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="docker",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="ecr-public",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="gcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="ghcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="denied"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="error"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="hit"} 1
kissmirror_client_requests_total{repo="golang",format="raw",result="miss"} 2
kissmirror_client_requests_total{repo="golang",format="raw",result="notfound"} 1
kissmirror_client_requests_total{repo="golang",format="raw",result="passthrough"} 0
kissmirror_client_requests_total{repo="golang",format="raw",result="stale"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="k8s",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="mcr",format="oci",result="stale"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="denied"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="error"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 3
kissmirror_client_requests_total{repo="pypi",format="pypi",result="miss"} 2
kissmirror_client_requests_total{repo="pypi",format="pypi",result="notfound"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="passthrough"} 0
kissmirror_client_requests_total{repo="pypi",format="pypi",result="stale"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="denied"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="error"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="hit"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="miss"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="notfound"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="passthrough"} 0
kissmirror_client_requests_total{repo="quay",format="oci",result="stale"} 0
# HELP kissmirror_disk_free_bytes Free bytes on the filesystem that holds the data directory.
# TYPE kissmirror_disk_free_bytes gauge
kissmirror_disk_free_bytes 5.19757791232e+11
# HELP kissmirror_upstream_bytes_total Body bytes received from upstreams.
# TYPE kissmirror_upstream_bytes_total counter
kissmirror_upstream_bytes_total{repo="docker",upstream="docker.io"} 9693
kissmirror_upstream_bytes_total{repo="golang",upstream="dl.google.com"} 1577
kissmirror_upstream_bytes_total{repo="pypi",upstream="pypi.org"} 109244
# HELP kissmirror_upstream_ratelimit_limit The pull limit an upstream last announced (Docker Hub's ratelimit-limit).
# TYPE kissmirror_upstream_ratelimit_limit gauge
kissmirror_upstream_ratelimit_limit{repo="docker",upstream="docker.io"} 100
# HELP kissmirror_upstream_ratelimit_remaining The pulls an upstream last said were left (Docker Hub's ratelimit-remaining).
# TYPE kissmirror_upstream_ratelimit_remaining gauge
kissmirror_upstream_ratelimit_remaining{repo="docker",upstream="docker.io"} 98
```

Create `demo/runner/testdata/status.json`:

```json
{
  "v": 1,
  "version": "dev",
  "started_at": "2026-09-25T09:11:08.867769Z",
  "uptime_seconds": 79.790698625,
  "index_ready": true,
  "low_disk": false,
  "downloads_in_flight": 0,
  "store": {
    "bytes": 4389979,
    "max_bytes": 0,
    "disk_free_bytes": 519757791232,
    "disk_total_bytes": 994662584320,
    "blobs": 2,
    "blob_bytes": 4092947,
    "blob_references": 4,
    "blob_saved_bytes": 4092947
  },
  "figures_at": "2026-09-25T09:12:08.868523Z",
  "repos": [
    {
      "name": "docker",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "docker.io",
          "breaker_open": false,
          "ratelimit_limit": 100,
          "ratelimit_remaining": 98,
          "ratelimit_at": "2026-09-25T09:11:56.600606Z"
        }
      ],
      "bytes": 4113036,
      "objects": 7,
      "packages": 2,
      "day": {
        "client_requests": 10,
        "hits": 5,
        "misses": 5,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 13,
        "upstream_errors": 0,
        "bytes_from_cache": 46439,
        "bytes_from_upstream": 4112734,
        "bytes_fetched": 4113049,
        "hit_ratio": 0.5,
        "bytes_saved": 46439
      },
      "total": {
        "client_requests": 10,
        "hits": 5,
        "misses": 5,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 13,
        "upstream_errors": 0,
        "bytes_from_cache": 46439,
        "bytes_from_upstream": 4112734,
        "bytes_fetched": 4113049,
        "hit_ratio": 0.5,
        "bytes_saved": 46439
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 10,
          "hits": 5,
          "hit_ratio": 0.5
        }
      ],
      "platforms": {
        "linux/arm64/v8": 1
      }
    },
    {
      "name": "ecr-public",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "public.ecr.aws",
          "breaker_open": false
        }
      ],
      "bytes": 4102324,
      "objects": 4,
      "packages": 1,
      "day": {
        "client_requests": 3,
        "hits": 2,
        "misses": 1,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 3,
        "upstream_errors": 0,
        "bytes_from_cache": 4092947,
        "bytes_from_upstream": 9226,
        "bytes_fetched": 9284,
        "hit_ratio": 0.6666666666666666,
        "bytes_saved": 4092947
      },
      "total": {
        "client_requests": 3,
        "hits": 2,
        "misses": 1,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 3,
        "upstream_errors": 0,
        "bytes_from_cache": 4092947,
        "bytes_from_upstream": 9226,
        "bytes_fetched": 9284,
        "hit_ratio": 0.6666666666666666,
        "bytes_saved": 4092947
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 3,
          "hits": 2,
          "hit_ratio": 0.6666666666666666
        }
      ]
    },
    {
      "name": "gcr",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "gcr.io",
          "breaker_open": false
        }
      ],
      "bytes": 0,
      "objects": 0,
      "packages": 0,
      "day": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "total": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 0,
          "hits": 0,
          "hit_ratio": -1
        }
      ]
    },
    {
      "name": "ghcr",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "ghcr.io",
          "breaker_open": false
        }
      ],
      "bytes": 0,
      "objects": 0,
      "packages": 0,
      "day": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "total": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 0,
          "hits": 0,
          "hit_ratio": -1
        }
      ]
    },
    {
      "name": "golang",
      "format": "raw",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "dl.google.com",
          "breaker_open": false
        }
      ],
      "bytes": 128,
      "objects": 2,
      "packages": 0,
      "day": {
        "client_requests": 4,
        "hits": 1,
        "misses": 2,
        "stale": 0,
        "not_found": 1,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 3,
        "upstream_errors": 0,
        "bytes_from_cache": 64,
        "bytes_from_upstream": 128,
        "bytes_fetched": 1577,
        "hit_ratio": 0.3333333333333333,
        "bytes_saved": 64
      },
      "total": {
        "client_requests": 4,
        "hits": 1,
        "misses": 2,
        "stale": 0,
        "not_found": 1,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 3,
        "upstream_errors": 0,
        "bytes_from_cache": 64,
        "bytes_from_upstream": 128,
        "bytes_fetched": 1577,
        "hit_ratio": 0.3333333333333333,
        "bytes_saved": 64
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 4,
          "hits": 1,
          "hit_ratio": 0.3333333333333333
        }
      ]
    },
    {
      "name": "k8s",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "registry.k8s.io",
          "breaker_open": false
        }
      ],
      "bytes": 0,
      "objects": 0,
      "packages": 0,
      "day": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "total": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 0,
          "hits": 0,
          "hit_ratio": -1
        }
      ]
    },
    {
      "name": "mcr",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "mcr.microsoft.com",
          "breaker_open": false
        }
      ],
      "bytes": 0,
      "objects": 0,
      "packages": 0,
      "day": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "total": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 0,
          "hits": 0,
          "hit_ratio": -1
        }
      ]
    },
    {
      "name": "pypi",
      "format": "pypi",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "pypi.org",
          "breaker_open": false
        }
      ],
      "bytes": 267438,
      "objects": 5,
      "packages": 3,
      "day": {
        "client_requests": 11,
        "hits": 5,
        "misses": 5,
        "stale": 0,
        "not_found": 1,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 6,
        "upstream_errors": 0,
        "bytes_from_cache": 119616,
        "bytes_from_upstream": 177622,
        "bytes_fetched": 267451,
        "hit_ratio": 0.5,
        "bytes_saved": 119616
      },
      "total": {
        "client_requests": 11,
        "hits": 5,
        "misses": 5,
        "stale": 0,
        "not_found": 1,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 6,
        "upstream_errors": 0,
        "bytes_from_cache": 119616,
        "bytes_from_upstream": 177622,
        "bytes_fetched": 267451,
        "hit_ratio": 0.5,
        "bytes_saved": 119616
      },
      "top_packages": [
        {
          "name": "six",
          "hits": 2
        }
      ],
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 11,
          "hits": 5,
          "hit_ratio": 0.5
        }
      ]
    },
    {
      "name": "quay",
      "format": "oci",
      "configured": true,
      "downloads_in_flight": 0,
      "upstreams": [
        {
          "name": "quay.io",
          "breaker_open": false
        }
      ],
      "bytes": 0,
      "objects": 0,
      "packages": 0,
      "day": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "total": {
        "client_requests": 0,
        "hits": 0,
        "misses": 0,
        "stale": 0,
        "not_found": 0,
        "passthrough": 0,
        "denied": 0,
        "errors": 0,
        "upstream_requests": 0,
        "upstream_errors": 0,
        "bytes_from_cache": 0,
        "bytes_from_upstream": 0,
        "bytes_fetched": 0,
        "hit_ratio": -1,
        "bytes_saved": 0
      },
      "top_packages": null,
      "hourly": [
        {
          "hour": 497313,
          "client_requests": 0,
          "hits": 0,
          "hit_ratio": -1
        }
      ]
    }
  ],
  "events": []
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./demo/runner/`
Expected: FAIL: build errors, `undefined: ParseMetrics` and the like.

- [ ] **Step 3: Write the implementation**

Create `demo/runner/main.go`:

```go
// Command demo-runner drives the KissMirror demo: three acts of real builds
// through one mirror, and a scoreboard (spec
// docs/superpowers/specs/2026-09-25-kissmirror-demo-design.md).
//
// This first version only lets the package build, so that the tests of the
// runner's offline core run on their own; Task 4 replaces it with the runner.
package main

func main() {}
```

Create `demo/runner/metrics.go`:

```go
package main

import (
	"strconv"
	"strings"
)

// Series is one sample of a /_metrics document: the metric name, its labels
// and its value. A histogram's series keep their suffixes (_bucket, _sum,
// _count) in the name, which is how the text format writes them.
type Series struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// Snapshot is a parsed /_metrics document, in the order it was written.
type Snapshot []Series

// ParseMetrics reads the Prometheus text exposition format. Comments (HELP
// and TYPE included) and blank lines are skipped, and so is any line that
// does not parse: a scrape is evidence for a figure, and one odd line must
// not cost the rest of the document.
//
// The parser is not the bench's (test/bench/loadgen/promdelta.go), for two
// reasons. The bench is a main package and cannot be imported, and it keys a
// series by its text up to the last closing brace, which is right for what
// the bench does (compare two scrapes series by series) and wrong for what
// the runner does (sum by label). Label values are read properly here,
// escapes and all, so that a `}` or a `,` inside a quoted value — an
// upstream's error message one day, a repo name the next — cannot shift a
// label into the value.
func ParseMetrics(text string) Snapshot {
	var out Snapshot
	for _, line := range strings.Split(text, "\n") {
		if s, ok := parseLine(line); ok {
			out = append(out, s)
		}
	}
	return out
}

// parseLine reads `name[{label="value",…}] value [timestamp]`.
func parseLine(line string) (Series, bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return Series{}, false
	}
	i := 0
	for i < len(line) && isNameByte(line[i], i == 0) {
		i++
	}
	if i == 0 {
		return Series{}, false
	}
	s := Series{Name: line[:i], Labels: map[string]string{}}
	rest := strings.TrimLeft(line[i:], " \t")
	if strings.HasPrefix(rest, "{") {
		var ok bool
		rest, ok = parseLabels(rest[1:], s.Labels)
		if !ok {
			return Series{}, false
		}
	}
	// What follows is the value and, optionally, a timestamp in
	// milliseconds, which the runner has no use for: it takes its own
	// snapshots and knows when.
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return Series{}, false
	}
	// ParseFloat takes "NaN", "+Inf" and "-Inf", which are the format's own
	// spellings, and the exponent notation the product writes large gauges
	// in (5.19757791232e+11).
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return Series{}, false
	}
	s.Value = v
	return s, true
}

// parseLabels reads label pairs up to the closing brace, into labels, and
// returns what follows the brace. Whitespace between the tokens and a
// trailing comma are accepted, as the format allows.
func parseLabels(s string, labels map[string]string) (string, bool) {
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return "", false
		}
		if s[0] == '}' {
			return s[1:], true
		}
		i := 0
		for i < len(s) && isNameByte(s[i], i == 0) {
			i++
		}
		if i == 0 {
			return "", false
		}
		name := s[:i]
		s = strings.TrimLeft(s[i:], " \t")
		if !strings.HasPrefix(s, "=") {
			return "", false
		}
		s = strings.TrimLeft(s[1:], " \t")
		if !strings.HasPrefix(s, `"`) {
			return "", false
		}
		value, n, ok := unquote(s[1:])
		if !ok {
			return "", false
		}
		labels[name] = value
		s = s[1+n:]
	}
}

// unquote reads a label value up to its closing quote. The format escapes
// three characters in a value: \\, \" and \n. It returns the value and how
// many bytes of s it used, the closing quote included.
func unquote(s string) (string, int, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			return b.String(), i + 1, true
		case '\\':
			if i+1 == len(s) {
				return "", 0, false
			}
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			default: // \\ and \" are the character itself
				b.WriteByte(s[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}

// isNameByte says whether c may appear in a metric or label name at that
// place: [a-zA-Z_:][a-zA-Z0-9_:]*.
func isNameByte(c byte, first bool) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == ':':
		return true
	case c >= '0' && c <= '9':
		return !first
	}
	return false
}

// Sum adds the values of every series called name whose labels satisfy
// where; a nil where takes them all. A name the snapshot does not hold sums
// to 0, which is what a counter that has not been created yet means.
func (s Snapshot) Sum(name string, where func(labels map[string]string) bool) float64 {
	var sum float64
	for _, x := range s {
		if x.Name == name && (where == nil || where(x.Labels)) {
			sum += x.Value
		}
	}
	return sum
}
```

Create `demo/runner/status.go`:

```go
package main

import (
	"sort"
	"time"
)

// Status is the part of KissMirror's /_status document the runner reads. The
// full shape is internal/dashboard/status.go's StatusDoc; the runner copies
// the few fields it needs, with the same JSON names, rather than importing
// the product: the demo shows the product from the outside, as any other
// client of the document would, and a field the product renamed would fail
// here, in a unit test against a captured document, not silently.
type Status struct {
	Version string       `json:"version"`
	Store   StatusStore  `json:"store"`
	Repos   []StatusRepo `json:"repos"`
}

// StatusStore is the store line of the document.
type StatusStore struct {
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	BlobSavedBytes int64  `json:"blob_saved_bytes"`
}

// StatusRepo is one repo. Configured is false for a repo that has left the
// configuration but whose files are still in the store.
type StatusRepo struct {
	Name       string           `json:"name"`
	Format     string           `json:"format"`
	Configured bool             `json:"configured"`
	Upstreams  []StatusUpstream `json:"upstreams"`
}

// StatusUpstream is one upstream's state. RateLimitRemaining is nil until the
// upstream has announced a pull budget (Docker Hub does, on manifest
// requests), and a pointer so that a spent budget reads 0. LastError stays
// until the next error replaces it, so LastErrorAt says whether it is news.
type StatusUpstream struct {
	Name               string     `json:"name"`
	BreakerOpen        bool       `json:"breaker_open"`
	LastError          string     `json:"last_error"`
	LastErrorAt        *time.Time `json:"last_error_at"`
	RateLimitRemaining *int64     `json:"ratelimit_remaining"`
}

// Formats maps each format KissMirror serves to the names of its configured
// repos, sorted. It is what makes the scoreboard's rows: a row is a format,
// and its figures are the sums over these repos (every build pulls its base
// image through the docker repo at the same time as the others run, so a
// finer attribution does not exist).
func (s Status) Formats() map[string][]string {
	out := map[string][]string{}
	for _, r := range s.Repos {
		if r.Configured {
			out[r.Format] = append(out[r.Format], r.Name)
		}
	}
	for _, names := range out {
		sort.Strings(names)
	}
	return out
}
```

Create `demo/runner/workload.go`:

```go
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// Workload is one directory of demo/workloads: a Dockerfile, what it copies,
// and a workload.yaml that says which format it exercises and with which
// build arguments. It is how a format joins the demo: a new format adds a
// directory, and nothing in the runner changes.
type Workload struct {
	Name   string            // the directory's name
	Dir    string            // absolute path: the build context
	Format string            // matched against the formats /_status reports
	Title  string            // what the build does, in a few words
	Full   map[string]string // build arguments of a full run, templates unexpanded
	Quick  map[string]string // of a quick run; full's when the file has no quick:
}

// MirrorRef is how a build reaches KissMirror from the builders' network: the
// base URL for tools that take one (pip, curl) and the bare host for tools
// that want a host (pip's trusted-host, an image reference).
type MirrorRef struct {
	URL  string // "http://kissmirror:8080"
	Host string // "kissmirror:8080"
}

// workloadFile is workload.yaml. There is deliberately no list of repos
// (ruling R2): the builds run in parallel and every one of them pulls its base
// image through the docker repo, so a row's figures are the sums over every
// repo of its format, and a file that named repos would promise an
// attribution the runner cannot make. An unknown key is an error, so that a
// file written against an older idea of the shape says so.
type workloadFile struct {
	Format string        `yaml:"format"`
	Title  string        `yaml:"title"`
	Full   *workloadMode `yaml:"full"`
	Quick  *workloadMode `yaml:"quick"`
}

type workloadMode struct {
	Args map[string]string `yaml:"args"`
}

// LoadWorkloads reads every workload under root, sorted by name. A file next
// to the workloads and a directory whose name starts with a dot are ignored;
// any other directory must be a complete workload. Everything that can be
// wrong with one — no Dockerfile, a key the runner does not know, a template
// that does not expand, two workloads of one format — is found here, in the
// preflight, and not half-way through Act 1.
func LoadWorkloads(root string) ([]Workload, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workloads: %w", err)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("workloads: %w", err)
	}
	var out []Workload
	byFormat := map[string]string{}
	for _, e := range entries { // ReadDir sorts by name
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		w, err := loadWorkload(abs, e.Name())
		if err != nil {
			return nil, err
		}
		// One row per format, and a row is the sum over the format's repos:
		// two workloads of one format would share every figure.
		if other, dup := byFormat[w.Format]; dup {
			return nil, fmt.Errorf("workloads: %q and %q are both format %s; a format has one workload", w.Name, other, w.Format)
		}
		byFormat[w.Format] = w.Name
		out = append(out, w)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("workloads: no workload under %s", abs)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func loadWorkload(root, name string) (Workload, error) {
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err != nil {
		return Workload{}, fmt.Errorf("workload %s: no Dockerfile: %w", name, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "workload.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return Workload{}, fmt.Errorf("workload %s: no workload.yaml", name)
	}
	if err != nil {
		return Workload{}, fmt.Errorf("workload %s: %w", name, err)
	}
	where := name + "/workload.yaml"

	var f workloadFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return Workload{}, fmt.Errorf("%s: %w", where, err)
	}
	if f.Format == "" {
		return Workload{}, fmt.Errorf("%s: no format", where)
	}
	w := Workload{Name: name, Dir: dir, Format: f.Format, Title: f.Title, Full: map[string]string{}}
	if w.Title == "" {
		w.Title = name
	}
	if f.Full != nil && f.Full.Args != nil {
		w.Full = f.Full.Args
	}
	w.Quick = w.Full
	if f.Quick != nil && f.Quick.Args != nil {
		w.Quick = f.Quick.Args
	}

	// Expand every template once against a placeholder mirror, so that a
	// typo is a load error.
	probe := MirrorRef{URL: "http://mirror:8080", Host: "mirror:8080"}
	for _, m := range []struct {
		name string
		args map[string]string
	}{{"full", w.Full}, {"quick", w.Quick}} {
		if _, err := expand(m.args, probe); err != nil {
			return Workload{}, fmt.Errorf("%s: %s: %w", where, m.name, err)
		}
	}
	return w, nil
}

// BuildArgs returns the build arguments of one mode with {{.Mirror}} and
// {{.MirrorHost}} expanded, in a new map.
func (w Workload) BuildArgs(quick bool, m MirrorRef) (map[string]string, error) {
	args := w.Full
	if quick {
		args = w.Quick
	}
	out, err := expand(args, m)
	if err != nil {
		return nil, fmt.Errorf("workload %s: %w", w.Name, err)
	}
	return out, nil
}

// expand runs each value through text/template with the mirror's two names.
// A field other than those two is an error (a template reading a missing
// field of a struct fails at execution), and so is a template that does not
// parse.
func expand(args map[string]string, m MirrorRef) (map[string]string, error) {
	data := struct{ Mirror, MirrorHost string }{m.URL, m.Host}
	out := make(map[string]string, len(args))
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys) // the first error is the same one every time
	for _, k := range keys {
		t, err := template.New(k).Option("missingkey=error").Parse(args[k])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		var b strings.Builder
		if err := t.Execute(&b, data); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = b.String()
	}
	return out, nil
}

// PlannedFormats are the formats the step-1 spec §14 plans after raw, pypi
// and oci, in the order the scoreboard's "coming next" line names them.
var PlannedFormats = []string{"npm", "apt", "rpm", "apk", "maven"}

// Discover matches the workloads against what KissMirror serves. run is the
// workloads whose format is served, in the order given. coming is the line
// under the scoreboard: the planned formats and the formats of workloads
// that are written but not served, less every format that is both served and
// built — planned ones first in their order, then the rest by name. A format
// served with no workload is on neither list: it works, and there is nothing
// to show for it yet.
func Discover(st Status, ws []Workload) (run []Workload, coming []string) {
	served := st.Formats()
	shown := map[string]bool{}
	var extra []string
	for _, w := range ws {
		if _, ok := served[w.Format]; ok {
			run = append(run, w)
			shown[w.Format] = true
			continue
		}
		extra = append(extra, w.Format)
	}
	planned := map[string]bool{}
	for _, f := range PlannedFormats {
		planned[f] = true
		if !shown[f] {
			coming = append(coming, f)
		}
	}
	sort.Strings(extra)
	for i, f := range extra {
		if !planned[f] && (i == 0 || extra[i-1] != f) {
			coming = append(coming, f)
		}
	}
	return run, coming
}
```

Create `demo/runner/measure.go`:

```go
package main

import (
	"sort"
	"strings"
)

// The metric families an act is measured with (spec §7.4), by their names in
// the product: internal/upstream/client.go and internal/cache/engine.go.
const (
	// Body bytes received from upstreams. A tag revalidated by HEAD, and a
	// page revalidated with a 304, add nothing: this is what came over the
	// internet, not how often the internet was asked.
	metricUpstreamBytes = "kissmirror_upstream_bytes_total"
	// Client requests by result (internal/cache/result.go).
	metricClientRequests = "kissmirror_client_requests_total"
	// The pulls an upstream last said were left (Docker Hub's
	// ratelimit-remaining header); a gauge.
	metricRateRemaining = "kissmirror_upstream_ratelimit_remaining"
)

// dockerHubUpstream is the name of the Docker Hub upstream in the metrics'
// upstream label: an upstream that takes a preset and no name of its own is
// named after the preset (internal/config/resolve.go), and the built-in
// docker repo's is docker.io (internal/config/defaults.yaml).
const dockerHubUpstream = "docker.io"

// resultKeys are the results a client request can end with, as the product
// labels them (internal/cache/result.go).
var resultKeys = []string{"hit", "miss", "stale", "notfound", "passthrough", "denied", "error"}

// Results counts client requests by result. Every key of resultKeys is
// present, zero or not, so that summary.json always has the same shape.
type Results map[string]int64

// HitRate is the share of requests answered from the store: (hit + stale)
// over every request (spec §7.4). A stale answer is a hit that the upstream
// could not confirm, which is Act 3's whole point. 0 when there were none.
func (r Results) HitRate() float64 {
	var all int64
	for _, n := range r {
		all += n
	}
	if all == 0 {
		return 0
	}
	return float64(r["hit"]+r["stale"]) / float64(all)
}

// Figures are what one act did to one row's repos.
type Figures struct {
	UpstreamBytes int64
	Results       Results
	Requests      int64 // every client request, whatever its result
}

// Measure returns the deltas between two snapshots over the given repos:
// the bytes received from upstreams and the client requests by result.
func Measure(before, after Snapshot, repos []string) Figures {
	in := map[string]bool{}
	for _, r := range repos {
		in[r] = true
	}
	ofRepos := func(l map[string]string) bool { return in[l["repo"]] }

	f := Figures{Results: Results{}}
	f.UpstreamBytes = int64(counterDelta(before, after, metricUpstreamBytes, ofRepos))
	for _, k := range resultKeys {
		f.Results[k] = int64(counterDelta(before, after, metricClientRequests, func(l map[string]string) bool {
			return ofRepos(l) && l["result"] == k
		}))
	}
	// Counted over the family rather than as the sum of the seven results,
	// so that a result a later release adds is still a request.
	f.Requests = int64(counterDelta(before, after, metricClientRequests, ofRepos))
	return f
}

// counterDelta sums, over the series of name that where accepts, how much
// each one grew between the snapshots. A series only in after grew from 0
// (it was created during the act). A series that went down was reset — the
// process restarted — and its delta is its new value, which is how
// Prometheus reads a counter; the demo never restarts KissMirror in an act,
// but a figure that went negative would be a worse answer than an
// undercount.
func counterDelta(before, after Snapshot, name string, where func(map[string]string) bool) float64 {
	prev := map[string]float64{}
	for _, s := range before {
		if s.Name == name && where(s.Labels) {
			prev[seriesKey(s.Labels)] = s.Value
		}
	}
	var sum float64
	for _, s := range after {
		if s.Name != name || !where(s.Labels) {
			continue
		}
		d := s.Value - prev[seriesKey(s.Labels)]
		if d < 0 {
			d = s.Value
		}
		sum += d
	}
	return sum
}

// seriesKey identifies a series among those of one name: its labels, sorted.
func seriesKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(0) // a byte no label of the product holds
	}
	return b.String()
}

// DockerHubPulls is how much Docker Hub's announced pull budget dropped
// between the snapshots, over every repo that uses the docker.io upstream.
// It is 0 when either snapshot has no figure (Docker Hub announces one on
// manifest requests only, so an instance that has not asked yet has none)
// and when the budget rose: the window reset during the act, and what was
// used is not knowable from two readings.
func DockerHubPulls(before, after Snapshot) int64 {
	hub := func(l map[string]string) bool { return l["upstream"] == dockerHubUpstream }
	b, bok := gauge(before, metricRateRemaining, hub)
	a, aok := gauge(after, metricRateRemaining, hub)
	if !bok || !aok || a >= b {
		return 0
	}
	return int64(b - a)
}

// gauge sums a gauge's series that where accepts, and says whether there
// were any.
func gauge(s Snapshot, name string, where func(map[string]string) bool) (float64, bool) {
	var sum float64
	found := false
	for _, x := range s {
		if x.Name == name && where(x.Labels) {
			sum += x.Value
			found = true
		}
	}
	return sum, found
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go vet -tags e2e ./test/... && go vet -tags live ./test/... && go vet -tags crash ./test/... && CGO_ENABLED=1 go test -race -count=1 ./demo/runner/`
Expected: `gofmt` prints nothing, every `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add demo/runner/main.go demo/runner/measure.go demo/runner/measure_test.go demo/runner/metrics.go demo/runner/metrics_test.go demo/runner/status.go demo/runner/status_test.go demo/runner/testdata/metrics-after.txt demo/runner/testdata/metrics-before.txt demo/runner/testdata/status.json demo/runner/workload.go demo/runner/workload_test.go
git commit -m "feat(demo): runner core: Prometheus parser, the /_status subset, workload files and discovery, per-format figures from metric deltas" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: Runner output: summary.json, the scoreboard, the terminal and plain UIs

What the audience sees and what the acceptance test reads. `Summary` is spec §9 (acts with their wall time `seconds`, rows with `requests` and all seven results, `failure` when the run stopped early), written atomically. `Honest()` returns the honesty violations: for every row that passed in both acts, Act 2's hits must be at least Act 1's misses. `RenderScoreboard` is pure and golden-tested: the cold/warm/cut columns (a `—` column for an act that did not run), `58s*` for a retried job, `✗` for a failed one, the total row as each act's wall time, the hit rates, the stale count of Act 3, Docker Hub pulls, the dedup line, the oci footnote, `!` lines for honesty violations and the "coming next" line. The TTY UI redraws the job block in place with a spinner and a live "from internet" counter, prints notes and failure tails above it, and is tested through a small terminal emulator that refuses any escape it does not know; the plain UI prints one line per event.

Goldens are regenerated with `go test ./demo/runner/ -update` when the output changes on purpose; here they are given as files and must match byte for byte.

**Files:**
- Create: `demo/runner/summary.go`
- Create: `demo/runner/scoreboard.go`
- Create: `demo/runner/ui.go`
- Test: `demo/runner/golden_test.go`
- Test: `demo/runner/summary_test.go`
- Test: `demo/runner/scoreboard_test.go`
- Test: `demo/runner/ui_test.go`
- Test: `demo/runner/testdata/summary.golden.json`
- Test: `demo/runner/testdata/scoreboard-full.golden`
- Test: `demo/runner/testdata/scoreboard-partial.golden`
- Test: `demo/runner/testdata/ui-plain.golden`
- Test: `demo/runner/testdata/ui-tty.golden`

**Interfaces:**
- Consumes: Task 2's `Results` and `Figures`.
- Produces: `type Summary struct { Version int; Mode, KissMirrorVersion string; StartedAt time.Time; Complete bool; Failure string; Acts []ActSummary; Coming []string }`; `type ActSummary struct { Name string; Seconds float64; Rows []RowSummary; DockerHubPulls, DedupSavedBytes int64 }`; `type RowSummary struct { Workload, Format string; OK, Retried bool; Seconds float64; UpstreamBytes, Requests int64; Results Results }`; `func (s Summary) Write(path string) error`; `func (s Summary) Honest() []string`; `type UI interface { Banner(dashboardURL, mode string); ActStart(act string, jobs []string); JobProgress(job string, elapsed time.Duration, upstreamBytes int64); JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string); ActDone(act string, elapsed time.Duration); Note(msg string); Final(s Summary) }`; `func NewUI(w io.Writer, tty bool) UI`; `func RenderScoreboard(s Summary) string`; `func HumanBytes(n int64) string`; `func actTitle(act string) string` (reuse it for act names). Names later tasks must not redeclare: `update`, `golden`, `results`, `sampleSummary`, `playAct`, `emulate`, `equalLines`, `actOrder`, `plural`, `padLeft`, `padRight`, `formatSeconds`, `spinner`, `csiUp`, `csiClearLine`, `csiClearDown`, `sgrBold`, `sgrGreen`, `sgrRed`, `sgrReset`, `plainUI`, `ttyUI`, `ttyJob`, `bannerLines`, `doneLine`, `failureLines`, `jobsWidth`, method `Summary.act`.

- [ ] **Step 1: Write the failing tests**

Create `demo/runner/golden_test.go`:

```go
package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// update rewrites the golden files of testdata/ from what the code produces:
//
//	go test ./demo/runner/ -update
//
// then read the diff. A golden file is the reviewable form of an output
// whose exact bytes matter to a reader: the scoreboard, the plain UI's
// lines, summary.json.
var update = flag.Bool("update", false, "rewrite the golden files of testdata/")

// golden compares got with testdata/name, or writes it there under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file (run with -update, then read the diff)\n--- got:\n%s\n--- want:\n%s", name, got, want)
	}
}
```

Create `demo/runner/summary_test.go`:

```go
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// results makes a full Results from the non-zero ones.
func results(kv ...any) Results {
	r := Results{}
	for _, k := range resultKeys {
		r[k] = 0
	}
	for i := 0; i < len(kv); i += 2 {
		r[kv[i].(string)] = int64(kv[i+1].(int))
	}
	return r
}

// sampleSummary is a complete full run of the three initial workloads, with
// figures of the size the spec's example shows.
func sampleSummary() Summary {
	row := func(w string, ok, retried bool, secs float64, bytes int64, r Results) RowSummary {
		var n int64
		for _, v := range r {
			n += v
		}
		return RowSummary{Workload: w, Format: w, OK: ok, Retried: retried, Seconds: secs, UpstreamBytes: bytes, Requests: n, Results: r}
	}
	return Summary{
		Version: 1, Mode: "full", KissMirrorVersion: "v0.3.0",
		StartedAt: time.Date(2026, 9, 25, 14, 3, 11, 0, time.UTC),
		Complete:  true,
		Acts: []ActSummary{
			{Name: "cold", Seconds: 104.1, DockerHubPulls: 6, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 102.4, 612_000_000, results("miss", 60, "hit", 4)),
				row("pypi", true, true, 58.2, 187_000_000, results("miss", 212)),
				row("raw", true, false, 21.0, 71_000_000, results("miss", 1)),
			}},
			{Name: "warm", Seconds: 9.4, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 9.1, 0, results("hit", 64)),
				row("pypi", true, false, 6.4, 0, results("hit", 212)),
				row("raw", true, false, 1.6, 0, results("hit", 1)),
			}},
			{Name: "cut", Seconds: 9.6, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 9.3, 0, results("hit", 58, "stale", 6)),
				row("pypi", true, false, 6.2, 0, results("hit", 207, "stale", 5)),
				row("raw", true, false, 2.4, 0, results("stale", 1)),
			}},
		},
		Coming: []string{"npm", "apt", "rpm", "apk", "maven"},
	}
}

// The document's field names are a contract with the live test and with
// whoever reads summary.json by hand; the golden file pins them.
func TestSummaryWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out", "summary.json")
	s := sampleSummary()
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "summary.golden.json", string(got))

	var back Summary
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, s) {
		t.Errorf("the document does not read back as written:\n%+v\n%+v", back, s)
	}

	// Written again over itself (the runner writes at every exit), with no
	// temporary file left next to it.
	s.Complete, s.Failure = false, "interrupted (SIGINT)"
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "summary.json" {
		t.Errorf("the directory holds %v, want summary.json alone", entries)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"failure": "interrupted (SIGINT)"`) || !strings.Contains(string(b), `"complete": false`) {
		t.Errorf("rewritten document:\n%s", b)
	}
}

// A run that stopped before its first act still writes "acts": [], never
// null, and "coming": [] likewise: a reader of the document indexes them.
func TestSummaryWriteEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.json")
	s := Summary{Version: 1, Mode: "quick", Failure: "preflight: /_health did not answer"}
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{`"acts": []`, `"coming": []`, `"complete": false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("document lacks %s:\n%s", want, b)
		}
	}
}

func TestSummaryWriteFails(t *testing.T) {
	// The parent is a file: nothing can be created under it.
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sampleSummary().Write(filepath.Join(parent, "summary.json")); err == nil {
		t.Error("Write under a file succeeded")
	}
}

// R4: a warm act that asks the mirror for fewer things than the cold act
// fetched means something between the builds and KissMirror kept a cache,
// and the warm figures measure that instead.
func TestSummaryHonest(t *testing.T) {
	if v := sampleSummary().Honest(); len(v) != 0 {
		t.Errorf("an honest run was flagged: %v", v)
	}

	s := sampleSummary()
	s.Acts[1].Rows[1].Results = results("hit", 150)
	v := s.Honest()
	if len(v) != 1 || !strings.Contains(v[0], "pypi") || !strings.Contains(v[0], "150") || !strings.Contains(v[0], "212") {
		t.Errorf("Honest() = %v, want one violation naming pypi, 150 and 212", v)
	}

	// A row that failed in either act proves nothing either way: a failed
	// build stops asking early. The failure is reported on its own.
	s.Acts[1].Rows[1].OK = false
	if v := s.Honest(); len(v) != 0 {
		t.Errorf("a failed row was judged: %v", v)
	}

	// A run that stopped before Act 2 has nothing to compare.
	s = sampleSummary()
	s.Acts = s.Acts[:1]
	if v := s.Honest(); len(v) != 0 {
		t.Errorf("a one-act run was judged: %v", v)
	}
}
```

Create `demo/runner/scoreboard_test.go`:

```go
package main

import (
	"strings"
	"testing"
)

func TestRenderScoreboardComplete(t *testing.T) {
	golden(t, "scoreboard-full.golden", RenderScoreboard(sampleSummary()))
}

// A run cut short in Act 2 by a failed job: the failure says so, the act that
// did not run is a column of dashes, and the Docker Hub line has no "after".
func TestRenderScoreboardPartial(t *testing.T) {
	s := sampleSummary()
	s.Complete = false
	s.Failure = "act 2: raw failed"
	s.Acts = s.Acts[:2]
	s.Acts[1].Rows[2].OK = false
	s.Acts[1].Rows[2].UpstreamBytes = 1_234
	s.Acts[1].Rows[2].Results = results("error", 1)
	s.Coming = nil
	golden(t, "scoreboard-partial.golden", RenderScoreboard(s))
}

// A warm act that asked for less than the cold act fetched is printed as a
// warning under the board, in the words of Honest.
func TestRenderScoreboardDishonest(t *testing.T) {
	s := sampleSummary()
	s.Acts[1].Rows[1].Results = results("hit", 150)
	out := RenderScoreboard(s)
	v := s.Honest()
	if len(v) != 1 || !strings.Contains(out, v[0]) {
		t.Errorf("the violation %q is not on the board:\n%s", v, out)
	}
	// Floored, never rounded up: 277 hits of 278 requests is not 100 %.
	s = sampleSummary()
	s.Acts[1].Rows[0].Results = results("hit", 64, "miss", 1)
	if out := RenderScoreboard(s); !strings.Contains(out, " 99 %") {
		t.Errorf("a near-perfect act rounded up:\n%s", out)
	}
}

// D5: the jobs of an act run side by side, so the total row is the act's own
// wall time (ActSummary.Seconds), never the sum of the rows: 102 + 58 + 21
// seconds of cold builds took 1m44s, not 3m02s.
func TestRenderScoreboardTotalIsWallTime(t *testing.T) {
	out := RenderScoreboard(sampleSummary())
	var total string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "total") {
			total = l
		}
	}
	if f := strings.Fields(total); len(f) < 4 || f[1] != "1m44s" || f[2] != "9s" || f[3] != "10s" {
		t.Errorf("total row = %q, want the acts' wall times 1m44s 9s 10s", total)
	}
}

// A preflight failure leaves no act: the board is the reason and the
// coming-next line.
func TestRenderScoreboardNoActs(t *testing.T) {
	s := Summary{Version: 1, Mode: "full", Failure: "preflight: Docker Hub pull budget is 2, the oci workload needs 6",
		Coming: []string{"npm", "apt"}}
	want := "  Run stopped early: preflight: Docker Hub pull budget is 2, the oci workload needs 6\n\n  npm · apt — coming next\n"
	if got := RenderScoreboard(s); got != want {
		t.Errorf("RenderScoreboard =\n%q\nwant\n%q", got, want)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{999, "999 B"},
		{1000, "1.0 kB"},
		{1_234, "1.2 kB"},
		{9_949, "9.9 kB"},
		{9_950, "10 kB"},
		{99_500, "100 kB"},
		{999_499, "999 kB"},
		{999_500, "1.0 MB"},
		{3_400_000, "3.4 MB"},
		{612_000_000, "612 MB"},
		{870_400_000, "870 MB"},
		{1_500_000_000, "1.5 GB"},
		{2_000_000_000_000, "2.0 TB"},
		{-5, "0 B"},
	}
	for _, c := range cases {
		if got := HumanBytes(c.n); got != c.want {
			t.Errorf("HumanBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestFormatSeconds(t *testing.T) {
	cases := []struct {
		s    float64
		want string
	}{
		{0, "0s"},
		{0.4, "0s"},
		{0.6, "1s"},
		{58.2, "58s"},
		{59.6, "1m00s"},
		{102.4, "1m42s"},
		{3599.4, "59m59s"},
		{3600, "1h00m"},
		{7384, "2h03m"},
	}
	for _, c := range cases {
		if got := formatSeconds(c.s); got != c.want {
			t.Errorf("formatSeconds(%v) = %q, want %q", c.s, got, c.want)
		}
	}
}
```

Create `demo/runner/ui_test.go`:

```go
package main

import (
	"bytes"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// playAct drives a UI through what the runner does in a run of two acts:
// banner, preflight notes, progress, one failure with its log tail.
func playAct(ui UI) {
	ui.Banner("http://localhost:8080/", "quick")
	ui.Note("preflight: KissMirror dev answers, 3 formats served, 3 workloads")
	jobs := []string{"oci", "pypi", "raw"}

	ui.ActStart("cold", jobs)
	ui.JobProgress("oci", 500*time.Millisecond, 0)
	ui.JobProgress("pypi", 500*time.Millisecond, 1_200_000)
	ui.JobProgress("raw", 500*time.Millisecond, 3_400_000)
	ui.JobDone("raw", true, false, 2100*time.Millisecond, nil, "out/logs/cold-raw.log")
	ui.JobProgress("oci", time.Second, 25_000_000)
	ui.JobProgress("pypi", time.Second, 187_000_000)
	ui.JobDone("pypi", true, true, 58*time.Second, nil, "out/logs/cold-pypi.log")
	ui.JobDone("oci", true, false, 102*time.Second, nil, "out/logs/cold-oci.log")
	ui.ActDone("cold", 102*time.Second)

	ui.Note("disconnected KissMirror from the internet")
	ui.ActStart("cut", jobs)
	ui.JobProgress("oci", 500*time.Millisecond, 0)
	ui.JobDone("oci", false, false, 3*time.Second,
		[]string{"#5 ERROR: failed to resolve source metadata", "error: exit code 1"}, "out/logs/cut-oci.log")
	ui.JobProgress("pypi", time.Second, 0)
	ui.Note("a note while jobs run goes above them")
	ui.JobDone("pypi", true, false, 6*time.Second, nil, "out/logs/cut-pypi.log")
	ui.JobDone("raw", true, false, 2*time.Second, nil, "out/logs/cut-raw.log")
	ui.ActDone("cut", 6*time.Second)
	ui.Note("reconnected KissMirror to the internet")
}

// Without a terminal, one line per event and not one escape: this is what a
// CI log and the live test read.
func TestPlainUI(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, false)
	playAct(ui)
	s := sampleSummary()
	s.Acts = s.Acts[:1]
	ui.Final(s)

	if strings.ContainsRune(out.String(), '\x1b') {
		t.Errorf("the plain UI wrote an escape:\n%q", out.String())
	}
	golden(t, "ui-plain.golden", out.String())
}

// The terminal UI is checked on the screen it leaves, through a terminal
// emulator that knows the four controls the UI uses; and at one moment in
// the middle, while jobs run, since that is what the audience watches.
func TestTTYUI(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, true)
	ui.Banner("http://localhost:8080/", "full")
	ui.ActStart("warm", []string{"oci", "pypi"})
	ui.JobProgress("oci", 1500*time.Millisecond, 0)
	ui.JobProgress("oci", 2*time.Second, 0)
	ui.JobProgress("pypi", 2*time.Second, 1_000)
	mid := emulate(t, out.String())
	wantMid := []string{
		"KissMirror demo — dashboard: http://localhost:8080/",
		"",
		"Act 2  warm cache",
		"  ⠹ oci      2s   0 B from internet",
		"  ⠙ pypi     2s   1.0 kB from internet",
	}
	if !equalLines(mid, wantMid) {
		t.Errorf("screen while jobs run:\n%s\nwant:\n%s", strings.Join(mid, "\n"), strings.Join(wantMid, "\n"))
	}

	out.Reset()
	ui = NewUI(&out, true)
	playAct(ui)
	s := sampleSummary()
	s.Acts = s.Acts[:1]
	ui.Final(s)
	golden(t, "ui-tty.golden", strings.Join(emulate(t, out.String()), "\n")+"\n")
}

// The runner calls JobProgress from a ticker and JobDone from each build's
// goroutine; the UI must take them in any order at once (run with -race).
func TestUIConcurrent(t *testing.T) {
	for _, tty := range []bool{false, true} {
		var out bytes.Buffer
		ui := NewUI(&out, tty)
		jobs := []string{"a", "b", "c", "d"}
		ui.ActStart("cold", jobs)
		var wg sync.WaitGroup
		for _, j := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 50 {
					ui.JobProgress(j, time.Duration(i)*500*time.Millisecond, int64(i*1000))
				}
				ui.Note("note from " + j)
				ui.JobDone(j, true, false, time.Second, nil, "")
			}()
		}
		wg.Wait()
		ui.ActDone("cold", time.Second)
		if tty {
			screen := strings.Join(emulate(t, out.String()), "\n")
			for _, j := range jobs {
				if !strings.Contains(screen, "✓ "+j+" ") {
					t.Errorf("job %s is not done on the screen:\n%s", j, screen)
				}
			}
		}
	}
}

// An unknown job, progress outside an act, and a second ActStart without an
// ActDone are ignored or start over; none of them panics or corrupts the
// screen.
func TestTTYUIOddCalls(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, true)
	ui.JobProgress("ghost", time.Second, 1)
	ui.JobDone("ghost", true, false, time.Second, nil, "")
	ui.ActStart("cold", []string{"a"})
	ui.JobProgress("ghost", time.Second, 1)
	ui.ActStart("warm", []string{"b"})
	ui.JobDone("b", true, false, time.Second, nil, "")
	ui.ActDone("warm", time.Second)
	got := emulate(t, out.String())
	want := []string{"", "Act 1  cold cache", "  ⠋ a     0s   0 B from internet", "", "Act 2  warm cache", "  ✓ b     1s", "  done in 1s"}
	if !equalLines(got, want) {
		t.Errorf("screen:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func equalLines(a, b []string) bool {
	return strings.Join(a, "\n") == strings.Join(b, "\n")
}

// emulate plays a byte stream on an unbounded screen and returns its lines,
// right-trimmed, with the trailing empty ones dropped. It knows what the UI
// writes: printable runes, \n (as a terminal with onlcr, which moves to
// column 0), \r, and the CSI sequences A (cursor up), K (2: clear the line),
// J (0: clear to the end of the screen) and m (colours, which it drops). Any
// other escape fails the test, so that the UI cannot start relying on one
// without this emulator learning it.
func emulate(t *testing.T, stream string) []string {
	t.Helper()
	var screen [][]rune
	row, col := 0, 0
	line := func() []rune {
		for len(screen) <= row {
			screen = append(screen, nil)
		}
		return screen[row]
	}
	rs := []rune(stream)
	for i := 0; i < len(rs); i++ {
		switch c := rs[i]; c {
		case '\n':
			row, col = row+1, 0
		case '\r':
			col = 0
		case '\x1b':
			if i+1 >= len(rs) || rs[i+1] != '[' {
				t.Fatalf("a lone escape at %d in %q", i, stream)
			}
			j := i + 2
			for j < len(rs) && (rs[j] >= '0' && rs[j] <= '9' || rs[j] == ';') {
				j++
			}
			if j >= len(rs) {
				t.Fatalf("an unterminated escape at %d in %q", i, stream)
			}
			arg := string(rs[i+2 : j])
			switch rs[j] {
			case 'A':
				n := 1
				if arg != "" {
					n, _ = strconv.Atoi(arg)
				}
				row = max(0, row-n)
			case 'K':
				if arg != "2" {
					t.Fatalf("CSI %sK: only 2K is expected", arg)
				}
				line()
				screen[row] = nil
			case 'J':
				if arg != "" && arg != "0" {
					t.Fatalf("CSI %sJ: only J is expected", arg)
				}
				l := line()
				if col < len(l) {
					screen[row] = l[:col]
				}
				screen = screen[:row+1]
			case 'm':
			default:
				t.Fatalf("an escape the emulator does not know: %q", string(rs[i:j+1]))
			}
			i = j
		default:
			l := line()
			for len(l) < col {
				l = append(l, ' ')
			}
			if col < len(l) {
				l[col] = c
			} else {
				l = append(l, c)
			}
			screen[row] = l
			col++
		}
	}
	out := make([]string, len(screen))
	for i, l := range screen {
		out[i] = strings.TrimRight(string(l), " ")
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// The emulator itself, on the controls it claims to know.
func TestEmulate(t *testing.T) {
	got := emulate(t, "one\ntwo\nthree\n\x1b[2A\r\x1b[2KTWO\n\x1b[1mbold\x1b[0m\x1b[J\nlast")
	want := []string{"one", "TWO", "bold", "last"}
	if !equalLines(got, want) {
		t.Errorf("emulate = %q, want %q", got, want)
	}
}
```

Create `demo/runner/testdata/summary.golden.json`:

```json
{
  "version": 1,
  "mode": "full",
  "kissmirror_version": "v0.3.0",
  "started_at": "2026-09-25T14:03:11Z",
  "complete": true,
  "acts": [
    {
      "name": "cold",
      "seconds": 104.1,
      "rows": [
        {
          "workload": "oci",
          "format": "oci",
          "ok": true,
          "retried": false,
          "seconds": 102.4,
          "upstream_bytes": 612000000,
          "requests": 64,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 4,
            "miss": 60,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        },
        {
          "workload": "pypi",
          "format": "pypi",
          "ok": true,
          "retried": true,
          "seconds": 58.2,
          "upstream_bytes": 187000000,
          "requests": 212,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 0,
            "miss": 212,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        },
        {
          "workload": "raw",
          "format": "raw",
          "ok": true,
          "retried": false,
          "seconds": 21,
          "upstream_bytes": 71000000,
          "requests": 1,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 0,
            "miss": 1,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        }
      ],
      "dockerhub_pulls": 6,
      "dedup_saved_bytes": 48000000
    },
    {
      "name": "warm",
      "seconds": 9.4,
      "rows": [
        {
          "workload": "oci",
          "format": "oci",
          "ok": true,
          "retried": false,
          "seconds": 9.1,
          "upstream_bytes": 0,
          "requests": 64,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 64,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        },
        {
          "workload": "pypi",
          "format": "pypi",
          "ok": true,
          "retried": false,
          "seconds": 6.4,
          "upstream_bytes": 0,
          "requests": 212,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 212,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        },
        {
          "workload": "raw",
          "format": "raw",
          "ok": true,
          "retried": false,
          "seconds": 1.6,
          "upstream_bytes": 0,
          "requests": 1,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 1,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 0
          }
        }
      ],
      "dockerhub_pulls": 0,
      "dedup_saved_bytes": 48000000
    },
    {
      "name": "cut",
      "seconds": 9.6,
      "rows": [
        {
          "workload": "oci",
          "format": "oci",
          "ok": true,
          "retried": false,
          "seconds": 9.3,
          "upstream_bytes": 0,
          "requests": 64,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 58,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 6
          }
        },
        {
          "workload": "pypi",
          "format": "pypi",
          "ok": true,
          "retried": false,
          "seconds": 6.2,
          "upstream_bytes": 0,
          "requests": 212,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 207,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 5
          }
        },
        {
          "workload": "raw",
          "format": "raw",
          "ok": true,
          "retried": false,
          "seconds": 2.4,
          "upstream_bytes": 0,
          "requests": 1,
          "results": {
            "denied": 0,
            "error": 0,
            "hit": 0,
            "miss": 0,
            "notfound": 0,
            "passthrough": 0,
            "stale": 1
          }
        }
      ],
      "dockerhub_pulls": 0,
      "dedup_saved_bytes": 48000000
    }
  ],
  "coming": [
    "npm",
    "apt",
    "rpm",
    "apk",
    "maven"
  ]
}
```

Create `demo/runner/testdata/scoreboard-full.golden`:

```text
            cold     warm      cut   from internet
  oci      1m42s       9s       9s   612 MB → 0 B → 0 B
  pypi      58s*       6s       6s   187 MB → 0 B → 0 B
  raw        21s       2s       2s    71 MB → 0 B → 0 B
  total    1m44s       9s      10s   870 MB → 0 B → 0 B
  hits              100 %    100 %   (act 3: 12 stale answers)
  * passed on its retry, after a failure in act 1
  Docker Hub pulls used: 6 in act 1, 0 after
  Layers shared between registries: 48 MB stored once
  Every build pulls its base image and any other image it copies from through the oci repos:
  those bytes count in the oci row.

  npm · apt · rpm · apk · maven — coming next
```

Create `demo/runner/testdata/scoreboard-partial.golden`:

```text
  Run stopped early: act 2: raw failed

            cold     warm      cut   from internet
  oci      1m42s       9s        —   612 MB →    0 B
  pypi      58s*       6s        —   187 MB →    0 B
  raw        21s     ✗ 2s        —    71 MB → 1.2 kB
  total    1m44s       9s        —   870 MB → 1.2 kB
  hits               99 %
  * passed on its retry, after a failure in act 1
  Docker Hub pulls used: 6 in act 1, 0 after
  Layers shared between registries: 48 MB stored once
  Every build pulls its base image and any other image it copies from through the oci repos:
  those bytes count in the oci row.
```

Create `demo/runner/testdata/ui-plain.golden`:

```text
KissMirror demo — dashboard: http://localhost:8080/
Quick run: the small workloads.
preflight: KissMirror dev answers, 3 formats served, 3 workloads

Act 1  cold cache
  · oci   started
  · pypi  started
  · raw   started
  ✓ raw      2s
  ✓ pypi    58s (retried)
  ✓ oci   1m42s
  done in 1m42s
disconnected KissMirror from the internet

Act 3  internet cut
  · oci   started
  · pypi  started
  · raw   started
  ✗ oci      3s
  oci failed; the end of its log (out/logs/cut-oci.log):
    | #5 ERROR: failed to resolve source metadata
    | error: exit code 1
a note while jobs run goes above them
  ✓ pypi     6s
  ✓ raw      2s
  done in 6s
reconnected KissMirror to the internet

            cold     warm      cut   from internet
  oci      1m42s        —        —   612 MB
  pypi      58s*        —        —   187 MB
  raw        21s        —        —    71 MB
  total    1m44s        —        —   870 MB
  hits
  * passed on its retry, after a failure in act 1
  Docker Hub pulls used: 6 in act 1
  Layers shared between registries: 48 MB stored once
  Every build pulls its base image and any other image it copies from through the oci repos:
  those bytes count in the oci row.

  npm · apt · rpm · apk · maven — coming next
```

Create `demo/runner/testdata/ui-tty.golden`:

```text
KissMirror demo — dashboard: http://localhost:8080/
Quick run: the small workloads.
preflight: KissMirror dev answers, 3 formats served, 3 workloads

Act 1  cold cache
  ✓ oci   1m42s
  ✓ pypi    58s (retried)
  ✓ raw      2s
  done in 1m42s
disconnected KissMirror from the internet

Act 3  internet cut
  oci failed; the end of its log (out/logs/cut-oci.log):
    | #5 ERROR: failed to resolve source metadata
    | error: exit code 1
a note while jobs run goes above them
  ✗ oci      3s
  ✓ pypi     6s
  ✓ raw      2s
  done in 6s
reconnected KissMirror to the internet

            cold     warm      cut   from internet
  oci      1m42s        —        —   612 MB
  pypi      58s*        —        —   187 MB
  raw        21s        —        —    71 MB
  total    1m44s        —        —   870 MB
  hits
  * passed on its retry, after a failure in act 1
  Docker Hub pulls used: 6 in act 1
  Layers shared between registries: 48 MB stored once
  Every build pulls its base image and any other image it copies from through the oci repos:
  those bytes count in the oci row.

  npm · apt · rpm · apk · maven — coming next
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./demo/runner/`
Expected: FAIL: build errors, `undefined: Summary`, `undefined: NewUI`, `undefined: RenderScoreboard`.

- [ ] **Step 3: Write the implementation**

Create `demo/runner/summary.go`:

```go
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Summary is demo/out/summary.json (spec §9): what the run did, act by act,
// written at the end of every run, complete or not. The live acceptance test
// asserts on it, so its field names are a contract (testdata/summary.golden.json
// pins them); Version changes if a field's meaning does.
type Summary struct {
	Version           int       `json:"version"` // 1
	Mode              string    `json:"mode"`    // "full" | "quick"
	KissMirrorVersion string    `json:"kissmirror_version"`
	StartedAt         time.Time `json:"started_at"`
	// Complete is false when the run stopped early (a preflight failure, a
	// signal, a failed act); the acts that ran are recorded all the same.
	Complete bool         `json:"complete"`
	Failure  string       `json:"failure,omitempty"` // why the run stopped early
	Acts     []ActSummary `json:"acts"`
	Coming   []string     `json:"coming"`
}

// ActSummary is one act: a row per workload, and the figures that are not
// per row.
type ActSummary struct {
	Name string `json:"name"` // "cold" | "warm" | "cut"
	// Seconds is the act's wall time: from the first build's start to the
	// last one's end. The builds run side by side, so it is not the sum of
	// the rows' times; and it leaves out the wait for KissMirror's figures
	// after Act 1, which is the demo measuring, not the mirror serving.
	Seconds        float64      `json:"seconds"`
	Rows           []RowSummary `json:"rows"`
	DockerHubPulls int64        `json:"dockerhub_pulls"`
	// DedupSavedBytes is kissmirror_blob_dedup_saved_bytes at the end of the
	// act: a gauge of the store, not a delta.
	DedupSavedBytes int64 `json:"dedup_saved_bytes"`
}

// RowSummary is one workload in one act. Its byte and request figures are
// those of every repo of its format (ruling R2), so the base images every
// build pulls through the docker repo count in the oci row.
type RowSummary struct {
	Workload      string  `json:"workload"`
	Format        string  `json:"format"`
	OK            bool    `json:"ok"`
	Retried       bool    `json:"retried"`
	Seconds       float64 `json:"seconds"`
	UpstreamBytes int64   `json:"upstream_bytes"`
	Requests      int64   `json:"requests"`
	Results       Results `json:"results"`
}

// Write saves the summary as indented JSON at path, creating its directory.
// It writes a temporary file beside it and renames it over the old one, so
// that a reader — the live test, a person with `cat` — sees the previous
// document or the new one, never half of one, even when the runner is killed
// while writing.
func (s Summary) Write(path string) error {
	// A document a program reads should not have to tell null from empty.
	if s.Acts == nil {
		s.Acts = []ActSummary{}
	}
	if s.Coming == nil {
		s.Coming = []string{}
	}
	acts := make([]ActSummary, len(s.Acts))
	for i, a := range s.Acts {
		if a.Rows == nil {
			a.Rows = []RowSummary{}
		}
		rows := make([]RowSummary, len(a.Rows))
		for j, r := range a.Rows {
			full := Results{}
			for _, k := range resultKeys {
				full[k] = r.Results[k]
			}
			for k, v := range r.Results { // a result a later release adds
				full[k] = v
			}
			r.Results = full
			rows[j] = r
		}
		a.Rows = rows
		acts[i] = a
	}
	s.Acts = acts

	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	b = append(b, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	f, err := os.CreateTemp(dir, ".summary-*.json")
	if err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // after the rename it names nothing; before, it is litter
	if _, err := f.Write(b); err != nil {
		f.Close()
		return fmt.Errorf("summary: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	// CreateTemp makes the file 0600; the document is not a secret, and the
	// person who ran the demo in a container may read it as another user.
	if err := os.Chmod(tmp, 0o644); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	return nil
}

// act returns the act of that name, or nil.
func (s Summary) act(name string) *ActSummary {
	for i := range s.Acts {
		if s.Acts[i].Name == name {
			return &s.Acts[i]
		}
	}
	return nil
}

// Honest checks ruling R4 and returns what violates it, one sentence per
// row; empty means the run is honest.
//
// Every act starts BuildKit with an empty state and builds with --no-cache,
// so the warm act must ask KissMirror for at least everything the cold act
// had to fetch: each of those misses comes back as a hit. If the warm act
// asked for less, something between the builds and the mirror remembered
// what it had downloaded — BuildKit's state survived, or a layer came from
// a local store — and the warm figures measure that cache, not KissMirror's.
//
// A row that failed in either act is not judged: a failed build stops asking
// early, and its failure is reported on its own.
func (s Summary) Honest() []string {
	cold, warm := s.act("cold"), s.act("warm")
	if cold == nil || warm == nil {
		return nil
	}
	var out []string
	for _, w := range warm.Rows {
		for _, c := range cold.Rows {
			if c.Workload != w.Workload || !c.OK || !w.OK {
				continue
			}
			if w.Results["hit"] < c.Results["miss"] {
				out = append(out, fmt.Sprintf(
					"%s: act 2 was answered %d times from the store, fewer than the %d objects act 1 fetched; something kept a cache between the builds and KissMirror, so act 2's figures are not KissMirror's",
					w.Workload, w.Results["hit"], c.Results["miss"]))
			}
		}
	}
	return out
}
```

Create `demo/runner/scoreboard.go`:

```go
package main

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// actOrder is the three acts, in the order they run and are shown.
var actOrder = []string{"cold", "warm", "cut"}

// actTitle is an act's name as the audience reads it.
func actTitle(name string) string {
	switch name {
	case "cold":
		return "Act 1  cold cache"
	case "warm":
		return "Act 2  warm cache"
	case "cut":
		return "Act 3  internet cut"
	}
	return name
}

// RenderScoreboard draws the board of spec §8 from a summary, for the end of
// a run and for nothing else: it is a pure function of the summary, so what
// the audience reads is exactly what summary.json holds.
//
//	          cold     warm      cut   from internet
//	oci      1m42s       9s       9s   612 MB → 0 B → 0 B
//	…
//
// A row is a workload; its times are the jobs' wall-clock times, and "total"
// is the act's own wall time (ActSummary.Seconds): the jobs run side by side,
// so the total is how long the audience waited, not the sum of the rows. An
// act that did not run is a column of dashes, a failed job is ✗ before its
// time, and a job that passed on its retry carries a *.
func RenderScoreboard(s Summary) string {
	var b strings.Builder
	if !s.Complete {
		reason := s.Failure
		if reason == "" {
			reason = "the run did not finish"
		}
		fmt.Fprintf(&b, "  Run stopped early: %s\n", reason)
	}

	acts := make([]*ActSummary, len(actOrder))
	ran := false
	for i, name := range actOrder {
		acts[i] = s.act(name)
		ran = ran || acts[i] != nil
	}
	if ran {
		if !s.Complete {
			b.WriteString("\n")
		}
		renderTable(&b, s, acts)
	}

	if len(s.Coming) > 0 {
		fmt.Fprintf(&b, "\n  %s — coming next\n", strings.Join(s.Coming, " · "))
	}
	// Blank cells at the end of a line pad nothing; a terminal recording
	// and a golden file are both better without them.
	lines := strings.Split(b.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// renderTable writes the rows, the totals and the notes under them.
func renderTable(b *strings.Builder, s Summary, acts []*ActSummary) {
	// The workloads, in the order they first appear.
	var names []string
	formats := map[string]string{}
	for _, a := range acts {
		if a == nil {
			continue
		}
		for _, r := range a.Rows {
			if _, seen := formats[r.Workload]; !seen {
				names = append(names, r.Workload)
				formats[r.Workload] = r.Format
			}
		}
	}
	row := func(a *ActSummary, name string) *RowSummary {
		if a == nil {
			return nil
		}
		for i := range a.Rows {
			if a.Rows[i].Workload == name {
				return &a.Rows[i]
			}
		}
		return nil
	}

	nameWidth := len("total")
	for _, n := range names {
		nameWidth = max(nameWidth, utf8.RuneCountInString(n))
	}
	const timeWidth = 8

	// Each act's bytes are right-aligned in their own width, so that the
	// arrows of the "from internet" column line up down the board.
	bytesCell := func(i int, name string) string {
		if name == "total" {
			var sum int64
			for _, r := range acts[i].Rows {
				sum += r.UpstreamBytes
			}
			return HumanBytes(sum)
		}
		if r := row(acts[i], name); r != nil {
			return HumanBytes(r.UpstreamBytes)
		}
		return "—"
	}
	bytesWidth := make([]int, len(acts))
	for i, a := range acts {
		if a == nil {
			continue
		}
		for _, n := range append(append([]string{}, names...), "total") {
			bytesWidth[i] = max(bytesWidth[i], utf8.RuneCountInString(bytesCell(i, n)))
		}
	}
	fromInternet := func(name string) string {
		var cells []string
		for i, a := range acts {
			if a != nil {
				cells = append(cells, padLeft(bytesCell(i, name), bytesWidth[i]))
			}
		}
		return strings.Join(cells, " → ")
	}

	// The header.
	fmt.Fprintf(b, "  %s", strings.Repeat(" ", nameWidth))
	for _, name := range actOrder {
		b.WriteString(padLeft(name, timeWidth+1))
	}
	b.WriteString("   from internet\n")

	// One line per workload.
	retried := false
	for _, n := range names {
		fmt.Fprintf(b, "  %s", padRight(n, nameWidth))
		for _, a := range acts {
			cell := "—"
			if r := row(a, n); r != nil {
				cell = formatSeconds(r.Seconds)
				if !r.OK {
					cell = "✗ " + cell
				}
				if r.Retried {
					cell += "*"
					retried = true
				}
			}
			b.WriteString(padLeft(cell, timeWidth+1))
		}
		fmt.Fprintf(b, "   %s\n", fromInternet(n))
	}

	// The totals.
	fmt.Fprintf(b, "  %s", padRight("total", nameWidth))
	for _, a := range acts {
		cell := "—"
		if a != nil {
			cell = formatSeconds(a.Seconds)
		}
		b.WriteString(padLeft(cell, timeWidth+1))
	}
	fmt.Fprintf(b, "   %s\n", fromInternet("total"))

	// The hit rate of the acts that should have been all hits. Act 1's is
	// left blank: a cold cache has nothing to hit, and a figure there would
	// only invite the question.
	fmt.Fprintf(b, "  %s", padRight("hits", nameWidth))
	b.WriteString(strings.Repeat(" ", timeWidth+1))
	var cutStale int64
	for _, a := range acts[1:] {
		cell := ""
		if a != nil {
			all := Results{}
			for _, r := range a.Rows {
				for k, v := range r.Results {
					all[k] += v
				}
			}
			if a.Name == "cut" {
				cutStale = all["stale"]
			}
			// Floored: 99.6 % is not 100 %, and the board must never round
			// a miss away.
			cell = fmt.Sprintf("%d %%", int(math.Floor(all.HitRate()*100)))
		}
		b.WriteString(padLeft(cell, timeWidth+1))
	}
	if acts[2] != nil {
		// A stale answer is how Act 3 is carried: every tag, page and file
		// was invalidated after the cut, asked for, and served from the
		// store because the upstream could not be reached (ruling R3).
		fmt.Fprintf(b, "   (act 3: %s)", plural(cutStale, "stale answer", "stale answers"))
	}
	b.WriteString("\n")

	// The notes.
	if retried {
		b.WriteString("  * passed on its retry, after a failure in act 1\n")
	}
	if acts[0] != nil {
		var after int64
		for _, a := range acts[1:] {
			if a != nil {
				after += a.DockerHubPulls
			}
		}
		fmt.Fprintf(b, "  Docker Hub pulls used: %d in act 1", acts[0].DockerHubPulls)
		if acts[1] != nil {
			fmt.Fprintf(b, ", %d after", after)
		}
		b.WriteString("\n")
	}
	var dedup int64
	for _, a := range acts {
		if a != nil {
			dedup = max(dedup, a.DedupSavedBytes)
		}
	}
	if dedup > 0 {
		fmt.Fprintf(b, "  Layers shared between registries: %s stored once\n", HumanBytes(dedup))
	}
	// Ruling R2: the builds run side by side, and every one of them pulls its
	// base image — and the pypi build its uv binary, copied from ghcr.io —
	// through the oci repos, so a row is a format, not a build.
	oci, others := false, false
	for _, n := range names {
		if formats[n] == "oci" {
			oci = true
		} else {
			others = true
		}
	}
	if oci && others {
		b.WriteString("  Every build pulls its base image and any other image it copies from through the oci repos:\n" +
			"  those bytes count in the oci row.\n")
	}
	for _, v := range s.Honest() {
		fmt.Fprintf(b, "  ! %s\n", v)
	}
}

// plural writes n and the noun that agrees with it.
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// HumanBytes writes a byte count in decimal units, as the spec's board does:
// "0 B", "999 B", "1.2 kB", "612 MB". Under ten units it keeps one decimal,
// above it none; a count that rounds to 1000 of a unit is written in the
// next one.
func HumanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"kB", "MB", "GB", "TB", "PB"}
	v := float64(n) / 1000
	u := 0
	for v >= 999.5 && u < len(units)-1 {
		v /= 1000
		u++
	}
	if r := math.Round(v*10) / 10; r < 10 {
		return fmt.Sprintf("%.1f %s", r, units[u])
	}
	return fmt.Sprintf("%d %s", int64(math.Round(v)), units[u])
}

// formatSeconds writes a job's time as the board does: "58s", "1m42s",
// "2h03m", rounded to the second.
func formatSeconds(secs float64) string {
	s := int64(math.Round(secs))
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
}

// padLeft and padRight pad to a width in runes: the board holds ✗, → and —,
// which are one column each and several bytes.
func padLeft(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return strings.Repeat(" ", width-n) + s
	}
	return s
}

func padRight(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}
```

Create `demo/runner/ui.go`:

```go
package main

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// UI is what the audience sees while the run goes on (spec §8). The runner
// calls it from several goroutines — a ticker for progress, one goroutine
// per build for its end — so every implementation serialises its calls.
type UI interface {
	Banner(dashboardURL, mode string)
	ActStart(act string, jobs []string) // act: "cold" | "warm" | "cut"
	// JobProgress is called every 500 ms per running job with its elapsed
	// time and the bytes its format has fetched from the internet so far
	// in this act. The plain UI ignores it.
	JobProgress(job string, elapsed time.Duration, upstreamBytes int64)
	JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string)
	ActDone(act string, elapsed time.Duration)
	Note(msg string) // preflight lines, "reconnected to the internet", …
	Final(s Summary) // prints RenderScoreboard
}

// NewUI returns the terminal UI when tty is true — a spinner and a live
// "from internet" counter per job, redrawn in place — and otherwise the
// plain one: one line per event and no escape, for CI logs and the live
// test. Neither needs a TUI library: four ANSI controls do (cursor up,
// clear the line, clear to the end of the screen, colour).
func NewUI(w io.Writer, tty bool) UI {
	if tty {
		return &ttyUI{w: w}
	}
	return &plainUI{w: w}
}

// The pieces both UIs write the same way.

func bannerLines(dashboardURL, mode string) []string {
	lines := []string{"KissMirror demo — dashboard: " + dashboardURL}
	if mode == "quick" {
		lines = append(lines, "Quick run: the small workloads.")
	}
	return lines
}

// doneLine is a finished job: "  ✓ oci    1m42s", with its mark coloured by
// the caller when it can.
func doneLine(mark, job string, width int, retried bool, elapsed time.Duration) string {
	s := fmt.Sprintf("  %s %s  %s", mark, padRight(job, width), padLeft(formatSeconds(elapsed.Seconds()), 5))
	if retried {
		s += " (retried)"
	}
	return s
}

// failureLines are what a failed job leaves on the screen: the end of its
// log, where the reason usually is, and where the rest is.
func failureLines(job string, tail []string, logPath string) []string {
	if len(tail) == 0 {
		return []string{fmt.Sprintf("  %s failed; its log: %s", job, logPath)}
	}
	lines := []string{fmt.Sprintf("  %s failed; the end of its log (%s):", job, logPath)}
	for _, l := range tail {
		lines = append(lines, "    | "+l)
	}
	return lines
}

func jobsWidth(jobs []string) int {
	w := 0
	for _, j := range jobs {
		w = max(w, utf8.RuneCountInString(j))
	}
	return w
}

// plainUI writes one line per event.
type plainUI struct {
	mu    sync.Mutex
	w     io.Writer
	width int
}

func (u *plainUI) println(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(u.w, l)
	}
}

func (u *plainUI) Banner(dashboardURL, mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println(bannerLines(dashboardURL, mode)...)
}

func (u *plainUI) ActStart(act string, jobs []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.width = jobsWidth(jobs)
	u.println("", actTitle(act))
	for _, j := range jobs {
		u.println(fmt.Sprintf("  · %s  started", padRight(j, u.width)))
	}
}

func (u *plainUI) JobProgress(string, time.Duration, int64) {}

func (u *plainUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	mark := "✓"
	if !ok {
		mark = "✗"
	}
	u.println(doneLine(mark, job, u.width, retried, elapsed))
	if !ok {
		u.println(failureLines(job, tail, logPath)...)
	}
}

func (u *plainUI) ActDone(act string, elapsed time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println("  done in " + formatSeconds(elapsed.Seconds()))
}

func (u *plainUI) Note(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println(msg)
}

func (u *plainUI) Final(s Summary) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprint(u.w, "\n"+RenderScoreboard(s))
}

// The terminal's controls.
const (
	csiUp        = "\x1b[%dA" // cursor up n lines
	csiClearLine = "\r\x1b[2K"
	csiClearDown = "\r\x1b[J" // from the cursor to the end of the screen
	sgrBold      = "\x1b[1m"
	sgrGreen     = "\x1b[32m"
	sgrRed       = "\x1b[31m"
	sgrReset     = "\x1b[0m"
)

// spinner is the Braille spinner most terminal tools use; one frame per
// progress call of a job, so that a job that stops reporting stops turning.
var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

// ttyJob is one line of the act's block.
type ttyJob struct {
	name          string
	frame         int
	elapsed       time.Duration
	upstreamBytes int64
	done, ok      bool
	retried       bool
}

// ttyUI keeps the running act's jobs as a block of lines at the bottom of
// the output and redraws the block in place: cursor up over it, then each
// line cleared and written again. Anything else printed while the block is
// on the screen — a failed job's log, a note — goes above it: the block is
// cleared, the text written, the block drawn again under it. So the block
// is always the last thing on the screen, and the cursor always sits at the
// start of the line below it.
type ttyUI struct {
	mu    sync.Mutex
	w     io.Writer
	jobs  []*ttyJob
	width int
	drawn int // lines of the block now on the screen; 0 when none
}

func (u *ttyUI) job(name string) *ttyJob {
	for _, j := range u.jobs {
		if j.name == name {
			return j
		}
	}
	return nil
}

func (u *ttyUI) line(j *ttyJob) string {
	if j.done {
		mark := sgrGreen + "✓" + sgrReset
		if !j.ok {
			mark = sgrRed + "✗" + sgrReset
		}
		return doneLine(mark, j.name, u.width, j.retried, j.elapsed)
	}
	return fmt.Sprintf("  %c %s  %s   %s from internet",
		spinner[j.frame%len(spinner)], padRight(j.name, u.width),
		padLeft(formatSeconds(j.elapsed.Seconds()), 5), HumanBytes(j.upstreamBytes))
}

// redraw writes the block over itself, or for the first time.
func (u *ttyUI) redraw() {
	var b strings.Builder
	if u.drawn > 0 {
		fmt.Fprintf(&b, csiUp, u.drawn)
	}
	for _, j := range u.jobs {
		b.WriteString(csiClearLine + u.line(j) + "\n")
	}
	u.drawn = len(u.jobs)
	fmt.Fprint(u.w, b.String())
}

// above prints lines above the block, which is drawn again under them.
func (u *ttyUI) above(lines ...string) {
	var b strings.Builder
	if u.drawn > 0 {
		fmt.Fprintf(&b, csiUp, u.drawn)
		b.WriteString(csiClearDown)
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	fmt.Fprint(u.w, b.String())
	if u.drawn > 0 {
		u.drawn = 0
		u.redraw()
	}
}

func (u *ttyUI) Banner(dashboardURL, mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	lines := bannerLines(dashboardURL, mode)
	lines[0] = sgrBold + lines[0] + sgrReset
	u.above(lines...)
}

func (u *ttyUI) ActStart(act string, jobs []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// A block left on the screen by an act that never said it was done
	// stays as it was drawn; the new act starts under it.
	u.drawn = 0
	u.jobs = nil
	for _, name := range jobs {
		u.jobs = append(u.jobs, &ttyJob{name: name})
	}
	u.width = jobsWidth(jobs)
	fmt.Fprint(u.w, "\n"+sgrBold+actTitle(act)+sgrReset+"\n")
	u.redraw()
}

func (u *ttyUI) JobProgress(job string, elapsed time.Duration, upstreamBytes int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.job(job)
	if j == nil || j.done || u.drawn == 0 {
		return
	}
	j.frame++
	j.elapsed, j.upstreamBytes = elapsed, upstreamBytes
	u.redraw()
}

func (u *ttyUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.job(job)
	if j == nil || u.drawn == 0 {
		return
	}
	j.done, j.ok, j.retried, j.elapsed = true, ok, retried, elapsed
	if ok {
		u.redraw()
		return
	}
	// above draws the block again, with this job's ✗, under its log.
	u.above(failureLines(job, tail, logPath)...)
}

func (u *ttyUI) ActDone(act string, elapsed time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.drawn > 0 {
		u.redraw()
	}
	// The block is final: what follows is written under it, and it is never
	// redrawn again.
	u.drawn = 0
	u.jobs = nil
	fmt.Fprint(u.w, "  done in "+formatSeconds(elapsed.Seconds())+"\n")
}

func (u *ttyUI) Note(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.above(msg)
}

func (u *ttyUI) Final(s Summary) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.drawn = 0
	u.jobs = nil
	fmt.Fprint(u.w, "\n"+RenderScoreboard(s))
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go vet -tags e2e ./test/... && go vet -tags live ./test/... && go vet -tags crash ./test/... && CGO_ENABLED=1 go test -race -count=1 ./demo/runner/`
Expected: `gofmt` prints nothing, every `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add demo/runner/golden_test.go demo/runner/scoreboard.go demo/runner/scoreboard_test.go demo/runner/summary.go demo/runner/summary_test.go demo/runner/testdata/scoreboard-full.golden demo/runner/testdata/scoreboard-partial.golden demo/runner/testdata/summary.golden.json demo/runner/testdata/ui-plain.golden demo/runner/testdata/ui-tty.golden demo/runner/ui.go demo/runner/ui_test.go
git commit -m "feat(demo): summary.json with the honesty check, the scoreboard, the terminal and plain UIs" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: The runner: workloads, preflight, the three acts, signals

The runner itself and the three workloads it builds. `Mirror` talks to KissMirror (`/_health`, `/_metrics`, `/_status`, the figures pass). `Docker` and `BuildKit` shell out to the `docker` CLI and `buildctl` with argv only (no shell) and fixed names, so the runner never needs a host path. Preflight (exit 2) checks the containers, KissMirror's health (else the tail of its log), disk from `kissmirror_disk_free_bytes`, the upstreams after a pypi page GET and a Docker Hub manifest HEAD (no breaker open, no error newer than the probes), Docker Hub's budget (at least 4) and the workloads. Each act: say and do the BuildKit reset (stop, empty the volume with the `kissmirror-demo-reset` container on no network, start, wait for `buildctl debug workers`), snapshot, build every workload in parallel with `--no-cache` (Act 1 retries a failed job once and names the registry if an upstream answered 429), snapshot, record the act's wall time; after Act 1 wait for the figures pass and read the dedup gauge with a fresh context. Act 3 disconnects KissMirror from `egress` and runs `admin invalidate` on every configured repo through `docker exec`. A deferred reconnect runs on every exit path; SIGINT/SIGTERM cancel the run with an `interrupted` cause and exit 128 + signal. The UI is serialised by `syncUI`.

The workloads: all three build from the same `python:3.13-slim` digest. `oci` copies from ghcr.io, quay.io and gcr.io stages and, in full mode, has crane pull ECR Public's copy of `python:3.13-slim` through the mirror as a second client (dedup cannot be shown with a second `FROM`: BuildKit fetches a digest once whichever registry names it). `pypi` installs numpy, pandas, scipy and pyarrow with pip and then uv (quick: requests with pip). `raw` downloads the Go toolchain for the build platform from the `golang` repo and checks its sha256.

The tests run the whole runner against a fake `docker` and `buildctl` (shell scripts in `testdata/bin/`, executable) and a fake KissMirror whose figures follow the logged builds and whose figures pass can lag; the harness reads the real `demo/workloads`, which is why the workloads come with this task.

**Files:**
- Create: `demo/workloads/oci/workload.yaml`
- Create: `demo/workloads/oci/Dockerfile`
- Create: `demo/workloads/pypi/workload.yaml`
- Create: `demo/workloads/pypi/Dockerfile`
- Create: `demo/workloads/pypi/requirements.txt`
- Create: `demo/workloads/pypi/requirements-quick.txt`
- Create: `demo/workloads/raw/workload.yaml`
- Create: `demo/workloads/raw/Dockerfile`
- Create: `demo/runner/mirror.go`
- Create: `demo/runner/docker.go`
- Create: `demo/runner/preflight.go`
- Create: `demo/runner/acts.go`
- Replace: `demo/runner/main.go`
- Test: `demo/runner/harness_test.go`
- Test: `demo/runner/mirror_test.go`
- Test: `demo/runner/docker_test.go`
- Test: `demo/runner/preflight_test.go`
- Test: `demo/runner/acts_test.go`
- Test: `demo/runner/main_test.go`
- Test: `demo/runner/testdata/bin/docker`
- Test: `demo/runner/testdata/bin/buildctl`
- Test: `demo/runner/testdata/runsh/docker`

**Interfaces:**
- Consumes: Tasks 2 and 3 (`ParseMetrics`, `Status`, `LoadWorkloads`, `Discover`, `Measure`, `DockerHubPulls`, `Summary`, `UI`, `NewUI`, `actTitle`).
- Produces: `type Mirror`, `NewMirror(base string) *Mirror` with `Ref`, `Health`, `WaitHealthy`, `Metrics`, `Status`, `FiguresAt`, `WaitFigures`, `Probe`; `type Stack` (the fixed names); `type Docker` with `ServerVersion`, `Running`, `Image`, `Stop`, `Start`, `EmptyVolume`, `Disconnect`, `Connect`, `Logs`, `Exec`; `type BuildKit` with `Ready`, `WaitReady`, `Build`; the runner's flags `--quick --keep --plain --workloads --out --shown-out --mirror --buildkit --dashboard` (`KISSMIRROR_DEMO_DASHBOARD`); `main.go` replaces Task 2's stub. Task 5's compose file runs this binary as `/usr/local/bin/demo-runner` in the `demo` service.

- [ ] **Step 1: Write the failing tests**

Create `demo/runner/harness_test.go`:

```go
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The harness of the runner's orchestration tests: the fake docker and
// buildctl of testdata/bin first on PATH, logging every call to one file, and
// a fake KissMirror whose /_metrics is computed from that log — each build
// logged so far adds to its repo's counters, as a miss in Act 1, a hit in
// Act 2 and a stale answer in Act 3 — so that the figures the runner records
// can be checked against the builds it ran.
//
// The fake also has an aggregates pass, as KissMirror does: the dedup gauge
// and /_status's figures_at are what the last pass saw. By default a pass
// runs on every request, so the gauge is always current; figuresEvery makes
// the passes as sparse as the product's (every 30 s), which is what the
// runner's wait after Act 1 is for.
//
// The real workload directories (demo/workloads) are the workloads: the tests
// also prove that they load.

// fakeRepoOf is the repo each real workload's builds are counted in.
var fakeRepoOf = map[string]string{"oci": "docker", "pypi": "pypi", "raw": "golang"}

type harness struct {
	t   *testing.T
	dir string
	log string
	ui  bytes.Buffer

	mu          sync.Mutex
	health      int    // /_health's code
	probeCode   int    // the preflight probes' code
	status      Status // /_status
	diskFree    int64
	hubLeft     int64 // -1: no ratelimit series at all
	warmHitsPer int64 // hits a warm build adds (10 unless a test lowers it)

	figuresEvery time.Duration // 0: a pass on every request
	passAt       time.Time     // when the last pass ran: figures_at
	passBuilds   int           // how many builds the last pass had seen
	// metricsDownAt: /_metrics answers 500 once this many builds are logged
	// (0: never).
	metricsDownAt int

	srv *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("testdata", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := &harness{
		t:           t,
		dir:         t.TempDir(),
		health:      http.StatusOK,
		probeCode:   http.StatusOK,
		diskFree:    50_000_000_000,
		hubLeft:     100,
		warmHitsPer: 10,
		passAt:      time.Now().UTC(),
		status: Status{
			Version: "v-test",
			Repos: []StatusRepo{
				{Name: "docker", Format: "oci", Configured: true, Upstreams: []StatusUpstream{{Name: "docker.io"}}},
				{Name: "ghcr", Format: "oci", Configured: true, Upstreams: []StatusUpstream{{Name: "ghcr.io"}}},
				{Name: "golang", Format: "raw", Configured: true, Upstreams: []StatusUpstream{{Name: "dl.google.com"}}},
				{Name: "gone", Format: "raw", Configured: false},
				{Name: "pypi", Format: "pypi", Configured: true, Upstreams: []StatusUpstream{{Name: "pypi.org"}}},
			},
		},
	}
	h.log = filepath.Join(h.dir, "calls.log")
	if err := os.WriteFile(h.log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", h.log)
	for _, v := range []string{"FAKE_FAIL", "FAKE_NOT_RUNNING", "FAKE_BUILD_FAIL", "FAKE_BUILD_FAIL_ONCE",
		"FAKE_BUILD_FAIL_MSG", "FAKE_BUILD_SLEEP", "FAKE_STOP_SLEEP"} {
		t.Setenv(v, "")
	}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *harness) set(f func(h *harness)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *harness) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	builds := len(h.builds())
	// The aggregates pass, run lazily: on the first request once it is due.
	if h.figuresEvery == 0 || time.Since(h.passAt) >= h.figuresEvery {
		h.passAt, h.passBuilds = time.Now().UTC(), builds
	}
	switch r.URL.Path {
	case "/_health":
		w.WriteHeader(h.health)
	case "/_status":
		b, _ := json.Marshal(h.status)
		var doc map[string]any
		_ = json.Unmarshal(b, &doc)
		doc["figures_at"] = h.passAt
		_ = json.NewEncoder(w).Encode(doc)
	case "/_metrics":
		if h.metricsDownAt > 0 && builds >= h.metricsDownAt {
			http.Error(w, "fake: down", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, h.metrics())
	case probePyPI, probeHub:
		w.WriteHeader(h.probeCode)
	default:
		http.NotFound(w, r)
	}
}

// metrics renders the counters the builds logged so far have earned.
func (h *harness) metrics() string {
	type counts struct{ hit, miss, stale, bytes int64 }
	c := map[string]*counts{}
	for _, repo := range fakeRepoOf {
		c[repo] = &counts{}
	}
	act := 0
	for _, line := range h.readLog() {
		if strings.HasPrefix(line, "docker start") {
			act++
			continue
		}
		if !strings.HasPrefix(line, "buildctl") || !strings.Contains(line, " build ") {
			continue
		}
		name := ""
		for _, f := range strings.Fields(line) {
			if strings.HasPrefix(f, "context=") {
				name = filepath.Base(strings.TrimPrefix(f, "context="))
			}
		}
		k := c[fakeRepoOf[name]]
		switch act {
		case 1:
			k.miss += 10
			k.bytes += 1000
		case 2:
			k.hit += h.warmHitsPer
		case 3:
			k.stale += 10
		}
	}
	var b strings.Builder
	repos := make([]string, 0, len(c))
	for repo := range c {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		k := c[repo]
		for _, r := range []struct {
			name string
			n    int64
		}{{"hit", k.hit}, {"miss", k.miss}, {"stale", k.stale}, {"error", 0}} {
			fmt.Fprintf(&b, "kissmirror_client_requests_total{repo=%q,format=\"x\",result=%q} %d\n", repo, r.name, r.n)
		}
		fmt.Fprintf(&b, "kissmirror_upstream_bytes_total{repo=%q,upstream=\"u\"} %d\n", repo, k.bytes)
	}
	fmt.Fprintf(&b, "kissmirror_disk_free_bytes %d\n", h.diskFree)
	if h.hubLeft >= 0 {
		fmt.Fprintf(&b, "kissmirror_upstream_ratelimit_remaining{repo=\"docker\",upstream=\"docker.io\"} %d\n", h.hubLeft)
	}
	// What the store saves once the cold builds have filled it, as the last
	// pass computed it.
	dedup := 0
	if h.passBuilds > 0 {
		dedup = 4096
	}
	fmt.Fprintf(&b, "kissmirror_blob_dedup_saved_bytes %d\n", dedup)
	return b.String()
}

// builds is the logged build calls.
func (h *harness) builds() []string {
	var out []string
	for _, line := range h.readLog() {
		if strings.HasPrefix(line, "buildctl") && strings.Contains(line, " build ") {
			out = append(out, line)
		}
	}
	return out
}

func (h *harness) readLog() []string {
	f, err := os.Open(h.log)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

// runner returns a runner wired to the fakes, writing into the harness's
// directory, with short waits.
func (h *harness) runner(quick bool) *runner {
	h.t.Helper()
	workloads, err := filepath.Abs(filepath.Join("..", "workloads"))
	if err != nil {
		h.t.Fatal(err)
	}
	r := newRunner(options{
		quick:     quick,
		workloads: workloads,
		out:       filepath.Join(h.dir, "out"),
		shownOut:  "demo/out",
		mirror:    h.srv.URL,
		buildkit:  "tcp://fake:1234",
		dashboard: "http://localhost:8080/",
	}, NewUI(&h.ui, false))
	r.healthWait = 300 * time.Millisecond
	r.buildkitWait = time.Second
	r.figuresWait = 3 * time.Second
	return r
}

func (h *harness) summary() Summary {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, "out", "summary.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var s Summary
	if err := json.Unmarshal(b, &s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

// calls returns the logged calls that start with one of the prefixes, in
// order.
func (h *harness) calls(prefixes ...string) []string {
	var out []string
	for _, line := range h.readLog() {
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

// networkCalls is the disconnects and connects, in order.
func (h *harness) networkCalls() []string {
	return h.calls("docker network")
}

// assertReconnected fails unless every disconnect was followed by a connect
// and the last network call is a connect.
func (h *harness) assertReconnected() {
	h.t.Helper()
	n := h.networkCalls()
	want := []string{
		"docker network disconnect kissmirror-demo-egress kissmirror-demo",
		"docker network connect kissmirror-demo-egress kissmirror-demo",
	}
	if strings.Join(n, "\n") != strings.Join(want, "\n") {
		h.t.Errorf("network calls:\n%s\nwant:\n%s", strings.Join(n, "\n"), strings.Join(want, "\n"))
	}
}

func rowOf(t *testing.T, s Summary, act, workload string) RowSummary {
	t.Helper()
	for _, a := range s.Acts {
		if a.Name != act {
			continue
		}
		for _, r := range a.Rows {
			if r.Workload == workload {
				return r
			}
		}
	}
	t.Fatalf("summary has no row %s in act %s", workload, act)
	return RowSummary{}
}
```

Create `demo/runner/mirror_test.go`:

```go
package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMirrorRef(t *testing.T) {
	m := NewMirror("http://kissmirror:8080/")
	if got := m.Ref(); got.URL != "http://kissmirror:8080" || got.Host != "kissmirror:8080" {
		t.Errorf("Ref = %+v", got)
	}
}

// /_status carries far more than the runner reads; the rest is ignored, so a
// new field in the product does not break the demo.
func TestMirrorStatusIgnoresUnknownFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"v":1,"version":"v1.2.3","index_ready":true,"store":{"bytes":5,"disk_free_bytes":42,"blob_saved_bytes":7},
			"repos":[{"name":"pypi","format":"pypi","configured":true,"day":{"hits":3},
			"upstreams":[{"name":"pypi.org","breaker_open":false,"ratelimit_remaining":9}]}],"events":[]}`))
	}))
	defer srv.Close()
	st, err := NewMirror(srv.URL).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "v1.2.3" || st.Store.DiskFreeBytes != 42 || len(st.Repos) != 1 ||
		st.Repos[0].Upstreams[0].RateLimitRemaining == nil || *st.Repos[0].Upstreams[0].RateLimitRemaining != 9 {
		t.Errorf("status = %+v", st)
	}
}

func TestMirrorErrorsNameTheEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	m := NewMirror(srv.URL)
	ctx := context.Background()
	if _, err := m.Metrics(ctx); err == nil || !strings.Contains(err.Error(), "/_metrics answered 503") {
		t.Errorf("Metrics: %v", err)
	}
	if _, err := m.Status(ctx); err == nil || !strings.Contains(err.Error(), "/_status answered 503") {
		t.Errorf("Status: %v", err)
	}
	start := time.Now()
	if err := m.WaitHealthy(ctx, 600*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not healthy") {
		t.Errorf("WaitHealthy: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("WaitHealthy did not stop at its deadline")
	}
}

// WaitHealthy keeps asking until the instance is up.
func TestMirrorWaitHealthy(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	if err := NewMirror(srv.URL).WaitHealthy(context.Background(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("calls = %d", calls)
	}
}

// WaitFigures returns once the aggregates pass is later than the given time,
// and gives up at its deadline.
func TestMirrorWaitFigures(t *testing.T) {
	at := time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, `{"figures_at":%q}`, at.Format(time.RFC3339Nano))
		at = at.Add(time.Second)
	}))
	defer srv.Close()
	m := NewMirror(srv.URL)
	if err := m.WaitFigures(context.Background(), time.Date(2026, 9, 25, 10, 0, 1, 500, time.UTC), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := m.WaitFigures(context.Background(), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 1500*time.Millisecond); err == nil {
		t.Error("WaitFigures did not give up")
	}
}
```

Create `demo/runner/docker_test.go`:

```go
package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The build command: the directory as context and Dockerfile, the arguments
// in a stable order, no cache, plain progress into the log.
func TestBuildCommand(t *testing.T) {
	h := newHarness(t)
	var log bytes.Buffer
	b := BuildKit{Bin: "buildctl", Addr: "tcp://buildkit:1234"}
	err := b.Build(context.Background(), "/demo/workloads/pypi", map[string]string{"Z": "last", "A": "a b"}, &log)
	if err != nil {
		t.Fatal(err)
	}
	want := "buildctl --addr tcp://buildkit:1234 build --frontend dockerfile.v0 " +
		"--local context=/demo/workloads/pypi --local dockerfile=/demo/workloads/pypi " +
		"--no-cache --progress plain --opt build-arg:A=a b --opt build-arg:Z=last"
	if got := h.calls("buildctl"); len(got) != 1 || got[0] != want {
		t.Errorf("calls = %q\nwant %q", got, want)
	}
	if !strings.HasPrefix(log.String(), "$ buildctl --addr") || !strings.Contains(log.String(), "#1 DONE") {
		t.Errorf("log = %q", log.String())
	}
}

// A failed docker command's error carries the command and what it printed.
func TestDockerErrorsCarryOutput(t *testing.T) {
	newHarness(t)
	t.Setenv("FAKE_FAIL", "stop")
	err := Docker{Bin: "docker"}.Stop(context.Background(), "kissmirror-demo-buildkit")
	if err == nil || !strings.Contains(err.Error(), "docker stop --time 10 kissmirror-demo-buildkit") ||
		!strings.Contains(err.Error(), "failed on purpose") {
		t.Errorf("err = %v", err)
	}
}

// EmptyVolume names the volume, not a host path, and checks it is empty. Its
// container has a fixed name, removed first if a killed run left it, and runs
// in the host's user namespace, as the buildkit service does (userns_mode:
// host in compose.yaml): on a daemon that remaps user namespaces, a remapped
// root could not delete what buildkitd's real root wrote into the volume.
func TestEmptyVolumeCommand(t *testing.T) {
	h := newHarness(t)
	if err := (Docker{Bin: "docker"}).EmptyVolume(context.Background(), "reset", "moby/buildkit:x", "vol"); err != nil {
		t.Fatal(err)
	}
	got := h.calls("docker rm", "docker run")
	if len(got) != 2 || got[0] != "docker rm -f reset" ||
		!strings.Contains(got[1], "--rm --name reset --userns host --network none --entrypoint sh --volume vol:/state moby/buildkit:x -c") ||
		!strings.Contains(got[1], `test -z "$(ls -A /state)"`) {
		t.Errorf("calls = %q", got)
	}
}

func TestRunningNamesTheMissing(t *testing.T) {
	newHarness(t)
	t.Setenv("FAKE_NOT_RUNNING", "b a")
	err := Docker{Bin: "docker"}.Running(context.Background(), "a", "b", "c")
	if err == nil || !strings.Contains(err.Error(), "not running: a, b") {
		t.Errorf("err = %v", err)
	}
}

// The fakes are executable: a checkout or a transcription that lost the mode
// bits would make every orchestration test fail with "permission denied",
// which reads like a runner bug.
func TestFakesAreExecutable(t *testing.T) {
	for _, n := range []string{"bin/docker", "bin/buildctl", "runsh/docker"} {
		fi, err := os.Stat(filepath.Join("testdata", n))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&0o111 == 0 {
			t.Errorf("testdata/%s is not executable (mode %v): chmod +x demo/runner/testdata/*/*", n, fi.Mode())
		}
	}
}
```

Create `demo/runner/preflight_test.go`:

```go
package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Every preflight failure exits 2, writes an incomplete summary that says why,
// and neither builds nor touches the network.
func TestPreflightFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   map[string]string
		setup func(h *harness)
		want  string // in summary.json's failure
		ui    string // on the terminal, when not empty
	}{
		{"docker does not answer", map[string]string{"FAKE_FAIL": "version"}, nil, "Docker daemon does not answer", ""},
		{"buildkit is not running", map[string]string{"FAKE_NOT_RUNNING": "kissmirror-demo-buildkit"}, nil,
			"not running: kissmirror-demo-buildkit", ""},
		{"kissmirror is not healthy", nil, func(h *harness) { h.health = http.StatusServiceUnavailable }, "not healthy",
			"fake kissmirror: open /data/index: permission denied"},
		{"kissmirror has no way out", nil, func(h *harness) { h.probeCode = http.StatusBadGateway }, "cannot reach the internet", ""},
		{"an upstream's breaker is open", nil, func(h *harness) {
			h.status.Repos[4].Upstreams[0].BreakerOpen = true
		}, "repo pypi: pypi.org (breaker open)", ""},
		{"an upstream failed after the probe", nil, func(h *harness) {
			at := time.Now().Add(time.Hour)
			h.status.Repos[0].Upstreams[0].LastError = "dial tcp: i/o timeout"
			h.status.Repos[0].Upstreams[0].LastErrorAt = &at
		}, "repo docker: docker.io (dial tcp: i/o timeout)", ""},
		{"the built-in repos are gone", nil, func(h *harness) { h.status.Repos = h.status.Repos[:1] }, `no repo "pypi"`, ""},
		{"the disk is short", nil, func(h *harness) { h.diskFree = 500_000_000 }, "the Docker data root has 500 MB free", ""},
		{"docker hub's budget is spent", nil, func(h *harness) { h.hubLeft = 1 }, "Docker Hub allows this address 1 more pulls", ""},
		{"no workload matches", nil, func(h *harness) {
			for i := range h.status.Repos {
				h.status.Repos[i].Format = "npm"
			}
		}, "no workload", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if tc.setup != nil {
				h.set(tc.setup)
			}
			if code := h.runner(false).execute(context.Background()); code != 2 {
				t.Errorf("exit %d, want 2; output:\n%s", code, h.ui.String())
			}
			s := h.summary()
			if s.Complete || !strings.Contains(s.Failure, tc.want) {
				t.Errorf("complete %v, failure %q, want it to contain %q", s.Complete, s.Failure, tc.want)
			}
			if tc.ui != "" && !strings.Contains(h.ui.String(), tc.ui) {
				t.Errorf("the output lacks %q:\n%s", tc.ui, h.ui.String())
			}
			if strings.HasPrefix(s.Failure, "preflight") {
				t.Errorf("the failure keeps its internal prefix: %q", s.Failure)
			}
			if c := h.calls("docker network", "buildctl --addr tcp://fake:1234 build", "docker stop"); len(c) != 0 {
				t.Errorf("the preflight failed and yet: %v", c)
			}
		})
	}
}

// The quick run needs less disk than the full one, and no ratelimit series at
// all (an account Docker Hub does not limit) is not a failure.
func TestPreflightQuickDiskAndNoRateLimit(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.diskFree, h.hubLeft = 2_000_000_000, -1 })
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Errorf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
}

// M3: an upstream's last error is sticky in /_status. One from before the
// preflight's probes (a blip an hour ago, on a mirror kept with --keep) says
// nothing about the internet now; the probes just went through.
func TestPreflightOldUpstreamErrorIsNotFatal(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		at := time.Now().Add(-time.Hour)
		h.status.Repos[4].Upstreams[0].LastError = "dial tcp: i/o timeout"
		h.status.Repos[4].Upstreams[0].LastErrorAt = &at
	})
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Errorf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
}

// A workload whose format KissMirror does not serve is not run and goes to
// the "coming next" line, as does a served format without a workload.
func TestPreflightDiscovery(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		h.status.Repos[2].Format = "maven" // golang: raw is no longer served
		h.status.Repos = append(h.status.Repos, StatusRepo{Name: "npmjs", Format: "npm", Configured: true})
	})
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	for _, a := range s.Acts {
		if len(a.Rows) != 2 {
			t.Errorf("act %s ran %d rows, want oci and pypi", a.Name, len(a.Rows))
		}
	}
	if got := strings.Join(s.Coming, " "); !strings.Contains(got, "raw") || !strings.Contains(got, "npm") {
		t.Errorf("coming = %v", s.Coming)
	}
}
```

Create `demo/runner/acts_test.go`:

```go
package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A whole run against the fakes: three acts, BuildKit emptied before each,
// the cut and the invalidations before Act 3, the reconnect after it, the
// figures of every row from the metrics deltas.
func TestRunThreeActs(t *testing.T) {
	h := newHarness(t)
	if code := h.runner(false).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	if !s.Complete || s.Failure != "" || s.Mode != "full" || s.KissMirrorVersion != "v-test" {
		t.Errorf("summary header = complete %v, failure %q, mode %q, version %q", s.Complete, s.Failure, s.Mode, s.KissMirrorVersion)
	}
	if len(s.Acts) != 3 || s.Acts[0].Name != "cold" || s.Acts[1].Name != "warm" || s.Acts[2].Name != "cut" {
		t.Fatalf("acts = %+v", s.Acts)
	}
	for _, w := range []string{"oci", "pypi", "raw"} {
		cold, warm, cut := rowOf(t, s, "cold", w), rowOf(t, s, "warm", w), rowOf(t, s, "cut", w)
		if !cold.OK || !warm.OK || !cut.OK || cold.Retried {
			t.Errorf("%s: ok %v %v %v, retried %v", w, cold.OK, warm.OK, cut.OK, cold.Retried)
		}
		if cold.UpstreamBytes != 1000 || cold.Results["miss"] != 10 || cold.Requests != 10 {
			t.Errorf("%s cold = %d bytes, %v", w, cold.UpstreamBytes, cold.Results)
		}
		if warm.UpstreamBytes != 0 || warm.Results["hit"] != 10 {
			t.Errorf("%s warm = %d bytes, %v", w, warm.UpstreamBytes, warm.Results)
		}
		if cut.Results["stale"] != 10 {
			t.Errorf("%s cut = %v", w, cut.Results)
		}
		if cold.Format != w {
			t.Errorf("%s: format %q", w, cold.Format)
		}
	}
	if s.Acts[0].DedupSavedBytes != 4096 {
		t.Errorf("dedup = %d", s.Acts[0].DedupSavedBytes)
	}
	if strings.Join(s.Coming, " ") != "npm apt rpm apk maven" {
		t.Errorf("coming = %v", s.Coming)
	}

	// BuildKit: stopped, emptied, started and waited for, before every act.
	var reset []string
	for _, c := range h.calls("docker stop", "docker run", "docker start", "buildctl --addr tcp://fake:1234 debug") {
		reset = append(reset, strings.Fields(c)[1])
	}
	if got, want := strings.Join(reset, " "), strings.TrimSpace(strings.Repeat("stop run start --addr ", 3)); got != want {
		t.Errorf("BuildKit reset sequence = %v", reset)
	}
	if run := h.calls("docker run"); len(run) != 3 || !strings.Contains(run[0],
		"--name kissmirror-demo-reset --userns host --network none --entrypoint sh --volume kissmirror-demo-buildkit-state:/state moby/buildkit:fake") {
		t.Errorf("volume emptying = %v", run)
	}
	// A reset container a killed run left behind is removed first: its name
	// is fixed, so that ./demo/run.sh down finds it, and a second one of the
	// same name could not start.
	if rm := h.calls("docker rm -f kissmirror-demo-reset"); len(rm) != 3 {
		t.Errorf("leftover reset containers removed %d times, want 3", len(rm))
	}
	if n := strings.Count(h.ui.String(), "BuildKit restarted on an empty state volume"); n != 3 {
		t.Errorf("the reset is announced %d times, want once per act:\n%s", n, h.ui.String())
	}

	// The cut: disconnect, then every configured repo invalidated (not the
	// unconfigured one), then Act 3's builds, then the reconnect.
	h.assertReconnected()
	var order []string
	for _, line := range h.readLog() {
		switch {
		case strings.HasPrefix(line, "docker network disconnect"):
			order = append(order, "disconnect")
		case strings.HasPrefix(line, "docker exec"):
			f := strings.Fields(line)
			order = append(order, "invalidate "+f[len(f)-1])
			if !strings.Contains(line, "docker exec kissmirror-demo /kissmirror admin --config /etc/kissmirror.yaml invalidate") {
				t.Errorf("invalidation call = %q", line)
			}
		case strings.HasPrefix(line, "docker network connect"):
			order = append(order, "connect")
		case strings.HasPrefix(line, "buildctl") && strings.Contains(line, " build ") && len(order) > 0 && order[len(order)-1] != "build":
			order = append(order, "build")
		}
	}
	want := "disconnect,invalidate docker,invalidate ghcr,invalidate golang,invalidate pypi,build,connect"
	if got := strings.Join(order, ","); got != want {
		t.Errorf("act 3 order = %s\nwant %s", got, want)
	}

	// One log per act and job.
	logs, _ := filepath.Glob(filepath.Join(h.dir, "out", "logs", "*.log"))
	if len(logs) != 9 {
		t.Errorf("logs = %v", logs)
	}
	if !strings.Contains(h.ui.String(), "reconnected") {
		t.Errorf("the output does not say KissMirror was reconnected:\n%s", h.ui.String())
	}
}

func TestRunQuickUsesQuickArgs(t *testing.T) {
	h := newHarness(t)
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	if s := h.summary(); s.Mode != "quick" {
		t.Errorf("mode = %q", s.Mode)
	}
	builds := strings.Join(h.calls("buildctl --addr tcp://fake:1234 build"), "\n")
	for _, want := range []string{
		"--opt build-arg:REQUIREMENTS=requirements-quick.txt",
		"--opt build-arg:EXTRAS=extras-quick",
		"--opt build-arg:INDEX=" + h.srv.URL + "/pypi/simple/",
		"--opt build-arg:MIRROR_HOST=" + strings.TrimPrefix(h.srv.URL, "http://"),
		"--no-cache",
	} {
		if !strings.Contains(builds, want) {
			t.Errorf("no build has %q:\n%s", want, builds)
		}
	}
}

// KissMirror is reconnected on every way out of the acts once it has been cut
// off, and never touched when it was not.
func TestReconnectOnEveryExitPath(t *testing.T) {
	for _, tc := range []struct {
		name         string
		env          map[string]string
		wantCode     int
		wantComplete bool
		cut          bool // whether Act 3 got as far as the disconnect
	}{
		{"a job fails in act 3", map[string]string{"FAKE_BUILD_FAIL": "cut:raw"}, 1, true, true},
		{"a job fails in act 2", map[string]string{"FAKE_BUILD_FAIL": "warm:pypi"}, 1, true, true},
		{"the invalidation fails", map[string]string{"FAKE_FAIL": "exec"}, 1, false, true},
		{"the disconnect fails", map[string]string{"FAKE_FAIL": "network-disconnect"}, 1, false, true},
		{"buildkit never restarts", map[string]string{"FAKE_FAIL": "start"}, 1, false, false},
		{"buildkitd never answers", map[string]string{"FAKE_FAIL": "workers"}, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			code := h.runner(true).execute(context.Background())
			if code != tc.wantCode {
				t.Errorf("exit %d, want %d; output:\n%s", code, tc.wantCode, h.ui.String())
			}
			s := h.summary()
			if s.Complete != tc.wantComplete {
				t.Errorf("complete = %v, want %v (failure %q)", s.Complete, tc.wantComplete, s.Failure)
			}
			if !tc.wantComplete && s.Failure == "" {
				t.Error("an incomplete run has no failure")
			}
			if tc.cut {
				h.assertReconnected()
			} else if n := h.networkCalls(); len(n) != 0 {
				t.Errorf("network calls without a cut: %v", n)
			}
			// A disconnect that failed left KissMirror connected; the
			// reconnect finding it so is not an error to shout about.
			if out := h.ui.String(); strings.Contains(out, "could not reconnect") {
				t.Errorf("a spurious reconnect failure:\n%s", out)
			}
		})
	}
}

// A signal in the middle of Act 3: the builds stop, KissMirror is reconnected,
// the summary says the run is incomplete and keeps the three acts, and the
// exit code is the signal's.
func TestSignalDuringCutReconnects(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("buildctl --addr tcp://fake:1234 build")) > 6 && len(h.calls("docker network disconnect")) == 1 {
				cancel(interrupted{sig: syscall.SIGTERM})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	code := h.runner(true).execute(ctx)
	if code != 143 {
		t.Errorf("exit %d, want 143; output:\n%s", code, h.ui.String())
	}
	h.assertReconnected()
	s := h.summary()
	if s.Complete || !strings.Contains(s.Failure, "interrupted") {
		t.Errorf("complete %v, failure %q", s.Complete, s.Failure)
	}
	if len(s.Acts) != 3 {
		t.Fatalf("acts = %d, want the three that started", len(s.Acts))
	}
	for _, r := range s.Acts[2].Rows {
		if r.OK {
			t.Errorf("act 3 row %s ok although it was interrupted", r.Workload)
		}
	}
	// The reconnect is printed before the scoreboard.
	out := h.ui.String()
	if i, j := strings.Index(out, "reconnected"), strings.LastIndex(out, "coming next"); i < 0 || j < 0 || i > j {
		t.Errorf("the reconnect is not reported before the scoreboard:\n%s", out)
	}
}

// A signal while BuildKit is being reset (docker stop killed half-way): the
// failure is the signal, not the killed command's "signal: killed".
func TestSignalDuringResetSaysInterrupted(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_STOP_SLEEP", "2")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("docker stop")) == 2 {
				cancel(interrupted{sig: syscall.SIGINT})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if s := h.summary(); s.Complete || s.Failure != "interrupted (SIGINT)" || len(s.Acts) != 1 {
		t.Errorf("complete %v, failure %q, %d acts; want the interruption and act 1", s.Complete, s.Failure, len(s.Acts))
	}
}

// A signal during the preflight (the live run's Ctrl-C right after the runner
// started): the failure is the signal, not the check the signal killed ("the
// Docker daemon does not answer … signal: killed"), and the exit code is
// 130, not the preflight's 2.
func TestSignalDuringPreflightSaysInterrupted(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(interrupted{sig: syscall.SIGINT})
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if s := h.summary(); s.Complete || s.Failure != "interrupted (SIGINT)" || len(s.Acts) != 0 {
		t.Errorf("complete %v, failure %q, %d acts; want the interruption and no act", s.Complete, s.Failure, len(s.Acts))
	}
}

// C1 and D5. KissMirror refreshes the dedup gauge in its aggregates pass, as
// rarely as every 30 seconds; after Act 1 the runner waits for a pass that
// began after the builds, then reads the gauge. Here a pass comes 12 s after
// the last one — longer than the 10 s the closing read may take — and the
// gauge must still be the pass's figure, not the stale one read at the end
// of the builds. The act's time is its builds' wall time: three one-second
// builds side by side take a second, not three, and the wait for the
// figures is not in it.
func TestDedupAfterASlowFiguresPass(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	h.set(func(h *harness) { h.figuresEvery = 12 * time.Second })
	r := h.runner(true)
	r.figuresWait = 20 * time.Second
	if code := r.execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	if s.Acts[0].DedupSavedBytes != 4096 {
		t.Errorf("act 1 dedup = %d, want the figure of the pass after the builds (4096)", s.Acts[0].DedupSavedBytes)
	}
	for _, a := range s.Acts {
		if a.Seconds < 1 || a.Seconds > 2.5 {
			t.Errorf("act %s took %.1fs, want the wall time of three parallel one-second builds", a.Name, a.Seconds)
		}
	}
	out := h.ui.String()
	done, wait := strings.Index(out, "done in"), strings.Index(out, "waiting for KissMirror's figures")
	if done < 0 || wait < 0 || wait < done {
		t.Errorf("the act must be done before the wait for the figures is announced:\n%s", out)
	}
}

// M1: the closing /_metrics read fails. The act's rows are kept — the builds
// ran and passed — with empty figures, and the run stops on the error.
func TestClosingFiguresFailureKeepsTheAct(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.metricsDownAt = 3 })
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if s.Complete || !strings.Contains(s.Failure, "/_metrics answered 500") {
		t.Errorf("complete %v, failure %q", s.Complete, s.Failure)
	}
	if len(s.Acts) != 1 || len(s.Acts[0].Rows) != 3 {
		t.Fatalf("acts = %+v, want act 1 and its three rows", s.Acts)
	}
	for _, r := range s.Acts[0].Rows {
		if !r.OK || r.UpstreamBytes != 0 {
			t.Errorf("row %+v, want ok with no figures", r)
		}
	}
}

// M6: a first attempt refused by an upstream's rate limit says which
// registry, on the terminal and in the log, before the retry.
func TestThrottledRetryNamesTheRegistry(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		h.status.Repos = append(h.status.Repos, StatusRepo{Name: "ecr-public", Format: "oci", Configured: true,
			Upstreams: []StatusUpstream{{Name: "public.ecr.aws"}}})
	})
	t.Setenv("FAKE_BUILD_FAIL_ONCE", "cold:oci")
	t.Setenv("FAKE_BUILD_FAIL_MSG", "Error: GET http://kissmirror:8080/v2/ecr-public/docker/library/python/manifests/sha256:0f: "+
		"unexpected status code 429 Too Many Requests")
	// The exit code is not the point: the fake counts both attempts' requests
	// as misses, which the honesty check then flags.
	h.runner(true).execute(context.Background())
	want := "public.ecr.aws refused KissMirror with 429 Too Many Requests"
	if out := h.ui.String(); !strings.Contains(out, "oci failed in act 1") || !strings.Contains(out, want) {
		t.Errorf("the retry does not name the registry:\n%s", out)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, "out", "logs", "cold-oci.log"))
	if !strings.Contains(string(b), want) {
		t.Errorf("cold-oci.log does not name the registry:\n%s", b)
	}
}

// A SIGINT in Act 1: no cut happened, so nothing is reconnected; 130.
func TestSignalDuringColdAct(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("buildctl --addr tcp://fake:1234 build")) > 0 {
				cancel(interrupted{sig: syscall.SIGINT})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if n := h.networkCalls(); len(n) != 0 {
		t.Errorf("network calls = %v", n)
	}
	if s := h.summary(); s.Complete || len(s.Acts) != 1 {
		t.Errorf("complete %v, %d acts", s.Complete, len(s.Acts))
	}
}

// Act 1 retries a failed job once; Acts 2 and 3 never retry.
func TestRetryOnlyInColdAct(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_FAIL_ONCE", "cold:oci warm:pypi")
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if r := rowOf(t, s, "cold", "oci"); !r.OK || !r.Retried {
		t.Errorf("cold oci: ok %v retried %v, want a successful retry", r.OK, r.Retried)
	}
	if r := rowOf(t, s, "warm", "pypi"); r.OK || r.Retried {
		t.Errorf("warm pypi: ok %v retried %v, want a failure without retry", r.OK, r.Retried)
	}
	b, err := os.ReadFile(filepath.Join(h.dir, "out", "logs", "cold-oci.log"))
	if err != nil || !strings.Contains(string(b), "Act 1 retries once") || strings.Count(string(b), "$ buildctl") != 2 {
		t.Errorf("cold-oci.log does not hold both attempts: %v\n%s", err, b)
	}
	// The failed job's tail and log path are shown.
	if out := h.ui.String(); !strings.Contains(out, "failed once on purpose") || !strings.Contains(out, "demo/out/logs/warm-pypi.log") {
		t.Errorf("the failure is not shown:\n%s", out)
	}
}

// R4: an Act 2 asking the mirror for less than Act 1 fetched means BuildKit
// kept something between the acts, and the run fails.
func TestHonestyViolationFails(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.warmHitsPer = 4 })
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if !s.Complete || len(s.Honest()) != 3 {
		t.Errorf("complete %v, honesty %v", s.Complete, s.Honest())
	}
}

// The previous run's logs go; the directory stays.
func TestPrepareOutEmptiesLogs(t *testing.T) {
	h := newHarness(t)
	r := h.runner(true)
	logs := filepath.Join(r.opts.out, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cold-old.log", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(logs, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.prepareOut(true); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(logs)
	if len(left) != 1 || left[0].Name() != "keep.txt" {
		t.Errorf("left = %v", left)
	}
}

func TestLastLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "l")
	var b strings.Builder
	for i := range 40 {
		b.WriteString(strings.Repeat("x", i) + "\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got := lastLines(p, 30)
	if len(got) != 30 || got[0] != strings.Repeat("x", 10) || got[29] != strings.Repeat("x", 39) {
		t.Errorf("lastLines = %d lines, first %q", len(got), got[0])
	}
	if lastLines(filepath.Join(t.TempDir(), "missing"), 30) != nil {
		t.Error("a missing file has lines")
	}
}
```

Create `demo/runner/main_test.go`:

```go
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	t.Setenv("KISSMIRROR_DEMO_DASHBOARD", "http://localhost:18080/")
	o, err := parseFlags([]string{"--quick", "--keep"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !o.quick || !o.keep || o.plain || o.workloads != "/demo/workloads" || o.out != "/demo/out" ||
		o.mirror != "http://kissmirror:8080" || o.buildkit != "tcp://buildkit:1234" || o.dashboard != "http://localhost:18080/" {
		t.Errorf("options = %+v", o)
	}
	var stderr strings.Builder
	if _, err := parseFlags([]string{"full"}, &stderr); err == nil || !strings.Contains(stderr.String(), `unexpected argument "full"`) {
		t.Errorf("a stray argument: %v, %q", err, stderr.String())
	}
	if code := realMain([]string{"--nope"}, io.Discard, io.Discard); code != 2 {
		t.Errorf("a bad flag exits %d", code)
	}
}

func TestExitCode(t *testing.T) {
	r := &runner{}
	for _, tc := range []struct {
		cause error
		want  int
	}{
		{nil, 7},
		{errors.New("other"), 7},
		{interrupted{sig: syscall.SIGINT}, 130},
		{interrupted{sig: syscall.SIGTERM}, 143},
		{interrupted{sig: os.Interrupt}, 130},
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		if tc.cause != nil {
			cancel(tc.cause)
		}
		if got := r.exitCode(ctx, 7); got != tc.want {
			t.Errorf("cause %v: exit %d, want %d", tc.cause, got, tc.want)
		}
		cancel(nil)
	}
}

func TestWatchSignals(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	sigs := make(chan os.Signal, 1)
	done := make(chan struct{})
	go func() { watchSignals(ctx, sigs, cancel); close(done) }()
	sigs <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchSignals did not return")
	}
	var in interrupted
	if !errors.As(context.Cause(ctx), &in) || in.sig != syscall.SIGTERM {
		t.Errorf("cause = %v", context.Cause(ctx))
	}

	// It also returns when the run ends without a signal.
	ctx2, cancel2 := context.WithCancelCause(context.Background())
	done2 := make(chan struct{})
	go func() { watchSignals(ctx2, make(chan os.Signal), cancel2); close(done2) }()
	cancel2(nil)
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("watchSignals outlived its run")
	}
}
```

Create `demo/runner/testdata/bin/docker` (executable: `chmod +x` it):

```bash
#!/bin/sh
# A fake docker CLI for the runner's tests (harness_test.go puts this directory
# first on PATH). It appends every call to $FAKE_LOG and answers what the
# runner asks. $FAKE_FAIL lists, space-separated, the calls that fail, by
# their first two words joined with a dash: version, network-disconnect,
# network-connect, stop, start, run, exec-kissmirror-demo.
# $FAKE_STOP_SLEEP makes `docker stop` take that many seconds.
#
# It keeps the one piece of state the runner can get wrong: whether
# KissMirror is on the egress network. Connecting a connected container
# fails as the real daemon does ("already exists").
echo "docker $*" >> "$FAKE_LOG"

key="$1-$2"
for f in $FAKE_FAIL; do
	case "$f" in
	"$1" | "$key")
		echo "fake docker: $* failed on purpose" >&2
		exit 1
		;;
	esac
done

cut="$FAKE_LOG.disconnected"
case "$1" in
version) echo "29.0.0-fake" ;;
stop) [ -z "${FAKE_STOP_SLEEP:-}" ] || exec sleep "$FAKE_STOP_SLEEP" ;;
logs) echo "fake kissmirror: open /data/index: permission denied" ;;
network)
	case "$2" in
	disconnect) : > "$cut" ;;
	connect)
		if [ ! -e "$cut" ]; then
			echo "Error response from daemon: endpoint with name $4 already exists in network $3" >&2
			exit 1
		fi
		rm -f "$cut"
		;;
	esac
	;;
inspect)
	case "$*" in
	*State.Running*)
		for n in $FAKE_NOT_RUNNING; do
			[ "$n" = "$4" ] && { echo false; exit 0; }
		done
		echo true
		;;
	*Config.Image*) echo "moby/buildkit:fake" ;;
	esac
	;;
exec) echo "0 objects will be revalidated on their next request; their bytes are kept" ;;
esac
exit 0
```

Create `demo/runner/testdata/bin/buildctl` (executable: `chmod +x` it):

```bash
#!/bin/sh
# A fake buildctl for the runner's tests. It appends every call to $FAKE_LOG.
# The act a build belongs to is the number of `docker start` calls logged so
# far (the runner starts BuildKit once per act): 1 cold, 2 warm, 3 cut.
#   FAKE_BUILD_FAIL       "act:workload ..." builds that always fail
#   FAKE_BUILD_FAIL_ONCE  "act:workload ..." builds whose first attempt fails
#   FAKE_BUILD_FAIL_MSG   what that first attempt prints (default: a plain error)
#   FAKE_BUILD_SLEEP      seconds each build takes
#   FAKE_FAIL             contains "workers": buildkitd never answers
echo "buildctl $*" >> "$FAKE_LOG"

case "$*" in
*"debug workers"*)
	case " $FAKE_FAIL " in *" workers "*) echo "connection refused" >&2; exit 1 ;; esac
	exit 0
	;;
esac

name=""
for a in "$@"; do
	case "$a" in context=*) name=$(basename "${a#context=}") ;; esac
done
act=$(grep -c '^docker start' "$FAKE_LOG")
case "$act" in 1) act=cold ;; 2) act=warm ;; 3) act=cut ;; esac

[ -z "${FAKE_BUILD_SLEEP:-}" ] || sleep "$FAKE_BUILD_SLEEP"
echo "#1 building $name in act $act"
for f in $FAKE_BUILD_FAIL; do
	[ "$f" = "$act:$name" ] && { echo "ERROR: $name failed on purpose" >&2; exit 1; }
done
for f in $FAKE_BUILD_FAIL_ONCE; do
	marker="$FAKE_LOG.$act-$name.failed"
	if [ "$f" = "$act:$name" ] && [ ! -e "$marker" ]; then
		: > "$marker"
		echo "${FAKE_BUILD_FAIL_MSG:-ERROR: $name failed once on purpose}" >&2
		exit 1
	fi
done
echo "#1 DONE"
```

Create `demo/runner/testdata/runsh/docker` (executable: `chmod +x` it):

```text
#!/bin/sh
# A fake docker CLI for run.sh's own test (runsh_test.go puts this directory
# first on PATH). It appends every call to $FAKE_LOG and answers each call
# run.sh makes with success and no output, except two.
#
# `docker compose … run …` is compose and the runner at once, as run.sh sees
# them: the runner's container exists only after $FAKE_CREATE_DELAY seconds
# (what compose takes to create it), then runs for $FAKE_RUNNER_SECONDS and
# exits with $FAKE_RUNNER_EXIT. Like the runner, it answers a SIGINT with 130
# and a SIGTERM with 143, and logs "runner got INT" or "runner got TERM"; a
# signal that arrives before the container exists goes to compose, which
# logs "compose got INT" and exits at once, as compose -T does.
#
# `docker kill --signal SIG kissmirror-demo-runner` fails, as the daemon's
# "No such container" does, until the container exists; then it signals it.
echo "docker $*" >> "$FAKE_LOG"

state="$FAKE_LOG.runner"
case "$*" in
kill\ *)
	[ -e "$state" ] || { echo "Error response from daemon: No such container: $4" >&2; exit 1; }
	kill -s "$3" "$(cat "$state")"
	exit 0
	;;
compose\ *\ run\ *)
	created=""
	trap 'if [ -n "$created" ]; then echo "runner got INT" >> "$FAKE_LOG"; else echo "compose got INT" >> "$FAKE_LOG"; fi; rm -f "$state"; exit 130' INT
	trap 'if [ -n "$created" ]; then echo "runner got TERM" >> "$FAKE_LOG"; else echo "compose got TERM" >> "$FAKE_LOG"; fi; rm -f "$state"; exit 143' TERM
	# Short sleeps: a shell runs its traps between commands only.
	n=0
	while [ "$n" -lt "$((${FAKE_CREATE_DELAY:-0} * 10))" ]; do sleep 0.1; n=$((n + 1)); done
	echo $$ > "$state"
	created=1
	echo "runner started" >> "$FAKE_LOG"
	n=0
	while [ "$n" -lt "$((${FAKE_RUNNER_SECONDS:-0} * 10))" ]; do sleep 0.1; n=$((n + 1)); done
	rm -f "$state"
	exit "${FAKE_RUNNER_EXIT:-0}"
	;;
esac
exit 0
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./demo/runner/`
Expected: FAIL: build errors, `undefined: NewMirror`, `undefined: newRunner`; `TestFakesAreExecutable` fails if the fakes lost their executable bit (`chmod +x demo/runner/testdata/bin/*`).

- [ ] **Step 3: Write the implementation**

Create `demo/workloads/oci/workload.yaml`:

```yaml
# The container-image row: several registries through one mirror, and the
# same image from two of them stored once.
format: oci
title: "python, uv, busybox, crane from four registries"
full:
  args:
    EXTRAS: extras-full
    MIRROR_HOST: "{{.MirrorHost}}"
quick:
  args:
    EXTRAS: extras-quick
    MIRROR_HOST: "{{.MirrorHost}}"
```

Create `demo/workloads/oci/Dockerfile`:

```dockerfile
# The oci workload of the demo (demo spec §6). BuildKit pulls every image
# below through KissMirror (demo/buildkitd.toml sends each registry to it);
# the build succeeding is the assertion, and the last RUN fails it if what
# arrived is unusable.
#
# Every reference is pinned by manifest-list digest (tags as of 2026-09-25 in
# the comments), so that the three acts, and two runs a month apart, pull the
# same bytes. No `# syntax=` line: that would pull the Dockerfile frontend
# from Docker Hub on every act, and the built-in frontend is enough.

# Which extras stage the final image starts from: extras-full adds quay.io,
# gcr.io and ECR Public, extras-quick adds nothing. BuildKit builds only the
# stages the final one reaches, so the quick run never contacts the three
# registries it does not need.
ARG EXTRAS=extras-full

# python:3.13-slim — the same base as the pypi and raw workloads (one pull per
# act for the three of them).
FROM python:3.13-slim@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0 AS hub
# ghcr.io/astral-sh/uv:0.12.19
FROM ghcr.io/astral-sh/uv:0.12.19@sha256:04d046b13e60d6bcec73cbc5e1cad25d680dea90c8573340950a0ac2d1aef424 AS uv
# quay.io/prometheus/busybox:latest
FROM quay.io/prometheus/busybox:latest@sha256:f07fff1d7544464a1041fc2b6be79873a335a3af8f0b747b82fa630287968d4d AS busybox
# gcr.io/go-containerregistry/crane:v0.22.1
FROM gcr.io/go-containerregistry/crane:v0.22.1@sha256:1f968817b95790bed063f71175aa6b8ff879fa17064020415f3e18bb6e6a36e1 AS crane

FROM hub AS extras-full
ARG MIRROR_HOST
ARG TARGETPLATFORM
COPY --from=busybox /bin/busybox /opt/extras/busybox
COPY --from=crane /ko-app/crane /opt/extras/crane
# ECR Public's copy of python:3.13-slim, pulled by a second client, crane.
# It is the same image as the hub stage's, byte for byte (the same index
# digest), which is what makes KissMirror store its layers once
# (kissmirror_blob_dedup_saved_bytes). It cannot be a `FROM public.ecr.aws/…`
# stage: BuildKit fetches a digest once whatever registry names it, so only
# one of the two registries would ever be asked, and nothing would be shared.
# crane is a separate client with its own download, as a second CI job
# pulling the ECR copy would be.
RUN /opt/extras/crane pull --insecure --platform "$TARGETPLATFORM" \
      "$MIRROR_HOST/ecr-public/docker/library/python@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0" \
      /tmp/ecr-python.tar \
 && ls -l /tmp/ecr-python.tar && rm /tmp/ecr-python.tar

FROM hub AS extras-quick

FROM ${EXTRAS}
COPY --from=uv /uv /usr/local/bin/uv
# Fails the build if an image arrived unusable. The extras only exist in the
# full run, hence the test.
RUN python3 --version && uv --version \
 && if [ -e /opt/extras/busybox ]; then /opt/extras/busybox true && /opt/extras/crane version; fi
```

Create `demo/workloads/pypi/workload.yaml`:

```yaml
# The Python row: large wheels, and two clients sharing one cache.
format: pypi
title: "numpy pandas scipy pyarrow (pip + uv)"
full:
  args:
    REQUIREMENTS: requirements.txt
    IMPORTS: "numpy, pandas, scipy, pyarrow"
    WITH_UV: "1"
    INDEX: "{{.Mirror}}/pypi/simple/"
    MIRROR_HOST: "{{.MirrorHost}}"
quick:
  args:
    REQUIREMENTS: requirements-quick.txt
    IMPORTS: requests
    WITH_UV: ""
    INDEX: "{{.Mirror}}/pypi/simple/"
    MIRROR_HOST: "{{.MirrorHost}}"
```

Create `demo/workloads/pypi/Dockerfile`:

```dockerfile
# The pypi workload of the demo (demo spec §6): the requirements installed
# with pip, then, in the full run, again with uv into a second environment.
# Neither client has a cache of its own (--no-cache-dir, UV_NO_CACHE), so the
# second install asks KissMirror for every file the first one fetched: that
# is two clients sharing one cache, and it shows as hits in Act 1 already.
#
# The index comes in as build arguments, never ENV, as the guides publish it
# (PIP_INDEX_URL, UV_DEFAULT_INDEX): an image built this way does not carry
# the mirror's address into production.

# python:3.13-slim, the base of every workload.
FROM python:3.13-slim@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0 AS base
ENV PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_CACHE_DIR=1 PIP_PROGRESS_BAR=off

ARG INDEX
ARG MIRROR_HOST
ARG REQUIREMENTS
ARG IMPORTS
ARG WITH_UV
COPY requirements.txt requirements-quick.txt /tmp/
RUN python3 -m venv /opt/pip \
 && /opt/pip/bin/pip install --index-url "$INDEX" --trusted-host "${MIRROR_HOST%%:*}" \
      -r "/tmp/$REQUIREMENTS" \
 && /opt/pip/bin/python -c "import $IMPORTS"
# uv 0.12.19 from ghcr.io, through the mirror like everything else. It is
# copied in the quick run too, where it costs nothing: the oci workload pulls
# the same digest in the same act, and BuildKit fetches a digest once. Only
# the full run installs with it; the quick one keeps to the smallest thing
# that proves the row.
COPY --from=ghcr.io/astral-sh/uv:0.12.19@sha256:04d046b13e60d6bcec73cbc5e1cad25d680dea90c8573340950a0ac2d1aef424 /uv /usr/local/bin/uv
RUN if [ -n "$WITH_UV" ]; then \
      UV_NO_CACHE=1 UV_DEFAULT_INDEX="$INDEX" UV_INSECURE_HOST="${MIRROR_HOST%%:*}" \
        uv venv /opt/uv \
 &&   UV_NO_CACHE=1 UV_DEFAULT_INDEX="$INDEX" UV_INSECURE_HOST="${MIRROR_HOST%%:*}" \
        uv pip install --python /opt/uv/bin/python -r "/tmp/$REQUIREMENTS" \
 &&   /opt/uv/bin/python -c "import $IMPORTS"; \
    fi
```

Create `demo/workloads/pypi/requirements.txt`:

```text
# Pinned, the whole resolution included, so that the three acts install the
# same files (resolved for Python 3.13 on 2026-09-25). Every one of them has a
# wheel for linux amd64 and arm64: nothing is compiled.
numpy==2.5.3
pandas==3.0.6
scipy==1.18.1
pyarrow==25.0.1
python-dateutil==2.9.0.post0
six==1.17.0
```

Create `demo/workloads/pypi/requirements-quick.txt`:

```text
# The quick run: a handful of small wheels (resolved on 2026-09-25).
requests==2.34.2
certifi==2026.7.22
charset-normalizer==3.5.1
idna==3.20
urllib3==2.8.0
```

Create `demo/workloads/raw/workload.yaml`:

```yaml
# The generic-file row: the Go toolchain from the golang raw repo.
format: raw
title: "Go 1.26.8 toolchain (checked against its sha256)"
full:
  args:
    MIRROR: "{{.Mirror}}"
quick:
  args:
    MIRROR: "{{.Mirror}}"
```

Create `demo/workloads/raw/Dockerfile`:

```dockerfile
# The raw workload of the demo (demo spec §6): the Go toolchain tarball for
# the build platform, fetched from KissMirror's golang repo (demo/kissmirror.yaml,
# upstream https://dl.google.com/go/), checked against the sha256 go.dev
# publishes, unpacked and run. The quick run does the same: it is one file,
# and a smaller one would prove less about large downloads.

# python:3.13-slim, the base of every workload: its python3 downloads the file
# (the image has no curl), and it is pulled once per act for all three rows.
FROM python:3.13-slim@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0

ARG MIRROR
ARG TARGETARCH
# From https://go.dev/dl/?mode=json on 2026-09-25.
ARG GO_VERSION=1.26.8
ARG GO_SHA256_amd64=d0f743b33e8d8945e6b1f432edd15785c70507121d6e2a723b21285eddf8b57b
ARG GO_SHA256_arm64=211ffced9dcb9633a55eac6364816ec0ddd951389a740e88fa8b3337971bdda0

RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) sum="$GO_SHA256_amd64" ;; \
      arm64) sum="$GO_SHA256_arm64" ;; \
      *) echo "no pinned Go toolchain for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    file="go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    python3 -c 'import sys, urllib.request; urllib.request.urlretrieve(sys.argv[1], sys.argv[2])' \
      "$MIRROR/golang/$file" "/tmp/$file"; \
    echo "$sum  /tmp/$file" | sha256sum -c -; \
    tar -C /usr/local -xzf "/tmp/$file"; \
    rm "/tmp/$file"; \
    /usr/local/go/bin/go version
```

Create `demo/runner/mirror.go`:

```go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Mirror is the runner's HTTP client of KissMirror's main listener: the three
// read-only endpoints every instance serves (/_health, /_metrics, /_status),
// and the probe requests of the preflight. The runner reaches it by its name
// on the builders network, as BuildKit does; nothing here needs the admin
// listener, which stays on the container's loopback.
type Mirror struct {
	Base string // "http://kissmirror:8080", no trailing slash
	HTTP *http.Client
}

// NewMirror returns a client with a timeout per request. The figures are read
// every 500 ms while builds run; a slow answer must not stack up requests, and
// ten seconds is far above what a loaded instance takes to render /_metrics.
func NewMirror(base string) *Mirror {
	return &Mirror{
		Base: strings.TrimSuffix(base, "/"),
		HTTP: &http.Client{Timeout: 10 * time.Second},
	}
}

// Ref is the mirror as the workloads' build arguments name it:
// {{.Mirror}} and {{.MirrorHost}}.
func (m *Mirror) Ref() MirrorRef {
	return MirrorRef{URL: m.Base, Host: strings.TrimPrefix(strings.TrimPrefix(m.Base, "http://"), "https://")}
}

// Health answers nil when /_health says 200.
func (m *Mirror) Health(ctx context.Context) error {
	code, _, err := m.do(ctx, http.MethodGet, "/_health")
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("%s/_health answered %d", m.Base, code)
	}
	return nil
}

// WaitHealthy polls /_health until it answers 200 or the deadline passes:
// run.sh starts the container just before the runner, and a store that opens
// its index takes a moment.
func (m *Mirror) WaitHealthy(ctx context.Context, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var err error
	for {
		if err = m.Health(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("KissMirror is not healthy after %s: %w", within, err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Metrics fetches and parses /_metrics.
func (m *Mirror) Metrics(ctx context.Context) (Snapshot, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_metrics")
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s/_metrics answered %d", m.Base, code)
	}
	return ParseMetrics(body), nil
}

// Status fetches /_status, the dashboard's document. Only the fields the
// runner reads are decoded; the others are ignored, so a new field in the
// product does not break the demo.
func (m *Mirror) Status(ctx context.Context) (Status, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_status")
	if err != nil {
		return Status{}, err
	}
	if code != http.StatusOK {
		return Status{}, fmt.Errorf("%s/_status answered %d (is the dashboard off in demo/kissmirror.yaml?)", m.Base, code)
	}
	var st Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		return Status{}, fmt.Errorf("%s/_status: %w", m.Base, err)
	}
	return st, nil
}

// FiguresAt is /_status's figures_at: when KissMirror's aggregates pass last
// ran. Gauges such as kissmirror_blob_dedup_saved_bytes are refreshed by that
// pass (every 30 seconds, internal/workers), not by the request that changed
// them. Zero before the first pass.
func (m *Mirror) FiguresAt(ctx context.Context) (time.Time, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_status")
	if err != nil {
		return time.Time{}, err
	}
	if code != http.StatusOK {
		return time.Time{}, fmt.Errorf("%s/_status answered %d", m.Base, code)
	}
	var doc struct {
		FiguresAt *time.Time `json:"figures_at"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return time.Time{}, fmt.Errorf("%s/_status: %w", m.Base, err)
	}
	if doc.FiguresAt == nil {
		return time.Time{}, nil
	}
	return *doc.FiguresAt, nil
}

// WaitFigures waits until the aggregates pass has run after since, so that
// the gauges it refreshes describe what happened up to since. It gives up
// after within and says so; the caller records the gauge as it stands.
func (m *Mirror) WaitFigures(ctx context.Context, since time.Time, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		at, err := m.FiguresAt(ctx)
		if err == nil && at.After(since) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("KissMirror's figures were not refreshed within %s", within)
		case <-time.After(time.Second):
		}
	}
}

// Probe sends one request through a repo and returns the status code: the
// preflight's way of making KissMirror talk to an upstream before any act.
func (m *Mirror) Probe(ctx context.Context, method, path string) (int, error) {
	code, _, err := m.do(ctx, method, path)
	return code, err
}

func (m *Mirror) do(ctx context.Context, method, path string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, m.Base+path, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	// /_metrics of an instance with every built-in repo is some tens of
	// kilobytes; 16 MiB bounds a misbehaving answer without ever truncating
	// a real one.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, "", err
	}
	return resp.StatusCode, string(b), nil
}
```

Create `demo/runner/docker.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// The two command-line tools the runner drives: the docker CLI, through the
// mounted socket, and buildctl, over TCP to buildkitd on the builders network.
// Both are run as programs rather than spoken to through an SDK: the runner
// stays standard-library only, and the commands in the logs are the ones a
// person would type to do the same by hand.
//
// Every name here is fixed by demo/compose.yaml (container_name and the
// networks' and volumes' `name:`), which is what lets the runner work on the
// stack with plain docker commands. It never runs `docker compose`: compose
// resolves bind mounts on the client, and inside the runner's container the
// client's paths are not the host's.

// Stack names the objects of demo/compose.yaml the runner acts on.
type Stack struct {
	KissMirror     string // container
	BuildKit       string // container
	BuildKitVolume string // BuildKit's state, emptied before every act
	Egress         string // the network Act 3 disconnects KissMirror from
	KissMirrorCfg  string // the configuration file inside the KissMirror container
	ResetContainer string // the throwaway container that empties BuildKitVolume
}

// DefaultStack is what demo/compose.yaml creates.
var DefaultStack = Stack{
	KissMirror:     "kissmirror-demo",
	BuildKit:       "kissmirror-demo-buildkit",
	BuildKitVolume: "kissmirror-demo-buildkit-state",
	Egress:         "kissmirror-demo-egress",
	KissMirrorCfg:  "/etc/kissmirror.yaml",
	ResetContainer: "kissmirror-demo-reset",
}

// Docker runs the docker CLI.
type Docker struct {
	Bin string // "docker", looked up on PATH
}

// run executes one docker command and returns its trimmed output. A failure
// carries the command and what it printed, which is the whole diagnosis in
// almost every case ("No such container", "permission denied" on the socket).
func (d Docker) run(ctx context.Context, args ...string) (string, error) {
	return command(ctx, d.Bin, args...)
}

func command(ctx context.Context, bin string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		if s == "" {
			return s, fmt.Errorf("%s %s: %w", bin, strings.Join(args, " "), err)
		}
		return s, fmt.Errorf("%s %s: %w: %s", bin, strings.Join(args, " "), err, s)
	}
	return s, nil
}

// ServerVersion answers whether the daemon behind the socket answers.
func (d Docker) ServerVersion(ctx context.Context) (string, error) {
	return d.run(ctx, "version", "--format", "{{.Server.Version}}")
}

// Running returns an error naming every container of names that does not
// exist or is not running.
func (d Docker) Running(ctx context.Context, names ...string) error {
	var missing []string
	for _, n := range names {
		out, err := d.run(ctx, "inspect", "--format", "{{.State.Running}}", n)
		if err != nil || out != "true" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("not running: %s (start the demo with ./demo/run.sh, which starts them)", strings.Join(missing, ", "))
	}
	return nil
}

// Image returns the image reference a container was created from, as the
// compose file wrote it (tag@digest).
func (d Docker) Image(ctx context.Context, container string) (string, error) {
	return d.run(ctx, "inspect", "--format", "{{.Config.Image}}", container)
}

func (d Docker) Stop(ctx context.Context, container string) error {
	_, err := d.run(ctx, "stop", "--time", "10", container)
	return err
}

func (d Docker) Start(ctx context.Context, container string) error {
	_, err := d.run(ctx, "start", container)
	return err
}

// EmptyVolume deletes everything in a named volume, from a throwaway container
// of the given image, and fails unless the volume is empty afterwards. The
// volume is named, so the daemon resolves it: no host path is involved, which
// is what makes this work from inside the runner's container.
//
// The container has a fixed name, in the stack's kissmirror-demo prefix, so
// that `./demo/run.sh down` finds one a killed run left behind (it holds the
// volume, which could not be removed while it exists); and one of that name
// left here is removed first, or the new one could not be created.
//
// It runs in the host's user namespace, as buildkitd does (userns_mode: host
// in compose.yaml): on a daemon that remaps user namespaces, the remapped root
// of an ordinary container could not delete the files buildkitd's real root
// wrote into the volume, and the check below would fail every act.
func (d Docker) EmptyVolume(ctx context.Context, name, image, volume string) error {
	_, _ = d.run(ctx, "rm", "-f", name) // usually "no such container"
	_, err := d.run(ctx, "run", "--rm", "--name", name, "--userns", "host", "--network", "none", "--entrypoint", "sh",
		"--volume", volume+":/state", image,
		"-c", `find /state -mindepth 1 -delete && test -z "$(ls -A /state)"`)
	return err
}

func (d Docker) Disconnect(ctx context.Context, network, container string) error {
	_, err := d.run(ctx, "network", "disconnect", network, container)
	return err
}

func (d Docker) Connect(ctx context.Context, network, container string) error {
	_, err := d.run(ctx, "network", "connect", network, container)
	return err
}

// Logs returns the last lines a container printed, stdout and stderr
// together, as `docker logs` shows them.
func (d Docker) Logs(ctx context.Context, container string, lines int) (string, error) {
	return d.run(ctx, "logs", "--tail", fmt.Sprint(lines), container)
}

// Exec runs a command inside a running container.
func (d Docker) Exec(ctx context.Context, container string, args ...string) (string, error) {
	return d.run(ctx, append([]string{"exec", container}, args...)...)
}

// BuildKit runs buildctl against buildkitd.
type BuildKit struct {
	Bin  string // "buildctl", looked up on PATH
	Addr string // "tcp://buildkit:1234"
}

// Ready answers nil once buildkitd lists its workers.
func (b BuildKit) Ready(ctx context.Context) error {
	_, err := command(ctx, b.Bin, "--addr", b.Addr, "debug", "workers")
	return err
}

// WaitReady polls Ready until it answers or the time is up: a buildkitd
// started on an empty state directory initialises its snapshotter first.
func (b BuildKit) WaitReady(ctx context.Context, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var err error
	for {
		if err = b.Ready(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("buildkitd does not answer after %s: %w", within, err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Build builds one workload: its directory as the context and the Dockerfile,
// the build arguments, no cache, and no output — the build succeeding is the
// assertion, so there is nothing to export. The build's plain progress goes
// to log.
func (b BuildKit) Build(ctx context.Context, dir string, args map[string]string, log io.Writer) error {
	argv := []string{"--addr", b.Addr, "build",
		"--frontend", "dockerfile.v0",
		"--local", "context=" + dir,
		"--local", "dockerfile=" + dir,
		"--no-cache",
		"--progress", "plain",
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		argv = append(argv, "--opt", "build-arg:"+k+"="+args[k])
	}
	fmt.Fprintf(log, "$ %s %s\n", b.Bin, strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, b.Bin, argv...)
	cmd.Stdout, cmd.Stderr = log, log
	// A cancelled context kills buildctl; buildkitd cancels the build when its
	// client goes. WaitDelay bounds the wait for the log pipes.
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}
```

Create `demo/runner/preflight.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The preflight of demo spec §7.2: everything that would make an act fail for
// a reason that is not KissMirror's is checked before Act 1, and a failure
// here exits 2, so that "the demo failed" (1) keeps meaning "a build through
// the mirror failed".

// Disk the run needs on the Docker data root, where both KissMirror's store and
// BuildKit's state live: the full run fills the store with some 400 MB and
// unpacks the wheels and the toolchain in BuildKit, which is emptied before
// each act; the figures leave room for both with a margin.
const (
	diskNeededFull  = 3_000_000_000
	diskNeededQuick = 1_000_000_000
)

// hubPullsNeeded is the Docker Hub pull budget Act 1 must find. Docker Hub
// counts a pull per image fetched: the GETs of one image's manifests (its
// index, then its platform's manifest) are one pull, and a HEAD is none. The
// workloads' one Docker Hub image is python:3.13-slim, which they share and
// BuildKit fetches once per act, so Act 1 costs one pull — the live runs of
// 2026-09-25 measured exactly that — and Acts 2 and 3 none: the manifests are
// in the store. Four leaves room for a retried job whose first attempt died
// before the manifests were stored, and for Docker Hub counting a little
// differently from what it documents, which it has done before.
const hubPullsNeeded = 4

// The probes the preflight sends through KissMirror so that it talks to an
// upstream of each kind before Act 1. Neither touches what a workload uses:
// pip's page is not in any requirements file (and the workloads turn pip's
// version check off), and hello-world is not a base image. The Docker Hub
// probe is a HEAD, which Docker Hub does not count as a pull and which still
// carries the ratelimit headers the budget check reads.
const (
	probePyPI = "/pypi/simple/pip/"
	probeHub  = "/v2/library/hello-world/manifests/latest"
)

// errPreflight marks the errors that exit 2.
var errPreflight = errors.New("preflight")

func preflightError(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errPreflight, fmt.Sprintf(format, a...))
}

// preflight checks the stack and returns KissMirror's status and the
// workloads that will run, with the "coming next" formats.
func (r *runner) preflight(ctx context.Context) (Status, []Workload, []string, error) {
	if v, err := r.docker.ServerVersion(ctx); err != nil {
		return Status{}, nil, nil, preflightError("the Docker daemon does not answer on the mounted socket: %v", err)
	} else {
		r.ui.Note("Docker " + v)
	}
	if err := r.docker.Running(ctx, r.stack.KissMirror, r.stack.BuildKit); err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	if err := r.mirror.WaitHealthy(ctx, r.healthWait); err != nil {
		// What KissMirror printed is the diagnosis: a configuration it
		// refused, a data volume it cannot write (SELinux, user namespaces).
		if logs, lerr := r.docker.Logs(ctx, r.stack.KissMirror, 20); lerr == nil && logs != "" {
			r.ui.Note("docker logs --tail 20 " + r.stack.KissMirror + ":\n  " + strings.ReplaceAll(logs, "\n", "\n  "))
		}
		return Status{}, nil, nil, preflightError("%v", err)
	}

	// Internet: one request through each of the two kinds of upstream, then
	// /_status must show their upstreams answering. A 404 from pypi.org would
	// still prove the path; a 502 or a timeout is the mirror having no way out.
	probed := time.Now()
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, probePyPI},
		{http.MethodHead, probeHub},
	} {
		code, err := r.mirror.Probe(ctx, p.method, p.path)
		if err != nil {
			return Status{}, nil, nil, preflightError("%s %s: %v", p.method, p.path, err)
		}
		if code >= 500 {
			return Status{}, nil, nil, preflightError("KissMirror answered %d to %s %s: it cannot reach the internet "+
				"(docker logs %s says why)", code, p.method, p.path, r.stack.KissMirror)
		}
	}
	st, err := r.mirror.Status(ctx)
	if err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	for _, repo := range []string{"pypi", "docker"} {
		if err := upstreamsUp(st, repo, probed); err != nil {
			return Status{}, nil, nil, preflightError("%v", err)
		}
	}

	snap, err := r.mirror.Metrics(ctx)
	if err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	// Disk: KissMirror's own figure (R5), because its data volume is on the
	// Docker data root — inside the Docker Desktop VM on a Mac — and that, not
	// the machine's disk, is what fills.
	need := uint64(diskNeededFull)
	if r.opts.quick {
		need = diskNeededQuick
	}
	if free := uint64(snap.Sum("kissmirror_disk_free_bytes", nil)); free < need {
		return Status{}, nil, nil, preflightError("the Docker data root has %s free and this run needs %s "+
			"(docker system df shows what takes the room)", HumanBytes(int64(free)), HumanBytes(int64(need)))
	}
	// Docker Hub's budget, when Docker Hub reported one: anonymous pulls are
	// counted per address over a rolling window. KissMirror's status does not
	// carry the window, so the message says what Docker Hub's anonymous
	// window is rather than inventing a reset time.
	if left, ok := hubRemaining(snap); ok && left < hubPullsNeeded {
		return Status{}, nil, nil, preflightError("Docker Hub allows this address %d more pulls and Act 1 needs %d; "+
			"its anonymous budget refills over a rolling window of up to 6 hours, so try again later", left, hubPullsNeeded)
	}

	ws, err := LoadWorkloads(r.opts.workloads)
	if err != nil {
		return Status{}, nil, nil, preflightError("workloads: %v", err)
	}
	run, coming := Discover(st, ws)
	if len(run) == 0 {
		return Status{}, nil, nil, preflightError("no workload in %s matches a format KissMirror serves", r.opts.workloads)
	}
	return st, run, coming, nil
}

// upstreamsUp fails when a repo is missing from the status, or one of its
// upstreams has its breaker open or an error since the probes began. An older
// error is history: /_status keeps an upstream's last error until the next
// one, and a mirror kept from an earlier run (--keep) may show a blip of an
// hour ago that the probes, which just went through, contradict.
func upstreamsUp(st Status, repo string, since time.Time) error {
	for _, rp := range st.Repos {
		if rp.Name != repo {
			continue
		}
		var bad []string
		for _, u := range rp.Upstreams {
			switch {
			case u.BreakerOpen:
				bad = append(bad, u.Name+" (breaker open)")
			case u.LastError != "" && (u.LastErrorAt == nil || !u.LastErrorAt.Before(since)):
				bad = append(bad, u.Name+" ("+u.LastError+")")
			}
		}
		if len(bad) > 0 {
			return fmt.Errorf("KissMirror cannot reach the internet: repo %s: %s", repo, strings.Join(bad, ", "))
		}
		return nil
	}
	return fmt.Errorf("KissMirror has no repo %q: demo/kissmirror.yaml must keep the built-in repos", repo)
}

// hubRemaining is kissmirror_upstream_ratelimit_remaining for Docker Hub, and
// whether Docker Hub reported it at all (a logged-in or unlimited account may
// send no header).
func hubRemaining(s Snapshot) (int64, bool) {
	found := false
	v := s.Sum("kissmirror_upstream_ratelimit_remaining", func(l map[string]string) bool {
		if l["upstream"] == hubUpstream {
			found = true
			return true
		}
		return false
	})
	return int64(v), found
}

// hubUpstream is the name of Docker Hub's preset in
// internal/config/defaults.yaml, which is the `upstream` label of its series.
const hubUpstream = "docker.io"
```

Create `demo/runner/acts.go`:

```go
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The three acts of demo spec §7.3, and the reconnect that ends every run.

// actNames is the order of the acts; the names are summary.json's.
var actNames = []string{"cold", "warm", "cut"}

// jobTimeout bounds one build. A full cold run takes a few minutes on a good
// connection; a build still going after this long is stuck, not slow, and the
// run should say so rather than hang a nightly job until its own timeout.
const jobTimeout = 45 * time.Minute

// progressEvery is how often the live "from internet" counters are refreshed.
const progressEvery = 500 * time.Millisecond

// tailLines is how much of a failed job's log is printed under it.
const tailLines = 30

// acts runs the three acts in order and records each in sum. It returns
// whether every job succeeded, and an error when the run had to stop early
// (a signal, or the stack itself failing: BuildKit not restarting, KissMirror
// not answering).
//
// KissMirror is reconnected to the internet on the way out, whatever the way
// out is — the end of Act 3, a failure, a signal cancelling ctx, a panic — and
// before anything else is printed: a person who stops the demo with Ctrl-C
// must not be left with a mirror that has no way out.
func (r *runner) acts(ctx context.Context, st Status, ws []Workload, sum *Summary) (allOK bool, err error) {
	defer r.reconnect()
	r.status = st
	formats := st.Formats()
	var repos []string
	for _, rp := range st.Repos {
		if rp.Configured {
			repos = append(repos, rp.Name)
		}
	}
	sort.Strings(repos)

	allOK = true
	for _, name := range actNames {
		if ctx.Err() != nil {
			return allOK, context.Cause(ctx)
		}
		a, ok, err := r.act(ctx, name, ws, formats, repos)
		if a != nil {
			sum.Acts = append(sum.Acts, *a)
		}
		allOK = allOK && ok
		if err != nil {
			// A signal kills whatever docker command was running, and its
			// "signal: killed" says nothing a person needs: the signal is
			// the reason the run stopped.
			if ctx.Err() != nil {
				return allOK, context.Cause(ctx)
			}
			return allOK, err
		}
	}
	if ctx.Err() != nil {
		// The signal arrived after the last build: the acts all ran, but
		// the run was still interrupted, and says so.
		return allOK, context.Cause(ctx)
	}
	return allOK, nil
}

// act runs one act. The ActSummary is returned whenever the builds started,
// even when the act was interrupted, so that summary.json keeps what ran.
func (r *runner) act(ctx context.Context, name string, ws []Workload, formats map[string][]string, repos []string) (*ActSummary, bool, error) {
	if name == "cut" {
		if err := r.cut(ctx, repos); err != nil {
			return nil, false, err
		}
	}
	if err := r.resetBuildKit(ctx); err != nil {
		return nil, false, err
	}
	before, err := r.mirror.Metrics(ctx)
	if err != nil {
		return nil, false, err
	}

	jobs := make([]string, len(ws))
	for i, w := range ws {
		jobs[i] = w.Name
	}
	r.ui.ActStart(name, jobs)
	start := time.Now()

	// The live counters: while the builds run, /_metrics is read every
	// progressEvery and each running job is shown the bytes its format's repos
	// fetched since the act began. A failed read skips one refresh; the
	// figures that count are the two snapshots around the act.
	var (
		mu      sync.Mutex
		running = map[string]bool{}
	)
	for _, j := range jobs {
		running[j] = true
	}
	stop := make(chan struct{})
	var progress sync.WaitGroup
	progress.Add(1)
	go func() {
		defer progress.Done()
		t := time.NewTicker(progressEvery)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			now, err := r.mirror.Metrics(ctx)
			if err != nil {
				continue
			}
			mu.Lock()
			for _, w := range ws {
				if running[w.Name] {
					r.ui.JobProgress(w.Name, time.Since(start), Measure(before, now, formats[w.Format]).UpstreamBytes)
				}
			}
			mu.Unlock()
		}
	}()

	rows := make([]RowSummary, len(ws))
	var wg sync.WaitGroup
	for i, w := range ws {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i] = r.job(ctx, name, w)
			mu.Lock()
			running[w.Name] = false
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(stop)
	progress.Wait()

	// The act's time is its builds' (demo spec §8 and D5): the audience waited
	// for them, side by side; what follows is the demo reading figures.
	took := time.Since(start)
	buildsEnd := start.Add(took)
	a := &ActSummary{Name: name, Seconds: took.Seconds(), Rows: rows}
	ok := true
	for _, row := range rows {
		ok = ok && row.OK
	}
	r.ui.ActDone(name, took)

	// The closing snapshot is taken even when a signal cancelled ctx, so
	// that an interrupted act still records what it fetched. When it cannot
	// be read, the act is still recorded — its builds ran, passed or failed,
	// and took the time they took — with no figures, and the run stops: the
	// acts after it would be measured against nothing.
	after, err := r.metricsNow(ctx)
	if err != nil {
		return a, ok, fmt.Errorf("KissMirror's figures after %s: %w", actTitle(name), err)
	}
	a.DockerHubPulls = DockerHubPulls(before, after)
	for i, w := range ws {
		f := Measure(before, after, formats[w.Format])
		a.Rows[i].UpstreamBytes, a.Rows[i].Results, a.Rows[i].Requests = f.UpstreamBytes, f.Results, f.Requests
	}

	// The dedup gauge is not a counter the requests move: KissMirror's
	// aggregates pass recomputes it every 30 seconds. Read right after Act 1's
	// builds it still says what the store held before them (0, on the first
	// run: the live run showed it). So after the act that fills the store,
	// the runner waits for a pass that began after the builds ended, then
	// reads it again, with a context of its own: the wait may take most of
	// the 30 seconds. Acts 2 and 3 store nothing new, and after that wait the
	// gauge is already current for them.
	dedup := after
	if name == "cold" && ctx.Err() == nil {
		r.ui.Note("waiting for KissMirror's figures pass, which refreshes the dedup figure every 30 s…")
		if err := r.mirror.WaitFigures(ctx, buildsEnd, r.figuresWait); err != nil {
			if ctx.Err() == nil {
				r.ui.Note(err.Error() + "; the dedup figure may lag")
			}
		} else if snap, err := r.metricsNow(ctx); err != nil {
			r.ui.Note("could not read KissMirror's figures again: " + err.Error() + "; the dedup figure may lag")
		} else {
			dedup = snap
		}
	}
	a.DedupSavedBytes = int64(dedup.Sum("kissmirror_blob_dedup_saved_bytes", nil))
	return a, ok, nil
}

// metricsNow reads /_metrics once, with ten seconds of its own: a closing
// figure is read even when a signal has cancelled the run's context.
func (r *runner) metricsNow(ctx context.Context) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return r.mirror.Metrics(ctx)
}

// job builds one workload and returns its row, figures not yet filled in.
// Act 1 retries a failed build once, because the internet may be flaky and
// that is not what the demo is about; Acts 2 and 3 never do, because a
// failure there is KissMirror's, and showing it is the point.
func (r *runner) job(ctx context.Context, act string, w Workload) RowSummary {
	row := RowSummary{Workload: w.Name, Format: w.Format, Results: Results{}}
	logName := act + "-" + w.Name + ".log"
	logPath := filepath.Join(r.opts.out, "logs", logName)
	shown := filepath.Join(r.opts.shownOut, "logs", logName)
	start := time.Now()

	err := func() error {
		args, err := w.BuildArgs(r.opts.quick, r.mirror.Ref())
		if err != nil {
			return err
		}
		f, err := os.Create(logPath)
		if err != nil {
			return err
		}
		defer f.Close()
		jctx, cancel := context.WithTimeout(ctx, jobTimeout)
		defer cancel()
		err = r.buildkit.Build(jctx, w.Dir, args, f)
		if err != nil && act == "cold" && ctx.Err() == nil {
			why := r.failureReason(logPath, err)
			fmt.Fprintf(f, "\n--- the build failed (%s); Act 1 retries once\n\n", why)
			r.ui.Note(fmt.Sprintf("%s failed in act 1 and is retried once: %s", w.Name, why))
			row.Retried = true
			err = r.buildkit.Build(jctx, w.Dir, args, f)
		}
		return err
	}()
	// A retried job's time includes its failed first attempt: it is how long
	// the row took in that act, which is what the scoreboard's column says,
	// and the retry mark next to it tells why it is longer.
	elapsed := time.Since(start)
	row.OK = err == nil
	row.Seconds = elapsed.Seconds()

	// An interrupted build's log ends mid-sentence, and the person who
	// pressed Ctrl-C knows why: its tail is not printed, only its path.
	var tail []string
	if !row.OK && ctx.Err() == nil {
		tail = lastLines(logPath, tailLines)
		if len(tail) == 0 {
			tail = []string{err.Error()}
		}
	}
	r.ui.JobDone(w.Name, row.OK, row.Retried, elapsed, tail, shown)
	return row
}

// failureReason says in one line why a build failed, for the retry's note.
// The one cause worth naming is an upstream's rate limit: ECR Public and
// Docker Hub limit anonymous pulls per address, a demo run from a busy
// network meets them, and KissMirror passes the refusal on. The line that
// says 429 carries KissMirror's path, whose first segment is the repo, and
// the repo's upstreams in /_status are the registry to name. Otherwise it is
// the log's last line, which is BuildKit's own summary of the failure.
func (r *runner) failureReason(logPath string, err error) string {
	lines := lastLines(logPath, 200)
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		lower := strings.ToLower(l)
		if !strings.Contains(l, "429") && !strings.Contains(lower, "toomanyrequests") &&
			!strings.Contains(lower, "too many requests") {
			continue
		}
		if reg := r.registryIn(l); reg != "" {
			return reg + " refused KissMirror with 429 Too Many Requests: its anonymous limit for this address is spent for now"
		}
		return "an upstream refused KissMirror with 429 Too Many Requests: " + strings.TrimSpace(l)
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return err.Error()
}

// registryIn names the upstreams of the repo a KissMirror path in line
// belongs to: the repo whose "/name/" comes first in the line (in
// "/v2/ecr-public/docker/library/python", ecr-public, not docker). Empty when
// no configured repo appears.
func (r *runner) registryIn(line string) string {
	best, at := "", -1
	for _, rp := range r.status.Repos {
		if !rp.Configured || len(rp.Upstreams) == 0 {
			continue
		}
		i := strings.Index(line, "/"+rp.Name+"/")
		if i < 0 || (at >= 0 && i >= at) {
			continue
		}
		names := make([]string, len(rp.Upstreams))
		for j, u := range rp.Upstreams {
			names[j] = u.Name
		}
		best, at = strings.Join(names, ", "), i
	}
	return best
}

// cut disconnects KissMirror from the egress network, then marks every object
// of every configured repo for revalidation (brief ruling R3). Without the
// second step, whether Act 3 shows a stale answer at all depends on timing: a
// tag looked up in Act 2 less than 30 seconds ago is still fresh and answers
// hit. Invalidated, every tag, pypi page and raw file is revalidated on its
// next request, the revalidation fails because there is no way out, and the
// cached copy answers stale — which is the behaviour Act 3 exists to show.
//
// The admin listener is on the container's loopback, so the command runs
// inside the container, with the binary's own admin client.
func (r *runner) cut(ctx context.Context, repos []string) error {
	// Marked before the call: a disconnect that failed half-way is still
	// undone on the way out, and reconnect takes a container that is still
	// connected for what it is.
	r.disconnected = true
	if err := r.docker.Disconnect(ctx, r.stack.Egress, r.stack.KissMirror); err != nil {
		return fmt.Errorf("cutting KissMirror off: %w", err)
	}
	r.ui.Note("KissMirror disconnected from " + r.stack.Egress + ": it has no way to the internet")
	for _, repo := range repos {
		if _, err := r.docker.Exec(ctx, r.stack.KissMirror,
			"/kissmirror", "admin", "--config", r.stack.KissMirrorCfg, "invalidate", repo); err != nil {
			return fmt.Errorf("invalidating %s: %w", repo, err)
		}
	}
	r.ui.Note(fmt.Sprintf("every cached tag, page and file of the %d repos is due for revalidation", len(repos)))
	return nil
}

// reconnect undoes cut. It runs on every way out of acts (deferred), with a
// context of its own: the run's may be cancelled by the very signal that
// brought us here.
func (r *runner) reconnect() {
	if !r.disconnected {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := r.docker.Connect(ctx, r.stack.Egress, r.stack.KissMirror)
	switch {
	case err == nil:
		r.disconnected = false
		r.ui.Note("KissMirror reconnected to the internet")
	case strings.Contains(err.Error(), "already exists"):
		// The daemon's answer for a container already on the network: the
		// disconnect failed, so there was nothing to undo.
		r.disconnected = false
		r.ui.Note("KissMirror is still connected to the internet")
	default:
		r.ui.Note(fmt.Sprintf("could not reconnect KissMirror to the internet: %v\n"+
			"  run: docker network connect %s %s", err, r.stack.Egress, r.stack.KissMirror))
	}
}

// resetBuildKit gives the act a BuildKit with nothing in it (demo spec §2:
// nothing in the numbers is borrowed from another cache).
//
// How: stop the compose-created container, empty its state volume from a
// throwaway container, start it again. The alternatives were weighed:
//   - removing the container and the volume and recreating both with
//     `docker run` would duplicate compose.yaml's definition in Go, and the
//     buildkitd.toml bind mount needs a host path the runner does not know
//     (compose resolved it on the host; this process is in a container);
//   - state on a tmpfs, emptied by a restart, holds the unpacked wheels and
//     toolchain in the VM's memory, several gigabytes in a full run;
//   - `buildctl prune --all` leaves the content store's metadata and
//     whatever it does not consider cache, and "prune removed everything" is
//     a claim to prove rather than to assume.
//
// Emptying the volume is complete by construction, and the check after the
// deletion fails the act if anything is left. The proof that no layer
// survived is in the figures (R4, Summary.Honest): an Act 2 that asked the
// mirror for less than Act 1 fetched would mean BuildKit kept something.
func (r *runner) resetBuildKit(ctx context.Context) error {
	if r.buildkitImage == "" {
		img, err := r.docker.Image(ctx, r.stack.BuildKit)
		if err != nil {
			return fmt.Errorf("resetting BuildKit: %w", err)
		}
		r.buildkitImage = img
	}
	if err := r.docker.Stop(ctx, r.stack.BuildKit); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.docker.EmptyVolume(ctx, r.stack.ResetContainer, r.buildkitImage, r.stack.BuildKitVolume); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.docker.Start(ctx, r.stack.BuildKit); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.buildkit.WaitReady(ctx, r.buildkitWait); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	r.ui.Note("BuildKit restarted on an empty state volume")
	return nil
}

// lastLines returns the last n lines of a file; nothing if it cannot be read.
func lastLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}
```

Replace `demo/runner/main.go`:

```go
// Command runner is the KissMirror demo's orchestrator (demo spec §7): it runs
// in a container of demo/compose.yaml, on the builders network, with the
// Docker socket, and drives three acts of real builds through KissMirror —
// cold, warm, and with the mirror cut off from the internet — then prints the
// scoreboard and writes summary.json.
//
// It is started by demo/run.sh (`docker compose run --rm demo [--quick]`),
// never by hand; the defaults of its flags are the paths and names of that
// container.
//
// Exit codes: 0 every job succeeded and the figures are honest; 1 a job failed,
// the stack failed during an act, or the honesty check (Summary.Honest) found
// that BuildKit kept something between acts; 2 the preflight failed; 130 and
// 143 interrupted by SIGINT and SIGTERM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type options struct {
	quick     bool
	keep      bool
	plain     bool
	workloads string // the workload directories, read-only
	out       string // summary.json and logs/, as this process sees them
	shownOut  string // the same directory as the person at the terminal sees it
	mirror    string // KissMirror's main listener on the builders network
	buildkit  string // buildkitd's address on the builders network
	dashboard string // KissMirror's dashboard as the person's browser reaches it
}

// runner holds what the acts share. It is used from one goroutine, except
// for ui (wrapped in syncUI) and the fields the acts' goroutines only read.
type runner struct {
	opts     options
	ui       UI
	docker   Docker
	buildkit BuildKit
	mirror   *Mirror
	stack    Stack

	// How long to wait for KissMirror to answer /_health, and for a restarted
	// buildkitd to list its workers. Fields rather than constants so that the
	// tests do not wait a minute for a failure they provoke.
	healthWait   time.Duration
	buildkitWait time.Duration
	figuresWait  time.Duration // for KissMirror's aggregates pass after Act 1

	buildkitImage string // what BuildKit's container runs, read once
	disconnected  bool   // Act 3 cut KissMirror off and nobody has reconnected it yet
	status        Status // KissMirror's /_status at the preflight: the repos and their upstreams
}

func main() {
	os.Exit(realMain(os.Args[1:], os.Stdout, os.Stderr))
}

func realMain(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go watchSignals(ctx, sigs, cancel)

	r := newRunner(opts, NewUI(stdout, !opts.plain && isTerminal(stdout)))
	return r.execute(ctx)
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	fs.BoolVar(&o.quick, "quick", false, "small workloads (CI, slow connections)")
	fs.BoolVar(&o.keep, "keep", false, "KissMirror stays up after the run (run.sh acts on it; the runner only says so)")
	fs.BoolVar(&o.plain, "plain", false, "one plain line per event even on a terminal")
	fs.StringVar(&o.workloads, "workloads", "/demo/workloads", "the workload directories")
	fs.StringVar(&o.out, "out", "/demo/out", "where summary.json and logs/ are written")
	fs.StringVar(&o.shownOut, "shown-out", "demo/out", "the output directory as printed to the person")
	fs.StringVar(&o.mirror, "mirror", "http://kissmirror:8080", "KissMirror's main listener")
	fs.StringVar(&o.buildkit, "buildkit", "tcp://buildkit:1234", "buildkitd's address")
	fs.StringVar(&o.dashboard, "dashboard", envOr("KISSMIRROR_DEMO_DASHBOARD", "http://localhost:8080/"),
		"KissMirror's dashboard, for the banner")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "runner: unexpected argument %q\n", fs.Arg(0))
		return o, errors.New("usage")
	}
	return o, nil
}

func newRunner(opts options, ui UI) *runner {
	return &runner{
		opts:     opts,
		ui:       &syncUI{ui: ui},
		docker:   Docker{Bin: "docker"},
		buildkit: BuildKit{Bin: "buildctl", Addr: opts.buildkit},
		mirror:   NewMirror(opts.mirror),
		stack:    DefaultStack,

		// run.sh starts KissMirror just before the runner, and a store opens
		// its index first; buildkitd on an empty state volume initialises its
		// snapshotter. Both take seconds; these are far above that.
		healthWait:   60 * time.Second,
		buildkitWait: 90 * time.Second,
		// The aggregates pass runs every 30 seconds; one full period and a
		// margin for a pass that is slow on a large index.
		figuresWait: 45 * time.Second,
	}
}

// execute is the whole run: preflight, the acts, summary.json, the
// scoreboard. It returns the exit code.
func (r *runner) execute(ctx context.Context) int {
	sum := Summary{
		Version:   1,
		Mode:      "full",
		StartedAt: time.Now().UTC().Truncate(time.Second),
		Acts:      []ActSummary{},
		Coming:    []string{},
	}
	if r.opts.quick {
		sum.Mode = "quick"
	}
	r.ui.Banner(r.opts.dashboard, sum.Mode)

	code := r.perform(ctx, &sum)

	if err := r.prepareOut(false); err == nil {
		if err := sum.Write(filepath.Join(r.opts.out, "summary.json")); err != nil {
			r.ui.Note("could not write summary.json: " + err.Error())
		}
	}
	r.ui.Final(sum)
	if r.opts.keep {
		r.ui.Note("KissMirror stays up: " + r.opts.dashboard)
	}
	return code
}

// perform fills sum and returns the exit code; execute does the output.
func (r *runner) perform(ctx context.Context, sum *Summary) int {
	if err := r.prepareOut(true); err != nil {
		sum.Failure = err.Error()
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 2)
	}
	st, ws, coming, err := r.preflight(ctx)
	if err != nil {
		sum.Failure = strings.TrimPrefix(err.Error(), errPreflight.Error()+": ")
		// A signal kills the check that was running, which then reads like
		// a broken stack ("the Docker daemon does not answer … signal:
		// killed"): the signal is the reason, as in acts.
		if ctx.Err() != nil {
			sum.Failure = context.Cause(ctx).Error()
		}
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 2)
	}
	sum.KissMirrorVersion, sum.Coming = st.Version, coming

	allOK, err := r.acts(ctx, st, ws, sum)
	if err != nil {
		sum.Failure = err.Error()
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 1)
	}
	sum.Complete = true
	if !allOK || len(sum.Honest()) > 0 {
		return 1
	}
	return 0
}

// prepareOut makes the output directory and, at the start of a run, empties
// logs/ of the previous run's files, so that a quick run does not leave a
// full run's logs beside its own. run.sh creates both directories as the
// person running it; this process runs as root in its container, and on a
// Linux host the files it writes are root's, but deletable by their owner
// because the directories are theirs.
func (r *runner) prepareOut(clean bool) error {
	logs := filepath.Join(r.opts.out, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	if !clean {
		return nil
	}
	old, _ := filepath.Glob(filepath.Join(logs, "*.log"))
	for _, f := range old {
		if err := os.Remove(f); err != nil {
			return fmt.Errorf("output directory: %w", err)
		}
	}
	return nil
}

// interrupted is the cancellation cause a signal leaves on the run's context.
type interrupted struct{ sig os.Signal }

func (i interrupted) Error() string {
	switch i.sig {
	case syscall.SIGINT:
		return "interrupted (SIGINT)"
	case syscall.SIGTERM:
		return "interrupted (SIGTERM)"
	}
	return "interrupted by " + i.sig.String()
}

// watchSignals cancels the run on the first SIGINT or SIGTERM. The builds
// see the cancelled context and stop; acts reconnects KissMirror on its way
// out; execute still writes summary.json (complete false) and the partial
// scoreboard. A second signal is not waited for: the first one's path out is
// short, and docker stops the container itself if it has to.
func watchSignals(ctx context.Context, sigs <-chan os.Signal, cancel context.CancelCauseFunc) {
	select {
	case s := <-sigs:
		cancel(interrupted{sig: s})
	case <-ctx.Done():
	}
}

// exitCode is 128 + the signal's number when a signal stopped the run (the
// shell's convention: 130 for SIGINT, 143 for SIGTERM), else fallback.
func (r *runner) exitCode(ctx context.Context, fallback int) int {
	var in interrupted
	if errors.As(context.Cause(ctx), &in) {
		if s, ok := in.sig.(syscall.Signal); ok {
			return 128 + int(s)
		}
		return 130
	}
	return fallback
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// isTerminal says whether w is a character device: `docker compose run`
// allocates a TTY when run.sh's own output is one, and not in CI.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// syncUI serialises the calls into the UI: the jobs of an act finish in
// their own goroutines and the live counters tick in another, and a UI that
// redraws lines in place must see one call at a time.
type syncUI struct {
	mu sync.Mutex
	ui UI
}

func (s *syncUI) Banner(d, mode string) { s.mu.Lock(); defer s.mu.Unlock(); s.ui.Banner(d, mode) }
func (s *syncUI) ActStart(act string, jobs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.ActStart(act, jobs)
}
func (s *syncUI) JobProgress(job string, elapsed time.Duration, upstreamBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.JobProgress(job, elapsed, upstreamBytes)
}
func (s *syncUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.JobDone(job, ok, retried, elapsed, tail, logPath)
}
func (s *syncUI) ActDone(act string, elapsed time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.ActDone(act, elapsed)
}
func (s *syncUI) Note(msg string) { s.mu.Lock(); defer s.mu.Unlock(); s.ui.Note(msg) }
func (s *syncUI) Final(sum Summary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.Final(sum)
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go vet -tags e2e ./test/... && go vet -tags live ./test/... && go vet -tags crash ./test/... && CGO_ENABLED=1 go test -race -count=1 ./demo/runner/`
Expected: `gofmt` prints nothing, every `vet` is silent, PASS. The package's tests take about 15 s: `TestDedupAfterASlowFiguresPass` lags the figures pass by 12 s on purpose, because only a lag above the runner's 10 s read deadline proves the dedup gauge is read with a fresh context; do not shorten it. Run them three times under `-race` (`-count=3`).

- [ ] **Step 5: Commit**

```bash
git add demo/runner/acts.go demo/runner/acts_test.go demo/runner/docker.go demo/runner/docker_test.go demo/runner/harness_test.go demo/runner/main.go demo/runner/main_test.go demo/runner/mirror.go demo/runner/mirror_test.go demo/runner/preflight.go demo/runner/preflight_test.go demo/runner/testdata/bin/buildctl demo/runner/testdata/bin/docker demo/runner/testdata/runsh/docker demo/workloads/oci/Dockerfile demo/workloads/oci/workload.yaml demo/workloads/pypi/Dockerfile demo/workloads/pypi/requirements-quick.txt demo/workloads/pypi/requirements.txt demo/workloads/pypi/workload.yaml demo/workloads/raw/Dockerfile demo/workloads/raw/workload.yaml
git commit -m "feat(demo): the runner: preflight, the three acts (BuildKit emptied before each, the cut and the invalidations), reconnect on every exit path, signals; the oci, pypi and raw workloads" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: The stack: compose, configuration, run.sh, README, Makefile, the live acceptance test

Everything that turns the runner into a one-command demo. `compose.yaml` declares the four services, three networks and two volumes with fixed names; `kissmirror.yaml` keeps the built-in repos, adds the raw `golang` repo and logs errors only; `buildkitd.toml` mirrors docker.io, ghcr.io, quay.io, gcr.io and ECR Public to KissMirror in the OCI spec's §15 form, with `networkMode = "host"` and `[dns]` naming Docker's embedded resolver (BuildKit otherwise swaps a loopback resolver for a public one inside `RUN` steps and `kissmirror` does not resolve). The runner's image is the runner plus the `docker` CLI plus `buildctl` from the same BuildKit digest. Both images build from the repository root, so each Dockerfile has its own `<Dockerfile>.dockerignore` (read before a root one): without them `demo/out/`, which changes on every run, sat in KissMirror's build context and recompiled it silently on every run, and a developer's `.git`, `bin/`, `data/` and Terraform directories went into the build. `run.sh` (bash 3.2+) checks the port (exit 2 naming `KISSMIRROR_DEMO_PORT`), brings any previous stack down so Act 1 is cold, starts the services, runs the runner as `kissmirror-demo-runner` in the background with its traps set first, forwarding INT and TERM to the runner's container (retried until the container exists; without a TTY compose runs in a process group of its own), so that an interrupted run still reconnects and prints its partial scoreboard, and brings everything down unless `--keep`; `down` removes containers, volumes and networks named `kissmirror-demo*` and carries on past failures. `TestRunShForwardsSignalsToTheRunner` runs `run.sh` offline against a fake `docker` (`testdata/runsh/docker`, from Task 4) whose `compose run` creates the runner container after a delay: a SIGINT to the group or a SIGTERM to run.sh before the container exists must still reach the runner (130, 143), and the runner's exit code must come back. The live test runs `run.sh --quick` (full with `KISSMIRROR_DEMO_FULL=1`) on a free port without a TTY and asserts spec §10's five items on `summary.json`; on its timeout it sends SIGINT to run.sh's process group and always runs `down`.

**Files:**
- Create: `contrib/docker/Dockerfile.dockerignore`
- Create: `demo/runner/Dockerfile.dockerignore`
- Create: `demo/compose.yaml`
- Create: `demo/kissmirror.yaml`
- Create: `demo/buildkitd.toml`
- Create: `demo/runner/Dockerfile`
- Create: `demo/run.sh`
- Create: `demo/.gitignore`
- Create: `demo/README.md`
- Create: `demo/demo.tape`
- Test: `demo/runner/runsh_test.go`
- Test: `test/live/demo_test.go`
- Modify: `Makefile` (`.PHONY`, targets `demo` and `e2e-demo`)

**Interfaces:**
- Consumes: Task 4's runner binary and flags, the workloads, the fixed names of the Global Constraints, `test/live/live_test.go`'s helpers (same package `live`).
- Produces: `./demo/run.sh [--quick] [--keep] [--plain] | down`, `make demo`, `make e2e-demo`, `TestDemo` (tags `live && unix`).

- [ ] **Step 1: Write the failing tests**

Create `demo/runner/runsh_test.go`:

```go
//go:build unix

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// run.sh's signal handling, offline: the fake docker of testdata/runsh stands
// for the daemon, compose and the runner (its comment says how). run.sh runs
// without a terminal, in a process group of its own, as under CI or a
// supervisor, and what it must do is what the runner's partial scoreboard
// depends on: a SIGINT to its group, or a SIGTERM to run.sh alone, reaches
// the runner, even when it arrives before compose has created the runner's
// container, and run.sh exits with the runner's code.
func TestRunShForwardsSignalsToTheRunner(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	for _, tc := range []struct {
		name string
		// delay is how long compose takes to create the runner's container,
		// in seconds; runner, how long the runner runs if nothing stops it.
		delay, runner string
		exit          string // the runner's exit code, if it is not stopped
		// sig is sent as soon as the fake has logged when, to run.sh's
		// process group (a Ctrl-C, a supervisor) or, with toScript, to run.sh
		// alone (a timeout wrapper, a service manager).
		when     string
		sig      syscall.Signal
		toScript bool
		wantCode int
		wantLog  string // a line the fake must have logged
	}{
		{"SIGINT to the group before the container exists", "2", "8", "0", composeRun, syscall.SIGINT, false, 130, "runner got INT"},
		{"SIGTERM to run.sh before the container exists", "2", "8", "0", composeRun, syscall.SIGTERM, true, 143, "runner got TERM"},
		{"SIGINT to the group while the runner runs", "0", "8", "0", "runner started", syscall.SIGINT, false, 130, "runner got INT"},
		{"the runner's own failure", "0", "0", "1", "", 0, false, 1, "runner started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "docker.log")
			bin, err := filepath.Abs(filepath.Join("testdata", "runsh"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join("..", "run.sh"), "--quick")
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"FAKE_LOG="+log,
				"FAKE_CREATE_DELAY="+tc.delay,
				"FAKE_RUNNER_SECONDS="+tc.runner,
				"FAKE_RUNNER_EXIT="+tc.exit,
				"KISSMIRROR_DEMO_PORT="+freePort(t),
			)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var out strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			t.Cleanup(func() {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				// compose runs in a group of its own: what the fake left
				// behind is found by its state file.
				if b, err := os.ReadFile(log + ".runner"); err == nil {
					if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
						_ = syscall.Kill(p, syscall.SIGKILL)
					}
				}
			})

			if tc.sig != 0 {
				waitForLog(t, log, tc.when, done)
				target := -pid
				if tc.toScript {
					target = pid
				}
				if err := syscall.Kill(target, tc.sig); err != nil {
					t.Fatal(err)
				}
			}

			var werr error
			select {
			case werr = <-done:
			case <-time.After(15 * time.Second):
				t.Fatalf("run.sh has not exited 15 s on (the runner runs %s s if nothing stops it); its output:\n%s", tc.runner, out.String())
			}
			code := 0
			var ee *exec.ExitError
			if errors.As(werr, &ee) {
				code = ee.ExitCode()
			} else if werr != nil {
				t.Fatal(werr)
			}
			logged, _ := os.ReadFile(log)
			if code != tc.wantCode {
				t.Errorf("run.sh exited %d, want %d", code, tc.wantCode)
			}
			if !strings.Contains(string(logged), tc.wantLog+"\n") {
				t.Errorf("the fake did not log %q", tc.wantLog)
			}
			if strings.Contains(string(logged), "compose got") {
				t.Error("the signal reached compose, which removes the runner's container, output and all")
			}
			if t.Failed() {
				t.Logf("run.sh's output:\n%s\nthe fake's log:\n%s", out.String(), logged)
			}
		})
	}
}

// composeRun is in the fake's log from the moment run.sh starts compose run.
const composeRun = " run --rm --name kissmirror-demo-runner "

// waitForLog waits for a line containing s in the fake's log, or run.sh's
// exit, which fails the test.
func waitForLog(t *testing.T, log, s string, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), s) {
			return
		}
		select {
		case err := <-done:
			b, _ := os.ReadFile(log)
			t.Fatalf("run.sh exited (%v) before the fake logged %q; its log:\n%s", err, s, b)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("the fake did not log %q within 10 s", s)
}

// freePort is a loopback port nothing listens on, for run.sh's check that
// the dashboard's port is free.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// `./demo/run.sh down` removes what is named kissmirror-demo*, and only that.
// docker's name filter matches anywhere in a name (it is a regular
// expression, unanchored), so an unanchored one would also remove a volume
// someone named my-kissmirror-demo-backup: every filter must be anchored.
func TestRunShDownFiltersOnThePrefixOnly(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	log := filepath.Join(t.TempDir(), "docker.log")
	bin, err := filepath.Abs(filepath.Join("testdata", "runsh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join("..", "run.sh"), "down")
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_LOG="+log,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run.sh down: %v\n%s", err, out)
	}
	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	filters := 0
	for _, f := range strings.Fields(string(logged)) {
		if !strings.HasPrefix(f, "name=") {
			continue
		}
		filters++
		if f != "name=^kissmirror-demo" {
			t.Errorf("run.sh down filters on %q, want name=^kissmirror-demo", f)
		}
	}
	// ps, volume ls and network ls, then the same three for the check.
	if filters != 6 {
		t.Errorf("run.sh down used %d name filters, want 6; the fake's log:\n%s", filters, logged)
	}
}
```

Create `test/live/demo_test.go`:

```go
//go:build live && unix

package live

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestDemo is the demo's live acceptance (demo spec §10): demo/run.sh --quick
// without a TTY — or the full run with KISSMIRROR_DEMO_FULL=1 — and then the
// assertions on demo/out/summary.json:
//
//  1. the run is complete and every row is ok in all three acts;
//  2. no row fetched a byte from the internet in Act 2 or Act 3;
//  3. in Act 3 no row has an error result, and at least one stale answer
//     exists (the cut happened, and the stale answer carried the lookups);
//  4. in the full run, layers shared between registries were stored once
//     (dedup_saved_bytes above 0 after Act 1);
//  5. (brief ruling R4) for every row, Act 2 answered at least as many hits
//     as Act 1 had misses: BuildKit kept nothing between the acts, or Act 2
//     would have asked the mirror for less.
//
// Times are logged, never asserted. The run needs docker with compose v2 and
// the internet; without them the test skips, unless KISSMIRROR_E2E_REQUIRE=1.
//
//	make e2e-demo
//	go test -tags live -count=1 -v -run Demo ./test/live/
func TestDemo(t *testing.T) {
	requireDocker(t)
	requireNetwork(t)
	if out, err := exec.Command("docker", "compose", "version").CombinedOutput(); err != nil {
		skipOrFail(t, fmt.Sprintf("docker compose v2 is missing: %v: %s", err, strings.TrimSpace(string(out))))
	}
	root := repoRoot(t)
	full := os.Getenv("KISSMIRROR_DEMO_FULL") == "1"
	args := []string{"--quick"}
	if full {
		args = nil
	}

	// A free port for the dashboard, so that the test does not collide with
	// a KissMirror the machine runs on 8080.
	port := freePort(t)
	summaryPath := filepath.Join(root, "demo", "out", "summary.json")
	_ = os.Remove(summaryPath) // a stale summary must not pass for this run's

	runSh := filepath.Join(root, "demo", "run.sh")
	// Registered before the run, so that it runs however the test ends — the
	// timeout, a failed assertion, a panic: run.sh brings the stack down
	// itself, and this covers a run.sh that did not get that far.
	t.Cleanup(func() {
		if out, err := exec.Command(runSh, "down").CombinedOutput(); err != nil {
			t.Logf("demo/run.sh down: %v\n%s", err, out)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), demoTimeout(full))
	defer cancel()
	cmd := exec.CommandContext(ctx, runSh, args...)
	cmd.Env = append(os.Environ(), "KISSMIRROR_DEMO_PORT="+strconv.Itoa(port))
	// The timeout must reach the runner, which is two processes below run.sh
	// (docker compose run, then the container), as the signal it handles:
	// on SIGINT it stops the builds, reconnects KissMirror and writes a
	// partial summary.json. So run.sh leads a process group of its own and
	// the cancellation is a SIGINT to the whole group, as Ctrl-C at a
	// terminal would be. Killing run.sh alone (CommandContext's default)
	// would leave compose holding the output pipe, and the test waiting on
	// it until go test's own timeout, with the stack up and cut off.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	// After the SIGINT, the runner's way out and run.sh's `down` take some
	// seconds; past this, run.sh is killed and the pipe closed regardless,
	// and the rest of its group is killed below.
	cmd.WaitDelay = 60 * time.Second
	// Not a TTY: the runner prints one plain line per event, which is what a
	// test log wants.
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	t.Logf("demo/run.sh %s:\n%s", strings.Join(args, " "), out)

	b, rerr := os.ReadFile(summaryPath)
	if rerr != nil {
		t.Fatalf("run.sh: %v, and no summary.json: %v", err, rerr)
	}
	var s demoSummary
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("summary.json: %v", err)
	}
	if err != nil {
		t.Errorf("run.sh failed: %v (the assertions below say where)", err)
	}
	for _, a := range s.Acts {
		for _, r := range a.Rows {
			t.Logf("%-5s %-5s ok=%v retried=%v %6.1fs from internet %s, results %v",
				a.Name, r.Workload, r.OK, r.Retried, r.Seconds, decimalBytes(r.UpstreamBytes), r.Results)
		}
		t.Logf("%-5s %6.1fs in all, Docker Hub pulls %d, dedup %s",
			a.Name, a.Seconds, a.DockerHubPulls, decimalBytes(a.DedupSavedBytes))
	}

	// 1. Complete, every row ok in every act.
	if !s.Complete {
		t.Fatalf("the run is not complete: %s", s.Failure)
	}
	acts := map[string]demoAct{}
	for _, a := range s.Acts {
		acts[a.Name] = a
	}
	for _, name := range []string{"cold", "warm", "cut"} {
		a, ok := acts[name]
		if !ok || len(a.Rows) == 0 {
			t.Fatalf("act %s is missing or has no rows", name)
		}
		for _, r := range a.Rows {
			if !r.OK {
				t.Errorf("act %s: %s failed (demo/out/logs/%s-%s.log)", name, r.Workload, name, r.Workload)
			}
		}
	}

	// 2. Nothing from the internet after Act 1.
	for _, name := range []string{"warm", "cut"} {
		for _, r := range acts[name].Rows {
			if r.UpstreamBytes != 0 {
				t.Errorf("act %s: %s fetched %d bytes from the internet, want 0", name, r.Workload, r.UpstreamBytes)
			}
		}
	}

	// 3. Act 3: no error, and at least one stale answer.
	var stale int64
	for _, r := range acts["cut"].Rows {
		if r.Results["error"] != 0 {
			t.Errorf("act cut: %s has %d error results", r.Workload, r.Results["error"])
		}
		stale += r.Results["stale"]
	}
	if stale == 0 {
		t.Error("act cut: no stale answer at all; the cut and the invalidation did not happen as the demo claims")
	}

	// 4. Dedup, in the full run (the quick run leaves out the second
	// registry that shares the base image's layers).
	if full && acts["cold"].DedupSavedBytes <= 0 {
		t.Error("full run: dedup_saved_bytes is 0 after act 1; the ECR copy of the base image was not stored once")
	}

	// 5. R4: Act 2 asked for everything Act 1 fetched. A row that failed in
	// either act is not judged (assertion 1 reports it): a failed build
	// stops asking early.
	for _, c := range acts["cold"].Rows {
		for _, w := range acts["warm"].Rows {
			if w.Workload == c.Workload && c.OK && w.OK && w.Results["hit"] < c.Results["miss"] {
				t.Errorf("%s: act 2 had %d hits for %d misses in act 1: BuildKit kept something between the acts",
					c.Workload, w.Results["hit"], c.Results["miss"])
			}
		}
	}
}

// demoSummary is the part of summary.json (demo spec §9) the test reads. The
// runner is a main package, so its types are not importable; the JSON is the
// contract anyway.
type demoSummary struct {
	Complete bool      `json:"complete"`
	Failure  string    `json:"failure"`
	Acts     []demoAct `json:"acts"`
}

type demoAct struct {
	Name            string    `json:"name"`
	Seconds         float64   `json:"seconds"`
	Rows            []demoRow `json:"rows"`
	DockerHubPulls  int64     `json:"dockerhub_pulls"`
	DedupSavedBytes int64     `json:"dedup_saved_bytes"`
}

type demoRow struct {
	Workload      string           `json:"workload"`
	OK            bool             `json:"ok"`
	Retried       bool             `json:"retried"`
	Seconds       float64          `json:"seconds"`
	UpstreamBytes int64            `json:"upstream_bytes"`
	Results       map[string]int64 `json:"results"`
}

// demoTimeout bounds run.sh: the image builds and three acts, the first of
// which downloads everything. Generous, because a slow connection is not what
// this test is about.
func demoTimeout(full bool) time.Duration {
	if full {
		return 60 * time.Minute
	}
	return 30 * time.Minute
}

// decimalBytes writes a byte count in the scoreboard's decimal units, so that
// the test log and the board it sits beside agree: "77 MB", not "73.43 MiB".
func decimalBytes(n int64) string {
	v, units := float64(n), []string{"B", "kB", "MB", "GB", "TB"}
	u := 0
	for v >= 1000 && u < len(units)-1 {
		v /= 1000
		u++
	}
	if u == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.*f %s", int(math.Max(0, 2-math.Floor(math.Log10(v)))), v, units[u])
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 -run TestRunSh ./demo/runner/`
Expected: FAIL, `TestRunShForwardsSignalsToTheRunner` cannot run `../run.sh`, which does not exist yet. (The live test would fail the same way.)

- [ ] **Step 3: Write the implementation**

Create `contrib/docker/Dockerfile.dockerignore`:

```text
# The build context of contrib/docker/Dockerfile, which is the repository root
# (`docker build -f contrib/docker/Dockerfile .`, and demo/compose.yaml). The
# Dockerfile copies the whole context before `go build ./cmd/kissmirror`, so
# anything in it that changes invalidates the compile: without this file every
# demo run recompiled KissMirror, because demo/out changes each run, and the
# daemon was sent .git, local binaries and data, and Terraform's providers.
# BuildKit reads <Dockerfile>.dockerignore in preference to a .dockerignore at
# the root of the context, so this applies to this Dockerfile alone.
#
# The binary needs go.mod, go.sum, cmd/ and internal/ (its templates and
# defaults are embedded from internal/, which stays whole). Nothing is
# embedded from anywhere else, and `go build` of one package reads no other
# package's directory, so what is left out below is safe to leave out; a
# package under cmd/ or internal/ that starts importing from one of these
# directories fails this build at once, which says to change this list.

# Version control, and the agents' and editors' scratch.
.git
.claude
.superpowers
.idea
.vscode
**/.DS_Store

# Local builds and runtime data (.gitignore's).
bin
dist
data
tmp
**/*.sqlite
**/*.sqlite-wal
**/*.sqlite-shm
**/*.test
**/*.out
**/coverage.*

# Not part of the binary: the documentation, the demo (its runner has an
# image of its own, and demo/out changes every run), the tests and the
# benchmark (bench/scaleway/.terraform holds provider binaries).
docs
demo
test
bench
```

Create `demo/runner/Dockerfile.dockerignore`:

```text
# The build context of demo/runner/Dockerfile is the repository root (the
# runner is a package of the main module), and the Dockerfile copies only
# go.mod, go.sum and demo/runner. The rest need not be sent to the daemon at
# all: .git, local binaries and data, demo/out, Terraform's providers.
# BuildKit reads <Dockerfile>.dockerignore in preference to a .dockerignore at
# the root of the context, so this applies to this Dockerfile alone.
*
!go.mod
!go.sum
!demo/runner
```

Create `demo/compose.yaml`:

```yaml
# The demo's topology (demo spec §5): KissMirror in front of BuildKit on a
# network with no route out. demo/run.sh drives it; read this file for the
# shape of the thing, and demo/runner for what compose cannot do (reset
# BuildKit between acts, cut the network, time the jobs, read the metrics).
#
# Every container, network and volume has a fixed name, because the runner
# works on them with plain `docker` commands from inside a container: it never
# runs `docker compose` itself, since compose resolves bind mounts on the
# client, and inside the runner's container the client's paths are not the
# host's. Fixed names also make `./demo/run.sh down` and a leftover check
# (`docker ps -a --filter name=^kissmirror-demo`) exact.
#
# Rootless Docker is not supported (BuildKit here is privileged). On a host
# with SELinux or user-namespace remapping, the `z` of the bind mounts and the
# `userns_mode: host` / `label=disable` below are what let the containers read
# their configuration and the runner use the Docker socket.
name: kissmirror-demo

services:
  kissmirror:
    # The checkout under test, built as it ships.
    build:
      context: ..
      dockerfile: contrib/docker/Dockerfile
      args:
        # run.sh sets it from `git describe`, as the Makefile does.
        VERSION: "${KISSMIRROR_DEMO_VERSION:-dev}"
    image: kissmirror-demo/kissmirror:dev
    container_name: kissmirror-demo
    command: ["serve", "--data", "/data", "--config", "/etc/kissmirror.yaml"]
    volumes:
      - kissmirror-data:/data
      - ./kissmirror.yaml:/etc/kissmirror.yaml:ro,z
    # No ports of its own: the dashboard is published by `front`, below,
    # because a port published here would go through the egress network,
    # which Act 3 disconnects.
    networks:
      # KissMirror is the only container on the builders network with a way
      # out that a builder can use.
      builders: {}
      egress: {}

  front:
    # alpine/socat:1.8.1.3, 2026-09-25.
    image: alpine/socat:1.8.1.3@sha256:24220ef2c80a2a421ea08e4624488e985330c421b6aa3329bae14b0933a1d403
    container_name: kissmirror-demo-front
    # The dashboard's door, which stays open through Act 3: Docker publishes
    # a port through a network that is not internal, and the only such
    # network KissMirror is on is the egress network the cut removes. So the
    # port is published here, on a network of its own (front), and every
    # connection is relayed over the builders network to KissMirror.
    #
    # This container is on the builders network and has a way out (front is
    # an ordinary bridge), and it gives the builders none: it is a fixed
    # relay, not a proxy — each connection accepted on 8080 is joined to
    # kissmirror:8080 and to nothing else, whatever the client sends (no
    # CONNECT, no destination taken from the request) — and it routes no
    # packets for anyone: nothing on the builders network has a route
    # through it (an internal network has no gateway, and a RUN step may not
    # add routes), and IP forwarding, which a container's namespace inherits
    # from the host (where Docker turns it on), is turned off in its own
    # (IPv4 only: none of the demo's networks has IPv6). A builder that
    # connects here reaches KissMirror, as it would directly.
    command: ["TCP-LISTEN:8080,fork,reuseaddr", "TCP:kissmirror:8080"]
    sysctls:
      net.ipv4.ip_forward: 0
    user: "65534:65534"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    # Loopback only: the dashboard is for the person at this machine.
    ports:
      - "127.0.0.1:${KISSMIRROR_DEMO_PORT:-8080}:8080"
    depends_on: [kissmirror]
    networks:
      builders: {}
      front: {}

  buildkit:
    # moby/buildkit:v0.33.0, 2026-09-25. The runner's buildctl is copied from
    # the same digest (demo/runner/Dockerfile).
    image: moby/buildkit:v0.33.0@sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
    container_name: kissmirror-demo-buildkit
    # buildkitd needs it to mount the build's snapshots; and a privileged
    # container cannot run in a remapped user namespace.
    privileged: true
    userns_mode: host
    command: ["--addr", "tcp://0.0.0.0:1234", "--config", "/etc/buildkit/buildkitd.toml"]
    volumes:
      # The runner stops the container and empties this volume before every
      # act, so that no layer survives from one act to the next.
      - buildkit-state:/var/lib/buildkit
      - ./buildkitd.toml:/etc/buildkit/buildkitd.toml:ro,z
    networks:
      builders: {}

  demo:
    # Started with `docker compose run`, never with `up`: the profile keeps it
    # out of `up`, and `run` enables a service's profile by itself.
    profiles: ["runner"]
    build:
      context: ..
      dockerfile: demo/runner/Dockerfile
    image: kissmirror-demo/runner:dev
    # The Docker socket is root's on the host: with user namespaces remapped
    # the runner's root would not be, and SELinux denies a container the
    # socket unless its labelling is off (which also makes the bind mounts
    # below readable without relabelling the checkout).
    userns_mode: host
    security_opt: ["label=disable"]
    environment:
      # Only for the banner: the runner reaches KissMirror by its name on the
      # builders network, and the person reaches it here.
      KISSMIRROR_DEMO_DASHBOARD: "http://localhost:${KISSMIRROR_DEMO_PORT:-8080}/"
    volumes:
      # The runner drives the daemon: recreates BuildKit's state, disconnects
      # KissMirror, runs `kissmirror admin` inside it.
      - /var/run/docker.sock:/var/run/docker.sock
      - ./workloads:/demo/workloads:ro
      - ./out:/demo/out
    networks:
      builders: {}

volumes:
  kissmirror-data:
    name: kissmirror-demo-data
  buildkit-state:
    name: kissmirror-demo-buildkit-state

networks:
  # internal: no route out of it at all. Whatever reaches BuildKit, and every
  # RUN step (they share buildkitd's network namespace, buildkitd.toml), came
  # from KissMirror.
  builders:
    name: kissmirror-demo-builders
    internal: true
  # KissMirror's way out; Act 3 disconnects it.
  egress:
    name: kissmirror-demo-egress
  # Only for publishing the dashboard's port (front, above); nothing else is
  # on it.
  front:
    name: kissmirror-demo-front
```

Create `demo/kissmirror.yaml`:

```yaml
# KissMirror's configuration for the demo (demo/compose.yaml mounts it at
# /etc/kissmirror.yaml). It is the built-in configuration plus one raw repo:
# the built-in pypi and oci repos are what the pypi and oci workloads use, as
# they are, because the demo shows the product as it ships.
#
# The admin listener stays on the container's loopback (the default); the
# runner reaches it with `docker exec` to invalidate the repos before Act 3.

# errors: the container's log holds what went wrong and nothing else, so that
# after a failed act `docker logs kissmirror-demo` is short enough to read.
log: { level: info, format: json, requests: errors }

repos:
  # The Go toolchain, for the raw workload. dl.google.com answers the file
  # itself, with no redirect (checked on 2026-09-25); the raw format follows
  # redirects anyway, so a move to a CDN host would not break the row. The
  # file of a given version never changes, so the default 24 h ttl is only
  # the interval at which KissMirror asks.
  golang:
    format: raw
    upstreams:
      - name: dl.google.com
        url: https://dl.google.com/go/
```

Create `demo/buildkitd.toml`:

```toml
# BuildKit's configuration for the demo (demo/compose.yaml mounts it at
# /etc/buildkit/buildkitd.toml).

# The RUN steps share buildkitd's own network namespace, which is on the
# internal `builders` network alone. The default ("auto") gives each RUN step
# a bridge of its own behind buildkitd; that works for addresses, but the
# step's resolv.conf cannot use Docker's embedded DNS (127.0.0.11 is only
# reachable inside buildkitd's namespace), so `kissmirror` would not resolve.
# Host mode here means buildkitd's container, not the machine.
[worker.oci]
  networkMode = "host"

# Every registry goes to KissMirror, in the form of OCI spec §15: a bare host
# for Docker Hub, which KissMirror's default oci repo answers at /v2/…, and
# host/<repo> for the others, BuildKit putting /v2 in front of the path
# itself. If a mirror answers badly BuildKit falls back to the registry; on the
# builders network that fallback cannot connect, so a mirror failure is a
# build failure, which is what the demo needs.
[registry."docker.io"]
  mirrors = ["kissmirror:8080"]
[registry."ghcr.io"]
  mirrors = ["kissmirror:8080/ghcr"]
[registry."quay.io"]
  mirrors = ["kissmirror:8080/quay"]
[registry."gcr.io"]
  mirrors = ["kissmirror:8080/gcr"]
[registry."public.ecr.aws"]
  mirrors = ["kissmirror:8080/ecr-public"]
[registry."kissmirror:8080"]
  http = true

[dns]
  nameservers = ["127.0.0.11"]
```

Create `demo/runner/Dockerfile`:

```dockerfile
# The demo's runner (demo spec §5): the Go program of demo/runner, the docker
# CLI it drives the stack with through the mounted socket, and buildctl, its
# client of buildkitd. demo/compose.yaml builds it from the repository root:
#   docker build -f demo/runner/Dockerfile .
#
# Every image is pinned by manifest-list digest (tags as of 2026-09-25 in the
# comments), so that the demo a person runs is the demo that was tested.

# golang:1.26.8-alpine
FROM golang:1.26.8-alpine@sha256:8ac98ca534ac3f51e1f420a1dd2c15e74c75cfa0f23f3ad27eb5d7236c349a0c AS build
WORKDIR /src
# The runner is a package of the main module and imports gopkg.in/yaml.v3 from
# it, so the module files come first (their download is cached apart from a
# change to the source), then the runner's source alone.
COPY go.mod go.sum ./
RUN go mod download
COPY demo/runner ./demo/runner
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags "-s -w" -o /demo-runner ./demo/runner

# moby/buildkit:v0.33.0 — the same digest as the buildkit service of
# demo/compose.yaml: a buildctl of another version would work, but one version
# is one less thing to wonder about when a build fails.
FROM moby/buildkit:v0.33.0@sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3 AS buildkit

# docker:29.8.1-cli — the official CLI image, which is Alpine with a shell: the
# base of the runner, rather than one more image to copy the CLI out of.
FROM docker:29.8.1-cli@sha256:018edbc908e08fcc9dbf029c812c34251e9b4719e6f71ca0e5eae2a987d014ca
COPY --from=buildkit /usr/bin/buildctl /usr/local/bin/buildctl
COPY --from=build /demo-runner /usr/local/bin/demo-runner
# Root, because the Docker socket is root's; the files it writes into demo/out
# are in directories run.sh created as the person running it (main.go,
# prepareOut).
ENTRYPOINT ["/usr/local/bin/demo-runner"]
```

Create `demo/run.sh` (executable: `chmod +x` it):

```bash
#!/usr/bin/env bash
# The KissMirror demo (demo spec §7.1): real builds through KissMirror three
# times — cold, warm, and with the mirror cut off from the internet — and a
# scoreboard.
#
#   ./demo/run.sh            full run
#   ./demo/run.sh --quick    small workloads (CI, slow connections)
#   ./demo/run.sh --keep     leave KissMirror running afterwards, reconnected to the internet
#   ./demo/run.sh down       remove the stack, its networks and its volumes
#
# KISSMIRROR_DEMO_PORT (default 8080) is where the dashboard is published, on
# 127.0.0.1 only; it stays reachable through Act 3. The exit code is the
# runner's: 0 all good, 1 a build failed (in Act 2 or 3 that is a KissMirror
# defect), 2 the preflight failed (or, from this script, the port is taken),
# 130/143 interrupted.
#
# Needs docker with the compose v2 plugin, and the internet. Written for the
# bash 3.2 that macOS ships.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
cd "$here"

export KISSMIRROR_DEMO_PORT="${KISSMIRROR_DEMO_PORT:-8080}"
# What `kissmirror version`, the dashboard and summary.json report: the
# checkout, as the Makefile names it.
KISSMIRROR_DEMO_VERSION=$(git -C "$here/.." describe --tags --always --dirty 2>/dev/null || echo dev)
export KISSMIRROR_DEMO_VERSION

usage() {
	# The comment at the top of this file, down to `set -eu`.
	sed -n '2,/^set -eu$/p' "$here/run.sh" | sed '$d' | sed 's/^# \{0,1\}//'
}

die() {
	echo "run.sh: $*" >&2
	exit 2
}

command -v docker >/dev/null 2>&1 || die "docker is not on PATH"
docker compose version >/dev/null 2>&1 || die "the docker compose v2 plugin is missing (docker compose version fails)"

compose() {
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner "$@"
}

# Everything the stack is made of has a name starting with kissmirror-demo
# (compose.yaml, and the runner's kissmirror-demo-reset). `compose down`
# removes what compose made, when it can; the sweep after it removes the rest,
# whatever state a killed run left: a runner container of a killed
# `compose run`, the reset container the runner empties BuildKit's volume
# with (which holds that volume while it exists). Containers go first, since
# a volume or a network in use cannot be removed; each step goes on when one
# removal fails, and the check at the end says what is left, if anything.
#
# docker's name filter is a regular expression matched anywhere in the name:
# `name=kissmirror-demo` would also take someone's my-kissmirror-demo-backup
# volume. Anchored, it takes only what starts with the stack's prefix
# (docker strips a container name's leading slash before matching).
prefix='^kissmirror-demo'
down() {
	compose down --volumes --remove-orphans --timeout 10 >/dev/null 2>&1 || true
	ids=$(docker ps -aq --filter "name=$prefix")
	# shellcheck disable=SC2086 # word lists on purpose
	[ -z "$ids" ] || docker rm -f $ids >/dev/null 2>&1 || true
	vols=$(docker volume ls -q --filter "name=$prefix")
	# shellcheck disable=SC2086
	[ -z "$vols" ] || docker volume rm $vols >/dev/null 2>&1 || true
	nets=$(docker network ls -q --filter "name=$prefix")
	# shellcheck disable=SC2086
	[ -z "$nets" ] || docker network rm $nets >/dev/null 2>&1 || true
	left="$(docker ps -aq --filter "name=$prefix")$(docker volume ls -q --filter "name=$prefix")$(docker network ls -q --filter "name=$prefix")"
	if [ -n "$left" ]; then
		echo "run.sh: could not remove everything named kissmirror-demo*; docker ps -a, docker volume ls and docker network ls, filtered on that name, show what is left" >&2
		return 1
	fi
}

quick=""
keep=""
for arg in "$@"; do
	case "$arg" in
	--quick) quick=1 ;;
	--keep) keep=1 ;;
	down)
		[ $# -eq 1 ] || die "down takes no other argument"
		down || exit 2
		echo "the demo's containers, networks and volumes are removed"
		exit 0
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown argument: $arg (see ./demo/run.sh --help)" ;;
	esac
done

# --quiet, since a build's own output would bury the scoreboard's; but the
# first build compiles KissMirror and the runner from scratch and pulls their
# base images, which takes minutes with nothing on the screen, so this says
# so. Later builds are cached, down to the compile (the ignore files next to
# the two Dockerfiles keep demo/out and the like out of the build context).
echo "building the images (KissMirror from this checkout, the runner; the first build takes a few minutes)…"
compose build --quiet kissmirror demo

# A cold Act 1 needs an empty store: the previous run's stack and volumes go,
# whatever state they were left in.
down || die "the previous run's stack is still there, so Act 1 would not be cold"

# Created here, as the person running this script, so that what the runner
# (root in its container) writes into them stays deletable on a Linux host.
mkdir -p "$here/out/logs"

# The dashboard's port must be free. Docker would say so too, but in the
# middle of starting the stack and in its own words; this says which variable
# to change. A connection that succeeds means something already listens.
if (exec 3<>"/dev/tcp/127.0.0.1/$KISSMIRROR_DEMO_PORT") 2>/dev/null; then
	die "127.0.0.1:$KISSMIRROR_DEMO_PORT is taken; choose another port: KISSMIRROR_DEMO_PORT=18080 ./demo/run.sh"
fi

echo "starting KissMirror, BuildKit and the dashboard's port…"
if ! compose up --detach --quiet-pull kissmirror buildkit front >/dev/null; then
	down || true
	die "the stack did not start (docker compose up failed; its message is above)"
fi

runner_args=""
[ -z "$quick" ] || runner_args="$runner_args --quick"
[ -z "$keep" ] || runner_args="$runner_args --keep"

# The runner handles SIGINT and SIGTERM itself: it stops the builds,
# reconnects KissMirror, writes summary.json and prints the partial
# scoreboard. The signal must reach it, and `docker compose run` must not act
# on it first. So compose runs in the background and this script, waiting for
# it, passes INT and TERM on to the runner's container, by its fixed name.
#
# compose takes a second or three to create that container, and a signal can
# come before it exists: forward tries again every half second for as long
# as compose runs (up to 15 s), and as a last resort interrupts compose
# itself, which ends the run at once, without the partial scoreboard. A
# signal that comes before compose is even started is kept, and forwarded
# once it is.
runner_name=kissmirror-demo-runner
pid=""
pending=""
forward() {
	if [ -z "$pid" ]; then
		pending=$1
		return
	fi
	tries=0
	while [ "$tries" -lt 30 ]; do
		docker kill --signal "$1" "$runner_name" >/dev/null 2>&1 && return
		kill -0 "$pid" 2>/dev/null || return
		sleep 0.5
		tries=$((tries + 1))
	done
	# compose's process group when it has one of its own (below), else compose.
	kill -INT -- "-$pid" 2>/dev/null || kill -INT "$pid" 2>/dev/null || true
}
# again: wait returned because a trapped signal came, not because compose
# exited, so it must be waited for again (the runner is on its way out).
# The traps are set before compose starts: a signal in between would
# otherwise kill this script with compose left running and no `down`.
again=""
trap 'forward INT; again=1' INT
trap 'forward TERM; again=1' TERM
set +e
# docker compose is spelled out, not called through compose(): a function in
# the background is a subshell, and $! would be that subshell's pid, which a
# signal does not stop, rather than compose's.
# shellcheck disable=SC2086 # runner_args is a word list on purpose
if [ -t 0 ] && [ -t 1 ]; then
	# A terminal: compose puts it in raw mode, so Ctrl-C is a keystroke that
	# reaches the runner through its own terminal, and no one gets a signal.
	# The runner redraws its job lines in place. compose stays in this
	# script's process group, the terminal's foreground one, and is given the
	# terminal as its stdin (a background job's would be /dev/null); running
	# it in the background only lets a SIGTERM to this script (a timeout
	# wrapper, a service manager) be forwarded while it runs.
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner \
		run --rm --name "$runner_name" demo $runner_args <&0 &
	pid=$!
else
	# No terminal (CI, a pipe, the live test): the runner prints one plain
	# line per event. A Ctrl-C, or a supervisor's SIGINT, goes to this
	# script's whole process group, and compose, under -T, answers it by
	# exiting at once and removing the container, output and all (a Go
	# program takes back a SIGINT a script's background job would ignore).
	# So compose runs in a process group of its own (set -m), which such a
	# signal does not reach, with no stdin (the runner reads none, and a
	# background group reading a terminal would be stopped).
	set -m
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner \
		run --rm --name "$runner_name" -T demo $runner_args </dev/null &
	pid=$!
	set +m
fi
[ -z "$pending" ] || forward "$pending"
again=1
while [ -n "$again" ]; do
	again=""
	wait "$pid"
	code=$?
done
trap - INT TERM
set -e

if [ -n "$keep" ]; then
	# The runner reconnects KissMirror on every way out; this covers the one it
	# cannot, being killed outright. Connecting a connected container fails,
	# harmlessly.
	docker network connect kissmirror-demo-egress kissmirror-demo >/dev/null 2>&1 || true
	echo "KissMirror is still running: http://localhost:$KISSMIRROR_DEMO_PORT/ (./demo/run.sh down removes it)"
else
	# The run's exit code is the runner's; a stack that would not go away
	# is said, not turned into another code.
	down || true
fi
echo "summary: $here/out/summary.json"
exit "$code"
```

Create `demo/.gitignore`:

```gitignore
# A run's logs and summary.json (demo spec §4).
/out/
# `go build` run inside demo/runner leaves the binary here (README.md says
# to build with -o bin/demo-runner from the root instead).
/runner/runner
```

Create `demo/README.md`:

````markdown
# KissMirror demo

One command, real builds, three times through one KissMirror:

```
./demo/run.sh            # full run: a few minutes, some 250 MB from the internet
./demo/run.sh --quick    # small workloads (CI, slow connections)
./demo/run.sh --keep     # leave KissMirror running afterwards, on the internet again
./demo/run.sh down       # remove the containers, networks and volumes
```

- **Act 1, cold**: KissMirror starts empty and fills from every upstream.
- **Act 2, warm**: the same builds; every byte comes from KissMirror's store.
- **Act 3, cut**: KissMirror is disconnected from the internet (a real
  `docker network disconnect`), every cached tag, page and file is marked for
  revalidation, and the same builds pass anyway, answered from the store.

The builders never have a route to the internet: BuildKit sits on an internal
network where KissMirror is the only way out (`compose.yaml`). Before every
act BuildKit is restarted on an empty state volume and builds with
`--no-cache`, so no figure is borrowed from BuildKit's own cache.

While it runs, KissMirror's dashboard is at <http://localhost:8080/>
(`KISSMIRROR_DEMO_PORT` changes the port), Act 3 included: a small relay on
the builders network publishes the port, so cutting KissMirror's way out does
not cut the browser's way in. At the end the runner prints a scoreboard —
time, bytes from the internet and hit rate per format and act, the total
being each act's wall time — and writes `demo/out/summary.json`; each build's
log is in `demo/out/logs/`.

Needs Docker with the compose v2 plugin (Docker Desktop, OrbStack or Linux;
not rootless Docker, since BuildKit runs privileged), 3 GB free for a full
run, and the internet. Exit codes: 0 all good, 1 a build failed (in Act 2 or
3 that is a KissMirror defect), 2 the preflight failed or the port is taken.

ECR Public and Docker Hub limit anonymous pulls per address. From a busy
network (an office, a CI runner) Act 1 may meet the limit: the runner retries
a failed Act 1 build once and says which registry refused; if the retry fails
too, run again later.

## Workloads

One directory per format under `workloads/`: a `Dockerfile` and a
`workload.yaml` giving the format, a title and the build arguments of the full
and the quick run (`{{.Mirror}}` and `{{.MirrorHost}}` expand to KissMirror's
address). The runner builds a workload when KissMirror serves its format; a
new format adds a directory, and neither the runner nor the compose file
changes.

| Workload | What it shows |
|---|---|
| `oci` | python, uv, busybox and crane from Docker Hub, ghcr.io, quay.io and gcr.io, and ECR Public's copy of the python image stored once beside Docker Hub's |
| `pypi` | numpy, pandas, scipy and pyarrow installed with pip and again with uv: two clients sharing one cache |
| `raw` | the Go toolchain from `dl.google.com`, checked against its sha256 |

`make e2e-demo` runs the quick demo as a live acceptance test and asserts on
`summary.json` (`test/live/demo_test.go`).

The runner is a Go program (`runner/`) that runs in a container of its own,
as root and with the host's Docker socket mounted: it stops and starts
BuildKit, empties its volume and disconnects KissMirror from the network, so
it has the run of the Docker daemon, as `docker` itself does. It touches only
what is named `kissmirror-demo*`. A run starts by removing whatever a previous
run left, a stack kept with `--keep` included (and its cache with it), since
Act 1 must start cold. `go test ./demo/runner/` tests the runner with a fake
`docker` and `buildctl`. To
build it on the host, write the binary where the repository ignores it:
`go build -o bin/demo-runner ./demo/runner`.
````

Create `demo/demo.tape`:

```text
# The README's recording of the demo (demo spec §10, "before a release"):
#   vhs demo/demo.tape
# from the repository root, with docker running and the internet. It records
# a full run; the images are built first, off camera, so that the recording
# starts at the banner rather than at a compile.
Output docs/demo.gif

Set Shell "bash"
Set FontSize 14
Set Width 1200
Set Height 720
Set Padding 16
Set TypingSpeed 40ms

Hide
Type "docker compose -f demo/compose.yaml --profile runner build --quiet && clear"
Enter
Wait@10m /\$ $/
Show

Type "./demo/run.sh"
Sleep 500ms
Enter
# The run ends with the summary's path; a slow connection gets its time.
Wait@30m /summary: /
Sleep 8s
```

- [ ] **Step 4: Add the Makefile targets**

In `Makefile`, add `demo e2e-demo` to the `.PHONY` list right after `e2e-live`, and insert this block after the `e2e-live` target (before the comment that opens the crash suite):

```makefile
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
```

The recipe lines start with a tab.

- [ ] **Step 5: Make run.sh executable**

Run: `chmod +x demo/run.sh`

- [ ] **Step 6: Run the tests to verify they pass**

Run: `test -z "$(gofmt -l .)" && go vet ./... && go vet -tags live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./demo/runner/ && KISSMIRROR_E2E_REQUIRE=1 KISSMIRROR_DEMO_PORT=18080 go test -tags live -count=1 -v -run '^TestDemo$' ./test/live/ -timeout 30m`
Expected: PASS in one to three minutes on a good connection (the quick run: Act 1 fetches about 130 MB, Acts 2 and 3 fetch 0 B, Act 3 has stale answers). It needs Docker (not rootless) and the internet; pick another port if 18080 is taken. Then run the demo by hand once, as a person would: `KISSMIRROR_DEMO_PORT=18080 ./demo/run.sh --quick` in a terminal; open `http://localhost:18080/` during Act 3 (it answers); the scoreboard ends with `0 B → 0 B` on every row. Finally `./demo/run.sh down` and check `docker ps -a; docker network ls; docker volume ls` show nothing named `kissmirror-demo*`.

- [ ] **Step 7: Commit**

```bash
git add Makefile contrib/docker/Dockerfile.dockerignore demo/.gitignore demo/README.md demo/buildkitd.toml demo/compose.yaml demo/demo.tape demo/kissmirror.yaml demo/run.sh demo/runner/Dockerfile demo/runner/Dockerfile.dockerignore demo/runner/runsh_test.go test/live/demo_test.go
git commit -m "feat(demo): the stack: compose topology with builders cut off from the internet and a relay for the dashboard, KissMirror and BuildKit configuration, run.sh, README, VHS tape, make demo and e2e-demo, the live acceptance test" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

## After the plan

- **Merging.** The step-1 spec and the Makefile may carry another session's uncommitted edits in the main checkout. Merge the branch without touching those working-copy edits (the approach used for Plans D and E: update `main` from the worktree's branch, and if a file the branch changed is modified in the main checkout, stop and ask the user rather than stash or overwrite it).
- **Formats to come.** npm and Maven were not on `main` when this plan was written. Each format's own plan adds `demo/workloads/<format>/` (a `workload.yaml` with `format:`, `title:`, `full:`/`quick:` args, and a Dockerfile whose last step fails if what was installed is unusable) and, where the client needs a mirror setting BuildKit or KissMirror do not give, the matching line in `kissmirror.yaml`; "its demo row passes" becomes one of that format's acceptance items. Nothing else changes: the runner discovers it.
- **Recording.** `vhs demo/demo.tape` writes `docs/demo.gif`; regenerate it before a release. VHS is not needed by anything else.
- **Not tried on:** Docker Desktop, plain Linux dockerd, SELinux enforcing, userns-remap. The options for them are in `compose.yaml` (`z`, `userns_mode: host`, `label=disable`); the first person to run it there should report.

## Amendments made while drafting

These are in the spec (§13) already, committed with this plan; listed here so a reader of the plan alone knows them.

1. Task 1: the product fix and the step-1 spec §7.1/§13.2 amendment.
2. `workload.yaml` is read with yaml.v3 and has no `repos:` key; a row's figures are those of every repo of its format.
3. Act 3 disconnects, then invalidates every configured repo, so stale answers happen whatever the TTLs; digest-pinned images answer hit, pages and raw files stale.
4. The honesty check (spec §10 assertion 5), the `requests` field, act `seconds`, `failure`.
5. BuildKit's state is emptied in place (stop, empty the volume, start), not recreated.
6. `buildkitd.toml` needs `networkMode = "host"` and `[dns]`; gcr.io is mirrored for crane.
7. Dedup is shown by crane pulling ECR's copy as a second client.
8. The dashboard is published by the `front` relay so that it survives the cut.
9. The total row is the act's wall time; the figures pass after Act 1 is waited for and not counted.
10. `run.sh`: port check, signal forwarding without a TTY, a tolerant `down`, fixed names; SELinux and userns options; rootless Docker is out of scope.

## Deferred

- HTTP/1.1 upstreams keep the 30 s wait once on a dead pooled connection (no ping in HTTP/1.1; `TCP_USER_TIMEOUT` is Linux-only). Silent-drop partitions wait the connect timeout per dial until the breaker opens. Both are documented in the step-1 spec §7.1.
- A no-clone one-liner (`docker compose -f oci://…`) after the first release publishes images (spec §11).
