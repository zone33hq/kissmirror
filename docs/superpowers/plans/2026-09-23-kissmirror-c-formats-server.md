# KissMirror Plan C — PyPI and Raw Formats, Guides, Server and the Client Matrix Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make KissMirror a working mirror: the PyPI and raw formats on top of the engine of Plan B, the integration guides every instance serves for its own repos, the HTTP server with its request log and shutdown drain, the `serve` and `client-config` commands, and the offline client matrix that runs every published guide snippet with real pip, uv, poetry, curl and wget in Docker (`make e2e`, `make e2e-quick`). After this plan `kissmirror serve --data <dir>` with no configuration file is a PyPI mirror that pip, uv and poetry install from.

**Architecture:** Formats never see the filesystem: they talk to `cache.Engine` only (spec §12). `internal/format` defines what a format is (a handler per repo, the package name of a key, its guides); `internal/format/pypi` parses PEP 691 JSON and PEP 503 HTML project pages, filters them (the open-proxy guard of §8.3), renders them with relative links for the negotiated output, keeps rendered pages in an LRU, and resolves `/files/…` requests through the page of the one upstream named in the URL (§8.4); `internal/format/raw` maps paths onto one upstream and serves them revalidated (or passed through for listings). `internal/guides` holds the guide types, the registry the formats fill, the `/_guides/` pages and the plain-text rendering `client-config` prints; the templates live in the format packages, and every snippet has an identifier the client matrix runs. `internal/server` routes `/<repo>/…`, `/_health`, `/_metrics`, `/_guides/`, keeps `sendfile` through its one `ResponseWriter` wrapper (which also arms a rolling write deadline), logs one line per request from the engine's `OnRequest` hook, re-panics `http.ErrAbortHandler`, and drains on shutdown. `index.Late` is the index that may arrive late: `serve` starts without it and retries. Two engine fixes found by the matrix open the plan. The client matrix is data (`test/e2e/matrix.yaml`), a Go fixture upstream that generates real wheels, and a harness that runs one container per row.

**Tech Stack:** Go 1.26, standard library only for the new packages (`html/template` and `text/template`, `net/http`, `net/http/httptest`, `archive/zip` for the fixture's wheels), `gopkg.in/yaml.v3` for the matrix. Docker for `make e2e` (skipped when absent unless `KISSMIRROR_E2E_REQUIRE=1`). No new dependency.

**Spec:** `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` — §2, §6.7–6.8, §8 (formats), §11.1 (listeners, shutdown), §11.2 (`serve`, `client-config`), §11.4 (`/_metrics`), §11.5 (logs, health), §11.7 (guides), §12, §13.1 (fuzz targets, the client support policy, the client matrix, the offline end-to-end), §13.2 items 1–5. HA design §8 (sendfile, writer wrappers). The footer "What later plans build on" of Plan B names the engine API used here.

**How this plan was made:** like Plan B, the code was written and tested in a scratch copy of the repository before the plan existed — three drafting agents (the PyPI format; raw, guides, server and the commands; the client matrix), one whole-draft review by the strongest model, one fix round, one scoped re-review — then each task was checked on a clean checkout (its tests fail before its code, the package builds, vets and passes after it), the tree was run under the race detector on macOS and on Linux (root and a plain user), and the full client matrix (20 rows) was run against the real binary. **The plan is assembled from those files: every code block is the file that was tested.**

**Later plan:** Plan D (workers: cleanup, stats, reconcile, the index rebuild worker that takes over `index.Late.Fill`; admin API and CLI; dashboard and `/_status`; packaging; live and crash suites; `make bench`).

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency**: the standard library, `gopkg.in/yaml.v3` and `modernc.org/sqlite` only; nothing from `golang.org/x` (the HTML page parser is written by hand).
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`.
- Tests pass on macOS and on Linux, as root and as a plain user. A task that touches `internal/cache` or `internal/server` is run several times under `-race` (`-count=5` at least) before it is committed. **No sleep as synchronisation in tests** (the rigs' `eventually`, `awaitCommit`, `settle` wait for an effect).
- The hit path keeps `sendfile` from the front door: the object's `*os.File` is handed to `http.ServeContent` as it is, and every `http.ResponseWriter` wrapper implements `io.ReaderFrom` by delegation. A test proves it through the whole server stack.
- A client never receives a short body that looks complete: the recover middleware re-panics `http.ErrAbortHandler`; a panic after the header is a dropped connection, never a 200 with a short body.
- Every client request is recorded exactly once: the engine records what it serves; a format records what it answers itself (301, 400, 403, 404, 405, 406, its rendered pages, the listing). Results follow spec §6.8; a 301, 400, 405, 406, 499 and the root listing carry **no result**.
- Formats never see the filesystem (spec §12). Serving a page or a file never uses the index (spec §2): the index is read only for the `/simple/` listing, and `serve` runs without it.
- KissMirror only ever fetches URLs listed by a configured upstream on the upstream's own host or one of its `file_hosts` (§8.3); a hand-made `/files/<upstream>/…` URL cannot pull a pinned name from the wrong upstream (§8.4); the deny list is applied to pages, files, `.metadata` and the listing.
- Credentials go to upstreams only; secrets, `Authorization` headers and query strings never appear in a log line, an error, an event or a guide.
- Metric names and labels are those of §11.4 exactly. Errors are prefixed with the package name (`pypi: …`, `raw: …`, `guides: …`, `server: …`, `index: …`).
- **What is documented is what is tested** (spec §2): every snippet identifier of every guide is run by at least one row of the client matrix (`TestMatrixRunsEverySnippet` fails otherwise), rendered for the test instance exactly as users see it.
- Decisions this plan takes where the spec left room (recorded here, spec amended by the controller): `serve` starts without an index and retries every 30 s, rebuilding once when the index is not ready (`index.Late`); `/` is a one-line text page and `/_status` is not served until Plan D's dashboard; the write deadline is rolling (`now + 60 s + size/64 KiB/s`, armed per 8 MiB chunk on the hit path); a non-404 4xx from an upstream through pass-through is relayed; a `Content-Encoding` body is refused (Plan B) and documented as a limit in the raw guide; a path that cannot be a store key answers 400 with no result (spec §4.3); the root listing is read from the index and cached 30 s; HTTPS speaks HTTP/1.1 only in this step; `X-Forwarded-For` is trusted for the log's `client`, with `remote` logged beside it.
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. Some blocks are templates (`.tmpl`), YAML or the Makefile: same rule.

---

## File Structure

```
internal/cache/fill.go              (replaced) a reader is done once every declared byte is written (E1)
internal/cache/serve.go             (replaced) a hit whose copy failed is aborted (E2)
internal/cache/writer.go            (replaced) the counting writer remembers a failed write (E2)

internal/index/late.go              Late: the index that may arrive late — Upsert/Delete, Names/Ready, Start, Fill, Close

internal/guides/guides.go           Data, Snippet, Guide, Template, Entry, Registry, HostFrom, DataFor, DataForHost
internal/guides/http.go             GET /_guides/ and /_guides/<repo>/<env>
internal/guides/pages.tmpl          the two pages (embedded; air-gap safe; copy buttons)
internal/guides/text.go             Text: what client-config prints

internal/format/format.go           Format, Deps, Lister
internal/format/pypi/normalize.go   PEP 503 normalisation
internal/format/pypi/model.go       File, MetadataRef, Page, PageMeta
internal/format/pypi/accept.go      Output, Negotiate, UpstreamAccept
internal/format/pypi/parse_json.go  ParseJSON (PEP 691, keeps the document)
internal/format/pypi/parse_html.go  ParseHTML (PEP 503, hand-written tokenizer)
internal/format/pypi/filter.go      Filter: the open-proxy guard
internal/format/pypi/render.go      RenderJSON, RenderHTML, ETag, CacheControl
internal/format/pypi/lru.go         the rendered-page LRU
internal/format/pypi/handler.go     Format, New, routing, recording
internal/format/pypi/page.go        the project page
internal/format/pypi/files.go       §8.4: files and .metadata through ServeFile
internal/format/pypi/root.go        the /simple/ listing
internal/format/pypi/guides.go      the seven guides (guides/*.tmpl embedded)

internal/format/raw/handler.go      Format, New: paths onto one upstream
internal/format/raw/guides.go       curl, wget, dockerfile (guides/*.tmpl embedded); ExamplePath

internal/server/writer.go           the one ResponseWriter wrapper: counting, status, rolling deadline, sendfile
internal/server/middleware.go       recover, the request path kept past StripPrefix
internal/server/log.go              RequestLog (the OnRequest hook), ClientAddr, RemoteAddr
internal/server/health.go           /_health, Draining
internal/server/server.go           Options, New, Handler, Listen, Addr, URL, Serve, Shutdown

cmd/kissmirror/formats.go           newFormats, newGuides, registerBuildInfo
cmd/kissmirror/serve_cmd.go         serve
cmd/kissmirror/client_config_cmd.go client-config

test/e2e/fixture/                   the fixture upstream (wheels, pages, raw)
test/e2e/matrix.yaml                the client matrix (20 rows)
test/e2e/*_test.go                  the harness (build tag e2e)
Makefile                            (replaced) e2e, e2e-quick, vet with -tags e2e, the new fuzz targets
```

---

### Task 1: Engine fixes found by the client matrix

Two defects of Plan B's engine that only real clients through a real server showed. **E1:** a reader of a fill waited for the fill to be `done` (hash check and commit) after it had already written every declared byte; a client that closes its connection as soon as `Content-Length` is satisfied (curl) cancelled the request context in that window, the outcome was marked aborted, `finish` panicked `http.ErrAbortHandler` on a finished response and the request log lied. Now a reader is complete once `off == size`; a download of unknown length still waits for `done`. **E2:** `serveObject` handed the file to `http.ServeContent` and never learned that the copy to the client failed: a client that left mid-file was logged as `status=200` with a short byte count and the connection was kept alive with a short body. Now the counting writer remembers a failed write and a 200 whose bytes fall short of the object's size is aborted, so `finish` drops the connection; a HEAD, a 206 and a 304 are never marked. Three files of Plan B are replaced whole, with their three test files.

**Files:**
- Replace: `internal/cache/fill.go`
- Replace: `internal/cache/serve.go`
- Replace: `internal/cache/writer.go`
- Test: `internal/cache/file_test.go` (replace)
- Test: `internal/cache/lookup_test.go` (replace)
- Test: `internal/cache/serve_test.go` (replace)

**Interfaces:**
- Consumes: `internal/cache` of Plan B.
- Produces: no API change. `countingWriter` gains `err error`, the first error the underlying writer returned (package-private); `fill.stream` reads the declared size under `f.mu` with the rest of its snapshot. `serve.go`'s `serveObject` sets `abort` when `cw.err != nil`, or when `cw.status == 200 && r.Method != HEAD && cw.n < m.Size`; `Fail` sends no cache header for an answer with no result.

- [ ] **Step 1: Write the failing tests**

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
// "pkg". resolves counts the calls to Resolve, which a hit must never make.
var resolves atomic.Int32

func init() {
	testRoutes["/file/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) {
				resolves.Add(1)
				return up.URL + "files/" + name, r.URL.Query().Get("sha256"), nil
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

Replace `internal/cache/serve_test.go`:

```go
package cache

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// /object/<upstream>/<key> serves what the store holds, as a hit;
// /pass/<upstream>/<path> proxies the upstream without caching.
func init() {
	testRoutes["/object/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, key, _ := strings.Cut(rest, "/")
		id := rawID(upName, key)
		obj, m, err := g.st.Open(r.Context(), id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		out := g.eng.serveObject(w, r, id, obj, m, Hit)
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
	testRoutes["/pass/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, path, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		out, status := g.eng.passthrough(w, r, g.eng.client("tools", up), up.URL+path)
		if out.Result == "" {
			http.Error(w, "upstream status", 500+status%100)
			return
		}
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
}

// commit stores an object through the engine, as a fill would.
func (g *rig) commit(id store.ID, kind store.Kind, body string, m store.Meta) {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	io.WriteString(tmp, body)
	s := sha256.Sum256([]byte(body))
	m.Kind, m.Size, m.SHA256, m.URL = kind, int64(len(body)), hex.EncodeToString(s[:]), "https://up.example/"+id.Key
	m.FetchedAt, m.CheckedAt = g.clock.now(), g.clock.now()
	if err := g.eng.commit(ctx, id, tmp, &m); err != nil {
		g.t.Fatal(err)
	}
}

func TestNewRequiresItsParts(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

func TestServeObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "files/pkg/pkg-1.0.whl"), store.KindFile, "0123456789", store.Meta{Name: "pkg"})
	g.commit(rawID("up", "dist/tool.tar.gz"), store.KindRaw, "raw bytes", store.Meta{ContentType: "application/gzip", LastModified: "Wed, 29 May 2024 15:37:47 GMT"})
	if row, ok, _ := g.ix.Get("tools", "up", "dist/tool.tar.gz"); !ok || row.Size != 9 {
		t.Fatalf("a commit through the engine is indexed: %+v %v", row, ok)
	}

	resp, body := g.mustGet("/object/up/files/pkg/pkg-1.0.whl")
	etag := `"` + sum("0123456789") + `"`
	if body != "0123456789" || resp.Header.Get("ETag") != etag || resp.Header.Get("Cache-Control") != immutableCache ||
		resp.Header.Get("Content-Type") != octetStream || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "" {
		t.Fatalf("an immutable file: %q %v", body, resp.Header)
	}
	resp, body = g.mustGet("/object/up/dist/tool.tar.gz")
	if body != "raw bytes" || resp.Header.Get("Content-Type") != "application/gzip" || resp.Header.Get("Cache-Control") != "" ||
		resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" {
		t.Fatalf("a raw file carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}

	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "Range", "bytes=2-5")
	if resp.StatusCode != http.StatusPartialContent || body != "2345" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified || body != "" {
		t.Fatalf("conditional: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/object/up/files/pkg/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.ContentLength != 10 {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}

	// Bytes are what was sent: 10 + 9 for the two full bodies, 4 for the
	// range, nothing for the 304 and the HEAD.
	want := metrics.Counts{ClientRequests: 5, Hits: 5, BytesFromCache: 23}
	if got := g.counts(5); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}
	stamps := map[string]int64{}
	for _, a := range g.eng.Stamps().Drain() {
		stamps[a.Key] = a.Hits
	}
	if stamps["files/pkg/pkg-1.0.whl"] != 4 || stamps["dist/tool.tar.gz"] != 1 {
		t.Errorf("every served object records an access stamp: %v", stamps)
	}
}

// The hit path must keep sendfile: the response writer is handed the
// *os.File itself (behind the LimitedReader of net/http), never a reader
// wrapped around it.
func TestServeObjectKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "big.bin"), store.KindRaw, strings.Repeat("x", 1<<16), store.Meta{})
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/object/up/big.bin", nil))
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

func TestPassthrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/pass/up/f.bin", "Range", "bytes=2-4", "Cookie", "session=secret")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" ||
		resp.Header.Get(CacheHeader) != "passthrough" || resp.Header.Get("ETag") == "" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	sent := g.ups["up"].lastRequest().Header
	if sent.Get("Range") != "bytes=2-4" || sent.Get("Cookie") != "" {
		t.Errorf("only the range and the validators of the client go upstream: %v", sent)
	}
	resp, _, _ = g.do(http.MethodHead, "/pass/up/f.bin")
	if resp.StatusCode != 200 || resp.ContentLength != 10 || g.ups["up"].lastRequest().Method != http.MethodHead {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if g.held(rawID("up", "f.bin")) {
		t.Error("a pass-through caches nothing")
	}
	want := metrics.Counts{ClientRequests: 2, Passthrough: 2, BytesFromUpstream: 3, UpstreamRequests: 2, BytesFetched: 3}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}

	// Without a body to relay, the caller gets the upstream's status and
	// decides: nothing was written.
	if resp, _ := g.mustGet("/pass/up/absent"); resp.StatusCode != 504 {
		t.Errorf("a 404 upstream is handed to the caller: %d", resp.StatusCode)
	}
	g.ups["up"].setDown(true)
	if resp, _ := g.mustGet("/pass/up/f.bin"); resp.StatusCode != 500 {
		t.Errorf("a 5xx upstream is handed to the caller: %d", resp.StatusCode)
	}
}

func TestRecordFeedsTheMetrics(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	g.eng.Record(req, "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, 20*time.Millisecond)
	g.eng.Record(req, "tools", Outcome{Result: Miss, Status: 200, Bytes: 5}, time.Second)
	g.eng.Record(req, "tools", Outcome{Result: Refused, Status: 403}, time.Millisecond)
	// A request that was not answered at all: only the request is counted,
	// and the histogram gets the "none" label, so the hit ratio is untouched.
	g.eng.Record(req, "tools", Outcome{Status: clientClosedRequest}, time.Millisecond)
	g.eng.Record(req, "absent-repo", Outcome{Result: Hit, Status: 200, Bytes: 99}, time.Millisecond)
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="denied"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 7`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="miss"} 1`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`,
		"kissmirror_negative_cache_entries 0",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Contains(b.String(), "absent-repo") {
		t.Error("a repo that is not configured is ignored")
	}
	if c := g.tallies.Snapshot()["tools"]; c.ClientRequests != 4 || c.Hits != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// Every configured repo and upstream has its series before its first
// request, so that a dashboard draws them from the start.
func TestTheSeriesExistFromTheStart(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="first"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="second"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="error"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s\n%s", want, b.String())
		}
	}
}

// Every answered request goes through one hook, aborted transfers included:
// it is where Plan C's request log hangs.
func TestOnRequestSeesEveryRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s %s %d", r.Method, repo, o.Result, o.Status))
		mu.Unlock()
	}
	g.commit(rawID("up", "a.bin"), store.KindRaw, "bytes", store.Meta{})
	g.mustGet("/object/up/a.bin")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "GET tools hit 200" {
		t.Fatalf("hook saw %v", seen)
	}
}

// Delete and Invalidate are how cleanup, purge and invalidate change the
// store: under the object's lock, with the index kept in step.
func TestDeleteAndInvalidateAnObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := rawID("up", "a.tar.gz")
	g.commit(id, store.KindRaw, "bytes", store.Meta{})

	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, err := g.st.Stat(ctx, id); err != nil || !m.CheckedAt.IsZero() {
		t.Fatalf("an invalidated object stays, with a zero checked_at: %+v, %v", m, err)
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := g.ix.Get("tools", "up", "a.tar.gz"); ok || g.held(id) {
		t.Fatal("Delete removes the object and its row")
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	if err := g.eng.Invalidate(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Invalidate of nothing: %v", err)
	}
}

// A hit whose copy to the client fails halfway must be recorded as aborted,
// so that the connection is dropped. http.ServeContent returns nothing, so
// without this the answer reads as a 200 with a short body and the connection
// is kept alive: the next response on it looks like the rest of this one.
func TestAHitThatCouldNotBeDeliveredIsAborted(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	// Far more than any socket buffer holds, so that the write really fails
	// once the client is gone.
	body := strings.Repeat("0123456789abcdef", 4<<16) // 4 MiB
	id := rawID("up", "files/pkg/big.whl")
	g.ups["up"].serve("/files/big.whl", body)
	path := "/file/up/big.whl?sha256=" + sum(body)

	// The hook is set before anything is served: assigning it later would
	// race with a request in flight.
	outcomes := make(chan Outcome, 8)
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) { outcomes <- o }
	g.prime(path, id)
	if o := <-outcomes; o.Result != Miss {
		t.Fatalf("the first fetch was %+v, want the miss that fills the cache", o)
	}

	// A client that reads a little of the file and goes away.
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", path, u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatalf("the first bytes must reach the client: %v", err)
	}
	conn.Close()

	var cut Outcome
	select {
	case cut = <-outcomes:
	case <-time.After(10 * time.Second):
		t.Fatal("the cut hit was never recorded")
	}
	if !cut.Aborted() {
		t.Errorf("a hit the client never received whole was recorded as %+v", cut)
	}
	if cut.Result != Hit || cut.Status != http.StatusOK {
		t.Errorf("recorded %+v", cut)
	}
	if cut.Bytes >= int64(len(body)) {
		t.Errorf("recorded %d bytes of %d: the transfer was not cut", cut.Bytes, len(body))
	}

	// What was delivered whole is not aborted: a full read, a HEAD, and a
	// range that sent exactly what it promised.
	if resp, got := g.mustGet(path); resp.StatusCode != http.StatusOK || got != body {
		t.Fatalf("status %d, %d bytes", resp.StatusCode, len(got))
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != int64(len(body)) {
		t.Errorf("a full read was recorded as %+v", o)
	}
	if _, _, err := g.do(http.MethodHead, path); err != nil {
		t.Fatal(err)
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != 0 {
		t.Errorf("a HEAD sends no body and is complete, recorded as %+v", o)
	}
	if resp, got := g.mustGet(path, "Range", "bytes=0-99"); resp.StatusCode != http.StatusPartialContent || len(got) != 100 {
		t.Fatalf("range: status %d, %d bytes", resp.StatusCode, len(got))
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != 100 {
		t.Errorf("a range delivered whole was recorded as %+v", o)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL: `TestAMissDeliveredWholeIsNotAborted` and `TestAHitWhoseCopyFailedIsAborted` fail (the old code marks the miss aborted and the cut hit complete); the other tests still pass.

- [ ] **Step 3: Write the implementation**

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

	header := http.Header{}
	if f.src.held != nil {
		if f.src.held.ETag != "" {
			header.Set("If-None-Match", f.src.held.ETag)
		}
		if f.src.held.LastModified != "" {
			header.Set("If-Modified-Since", f.src.held.LastModified)
		}
	}
	resp, err := f.src.client.Fetch(e.ctx, http.MethodGet, f.src.url, header)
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
		e.notFound(f.id, f.src.name, f.src.held != nil)
		f.answered(resp)
		return nil
	}
	return fmt.Errorf("cache: %s answered %d for %s", f.id.Upstream, resp.StatusCode, f.id.Key)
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

	sum := sha256.New()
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
	if f.src.sha256 != "" && !strings.EqualFold(f.src.sha256, digest) {
		store.Discard(tmp)
		e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
		e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded", f.id.Key)
		return fmt.Errorf("cache: hash mismatch on %s: got %s, the index says %s", f.id.Key, digest, f.src.sha256)
	}

	m := f.src.meta
	m.URL, m.Size, m.SHA256 = f.src.url, written, digest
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
		for off >= f.written && !f.done && ctx.Err() == nil && !(f.size >= 0 && off == f.size) {
			f.cond.Wait()
		}
		written, done, ferr, file, size := f.written, f.done, f.err, f.rd, f.size
		f.mu.Unlock()
		if size >= 0 && off == size {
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

Replace `internal/cache/serve.go`:

```go
package cache

import (
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	// CacheHeader says how a request was answered; the formats set it on the
	// documents they render themselves.
	CacheHeader    = "X-KissMirror-Cache"
	immutableCache = "public, max-age=31536000, immutable"
	octetStream    = "application/octet-stream"
)

// clientClosedRequest is the status recorded for a client that went away
// before it was answered. Nothing is sent: there is nobody to send it to.
const clientClosedRequest = 499

// immutable reports whether objects of that kind never change once fetched
// (spec §6.2).
func immutable(k store.Kind) bool { return k == store.KindFile || k == store.KindMetadata }

// serveObject answers a request from the store (spec §6.7): Range support,
// the sha256 as ETag, conditional requests honoured. obj is handed to
// http.ServeContent as it is, an *os.File for the filesystem store, so that
// the bytes go out through sendfile.
func (e *Engine) serveObject(w http.ResponseWriter, r *http.Request, id store.ID, obj store.Object, m *store.Meta, res Result) Outcome {
	defer obj.Close()
	h := w.Header()
	h.Set("Content-Type", contentType(m.ContentType))
	h.Set("ETag", `"`+m.SHA256+`"`)
	h.Set(CacheHeader, string(res))
	var modified time.Time
	if immutable(m.Kind) {
		h.Set("Cache-Control", immutableCache)
	} else if t, err := http.ParseTime(m.LastModified); err == nil {
		modified = t // raw objects carry the upstream's Last-Modified and no Cache-Control
	}
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, "", modified, obj)
	e.stamps.Record(id, e.now())
	// http.ServeContent returns nothing, so a copy that failed halfway would
	// otherwise be recorded as a 200 with a short body — and the connection
	// kept alive, with the next response reading as the rest of this one. A
	// write that failed says so, and a 200 that sent fewer bytes than the
	// object holds is the same thing seen from the other side (a HEAD sends
	// none and is complete; a 206 sends the range it promised, and its own
	// short write is caught by the error).
	short := cw.status == http.StatusOK && r.Method != http.MethodHead && cw.n < m.Size
	return Outcome{
		Result: res, Status: cw.status, Upstream: id.Upstream, Bytes: cw.n,
		abort: cw.err != nil || short,
	}
}

// serveHeld answers from the store. ok is false when the object is not
// there after all.
func (e *Engine) serveHeld(w http.ResponseWriter, r *http.Request, id store.ID, res Result) (Outcome, bool) {
	obj, m, err := e.store.Open(r.Context(), id)
	if err != nil {
		return Outcome{}, false
	}
	return e.serveObject(w, r, id, obj, m, res), true
}

func contentType(ct string) string {
	if ct == "" {
		return octetStream
	}
	return ct
}

// Fail answers with an error status and a one-line body. The formats use it
// for the answers they write themselves, so that every answer carries the
// cache header and is counted the same way.
func Fail(w http.ResponseWriter, status int, res Result, upstream, msg string) Outcome {
	if res != "" { // an answer with no result (a 400, a 405) carries no cache header
		w.Header().Set(CacheHeader, string(res))
	}
	http.Error(w, msg, status)
	return Outcome{Result: res, Status: status, Upstream: upstream}
}

// refuseMethod answers 405 to anything but a GET or a HEAD, before the
// request reaches the store or an upstream. A refused method has no result:
// it is counted as a request and leaves the hit ratio alone.
func refuseMethod(w http.ResponseWriter, r *http.Request) (Outcome, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return Outcome{}, true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return Outcome{Status: http.StatusMethodNotAllowed}, false
}

// lastSegment is the file name of a key, what the deny list matches for a
// file (spec §6.5).
func lastSegment(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}
```

Replace `internal/cache/writer.go`:

```go
package cache

import (
	"io"
	"net/http"
)

// countingWriter records the status and the number of body bytes of a
// response. It implements io.ReaderFrom by handing the source to the
// underlying writer untouched, so that a cached file still reaches sendfile
// (spec §6.7): bytes are counted from what the writer reports, never by
// wrapping the file in a counting reader.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
	// err is the first failure the underlying writer reported. http.ServeContent
	// returns nothing, so this is the only way to know that a body did not
	// reach the client whole.
	err error
}

func (w *countingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	w.fail(err)
	return n, err
}

// ReadFrom keeps the fast path: the underlying writer sees the very reader
// it was given (an *os.File behind an *io.LimitedReader for a cached
// object) and can use sendfile.
func (w *countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	var n int64
	var err error
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
	}
	w.n += n
	w.fail(err)
	return n, err
}

// fail remembers the first write that did not go through.
func (w *countingWriter) fail(err error) {
	if err != nil && w.err == nil {
		w.err = err
	}
}

func (w *countingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache/file_test.go internal/cache/fill.go internal/cache/lookup_test.go internal/cache/serve.go internal/cache/serve_test.go internal/cache/writer.go
git commit -m "fix(cache): a reader is done once every declared byte is written; a hit whose copy failed is aborted"
```

---

### Task 2: Index: the index that may arrive late

Serving never needs the index (spec §2), so `serve` must not depend on `index.Open` succeeding at start. `index.Late` wraps an index that may not exist yet: it implements `cache.Indexer` (`Upsert`, `Delete` — dropped while there is no index) and `format.Lister` (`Names`, `Ready`); `Start` opens the index, retries every `RetryInterval` (30 s) while it cannot, and runs `Fill` — one `index.Rebuild` — when the index is not ready or was opened late (so that what was committed in the meantime is not lost until Plan D's reconcile); `Close` waits for its goroutines. It registers `kissmirror_index_rebuilds_total`. Plan D's rebuild worker takes `Fill` over.

**Files:**
- Create: `internal/index/late.go`
- Test: `internal/index/late_test.go`

**Interfaces:**
- Consumes: `index.Open`, `Rebuild`, `Ready`, `Names`, `Row` (Plan A); `store.Store`; `metrics.Registry`, `metrics.Events`.
- Produces: `var index.RetryInterval = 30 * time.Second`; `type Late struct{…}`; `NewLate(path string, st store.Store, log *slog.Logger, events *metrics.Events, reg *metrics.Registry, now func() time.Time) *Late`; `(*Late).Start(ctx)`, `Upsert(Row) error`, `Delete(repo, upstream, key string) error`, `Names(repo) ([]string, error)`, `Ready() bool`, `Fill(ctx)`, `Close()`.

- [ ] **Step 1: Write the failing tests**

Create `internal/index/late_test.go`:

```go
package index

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// shortRetry makes the retry ticker fire at once, so that no test waits on a
// clock. It is restored when the test ends.
func shortRetry(t *testing.T) {
	t.Helper()
	old := RetryInterval
	RetryInterval = time.Millisecond
	t.Cleanup(func() { RetryInterval = old })
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// newLate builds a Late over a store, with a path a test can make openable or
// not, and returns it with its registry.
func newLate(t *testing.T, path string, st store.Store) (*Late, *metrics.Registry) {
	t.Helper()
	reg := metrics.NewRegistry()
	l := NewLate(path, st, nil, metrics.NewEvents(), reg, time.Now)
	t.Cleanup(l.Close)
	return l, reg
}

// rebuildCount reads kissmirror_index_rebuilds_total out of the registry's
// text, which is the only way in: asking for the counter again would register
// it a second time.
func rebuildCount(t *testing.T, reg *metrics.Registry) int {
	t.Helper()
	var b strings.Builder
	if err := reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(b.String(), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok || name != "kissmirror_index_rebuilds_total" {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		return int(n)
	}
	return 0
}

// TestLateWithoutAnIndexDropsWrites: an index that cannot be opened must not
// keep the process from serving. Writes go nowhere, listings are empty, and
// Ready says so.
func TestLateWithoutAnIndexDropsWrites(t *testing.T) {
	st := newStore(t)
	// A directory where the file should be: Open cannot make a database of it,
	// and it is not the "unreadable file" case Open repairs by itself.
	dir := filepath.Join(t.TempDir(), "index.sqlite")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, _ := newLate(t, dir, st)
	l.Start(context.Background())

	if l.Ready() {
		t.Error("Ready without an index")
	}
	if err := l.Upsert(Row{Repo: "pypi", Upstream: "up", Key: "a"}); err != nil {
		t.Errorf("Upsert without an index: %v", err)
	}
	if err := l.Delete("pypi", "up", "a"); err != nil {
		t.Errorf("Delete without an index: %v", err)
	}
	names, err := l.Names("pypi")
	if err != nil || len(names) != 0 {
		t.Errorf("Names = %v, %v", names, err)
	}
}

// The heart of the ruling: an index that opens late missed every write since
// the process started, so it must be rebuilt even though the file on disk
// calls itself ready. Without that, everything committed during the outage
// stays out of the listing until a much later worker notices.
func TestLateOpenRebuildsEvenWhenTheIndexSaysItIsReady(t *testing.T) {
	shortRetry(t)
	st := newStore(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "index.sqlite")

	// An index that is already complete: built once, closed, left on disk.
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Rebuild(context.Background(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !first.Ready() {
		t.Fatal("the index did not become ready")
	}
	first.Close()

	// Put it aside and leave a directory in its place, which Open cannot make
	// a database of and does not replace by itself.
	aside := filepath.Join(dir, "aside")
	moveIndex(t, path, aside)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}

	l, reg := newLate(t, path, st)
	l.Start(context.Background())
	if l.Ready() {
		t.Fatal("the index opened although its path is a directory")
	}
	// An object committed during the outage: its Upsert goes nowhere.
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl"}, store.KindFile, "requests", "wheel")
	if err := l.Upsert(Row{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl", Name: "requests"}); err != nil {
		t.Fatal(err)
	}

	// The index arrives, ready and stale. The rebuild must run all the same.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	moveIndex(t, aside, path)

	eventually(t, "the late open", l.Ready)
	eventually(t, "the rebuild after the late open", func() bool { return rebuildCount(t, reg) == 1 })

	names, err := l.Names("pypi")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "requests" {
		t.Errorf("names %v: the object committed during the outage is missing", names)
	}
}

// moveIndex moves a SQLite database and whatever journal files it left.
func moveIndex(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(from + suffix); err != nil {
			continue
		}
		if err := os.Rename(from+suffix, to+suffix); err != nil {
			t.Fatal(err)
		}
	}
}

// An index that opens at once and is already complete is not rebuilt: a
// restart of a healthy instance must not walk the whole store.
func TestFillDoesNothingForAReadyIndex(t *testing.T) {
	st := newStore(t)
	path := filepath.Join(t.TempDir(), "index.sqlite")
	l, reg := newLate(t, path, st)
	l.Start(context.Background())
	eventually(t, "the first fill", func() bool { return rebuildCount(t, reg) == 1 })

	// A second Fill on the same, now ready, index does nothing.
	l.Fill(context.Background())
	if got := rebuildCount(t, reg); got != 1 {
		t.Errorf("%v rebuilds, want the one at start", got)
	}
}

// Close must wait for what Start began: a retry that opens an index after
// Close returned would leak a handle, and a rebuild would write to a database
// that is closing.
func TestCloseStopsTheRetry(t *testing.T) {
	shortRetry(t)
	st := newStore(t)
	blocked := filepath.Join(t.TempDir(), "blocked.sqlite")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	l := NewLate(blocked, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l.Start(context.Background())

	l.Close()
	// After Close the holder is empty and stays empty, however the retry was
	// scheduled: it can no longer install anything.
	l.mu.Lock()
	closed, ix := l.closed, l.ix
	l.mu.Unlock()
	if !closed || ix != nil {
		t.Fatalf("closed %v, index %v", closed, ix)
	}
	// A second Close is harmless, and so is a Start after one.
	l.Close()
	l.Start(context.Background())
	if l.Ready() {
		t.Error("a Start after Close opened an index")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/index/`
Expected: FAIL to build with `undefined: NewLate`.

- [ ] **Step 3: Write the implementation**

Create `internal/index/late.go`:

```go
package index

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// RetryInterval is how long Late waits before trying to open the index again.
// It is a variable so that a test can shorten it; nothing else changes it.
var RetryInterval = 30 * time.Second

// Late is the index as a running instance holds it: possibly absent, and
// possibly arriving later.
//
// Serving a page or a file never uses the index (spec §2), so a failure to
// open it must not keep the server from starting: it is reported, retried in
// the background until it opens, and the listings it backs answer empty in
// the meantime. Open already replaces a file it cannot read as a database;
// what is left here is a directory that is not writable, a lock held by
// another program, a full disk — conditions that pass.
//
// It satisfies cache.Indexer (Upsert, Delete) and the formats' Lister
// (Names, Ready). It lives here rather than in the command so that the
// workers of a later step — rebuild, reconcile, cleanup, statistics — can use
// the same "index that may arrive late" and the same counter.
type Late struct {
	path     string
	store    store.Store
	log      *slog.Logger
	events   *metrics.Events
	now      func() time.Time
	rebuilds *metrics.Counter

	mu sync.RWMutex
	ix *Index
	// dirty says that objects were committed while there was no index to
	// write them to, so what is on disk does not describe the store even if
	// the index calls itself ready. Every late open sets it: between the
	// failure at start and the open, every Upsert and every Delete was
	// dropped (they return nil on purpose — the index is a cache of the
	// sidecars), and only a rebuild can find those objects again.
	dirty bool
	// closed is set by Close under the mutex, so that a retry that wins the
	// race against a shutdown does not install an index nobody will close.
	closed bool

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewLate builds the index holder. Nothing is opened until Start.
func NewLate(path string, st store.Store, log *slog.Logger, events *metrics.Events, reg *metrics.Registry, now func() time.Time) *Late {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if now == nil {
		now = time.Now
	}
	l := &Late{path: path, store: st, log: log, events: events, now: now}
	if reg != nil {
		l.rebuilds = reg.Counter("kissmirror_index_rebuilds_total", "Index rebuilds that finished.")
	}
	return l
}

func (l *Late) get() *Index {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.ix
}

// Upsert and Delete are cache.Indexer: an index write that has nowhere to go
// is not an error, because the index is a cache of the sidecars and a rebuild
// will find the object again (spec §9.2).
func (l *Late) Upsert(row Row) error {
	if ix := l.get(); ix != nil {
		return ix.Upsert(row)
	}
	return nil
}

func (l *Late) Delete(repo, upstream, key string) error {
	if ix := l.get(); ix != nil {
		return ix.Delete(repo, upstream, key)
	}
	return nil
}

// Names and Ready are the formats' Lister. Without an index there is nothing
// to list, and Ready says so: a format that lists answers empty and tells the
// client not to store the answer (Plan C ruling 1).
func (l *Late) Names(repo string) ([]string, error) {
	if ix := l.get(); ix != nil {
		return ix.Names(repo)
	}
	return nil, nil
}

func (l *Late) Ready() bool {
	ix := l.get()
	return ix != nil && ix.Ready()
}

// Start opens the index and, once it is open, fills it in the background when
// it does not describe the store. It never blocks the caller for longer than
// one open, and everything it starts is finished by Close.
func (l *Late) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		cancel()
		return
	}
	l.cancel = cancel
	l.mu.Unlock()

	if err := l.open(false); err != nil {
		l.log.Error("the index could not be opened; listings stay empty until it is",
			"path", l.path, "retry", RetryInterval.String(), "err", err)
		l.event("warn", "the index could not be opened: listings stay empty until it is")
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			l.retry(ctx)
		}()
		return
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		l.Fill(ctx)
	}()
}

// open opens the index and installs it, unless Close already ran. A late open
// marks the holder dirty: the writes of everything committed while there was
// no index went nowhere.
func (l *Late) open(late bool) error {
	ix, err := Open(l.path)
	if err != nil {
		return err
	}
	if err := ix.Replaced(); err != nil {
		l.log.Warn("the index file could not be read and was replaced; its statistics are lost", "err", err)
		l.event("warn", "the index was replaced: its statistics are lost")
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		ix.Close()
		return nil
	}
	l.ix = ix
	if late {
		l.dirty = true
	}
	l.mu.Unlock()
	return nil
}

func (l *Late) retry(ctx context.Context) {
	t := time.NewTicker(RetryInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := l.open(true); err != nil {
				continue
			}
			if l.get() == nil {
				return // Close won the race
			}
			l.log.Info("the index was opened", "path", l.path)
			l.Fill(ctx)
			return
		}
	}
}

// Fill rebuilds the index from the store when it does not describe it: a new
// data directory, an index that was replaced, a rebuild that was interrupted,
// or an index that opened late and so missed every write since the process
// started. It is exported because the rebuild worker of a later step owns
// this call (Plan C ruling 1).
func (l *Late) Fill(ctx context.Context) {
	l.mu.Lock()
	ix, dirty := l.ix, l.dirty
	l.dirty = false
	l.mu.Unlock()
	if ix == nil || (ix.Ready() && !dirty) {
		return
	}
	n, err := ix.Rebuild(ctx, l.store, l.now())
	if ctx.Err() != nil {
		return // a shutdown, not a failure
	}
	if err != nil {
		l.log.Error("the index could not be rebuilt", "err", err)
		l.event("warn", "the index could not be rebuilt")
		return
	}
	if l.rebuilds != nil {
		l.rebuilds.Inc()
	}
	l.log.Info("the index was rebuilt from the store", "objects", n)
	l.event("info", "the index was rebuilt from the store")
}

// Close stops the background work and closes the index if it was ever opened.
// It waits: a retry that is in the middle of an open must not install a
// handle after the process decided to stop, and a rebuild must not write to a
// database that is closing.
func (l *Late) Close() {
	l.mu.Lock()
	l.closed = true
	cancel := l.cancel
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	l.wg.Wait()

	l.mu.Lock()
	ix := l.ix
	l.ix = nil
	l.mu.Unlock()
	if ix != nil {
		ix.Close()
	}
}

func (l *Late) event(level, message string) {
	if l.events != nil {
		l.events.Add(metrics.Event{Level: level, Message: message})
	}
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/index/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/index
git commit -m "feat(index): Late, the index that may arrive late"
```

---

### Task 3: Guides: types, registry, pages and text

The integration guides of spec §11.7 as a package the formats fill: `Data` (the instance as the client sees it, the repo, plain http or not, pinned or not), `Snippet` (a unit with a stable identifier — what the client matrix runs), `Guide`, `Template` (one per format and environment), the `Registry` (`Add`, `Envs`, `Render`, `Snippet`, `List`), `HostFrom` (`Host`, `X-Forwarded-Host`, `X-Forwarded-Proto`), the `/_guides/` index and guide pages (`html/template`, embedded CSS, inline copy buttons that fall back to selecting the text when `navigator.clipboard` is absent, a `Content-Security-Policy` of `default-src 'none'`, nothing external), and `Text`, the plain rendering `client-config` prints.

**Files:**
- Create: `internal/guides/guides.go`
- Create: `internal/guides/http.go`
- Create: `internal/guides/pages.tmpl`
- Create: `internal/guides/text.go`
- Test: `internal/guides/http_test.go`
- Test: `internal/guides/text_test.go`

**Interfaces:**
- Consumes: `config.Config`, `config.Repo`.
- Produces: `guides.Data{Host string; Repo *config.Repo; Insecure, Pinned bool}`; `Snippet{ID, Title, Lang, Body string}`; `Guide{Format, Env, Title, Purpose string; Snippets []Snippet; Check string; Pitfalls []string}`; `Template interface{ Env() string; Title() string; Render(Data) (Guide, error) }`; `Entry{Repo, Format, Env, Title string}`; `New() *Registry`; `(*Registry).Add(format string, t Template)`, `Envs(format) []string`, `Render(format, env string, d Data) (Guide, error)`, `Snippet(env, id string, d Data) (Snippet, error)`, `List(cfg *config.Config) []Entry`; `HostFrom(r *http.Request) string`, `DataFor(r, repo) Data`, `DataForHost(host string, repo *config.Repo) Data`; `const Path = "/_guides/"`; `Handler(reg *Registry, cfg *config.Config) http.Handler`; `Text(g Guide) string`.

- [ ] **Step 1: Write the failing tests**

Create `internal/guides/http_test.go`:

```go
package guides

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// fakeTemplate is a guide written by hand: the guides package cannot import a
// format (a format imports it), so its tests bring their own.
type fakeTemplate struct {
	env, title string
	body       string
	fail       bool
}

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return f.title }

func (f fakeTemplate) Render(d Data) (Guide, error) {
	if f.fail {
		return Guide{}, errBroken
	}
	return Guide{
		Purpose:  "Point " + f.env + " at " + d.Host + ".",
		Snippets: []Snippet{{ID: f.env + ".conf", Title: "Configuration", Lang: "ini", Body: f.body + "\nindex = " + d.Host + "/" + d.Repo.Name}},
		Check:    "curl -sI " + d.Host + "/" + d.Repo.Name + "/",
		Pitfalls: []string{"one pitfall <with markup>"},
	}, nil
}

var errBroken = &brokenError{}

type brokenError struct{}

func (*brokenError) Error() string { return "broken" }

func testRig(t *testing.T) (http.Handler, *config.Config) {
	t.Helper()
	cfg := &config.Config{Repos: []*config.Repo{
		{Name: "pkgs", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}},
		{Name: "tools", Format: config.FormatRaw},
	}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# <b>not markup</b>"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "wget", title: "wget", body: "# wget"})
	return Handler(reg, cfg), cfg
}

func get(t *testing.T, h http.Handler, path string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIndexListsEveryGuide(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	body := w.Body.String()
	for _, want := range []string{`href="/_guides/pkgs/curl"`, `href="/_guides/pkgs/wget"`, `href="/_guides/tools/curl"`, "client-config"} {
		if !strings.Contains(body, want) {
			t.Errorf("the index does not contain %q", want)
		}
	}
}

// Nothing is fetched from anywhere: the guides work in an air gap (§11.7).
func TestPagesLoadNothingExternal(t *testing.T) {
	h, _ := testRig(t)
	external := regexp.MustCompile(`(?i)(src|href)\s*=\s*"[a-z]+:`)
	for _, path := range []string{Path, Path + "pkgs/curl"} {
		w := get(t, h, path)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		if m := external.FindString(w.Body.String()); m != "" {
			t.Errorf("%s loads something external: %q", path, m)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
			t.Errorf("%s: policy %q", path, csp)
		}
	}
}

func TestGuidePage(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path+"pkgs/curl")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	body := w.Body.String()
	// The snippet is rendered for the host the client used.
	if !strings.Contains(body, "index = http://example.com/pkgs") {
		t.Errorf("the snippet is not rendered for this instance:\n%s", body)
	}
	// A snippet is text, never markup.
	if strings.Contains(body, "<b>not markup</b>") {
		t.Error("a snippet body must be escaped")
	}
	if !strings.Contains(body, "&lt;b&gt;not markup&lt;/b&gt;") {
		t.Errorf("the escaped snippet is missing:\n%s", body)
	}
	// Without script the plain <pre> stays selectable, so the buttons are
	// hidden until the inline script shows them.
	if !strings.Contains(body, `class="copy"`) || !strings.Contains(body, "hidden>") {
		t.Error("the copy buttons must be there and start hidden")
	}
	if !strings.Contains(body, "navigator.clipboard") {
		t.Error("the inline copy script is missing")
	}
	if !strings.Contains(body, `href="/_guides/"`) {
		t.Error("a guide links back to the index")
	}
}

// A reverse proxy in front decides what the client sees (§11.7).
func TestGuideUsesTheForwardedHost(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https")
	if !strings.Contains(w.Body.String(), "index = https://mirror.corp/pkgs") {
		t.Errorf("the forwarded host is not used:\n%s", w.Body.String())
	}
}

// Nothing decides yet which proxies are trusted, so X-Forwarded-Host is taken
// from anyone: a value that is not a host[:port] is ignored, and the guide
// keeps rendering the request's own Host. A junk header must never end up in
// a `trusted-host` line or in a command a user copies.
func TestGuideIgnoresAJunkForwardedHost(t *testing.T) {
	h, _ := testRig(t)
	for _, bad := range []string{
		"x; curl http://evil/", "mirror.corp/../evil", "mirror corp", `mirror"corp`, "",
		"mirror.corp\nX-Other: 1", strings.Repeat("a", 300),
	} {
		w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", bad)
		body := w.Body.String()
		if !strings.Contains(body, "index = http://example.com/pkgs") {
			t.Errorf("X-Forwarded-Host %q was not ignored:\n%s", bad, body)
		}
	}
	// A host name, an IP literal and a port are all still accepted.
	for _, good := range []string{"mirror.corp", "mirror.corp:8080", "10.0.0.1:8080", "[2001:db8::1]:8080"} {
		w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", good)
		if !strings.Contains(w.Body.String(), "index = http://"+good+"/pkgs") {
			t.Errorf("X-Forwarded-Host %q was refused:\n%s", good, w.Body.String())
		}
	}
}

func TestUnknownGuidesAre404(t *testing.T) {
	h, _ := testRig(t)
	for _, path := range []string{Path + "nope/curl", Path + "pkgs/nope", Path + "pkgs", Path + "pkgs/curl/extra", "/_guidesx"} {
		if w := get(t, h, path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, w.Code)
		}
	}
}

func TestTrailingSlashesAreAccepted(t *testing.T) {
	h, _ := testRig(t)
	if w := get(t, h, Path+"pkgs/curl/"); w.Code != http.StatusOK {
		t.Errorf("a trailing slash must reach the guide: status %d", w.Code)
	}
	w := get(t, h, strings.TrimSuffix(Path, "/"))
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != Path {
		t.Errorf("status %d, location %q", w.Code, w.Header().Get("Location"))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h, _ := testRig(t)
	r := httptest.NewRequest(http.MethodPost, Path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("status %d, allow %q", w.Code, w.Header().Get("Allow"))
	}
}

// A template that fails is a 404, not a 500 with its error in it: what went
// wrong is the operator's business, not the client's.
func TestBrokenTemplateIsNotLeaked(t *testing.T) {
	cfg := &config.Config{Repos: []*config.Repo{{Name: "pkgs", Format: config.FormatRaw}}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", fail: true})
	w := get(t, Handler(reg, cfg), Path+"pkgs/curl")
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "broken") {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
}

func TestIndexOfAnInstanceWithNoRepo(t *testing.T) {
	w := get(t, Handler(New(), &config.Config{}), Path)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No repository is enabled") {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
}

// Plain HTTP is a first-class way to run an instance, and navigator.clipboard
// does not exist outside a secure context: the copy button must fall back to
// selecting the snippet, not throw and stay on "Copy".
func TestCopyButtonWorksWithoutTheClipboardAPI(t *testing.T) {
	h, _ := testRig(t)
	page := get(t, h, Path+"pkgs/curl").Body.String()
	if !strings.Contains(page, "if (!navigator.clipboard)") {
		t.Error("the copy handler does not check for the clipboard API")
	}
	if !strings.Contains(page, "Press ctrl-C") || !strings.Contains(page, "selectNodeContents") {
		t.Errorf("the fallback does not select the snippet and say what to press:\n%s", page)
	}
}
```

Create `internal/guides/text_test.go`:

```go
package guides

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

func TestText(t *testing.T) {
	g := Guide{
		Format: "raw", Env: "curl", Title: "curl",
		Purpose:  "Download files through KissMirror.",
		Snippets: []Snippet{{ID: "curl", Title: "Download a file", Lang: "bash", Body: "curl -fLO http://m/tools/a.tgz"}},
		Check:    "curl -sI http://m/tools/a.tgz",
		Pitfalls: []string{"first", "second"},
	}
	out := Text(g)
	for _, want := range []string{
		"curl\n====\n",
		"Download files through KissMirror.",
		"Download a file  [curl]\n",
		"\ncurl -fLO http://m/tools/a.tgz\n", // flush left: it can be pasted
		"Check that traffic goes through KissMirror",
		"  - first\n  - second\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the text does not contain %q:\n%s", want, out)
		}
	}
	if strings.HasSuffix(out, "\n\n\n") {
		t.Errorf("the text ends with too many blank lines: %q", out[len(out)-6:])
	}
}

// A guide with nothing but a title must still render: a format may ship one
// before its prose is written.
func TestTextOfAnEmptyGuide(t *testing.T) {
	out := Text(Guide{Format: "raw", Env: "curl"})
	if out != "raw/curl\n========\n\n" {
		t.Fatalf("%q", out)
	}
}

func TestDataForHost(t *testing.T) {
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up"}}}
	d := DataForHost("http://localhost:8080/", repo)
	if d.Host != "http://localhost:8080" || !d.Insecure || d.Pinned {
		t.Errorf("%+v", d)
	}
	repo.Upstreams[0].Names = []string{"a/*"}
	if d := DataForHost("https://mirror.corp", repo); d.Insecure || !d.Pinned {
		t.Errorf("%+v", d)
	}
}

// HostFrom is what the guides put in every snippet, so a reverse proxy in
// front of the instance must be able to change it — the scheme on its own as
// well as the host, which is the common TLS-terminating setup.
func TestHostFrom(t *testing.T) {
	for _, tc := range []struct {
		name string
		tls  bool
		host string
		hdr  map[string]string
		want string
	}{
		{name: "plain", host: "mirror.corp:8080", want: "http://mirror.corp:8080"},
		{name: "tls", tls: true, host: "mirror.corp", want: "https://mirror.corp"},
		{
			name: "proto alone", host: "mirror.corp:8080",
			hdr:  map[string]string{"X-Forwarded-Proto": "https"},
			want: "https://mirror.corp:8080",
		},
		{
			name: "host alone", host: "10.0.0.7:8080",
			hdr:  map[string]string{"X-Forwarded-Host": "mirror.corp"},
			want: "http://mirror.corp",
		},
		{
			name: "both, first value of each", host: "10.0.0.7:8080",
			hdr:  map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-Host": "mirror.corp, inner"},
			want: "https://mirror.corp",
		},
		{
			name: "a proto nobody speaks is ignored", host: "mirror.corp",
			hdr:  map[string]string{"X-Forwarded-Proto": "gopher"},
			want: "http://mirror.corp",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/_guides/", nil)
			r.Host = tc.host
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			for k, v := range tc.hdr {
				r.Header.Set(k, v)
			}
			if got := HostFrom(r); got != tc.want {
				t.Errorf("HostFrom = %q, want %q", got, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/guides/`
Expected: FAIL to build with `undefined: Handler`, `undefined: Text` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/guides/guides.go`:

```go
// Package guides serves the integration guides of spec §11.7: how to point
// pip, uv, poetry, curl and the rest at this instance, generated with the
// instance's own URLs. The formats declare their guides as templates; this
// package renders them for a request, lists them, and lets the client matrix
// pull one snippet by identifier, rendered exactly as users see it.
package guides

import (
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/jonhicks/kissmirror/internal/config"
)

// Data is what a guide is rendered with: the instance as the client sees it,
// and the repo the guide is for.
type Data struct {
	Host     string       // scheme://host[:port], no trailing slash
	Repo     *config.Repo // the repo the guide is for
	Insecure bool         // plain http: pip needs trusted-host, uv allow-insecure-host
	Pinned   bool         // the repo pins names to an internal upstream: lead with the single-index setup
}

// Snippet is one unit of a guide: something to copy, run by the client
// matrix under its identifier (spec §11.7 and §13.1).
type Snippet struct {
	ID    string // stable identifier, unique within a guide: "pip.conf", "uv.env", ...
	Title string
	Lang  string // "ini", "toml", "bash", "dockerfile", "yaml", "groovy": a hint for display
	Body  string // rendered for Data
}

// Guide is one rendered guide: one environment of one repo.
type Guide struct {
	Format   string // "pypi", "raw"
	Env      string // "pip", "uv", ...
	Title    string
	Purpose  string    // one line
	Snippets []Snippet // in the order to show them
	Check    string    // how to see that traffic goes through KissMirror
	Pitfalls []string
}

// Template renders a guide for one environment. A format ships one per
// environment it supports (spec §11.7).
type Template interface {
	Env() string
	Title() string
	Render(d Data) (Guide, error)
}

// Entry is one line of the guides index.
type Entry struct {
	Repo, Format, Env, Title string
}

// Registry holds the templates of every format.
type Registry struct {
	mu    sync.RWMutex
	byFmt map[string][]Template
}

func New() *Registry { return &Registry{byFmt: map[string][]Template{}} }

// Add registers a template for a format. Registering an environment twice
// for one format is a programming error.
func (r *Registry) Add(format string, t Template) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, have := range r.byFmt[format] {
		if have.Env() == t.Env() {
			panic(fmt.Sprintf("guides: %s/%s registered twice", format, t.Env()))
		}
	}
	r.byFmt[format] = append(r.byFmt[format], t)
}

// Envs lists the environments of a format, in registration order.
func (r *Registry) Envs(format string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.byFmt[format]))
	for _, t := range r.byFmt[format] {
		out = append(out, t.Env())
	}
	return out
}

// Render renders the guide of one environment of a format.
func (r *Registry) Render(format, env string, d Data) (Guide, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, t := range r.byFmt[format] {
		if t.Env() == env {
			g, err := t.Render(d)
			if err != nil {
				return Guide{}, fmt.Errorf("guides: %s/%s: %w", format, env, err)
			}
			g.Format, g.Env, g.Title = format, env, t.Title()
			return g, nil
		}
	}
	return Guide{}, fmt.Errorf("guides: no guide %s/%s", format, env)
}

// Snippet renders one snippet of one guide of a repo, by identifier: what the
// client matrix runs.
func (r *Registry) Snippet(env, id string, d Data) (Snippet, error) {
	if d.Repo == nil {
		return Snippet{}, fmt.Errorf("guides: no repo")
	}
	g, err := r.Render(d.Repo.Format, env, d)
	if err != nil {
		return Snippet{}, err
	}
	for _, s := range g.Snippets {
		if s.ID == id {
			return s, nil
		}
	}
	return Snippet{}, fmt.Errorf("guides: %s/%s has no snippet %q", d.Repo.Format, env, id)
}

// List is the guides index: every environment of every enabled repo, by repo
// name then registration order.
func (r *Registry) List(cfg *config.Config) []Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Entry
	for _, repo := range cfg.Repos {
		for _, t := range r.byFmt[repo.Format] {
			out = append(out, Entry{Repo: repo.Name, Format: repo.Format, Env: t.Env(), Title: t.Title()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}

// forwardedHostRE is what a reverse proxy may legitimately put in
// X-Forwarded-Host: a host name or an IP literal, with an optional port.
// Letters, digits, ".", "-", ":", "[" and "]" and nothing else — no space, no
// ";", no "/", no quote — so that a junk header can never turn a guide's
// `trusted-host` line or its URLs into something else. Anything the pattern
// refuses falls back to the request's own Host, as X-Forwarded-Proto already
// falls back to http/https.
var forwardedHostRE = regexp.MustCompile(`^[A-Za-z0-9.\-:\[\]]{1,255}$`)

// HostFrom is the instance as the client sees it: the request's Host, or
// what a reverse proxy in front says (X-Forwarded-Host, X-Forwarded-Proto).
// Both headers are taken from anyone — there is no trusted_proxies setting
// yet — so both are checked against what they are allowed to be.
func HostFrom(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); p == "http" || p == "https" {
		scheme = p
	}
	host := r.Host
	if h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); forwardedHostRE.MatchString(h) {
		host = h
	}
	return scheme + "://" + host
}

// DataFor is the Data of a repo for a request.
func DataFor(r *http.Request, repo *config.Repo) Data {
	return DataForHost(HostFrom(r), repo)
}

// DataForHost is DataFor without a request: what `kissmirror client-config`
// renders with, where the host comes from --host or from `listen`.
func DataForHost(host string, repo *config.Repo) Data {
	host = strings.TrimSuffix(host, "/")
	pinned := false
	for _, up := range repo.Upstreams {
		if len(up.Names) > 0 {
			pinned = true
		}
	}
	return Data{Host: host, Repo: repo, Insecure: strings.HasPrefix(host, "http://"), Pinned: pinned}
}
```

Create `internal/guides/http.go`:

```go
package guides

import (
	_ "embed"
	"html/template"
	"io"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
)

// Path is where the guides are served (spec §11.7). The handler matches the
// whole request path, so that the links it writes need no other prefix.
const Path = "/_guides/"

//go:embed pages.tmpl
var pagesTmpl string

// pages holds the index and the guide page. Like the dashboard, they embed
// their CSS and their few lines of script and load nothing from anywhere:
// an instance in an air gap renders them whole (spec §11.7).
var pages = template.Must(template.New("pages").Parse(pagesTmpl))

// contentSecurityPolicy says what the page may load: its own inline style and
// script, and nothing else. It is the machine-readable form of "works in an
// air gap", and it is what would catch an external resource slipping in.
const contentSecurityPolicy = "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"

// indexPage and its parts are what the index template is rendered with.
type indexPage struct{ Repos []indexRepo }

type indexRepo struct {
	Name, Format string
	Envs         []indexEnv
}

type indexEnv struct{ Env, Title, URL string }

// guidePage is what the guide template is rendered with.
type guidePage struct {
	Repo     string
	IndexURL string
	Guide    Guide
}

// Handler serves GET /_guides/ (the index) and GET /_guides/<repo>/<env>
// (one guide), rendered for the host the client used.
func Handler(reg *Registry, cfg *config.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, Path)
		if !ok {
			// /_guides without the trailing slash: the index lives at Path.
			if r.URL.Path == strings.TrimSuffix(Path, "/") {
				http.Redirect(w, r, Path, http.StatusMovedPermanently)
				return
			}
			notFound(w)
			return
		}
		switch rest = strings.Trim(rest, "/"); {
		case rest == "":
			render(w, "index", buildIndex(reg, cfg))
		default:
			repoName, env, found := strings.Cut(rest, "/")
			repo := cfg.Repo(repoName)
			if !found || env == "" || strings.Contains(env, "/") || repo == nil {
				notFound(w)
				return
			}
			g, err := reg.Render(repo.Format, env, DataFor(r, repo))
			if err != nil {
				// Either the environment is unknown or its template is
				// broken; the client is told nothing about which.
				notFound(w)
				return
			}
			render(w, "guide", guidePage{Repo: repo.Name, IndexURL: Path, Guide: g})
		}
	})
}

// buildIndex lists every environment of every enabled repo, in the order of
// Registry.List.
func buildIndex(reg *Registry, cfg *config.Config) indexPage {
	var page indexPage
	for _, e := range reg.List(cfg) {
		if n := len(page.Repos); n > 0 && page.Repos[n-1].Name == e.Repo {
			page.Repos[n-1].Envs = append(page.Repos[n-1].Envs, envEntry(e))
			continue
		}
		page.Repos = append(page.Repos, indexRepo{Name: e.Repo, Format: e.Format, Envs: []indexEnv{envEntry(e)}})
	}
	return page
}

func envEntry(e Entry) indexEnv {
	return indexEnv{Env: e.Env, Title: e.Title, URL: Path + e.Repo + "/" + e.Env}
}

// render writes one page. The template is executed into memory first: a
// failure halfway would otherwise leave half a page under a 200.
func render(w http.ResponseWriter, name string, data any) {
	var b strings.Builder
	if err := pages.ExecuteTemplate(&b, name, data); err != nil {
		http.Error(w, "the guide could not be rendered", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("Cache-Control", "no-cache")
	io.WriteString(w, b.String())
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "no such guide; see "+Path, http.StatusNotFound)
}
```

Create `internal/guides/pages.tmpl`:

```
{{define "head" -}}
<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.}} — KissMirror</title>
<style>
:root { color-scheme: light dark; --fg: #1a1a1a; --bg: #fff; --muted: #5b5b5b; --line: #d8d8d8; --code-bg: #f4f4f4; --accent: #0b5fa5; }
@media (prefers-color-scheme: dark) {
  :root { --fg: #e6e6e6; --bg: #17181a; --muted: #a0a0a0; --line: #34363a; --code-bg: #202226; --accent: #79b8ff; }
}
* { box-sizing: border-box; }
body { margin: 0 auto; max-width: 52rem; padding: 2rem 1rem 4rem; background: var(--bg); color: var(--fg);
       font: 16px/1.55 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; }
a { color: var(--accent); }
h1 { font-size: 1.6rem; margin: 0 0 .25rem; }
h2 { font-size: 1.1rem; margin: 2rem 0 .5rem; }
p.lead { color: var(--muted); margin: 0 0 1.5rem; }
nav { margin-bottom: 1.5rem; font-size: .9rem; }
ul { padding-left: 1.2rem; }
li { margin: .3rem 0; }
.repo { border-top: 1px solid var(--line); padding-top: 1rem; margin-top: 1.5rem; }
.repo h2 { margin-top: 0; }
.tag { color: var(--muted); font-size: .85rem; font-weight: normal; }
.snippet { border: 1px solid var(--line); border-radius: 6px; overflow: hidden; margin-bottom: 1rem; }
.snippet header { display: flex; align-items: center; justify-content: space-between; gap: 1rem;
                  padding: .4rem .7rem; background: var(--code-bg); border-bottom: 1px solid var(--line); font-size: .9rem; }
.snippet .id { color: var(--muted); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .8rem; }
pre { margin: 0; padding: .8rem; overflow-x: auto; background: var(--code-bg); }
code, pre { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: .86rem; }
button.copy { font: inherit; font-size: .8rem; padding: .15rem .6rem; cursor: pointer;
              color: var(--fg); background: var(--bg); border: 1px solid var(--line); border-radius: 4px; }
footer { margin-top: 3rem; border-top: 1px solid var(--line); padding-top: 1rem; color: var(--muted); font-size: .85rem; }
</style>
{{- end}}

{{define "index" -}}
{{template "head" "Integration guides"}}
<h1>Integration guides</h1>
<p class="lead">How to point your tools at this KissMirror instance. Every snippet below is written with this
instance's own address, so it can be copied as it is.</p>
{{if not .Repos}}<p>No repository is enabled on this instance.</p>{{end}}
{{range .Repos}}
<section class="repo">
  <h2>{{.Name}} <span class="tag">{{.Format}}</span></h2>
  <ul>
    {{range .Envs}}<li><a href="{{.URL}}">{{.Title}}</a></li>{{end}}
  </ul>
</section>
{{end}}
<footer>The same guides are printed by <code>kissmirror client-config &lt;repo&gt; --env &lt;name&gt;</code>.</footer>
{{- end}}

{{define "guide" -}}
{{template "head" .Guide.Title}}
<nav><a href="{{.IndexURL}}">← all guides</a></nav>
<h1>{{.Guide.Title}}</h1>
<p class="lead">{{.Repo}} <span class="tag">({{.Guide.Format}})</span> — {{.Guide.Purpose}}</p>
{{range $i, $s := .Guide.Snippets}}
<div class="snippet">
  <header>
    <span>{{$s.Title}} <span class="id">{{$s.ID}}</span></span>
    <button class="copy" type="button" data-for="snippet-{{$i}}" hidden>Copy</button>
  </header>
  <pre id="snippet-{{$i}}"><code>{{$s.Body}}</code></pre>
</div>
{{end}}
<h2>Check that traffic goes through KissMirror</h2>
<pre><code>{{.Guide.Check}}</code></pre>
{{if .Guide.Pitfalls}}
<h2>Pitfalls</h2>
<ul>{{range .Guide.Pitfalls}}<li>{{.}}</li>{{end}}</ul>
{{end}}
<footer>Printed by <code>kissmirror client-config {{.Repo}} --env {{.Guide.Env}}</code>.</footer>
<script>
// Without script the plain <pre> stays selectable, so the buttons only
// appear once this ran.
function select(pre) {
  var r = document.createRange();
  r.selectNodeContents(pre);
  var s = window.getSelection();
  s.removeAllRanges();
  s.addRange(r);
}
document.querySelectorAll("button.copy").forEach(function (b) {
  b.hidden = false;
  b.addEventListener("click", function () {
    var pre = document.getElementById(b.dataset.for);
    // navigator.clipboard exists only in a secure context, and plain HTTP is
    // a first-class way to run this — the guides have a variant for it. So
    // when there is no clipboard, the snippet is selected instead and the
    // button says what to press. Nothing here throws either way.
    if (!navigator.clipboard) {
      select(pre);
      b.textContent = "Press ctrl-C";
      return;
    }
    navigator.clipboard.writeText(pre.innerText).then(function () {
      b.textContent = "Copied";
      setTimeout(function () { b.textContent = "Copy"; }, 1200);
    }, function () {
      select(pre);
      b.textContent = "Press ctrl-C";
    });
  });
});
</script>
{{- end}}
```

Create `internal/guides/text.go`:

```go
package guides

import (
	"strings"
)

// Text renders a guide as the plain text `kissmirror client-config` prints
// (spec §11.2): the same content as the page, in a terminal.
//
// Snippet bodies are written flush left and never indented or decorated, so
// that a user can select one and paste it without cleaning it up first; the
// headings around them are what makes the shape readable.
func Text(g Guide) string {
	var b strings.Builder
	title := g.Title
	if title == "" {
		title = g.Format + "/" + g.Env
	}
	heading(&b, title, '=')
	if g.Purpose != "" {
		b.WriteString(g.Purpose)
		b.WriteString("\n\n")
	}
	for _, s := range g.Snippets {
		heading(&b, s.Title+"  ["+s.ID+"]", '-')
		b.WriteString(s.Body)
		b.WriteString("\n\n")
	}
	if g.Check != "" {
		heading(&b, "Check that traffic goes through KissMirror", '-')
		b.WriteString(g.Check)
		b.WriteString("\n\n")
	}
	if len(g.Pitfalls) > 0 {
		heading(&b, "Pitfalls", '-')
		for _, p := range g.Pitfalls {
			b.WriteString("  - ")
			b.WriteString(p)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// heading writes a title underlined with rule, the way a plain-text document
// marks a section without any markup to read.
func heading(b *strings.Builder, title string, rule byte) {
	b.WriteString(title)
	b.WriteByte('\n')
	// The rule counts runes, not bytes: an accented title is underlined to
	// its own width, which is what a translation needs.
	b.WriteString(strings.Repeat(string(rule), len([]rune(title))))
	b.WriteString("\n\n")
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/guides/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/guides
git commit -m "feat(guides): guide types, the registry, the /_guides/ pages and the text rendering"
```

---

### Task 4: PyPI: the format interface, name normalisation, the page model and content negotiation

`internal/format` is what the server sees of a format. `internal/format/pypi` starts with the pure parts: PEP 503 normalisation (lower case, runs of `-`, `_`, `.` become `-`), the page model (`File` with hashes, `requires-python`, yanked, core metadata as a boolean or hashes, size, upload time, GPG flag; `Page` keeps the original JSON document of a JSON upstream so that unknown fields pass through), and PEP 691 negotiation with q-values: JSON, HTML v1 and plain `text/html` are three outputs so that pip 9 gets `text/html` and PEP 691 clients the type they asked for; ties go to HTML; nothing acceptable is 406.

**Files:**
- Create: `internal/format/format.go`
- Create: `internal/format/pypi/normalize.go`
- Create: `internal/format/pypi/model.go`
- Create: `internal/format/pypi/accept.go`
- Test: `internal/format/pypi/normalize_test.go`
- Test: `internal/format/pypi/model_test.go`
- Test: `internal/format/pypi/accept_test.go`

**Interfaces:**
- Consumes: `cache.Engine` and friends (Plan B), `guides.Template` (Task 3), `config.Repo`.
- Produces: `format.Lister interface{ Names(repo string) ([]string, error); Ready() bool }`; `format.Deps{Engine *cache.Engine; Index Lister; Logger *slog.Logger; Events *metrics.Events; Now func() time.Time}`; `format.Format interface{ Name() string; Handler(repo *config.Repo) http.Handler; PackageName(key string) string; Guides() []guides.Template }`. `pypi.Normalize(name) string`, `IsNormalized(name) bool`; `MetadataRef{Hashes map[string]string}` (present with no hash when empty), `File{Filename, URL string; Hashes map[string]string; RequiresPython string; Yanked bool; YankedReason string; CoreMetadata *MetadataRef; Size int64; UploadTime string; GPGSig *bool}` with `Hash() (name, value string)` (sha256 preferred, validated tokens only); `PageMeta`, `Page{Name string; Files []File; JSON json.RawMessage; Meta PageMeta; Versions []string}` with `FromJSON()`, `Find(filename) (File, bool)`; `const UpstreamAccept` (the §8.3 Accept header); `type Output` (`OutputHTML`, `OutputHTMLv1`, `OutputJSON`) with `ContentType()`, `IsJSON()`, `String()`; `Negotiate(accept string) (Output, bool)`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/pypi/normalize_test.go`:

```go
package pypi

import "testing"

func TestNormalizeIsPEP503(t *testing.T) {
	cases := map[string]string{
		"requests":               "requests",
		"Django":                 "django",
		"zope.interface":         "zope-interface",
		"backports_abc":          "backports-abc",
		"a.-_b":                  "a-b",
		"Twisted--Core":          "twisted-core",
		"":                       "",
		"...":                    "-",
		"ruamel.yaml.clib":       "ruamel-yaml-clib",
		"typing_extensions":      "typing-extensions",
		"OPENTELEMETRY_SDK.Test": "opentelemetry-sdk-test",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeIsIdempotent(t *testing.T) {
	for _, in := range []string{"Zope.Interface", "a__b", "---", "x", "A-.-B"} {
		once := Normalize(in)
		if twice := Normalize(once); twice != once {
			t.Errorf("Normalize(%q) = %q, then %q", in, once, twice)
		}
		if !IsNormalized(once) {
			t.Errorf("IsNormalized(Normalize(%q)) is false for %q", in, once)
		}
	}
}

func TestIsNormalizedAgreesWithNormalize(t *testing.T) {
	for _, in := range []string{"requests", "Django", "a.b", "a_b", "a--b", "a-b", "", "-", "a-b-c", "ä"} {
		if got, want := IsNormalized(in), Normalize(in) == in; got != want {
			t.Errorf("IsNormalized(%q) = %v, Normalize gives %q", in, got, Normalize(in))
		}
	}
}
```

Create `internal/format/pypi/model_test.go`:

```go
package pypi

import "testing"

func TestFileHashPrefersSHA256(t *testing.T) {
	f := File{Hashes: map[string]string{"md5": "bb", "sha256": "aa", "blake2b": "cc"}}
	if n, v := f.Hash(); n != "sha256" || v != "aa" {
		t.Errorf("Hash = %q, %q", n, v)
	}
	// Without sha256, the first name in order, so that two renderings agree.
	f = File{Hashes: map[string]string{"md5": "bb", "blake2b": "cc"}}
	if n, v := f.Hash(); n != "blake2b" || v != "cc" {
		t.Errorf("Hash = %q, %q", n, v)
	}
	if n, _ := (File{}).Hash(); n != "" {
		t.Error("a file with no hash gave one")
	}
	// A value that cannot go into a URL fragment is not a hash.
	f = File{Hashes: map[string]string{"sha256": "aa bb", "md5": "cc"}}
	if n, v := f.Hash(); n != "md5" || v != "cc" {
		t.Errorf("Hash = %q, %q: an unusable value was used", n, v)
	}
}

func TestIsHashToken(t *testing.T) {
	cases := map[string]bool{
		"sha256": true, "aa00-bb_cc.dd": true, "": false, "a b": false,
		"a%20": false, `a"b`: false, "a#b": false, "a/b": false,
	}
	for in, want := range cases {
		if got := isHashToken(in); got != want {
			t.Errorf("isHashToken(%q) = %v", in, got)
		}
	}
}

func TestPageFindIsExact(t *testing.T) {
	p := &Page{Files: []File{{Filename: "A-1.whl"}, {Filename: "a-1.whl"}}}
	f, ok := p.Find("a-1.whl")
	if !ok || f.Filename != "a-1.whl" {
		t.Errorf("Find = %+v, %v", f, ok)
	}
	if _, ok := p.Find("A-1.WHL"); ok {
		t.Error("Find folded case: a file name is part of a hash-checked identity")
	}
	if _, ok := p.Find("absent"); ok {
		t.Error("Find invented a file")
	}
}

func TestIsJSONContentType(t *testing.T) {
	cases := map[string]bool{
		mediaJSON:                     true,
		mediaJSON + "; charset=utf-8": true,
		"application/json":            true,
		"APPLICATION/JSON":            true,
		"application/vnd.x+json":      true,
		mediaHTMLv1:                   false,
		"text/html; charset=utf-8":    false,
		"":                            false,
		"application/octet-stream":    false,
	}
	for in, want := range cases {
		if got := isJSONContentType(in); got != want {
			t.Errorf("isJSONContentType(%q) = %v", in, got)
		}
	}
}

func TestFromJSONTellsTheParsersApart(t *testing.T) {
	if (&Page{}).FromJSON() {
		t.Error("a page with no document says it came from JSON")
	}
	if !(&Page{JSON: []byte("{}")}).FromJSON() {
		t.Error("a page with a document says it did not")
	}
}
```

Create `internal/format/pypi/accept_test.go`:

```go
package pypi

import "testing"

func TestNegotiate(t *testing.T) {
	cases := []struct {
		accept string
		want   Output
		ok     bool
	}{
		{"", OutputHTML, true},
		{"   ", OutputHTML, true},
		{"*/*", OutputHTML, true},
		{"text/html", OutputHTML, true},
		{"text/*", OutputHTML, true},
		{mediaJSON, OutputJSON, true},
		{mediaHTMLv1, OutputHTMLv1, true},
		// Both PEP 691 types are application/*: the tie goes to HTML, like
		// every other tie.
		{"application/*", OutputHTMLv1, true},
		// pip sends the three, JSON first: JSON wins.
		{mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, text/html;q=0.01", OutputJSON, true},
		// The same q everywhere gives HTML, which every installer reads.
		{mediaJSON + ", text/html", OutputHTML, true},
		// An explicit refusal of JSON.
		{mediaJSON + ";q=0, text/html", OutputHTML, true},
		{"text/html;q=0.5, " + mediaJSON + ";q=0.9", OutputJSON, true},
		// Nothing acceptable.
		{"application/xml", OutputHTML, false},
		{"text/html;q=0", OutputHTML, false},
		{"*/*;q=0", OutputHTML, false},
		// A wildcard is less specific than an exact refusal.
		{"*/*, " + mediaJSON + ";q=0", OutputHTML, true},
		// Nonsense is treated as no header rather than as a refusal.
		{",,,", OutputHTML, true},
		{";;;", OutputHTML, true},
		// Case and spacing are not significant.
		{"TEXT/HTML ; Q=1.0", OutputHTML, true},
		{"  " + mediaJSON + "  ", OutputJSON, true},
	}
	for _, c := range cases {
		got, ok := Negotiate(c.accept)
		if got != c.want || ok != c.ok {
			t.Errorf("Negotiate(%q) = %v, %v; want %v, %v", c.accept, got, ok, c.want, c.ok)
		}
	}
}

func TestOutputContentType(t *testing.T) {
	if got := OutputHTML.ContentType(); got != htmlCharset {
		t.Errorf("html content type = %q", got)
	}
	if got := OutputHTMLv1.ContentType(); got != mediaHTMLv1 {
		t.Errorf("html v1 content type = %q", got)
	}
	if got := OutputJSON.ContentType(); got != mediaJSON {
		t.Errorf("json content type = %q", got)
	}
	if !OutputJSON.IsJSON() || OutputHTMLv1.IsJSON() {
		t.Error("IsJSON does not tell the two apart")
	}
	if OutputJSON.String() != "json" || OutputHTMLv1.String() != "html-v1" || OutputHTML.String() != "html" {
		t.Error("the output names are not the ones the cache keys on")
	}
}

func TestUpstreamAcceptPrefersJSON(t *testing.T) {
	// What KissMirror sends upstream must itself negotiate to JSON, or a
	// mirror of a mirror would settle on HTML and lose PEP 700.
	if got, ok := Negotiate(UpstreamAccept); !ok || got != OutputJSON {
		t.Errorf("UpstreamAccept negotiates to %v, %v", got, ok)
	}
}

func TestParseQ(t *testing.T) {
	cases := map[string]int{"1": 1000, "1.0": 1000, "0.5": 500, "0.001": 1, "0": 0, "x": 0, "-1": 0, "2": 1000}
	for in, want := range cases {
		if got := parseQ(in); got != want {
			t.Errorf("parseQ(%q) = %d, want %d", in, got, want)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/pypi/`
Expected: FAIL to build with `undefined: Normalize`, `undefined: Negotiate` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/format/format.go`:

```go
// Package format is what a repository format looks like to the server: an
// HTTP handler per repo, the package name of a key for the index, and the
// integration guides of spec §11.7. Formats never see the filesystem
// (spec §12): they talk to the cache engine only.
package format

import (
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
```

Create `internal/format/pypi/normalize.go`:

```go
// Package pypi is the PyPI repository format of spec §8.2–8.4: the simple
// endpoints, the two page parsers, the model, the renderers, content
// negotiation, the file lookup and the integration guides.
//
// The package understands the minimum and passes the rest through (spec §2):
// a page from a JSON upstream is re-rendered from the document the upstream
// sent, with only the file URLs rewritten, so that a field a future PEP adds
// keeps working without a release of KissMirror.
package pypi

import "strings"

// Normalize is the PEP 503 normalisation of a project name: runs of '-', '_'
// and '.' become a single '-', and ASCII letters are lower-cased.
//
// Only ASCII is lower-cased. Project names are ASCII by PEP 508, and a
// Unicode fold would map some runes to several runes, which would make the
// function non-idempotent on names it has no business rewriting.
func Normalize(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	dash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' || c == '_' || c == '.' {
			if !dash {
				b.WriteByte('-')
				dash = true
			}
			continue
		}
		dash = false
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// IsNormalized reports whether a name is already its own normal form. It is
// what decides between serving a page and answering the 301 of spec §8.2, so
// it does the work without allocating.
func IsNormalized(name string) bool {
	dash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '_' || c == '.':
			return false
		case 'A' <= c && c <= 'Z':
			return false
		case c == '-':
			if dash {
				return false
			}
			dash = true
		default:
			dash = false
		}
	}
	return true
}
```

Create `internal/format/pypi/model.go`:

```go
package pypi

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// MetadataRef is what a file says about its PEP 658 core metadata: that it
// exists, and the hashes of it when the upstream gives them. A nil
// *MetadataRef means the upstream advertises none, and KissMirror then
// advertises none either (spec §8.3).
type MetadataRef struct {
	Hashes map[string]string // may be empty: "true" with no hash
}

// File is one distribution file of a project page.
type File struct {
	Filename       string
	URL            string // absolute, resolved against the page's own URL
	Hashes         map[string]string
	RequiresPython string
	Yanked         bool
	YankedReason   string
	CoreMetadata   *MetadataRef
	Size           int64  // PEP 700; 0 when unknown
	UploadTime     string // PEP 700, RFC 3339; "" when unknown
	GPGSig         *bool  // nil when the upstream says nothing

	// raw is the file's own object as the JSON upstream sent it. Rendering a
	// page for a JSON client starts from it, so that fields this version does
	// not know survive (spec §2). It is nil for a page parsed from HTML.
	raw json.RawMessage
}

// Hash is what the link fragment carries: sha256 when the upstream gives
// one, else the first hash it gives, by name, so that two renderings of one
// page agree.
func (f File) Hash() (name, value string) {
	if v, ok := f.Hashes["sha256"]; ok && isHashToken(v) {
		return "sha256", v
	}
	for _, n := range sortedHashNames(f.Hashes) {
		if isHashToken(n) && isHashToken(f.Hashes[n]) {
			return n, f.Hashes[n]
		}
	}
	return "", ""
}

// isHashToken reports whether a hash name or value can go into a URL
// fragment and an HTML attribute as it stands. An upstream that writes
// anything else — a percent sign, a space, a quote — is not describing a
// hash, and a link built from it would be a link no client can parse.
func isHashToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.' || c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// sortedHashNames orders hash names so that a page renders the same way
// twice: Go's map iteration does not.
func sortedHashNames(h map[string]string) []string {
	out := make([]string, 0, len(h))
	for n := range h {
		out = append(out, n)
	}
	// Small maps: an insertion sort avoids pulling in sort for three entries.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// PageMeta is the `meta` object of a PEP 691 page. Only the API version is
// modelled; the rest of the document travels untouched.
type PageMeta struct {
	APIVersion string
}

// Page is a parsed project page.
type Page struct {
	// Name is the project the page is rendered for. The parsers set it from
	// the document (or leave it empty for HTML); the handler overwrites it
	// with the requested, normalised project before rendering, because the
	// rendered links carry it and an upstream must not choose it.
	Name     string
	Files    []File   // in the upstream's order
	Meta     PageMeta // the `meta` object, or the repository-version of an HTML page
	Versions []string // PEP 700; nil for an HTML upstream

	// JSON is the document a JSON upstream sent, kept whole. It is nil for a
	// page parsed from HTML, which is what tells the renderers which of the
	// two JSON outputs of spec §8.3 to produce.
	JSON json.RawMessage
}

// FromJSON reports whether the page came from a JSON upstream, and therefore
// carries a document to re-render from.
func (p *Page) FromJSON() bool { return p.JSON != nil }

// Find returns the file of that name. Filenames are compared exactly: a
// distribution file name is part of its hash-checked identity, and folding
// case here would let one name resolve to another file (spec §8.4).
func (p *Page) Find(filename string) (File, bool) {
	for _, f := range p.Files {
		if f.Filename == filename {
			return f, true
		}
	}
	return File{}, false
}

// isJSONContentType reports whether a stored page body is JSON, which is what
// decides the parser (spec §8.3: the response's content type decides).
func isJSONContentType(ct string) bool {
	t := ct
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = t[:i]
	}
	t = strings.ToLower(strings.TrimSpace(t))
	return t == mediaJSON || t == "application/json" || strings.HasSuffix(t, "+json")
}

// errNoFileURL marks an entry that points at no file of its own: a JSON entry
// with no `url`, an anchor whose href is only a fragment or only a query. Such
// a reference resolves to the page itself, which is on the upstream's host and
// therefore passes Filter — and a miss would then download the page and store
// it under a wheel's name. An upstream is trusted, but a broken page must
// degrade to "that file is absent", never to a document served as a
// distribution.
var errNoFileURL = errors.New("pypi: a file entry points at no file")

// resolveFileURL resolves a file reference against the page's own URL and
// refuses the two ways an entry can end up naming the page itself.
func resolveFileURL(base, ref *url.URL) (*url.URL, error) {
	if ref.Path == "" {
		return nil, errNoFileURL
	}
	abs := base.ResolveReference(ref)
	if base != nil && abs.Host == base.Host && abs.Path == base.Path {
		return nil, errNoFileURL
	}
	return abs, nil
}
```

Create `internal/format/pypi/accept.go`:

```go
package pypi

import (
	"strconv"
	"strings"
)

// The three media types of PEP 691, plus the content type of an HTML answer
// to a client that asked for plain text/html.
const (
	mediaJSON   = "application/vnd.pypi.simple.v1+json"
	mediaHTMLv1 = "application/vnd.pypi.simple.v1+html"
	mediaHTML   = "text/html"
	htmlCharset = "text/html; charset=utf-8"
)

// UpstreamAccept is what an upstream is asked with (spec §8.3). JSON is
// preferred because it carries the sizes and versions of PEP 700; the two
// HTML types follow, so that an upstream that speaks only HTML still answers.
const UpstreamAccept = mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, " + mediaHTML + ";q=0.1"

// Output is the representation a client asked for.
type Output uint8

const (
	// OutputHTML is the PEP 503 page served as text/html: what a client that
	// sends no Accept, or */*, gets (spec §8.3).
	OutputHTML Output = iota
	// OutputHTMLv1 is the same document served under the PEP 691 HTML media
	// type, for a client that asked for it by name.
	OutputHTMLv1
	// OutputJSON is the PEP 691 JSON page.
	OutputJSON
)

// ContentType is what the answer is labelled with. PEP 691 requires the
// negotiated type: a client that asked for text/html must not be handed
// application/vnd.pypi.simple.v1+html, which older pip does not know.
func (o Output) ContentType() string {
	switch o {
	case OutputJSON:
		return mediaJSON
	case OutputHTMLv1:
		return mediaHTMLv1
	}
	return htmlCharset
}

// IsJSON reports whether the output is the JSON representation. The two HTML
// outputs share one rendered body, so this is also what the rendered-page
// cache keys on.
func (o Output) IsJSON() bool { return o == OutputJSON }

func (o Output) String() string {
	switch o {
	case OutputJSON:
		return "json"
	case OutputHTMLv1:
		return "html-v1"
	}
	return "html"
}

// Negotiate applies PEP 691 content negotiation with q-values to an Accept
// header. ok is false when nothing the format can produce is acceptable,
// which is a 406.
//
// An empty or absent header, and one that only says */*, give HTML: that is
// what every installer before PEP 691 expects. Between representations of
// equal quality HTML wins for the same reason; JSON is served only to a
// client that asked for it more loudly than for HTML.
func Negotiate(accept string) (Output, bool) {
	if strings.TrimSpace(accept) == "" {
		return OutputHTML, true
	}
	ranges := parseAccept(accept)
	if ranges == nil {
		// A header that holds nothing usable at all is treated as no header:
		// a broken Accept must not make a mirror unusable.
		return OutputHTML, true
	}
	qJSON := quality(ranges, mediaJSON)
	qHTMLv1 := quality(ranges, mediaHTMLv1)
	qHTML := quality(ranges, mediaHTML)
	best := max(qJSON, max(qHTMLv1, qHTML))
	switch {
	case best <= 0:
		return OutputHTML, false
	case qHTML == best:
		return OutputHTML, true
	case qHTMLv1 == best:
		return OutputHTMLv1, true
	}
	return OutputJSON, true
}

// acceptRange is one media range of an Accept header, with its quality in
// thousandths so that comparisons are exact.
type acceptRange struct {
	typ, sub string // "*" for a wildcard
	q        int    // 0..1000
}

// parseAccept reads the media ranges of an Accept header, skipping whatever
// it cannot make sense of. A header is client input: it is tolerated, never
// rejected.
func parseAccept(accept string) []acceptRange {
	var out []acceptRange
	for _, part := range strings.Split(accept, ",") {
		params := strings.Split(part, ";")
		name := strings.ToLower(strings.TrimSpace(params[0]))
		typ, sub, ok := strings.Cut(name, "/")
		if !ok || typ == "" || sub == "" {
			continue
		}
		r := acceptRange{typ: typ, sub: sub, q: 1000}
		for _, p := range params[1:] {
			k, v, ok := strings.Cut(p, "=")
			if !ok || strings.ToLower(strings.TrimSpace(k)) != "q" {
				continue
			}
			r.q = parseQ(strings.TrimSpace(v))
		}
		out = append(out, r)
	}
	return out
}

// parseQ reads a q-value into thousandths. Anything malformed is q=0: a
// client that writes nonsense where it means "I accept this" is not served
// something it may not be able to read.
func parseQ(v string) int {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	if f >= 1 {
		return 1000
	}
	return int(f*1000 + 0.5)
}

// quality is the q-value a header gives one media type: the most specific
// range that matches wins, exact type before "type/*" before "*/*".
func quality(ranges []acceptRange, media string) int {
	typ, sub, _ := strings.Cut(media, "/")
	best, bestRank := 0, -1
	for _, r := range ranges {
		rank := -1
		switch {
		case r.typ == typ && r.sub == sub:
			rank = 2
		case r.typ == typ && r.sub == "*":
			rank = 1
		case r.typ == "*" && r.sub == "*":
			rank = 0
		}
		if rank < 0 {
			continue // this range says nothing about this media type
		}
		// A more specific range replaces a wider one; among equally specific
		// ranges, the loudest wins.
		if rank > bestRank || (rank == bestRank && r.q > best) {
			best, bestRank = r.q, rank
		}
	}
	return best
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/pypi/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format internal/format/pypi
git commit -m "feat(pypi): the format interface, PEP 503 normalisation, the page model and PEP 691 negotiation"
```

---

### Task 5: PyPI: the page parsers and the open-proxy filter

`ParseJSON` reads a PEP 691 document (all four core-metadata spellings; `yanked` as a boolean or a reason; PEP 700 sizes, upload times and `versions`) and keeps the original document; `ParseHTML` is a hand-written tolerant tokenizer for PEP 503 anchors (`data-requires-python`, `data-yanked`, `data-core-metadata`, `data-dist-info-metadata`, `data-gpg-sig`, entities, unquoted values, `<base href>`), with links resolved against the page URL; an entry whose reference has no path, or resolves to the page itself, is dropped. `Filter` is the guard of §8.3: a file is dropped when its URL host is neither the upstream's nor one of its `file_hosts` (one event per upstream and host, across requests), when it carries userinfo, when its name is not a valid key segment, or when it matches `deny`. The fuzz seed found by `FuzzParseHTML` is kept.

**Files:**
- Create: `internal/format/pypi/parse_json.go`
- Create: `internal/format/pypi/parse_html.go`
- Create: `internal/format/pypi/filter.go`
- Test: `internal/format/pypi/parse_json_test.go`
- Test: `internal/format/pypi/parse_html_test.go`
- Test: `internal/format/pypi/filter_test.go`
- Test: `internal/format/pypi/testdata/fuzz/FuzzParseHTML/99161fdb9603ebe1`

**Interfaces:**
- Consumes: Task 4; `store.ValidateKey`; `cache.Denied`; `metrics.Event`.
- Produces: `ParseJSON(body []byte, base *url.URL) (*Page, error)`; `ParseHTML(body []byte, base *url.URL) (*Page, error)`; `type Reporter interface{ Add(metrics.Event) }`; `Filter(p *Page, up *config.Upstream, repo *config.Repo, events Reporter)`. Package-private: `onceEvents` (one event per upstream and host).

- [ ] **Step 1: Write the failing tests**

Create `internal/format/pypi/parse_json_test.go`:

```go
package pypi

import (
	"net/url"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseJSONReadsAPage(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/requests/")
	body := []byte(`{
      "meta": {"api-version": "1.1"},
      "name": "requests",
      "versions": ["2.32.3"],
      "files": [
        {"filename": "requests-2.32.3-py3-none-any.whl",
         "url": "../../packages/requests-2.32.3-py3-none-any.whl",
         "hashes": {"sha256": "aa"},
         "requires-python": ">=3.8",
         "size": 64928,
         "upload-time": "2024-05-29T15:37:47.123456Z",
         "gpg-sig": false,
         "yanked": "broken wheel"}
      ]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "requests" || p.Meta.APIVersion != "1.1" || len(p.Versions) != 1 {
		t.Fatalf("page header: %+v", p)
	}
	if !p.FromJSON() {
		t.Error("the original document was not kept")
	}
	if len(p.Files) != 1 {
		t.Fatalf("files: %+v", p.Files)
	}
	f := p.Files[0]
	if f.URL != "https://pypi.example/packages/requests-2.32.3-py3-none-any.whl" {
		t.Errorf("url not resolved against the page: %q", f.URL)
	}
	if !f.Yanked || f.YankedReason != "broken wheel" {
		t.Errorf("yanked: %v %q", f.Yanked, f.YankedReason)
	}
	if f.Size != 64928 || f.UploadTime == "" || f.RequiresPython != ">=3.8" {
		t.Errorf("PEP 700 fields: %+v", f)
	}
	if f.GPGSig == nil || *f.GPGSig {
		t.Errorf("gpg-sig: %v", f.GPGSig)
	}
	if f.CoreMetadata != nil {
		t.Error("core metadata advertised where the upstream advertised none")
	}
}

func TestParseJSONReadsTheFourCoreMetadataSpellings(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	for _, key := range coreMetadataKeys {
		body := []byte(`{"files":[{"filename":"x-1.whl","url":"x-1.whl","` + key + `":{"sha256":"cc"}}]}`)
		p, err := ParseJSON(body, base)
		if err != nil {
			t.Fatal(err)
		}
		m := p.Files[0].CoreMetadata
		if m == nil || m.Hashes["sha256"] != "cc" {
			t.Errorf("%s: core metadata = %+v", key, m)
		}
	}
	// The boolean form, in both directions.
	for _, body := range []string{
		`{"files":[{"filename":"x-1.whl","url":"x-1.whl","core-metadata":true}]}`,
		`{"files":[{"filename":"x-1.whl","url":"x-1.whl","dist-info-metadata":true}]}`,
	} {
		p, err := ParseJSON([]byte(body), base)
		if err != nil {
			t.Fatal(err)
		}
		if m := p.Files[0].CoreMetadata; m == nil || len(m.Hashes) != 0 {
			t.Errorf("%s: core metadata = %+v", body, m)
		}
	}
	p, err := ParseJSON([]byte(`{"files":[{"filename":"x-1.whl","url":"x-1.whl","core-metadata":false}]}`), base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].CoreMetadata != nil {
		t.Error("core-metadata: false advertises metadata")
	}
}

func TestParseJSONSkipsUnusableEntries(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	body := []byte(`{"files":[
      {"url":"no-name.whl"},
      "not an object",
      {"filename":"good-1.whl","url":"good-1.whl"}
    ]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	// One bad entry must not cost the client the rest of the page.
	if len(p.Files) != 1 || p.Files[0].Filename != "good-1.whl" {
		t.Fatalf("files: %+v", p.Files)
	}
}

func TestParseJSONRejectsWhatIsNotAPage(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	for _, body := range []string{"", "[]", "not json", `{"files": 3}`} {
		if _, err := ParseJSON([]byte(body), base); err == nil {
			t.Errorf("ParseJSON(%q) returned no error", body)
		}
	}
	// A project with no files at all is a page, not an error.
	p, err := ParseJSON([]byte(`{"name":"x","meta":{"api-version":"1.0"}}`), base)
	if err != nil || p == nil || len(p.Files) != 0 {
		t.Fatalf("empty page: %+v, %v", p, err)
	}
}

// An entry with no `url`, or one whose url is only a fragment or a query,
// points at no file of its own: url.ResolveReference gives the page's own
// URL, which is on the upstream's host and therefore survives Filter. On a
// miss the page would be downloaded and stored under the wheel's name — with
// no hash to catch it. A broken page must degrade to "that file is absent".
func TestJSONEntriesWithoutAFileURLAreDropped(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := `{"name":"requests","files":[
	  {"filename":"no-url-1.whl"},
	  {"filename":"empty-1.whl","url":""},
	  {"filename":"fragment-1.whl","url":"#sha256=aa"},
	  {"filename":"query-1.whl","url":"?x=1"},
	  {"filename":"self-1.whl","url":"https://nexus.example/repository/pypi/simple/requests/"},
	  {"filename":"real-1.whl","url":"../../packages/real-1.whl"}]}`
	p, err := ParseJSON([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "real-1.whl" {
		for _, f := range p.Files {
			t.Logf("kept %s -> %s", f.Filename, f.URL)
		}
		t.Fatalf("kept %d files, want only the one with a URL of its own", len(p.Files))
	}
}
```

Create `internal/format/pypi/parse_html_test.go`:

```go
package pypi

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseHTMLReadsAnchors(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := []byte(`<!DOCTYPE html>
<html><head><meta name="pypi:repository-version" content="1.0"><title>Links for requests</title></head>
<body>
<h1>Links for requests</h1>
<!-- <a href="commented-out.whl">never</a> -->
<a href="../../packages/requests-2.32.3-py3-none-any.whl#sha256=aa" data-requires-python="&gt;=3.8" data-core-metadata="sha256=bb">requests-2.32.3-py3-none-any.whl</a><br/>
<A HREF='requests-2.31.0.tar.gz#md5=cc' DATA-YANKED='broken' data-gpg-sig="true">requests-2.31.0.tar.gz</A><br/>
<a href=requests-2.30.0.tar.gz data-dist-info-metadata>requests-2.30.0.tar.gz</a><br/>
<a>no href at all</a>
</body></html>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Meta.APIVersion != "1.0" {
		t.Errorf("repository version = %q", p.Meta.APIVersion)
	}
	if len(p.Files) != 3 {
		t.Fatalf("files: %d, %+v", len(p.Files), p.Files)
	}
	f := p.Files[0]
	if f.URL != "https://nexus.example/repository/pypi/packages/requests-2.32.3-py3-none-any.whl" {
		t.Errorf("relative link not resolved: %q", f.URL)
	}
	if f.Hashes["sha256"] != "aa" {
		t.Errorf("fragment hash: %+v", f.Hashes)
	}
	if f.RequiresPython != ">=3.8" {
		t.Errorf("entity not decoded: %q", f.RequiresPython)
	}
	if f.CoreMetadata == nil || f.CoreMetadata.Hashes["sha256"] != "bb" {
		t.Errorf("core metadata: %+v", f.CoreMetadata)
	}
	// Upper-case tags and attributes, single quotes.
	y := p.Files[1]
	if !y.Yanked || y.YankedReason != "broken" || y.Hashes["md5"] != "cc" {
		t.Errorf("second anchor: %+v", y)
	}
	if y.GPGSig == nil || !*y.GPGSig {
		t.Errorf("gpg-sig: %v", y.GPGSig)
	}
	// An unquoted href, and a bare data-dist-info-metadata.
	u := p.Files[2]
	if u.URL != "https://nexus.example/repository/pypi/simple/requests/requests-2.30.0.tar.gz" {
		t.Errorf("unquoted href: %q", u.URL)
	}
	if u.CoreMetadata == nil || len(u.CoreMetadata.Hashes) != 0 {
		t.Errorf("bare attribute: %+v", u.CoreMetadata)
	}
}

func TestParseHTMLHonoursBaseHref(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	body := []byte(`<html><head><base href="https://files.example/x/"></head><body>
<a href="x-1.whl">x-1.whl</a></body></html>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].URL != "https://files.example/x/x-1.whl" {
		t.Errorf("base href ignored: %q", p.Files[0].URL)
	}
}

func TestParseHTMLTakesTheFilenameFromTheURLWhenTheAnchorIsEmpty(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	p, err := ParseHTML([]byte(`<a href="/d/x-1.whl#sha256=aa"></a>`), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "x-1.whl" {
		t.Fatalf("files: %+v", p.Files)
	}
}

func TestParseHTMLDecodesEntities(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	body := []byte(`<a href="a&amp;b.whl" data-requires-python="&gt;=3.8,&lt;4 &quot;x&quot; &#39;y&#39; &#x41;&#66;&unknown;">a&amp;b.whl</a>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	f := p.Files[0]
	if f.Filename != "a&b.whl" {
		t.Errorf("text entity: %q", f.Filename)
	}
	if want := `>=3.8,<4 "x" 'y' AB&unknown;`; f.RequiresPython != want {
		t.Errorf("attribute entities: %q, want %q", f.RequiresPython, want)
	}
	if !strings.Contains(f.URL, "a&b.whl") {
		t.Errorf("href entity: %q", f.URL)
	}
}

func TestParseHTMLSurvivesRubbish(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	for _, body := range []string{
		"", "<", "<a", "<a href", "<a href=", `<a href="`, "<!--", "<!-- unterminated",
		"< a href=x>y</a>", "<a href=x", "</a>", "<a href='x' >text", "<a//href=x>y</a>",
		"<a href=x =>y</a>", "&", "&#;", "&#x;", "&#999999999;", "&#xD800;",
	} {
		if _, err := ParseHTML([]byte(body), base); err != nil {
			t.Errorf("ParseHTML(%q): %v", body, err)
		}
	}
}

func TestDecodeEntities(t *testing.T) {
	cases := map[string]string{
		"":             "",
		"plain":        "plain",
		"&amp;":        "&",
		"&AMP;":        "&",
		"&lt;&gt;":     "<>",
		"&quot;&#39;":  `"'`,
		"&apos;":       "'",
		"&#65;":        "A",
		"&#x41;":       "A",
		"&#X41;":       "A",
		"a & b":        "a & b",
		"&notanentity": "&notanentity",
		"&#0;":         "&#0;",
		"&#xD800;":     "&#xD800;",
	}
	for in, want := range cases {
		if got := decodeEntities(in); got != want {
			t.Errorf("decodeEntities(%q) = %q, want %q", in, got, want)
		}
	}
}

// An anchor whose href is only a fragment or only a query is not a file: it
// resolves to the page's own URL, passes the host check of Filter, and would
// be downloaded as a distribution file on the first miss.
func TestAnchorsWithoutAFileURLAreDropped(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := `<a href="#sha256=aa">fragment-1.whl</a>
<a href="?x=1">query-1.whl</a>
<a href="">empty-1.whl</a>
<a href="./">self-1.whl</a>
<a href="../../packages/real-1.whl#sha256=bb">real-1.whl</a>`
	p, err := ParseHTML([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "real-1.whl" {
		for _, f := range p.Files {
			t.Logf("kept %s -> %s", f.Filename, f.URL)
		}
		t.Fatalf("kept %d files, want only the anchor with a URL of its own", len(p.Files))
	}
}

// A run of ampersands must not cost a scan to the end of the page for each
// one: the entity decoder looks only as far as a reference can reach.
func TestARunOfAmpersandsIsLinear(t *testing.T) {
	body := "<a href=\"x-1.0.whl\">" + strings.Repeat("&", 1<<20) + "</a>"
	base, _ := url.Parse("https://up.example/simple/x/")
	start := time.Now()
	p, err := ParseHTML([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 {
		t.Fatalf("%d files", len(p.Files))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("1 MiB of & took %s", d)
	}
}
```

Create `internal/format/pypi/filter_test.go`:

```go
package pypi

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

func filterPage(files ...File) *Page { return &Page{Name: "x", Files: files} }

func TestFilterKeepsTheUpstreamsOwnHostAndItsFileHosts(t *testing.T) {
	up := &config.Upstream{Name: "pypi.org", URL: "https://pypi.example/simple/", FileHosts: []string{"files.example"}}
	repo := &config.Repo{Name: "pypi"}
	p := filterPage(
		File{Filename: "own.whl", URL: "https://pypi.example/p/own.whl"},
		File{Filename: "listed.whl", URL: "https://files.example/p/listed.whl"},
		File{Filename: "case.whl", URL: "https://FILES.EXAMPLE/p/case.whl"},
		File{Filename: "foreign.whl", URL: "https://evil.example/p/foreign.whl"},
		File{Filename: "also-foreign.whl", URL: "https://evil.example/p/also.whl"},
		File{Filename: "other.whl", URL: "https://other.example/p/other.whl"},
		File{Filename: "ftp.whl", URL: "ftp://pypi.example/p/ftp.whl"},
	)
	events := metrics.NewEvents()
	Filter(p, up, repo, events)
	if got := names(p); strings.Join(got, ",") != "own.whl,listed.whl,case.whl" {
		t.Fatalf("kept %v", got)
	}
	// One event per host, whatever the number of files it hosted.
	var warned []string
	for _, ev := range events.Recent() {
		if ev.Upstream != "pypi.org" {
			t.Errorf("event of another upstream: %+v", ev)
		}
		warned = append(warned, ev.Message)
	}
	if len(warned) != 2 {
		t.Fatalf("events: %v", warned)
	}
	joined := strings.Join(warned, "\n")
	if !strings.Contains(joined, "evil.example") || !strings.Contains(joined, "other.example") {
		t.Errorf("events do not name the hosts: %v", warned)
	}
}

func TestFilterDropsUnusableNamesAndDeniedFiles(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "https://p.example/simple/"}
	repo := &config.Repo{Name: "pypi", Deny: []string{"evil-*"}}
	p := filterPage(
		File{Filename: "good-1.whl", URL: "https://p.example/good-1.whl"},
		File{Filename: "evil-1.whl", URL: "https://p.example/evil-1.whl"},
		File{Filename: "..", URL: "https://p.example/dots"},
		File{Filename: "", URL: "https://p.example/empty"},
		File{Filename: "a/b.whl", URL: "https://p.example/a/b.whl"},
		File{Filename: strings.Repeat("n", 300) + ".whl", URL: "https://p.example/long"},
		File{Filename: "bad\x01.whl", URL: "https://p.example/ctrl"},
	)
	Filter(p, up, repo, nil)
	if got := names(p); len(got) != 1 || got[0] != "good-1.whl" {
		t.Fatalf("kept %v", got)
	}
}

func TestFilterDropsEverythingWhenTheUpstreamURLIsUnusable(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "://not a url"}
	p := filterPage(File{Filename: "x.whl", URL: "https://p.example/x.whl"})
	Filter(p, up, &config.Repo{Name: "pypi"}, nil)
	if len(p.Files) != 0 {
		t.Fatalf("kept %v with no upstream host to compare against", names(p))
	}
}

func TestOnceEventsSaysItOnce(t *testing.T) {
	events := metrics.NewEvents()
	once := newOnceEvents(events)
	for range 5 {
		once.Add(metrics.Event{Level: "warn", Repo: "pypi", Upstream: "u", Message: "same"})
	}
	once.Add(metrics.Event{Level: "warn", Repo: "pypi", Upstream: "u", Message: "other"})
	if got := len(events.Recent()); got != 2 {
		t.Fatalf("%d events, want 2", got)
	}
}

func TestOnceEventsToleratesNoSink(t *testing.T) {
	newOnceEvents(nil).Add(metrics.Event{Message: "x"}) // must not panic
}

func names(p *Page) []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, f.Filename)
	}
	return out
}

// A link with userinfo passes the host check but is not a URL KissMirror may
// fetch: Go's client turns userinfo into an Authorization header on a request
// that carries none, so an upstream page could make this instance send a
// credential. The configuration refuses credentials in an upstream's url for
// the same reason.
func TestFilterDropsAFileURLWithUserinfo(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "https://p.example/simple/", FileHosts: []string{"files.example"}}
	repo := &config.Repo{Name: "pypi"}
	p := &Page{Files: []File{
		{Filename: "a-1.whl", URL: "https://user:pw@p.example/packages/a-1.whl"},
		{Filename: "b-1.whl", URL: "https://user@files.example/packages/b-1.whl"},
		{Filename: "c-1.whl", URL: "https://p.example/packages/c-1.whl"},
	}}
	Filter(p, up, repo, nil)
	if len(p.Files) != 1 || p.Files[0].Filename != "c-1.whl" {
		t.Fatalf("kept %+v, want only c-1.whl", p.Files)
	}
}
```

Create `internal/format/pypi/testdata/fuzz/FuzzParseHTML/99161fdb9603ebe1`:

```
go test fuzz v1
string("<a href=\"a-1.whl#sh%250=00000000000000000000000000000000000000000000000000000000000")
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/pypi/`
Expected: FAIL to build with `undefined: ParseJSON`, `undefined: ParseHTML`, `undefined: Filter`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/pypi/parse_json.go`:

```go
package pypi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// The four spellings of the core-metadata key that have been in use: PEP 658
// named it dist-info-metadata, PEP 714 renamed it core-metadata, and the
// HTML attribute names travelled into some JSON documents. All four are read
// (spec §8.3).
var coreMetadataKeys = []string{"core-metadata", "dist-info-metadata", "data-core-metadata", "data-dist-info-metadata"}

// ParseJSON reads a PEP 691 project page. The document is kept whole in
// Page.JSON so that rendering can hand back everything this version does not
// understand; base is the page's own URL, against which file URLs are
// resolved.
func ParseJSON(body []byte, base *url.URL) (*Page, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("pypi: the JSON page could not be read: %w", err)
	}
	p := &Page{JSON: append(json.RawMessage(nil), body...)}
	if raw, ok := doc["name"]; ok {
		_ = json.Unmarshal(raw, &p.Name)
	}
	if raw, ok := doc["meta"]; ok {
		var meta struct {
			APIVersion string `json:"api-version"`
		}
		_ = json.Unmarshal(raw, &meta)
		p.Meta.APIVersion = meta.APIVersion
	}
	if raw, ok := doc["versions"]; ok {
		_ = json.Unmarshal(raw, &p.Versions)
	}
	raw, ok := doc["files"]
	if !ok {
		return p, nil // a project with no file is a page all the same
	}
	var files []json.RawMessage
	if err := json.Unmarshal(raw, &files); err != nil {
		return nil, fmt.Errorf("pypi: the JSON page has no readable file list: %w", err)
	}
	for _, rawFile := range files {
		f, err := parseJSONFile(rawFile, base)
		if err != nil {
			// One unreadable entry does not lose the rest of the page: a
			// client that cannot see a file falls back to another version,
			// where a 502 stops the install.
			continue
		}
		p.Files = append(p.Files, f)
	}
	return p, nil
}

// errNoFilename marks an entry that names no file, which nothing can be done
// with: it has no key, so it can neither be linked to nor stored.
var errNoFilename = errors.New("pypi: a file entry has no filename")

func parseJSONFile(raw json.RawMessage, base *url.URL) (File, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return File{}, err
	}
	f := File{raw: append(json.RawMessage(nil), raw...)}
	_ = json.Unmarshal(obj["filename"], &f.Filename)
	if f.Filename == "" {
		return File{}, errNoFilename
	}
	var href string
	_ = json.Unmarshal(obj["url"], &href)
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return File{}, err
	}
	abs, err := resolveFileURL(base, u)
	if err != nil {
		return File{}, err
	}
	f.URL = abs.String()
	_ = json.Unmarshal(obj["hashes"], &f.Hashes)
	_ = json.Unmarshal(obj["requires-python"], &f.RequiresPython)
	_ = json.Unmarshal(obj["size"], &f.Size)
	_ = json.Unmarshal(obj["upload-time"], &f.UploadTime)
	if v, ok := obj["gpg-sig"]; ok {
		var sig bool
		if json.Unmarshal(v, &sig) == nil {
			f.GPGSig = &sig
		}
	}
	f.Yanked, f.YankedReason = parseYanked(obj["yanked"])
	f.CoreMetadata = parseCoreMetadata(obj)
	return f, nil
}

// parseYanked reads the `yanked` key, which PEP 592 lets be either a boolean
// or the reason as a string.
func parseYanked(raw json.RawMessage) (bool, string) {
	if len(raw) == 0 {
		return false, ""
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, ""
	}
	var reason string
	if json.Unmarshal(raw, &reason) == nil && reason != "" {
		return true, reason
	}
	return false, ""
}

// parseCoreMetadata reads whichever of the four spellings the document uses.
// Like `yanked`, the value is a boolean or a map of hashes.
func parseCoreMetadata(obj map[string]json.RawMessage) *MetadataRef {
	for _, key := range coreMetadataKeys {
		raw, ok := obj[key]
		if !ok || len(raw) == 0 {
			continue
		}
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			if !b {
				return nil
			}
			return &MetadataRef{}
		}
		var hashes map[string]string
		if json.Unmarshal(raw, &hashes) == nil {
			return &MetadataRef{Hashes: hashes}
		}
	}
	return nil
}
```

Create `internal/format/pypi/parse_html.go`:

```go
package pypi

import (
	"net/url"
	"path"
	"strings"
)

// ParseHTML reads a PEP 503 simple page. It is deliberately a small tolerant
// tokenizer rather than a conforming HTML parser: the format only needs the
// anchors of the page, and a repository manager that writes an unclosed tag
// somewhere else must not cost a mirror its page. Anything it cannot make
// sense of is skipped, and the function has no error case for that reason —
// the signature keeps one so that callers do not change when a body that
// cannot be a page at all (too large, not text) is rejected here.
//
// base is the page's own URL: relative links, which a Nexus-style repository
// serves, are resolved against it (spec §8.3), and against a <base href> when
// the page carries one.
func ParseHTML(body []byte, base *url.URL) (*Page, error) {
	p := &Page{}
	t := &tokenizer{s: string(body)}
	ref := base
	for {
		tag, ok := t.next()
		if !ok {
			return p, nil
		}
		switch tag.name {
		case "base":
			if href := strings.TrimSpace(tag.attr("href")); href != "" {
				if u, err := url.Parse(href); err == nil {
					ref = base.ResolveReference(u)
				}
			}
		case "meta":
			if strings.EqualFold(tag.attr("name"), "pypi:repository-version") {
				p.Meta.APIVersion = tag.attr("content")
			}
		case "a":
			if f, ok := anchorFile(tag, t.text(), ref); ok {
				p.Files = append(p.Files, f)
			}
		}
	}
}

// anchorFile turns one anchor into a file. An anchor without a usable href is
// not a file: it is a link to something else on the page.
func anchorFile(tag startTag, text string, base *url.URL) (File, bool) {
	href := strings.TrimSpace(tag.attr("href"))
	if href == "" || !tag.has("href") {
		return File{}, false
	}
	u, err := url.Parse(href)
	if err != nil {
		return File{}, false
	}
	// An href that is only a fragment ("#sha256=…") or only a query ("?x=1")
	// names no file: it resolves to the page itself.
	abs, err := resolveFileURL(base, u)
	if err != nil {
		return File{}, false
	}
	f := File{RequiresPython: tag.attr("data-requires-python")}
	// The fragment carries the hash and is not part of the file's URL: it is
	// re-added, from the hash, by the renderers.
	fragment := abs.Fragment
	abs.Fragment, abs.RawFragment = "", ""
	f.URL = abs.String()

	f.Filename = strings.TrimSpace(text)
	if f.Filename == "" {
		// A page whose anchors carry no text still names the file in its URL.
		f.Filename = path.Base(abs.Path)
		if f.Filename == "/" || f.Filename == "." {
			return File{}, false
		}
	}
	if name, value, ok := strings.Cut(fragment, "="); ok && name != "" && value != "" {
		f.Hashes = map[string]string{strings.ToLower(name): value}
	}
	if tag.has("data-yanked") {
		f.Yanked, f.YankedReason = true, tag.attr("data-yanked")
	}
	if tag.has("data-gpg-sig") {
		sig := !strings.EqualFold(tag.attr("data-gpg-sig"), "false")
		f.GPGSig = &sig
	}
	f.CoreMetadata = anchorCoreMetadata(tag)
	return f, true
}

// anchorCoreMetadata reads data-core-metadata, or the older
// data-dist-info-metadata, whose value is "true" or "<hash name>=<value>".
func anchorCoreMetadata(tag startTag) *MetadataRef {
	for _, name := range []string{"data-core-metadata", "data-dist-info-metadata"} {
		if !tag.has(name) {
			continue
		}
		v := strings.TrimSpace(tag.attr(name))
		if strings.EqualFold(v, "false") {
			return nil
		}
		if hash, value, ok := strings.Cut(v, "="); ok && hash != "" && value != "" {
			return &MetadataRef{Hashes: map[string]string{strings.ToLower(hash): value}}
		}
		return &MetadataRef{}
	}
	return nil
}

// startTag is an opening tag: its lower-cased name and its attributes, in the
// order they were written, with lower-cased names and decoded values.
type startTag struct {
	name  string
	attrs []attr
}

type attr struct{ name, value string }

func (t startTag) attr(name string) string {
	for _, a := range t.attrs {
		if a.name == name {
			return a.value
		}
	}
	return ""
}

func (t startTag) has(name string) bool {
	for _, a := range t.attrs {
		if a.name == name {
			return true
		}
	}
	return false
}

// tokenizer walks a page looking for opening tags. Closing tags, comments,
// doctypes and processing instructions are skipped; text is read on demand,
// by text, right after an opening tag.
type tokenizer struct {
	s string
	i int
}

// next returns the next opening tag, or ok=false at the end of the document.
func (t *tokenizer) next() (startTag, bool) {
	for {
		lt := strings.IndexByte(t.s[t.i:], '<')
		if lt < 0 {
			t.i = len(t.s)
			return startTag{}, false
		}
		t.i += lt + 1
		switch {
		case t.skip("!--"):
			t.until("-->")
			continue
		case t.i < len(t.s) && (t.s[t.i] == '!' || t.s[t.i] == '?' || t.s[t.i] == '/'):
			t.until(">")
			continue
		}
		name := t.name()
		if name == "" {
			continue // "< " and the like: not a tag at all
		}
		return startTag{name: name, attrs: t.attributes()}, true
	}
}

// text is the character data that follows the tag just returned, up to the
// next tag, with entities decoded.
func (t *tokenizer) text() string {
	lt := strings.IndexByte(t.s[t.i:], '<')
	if lt < 0 {
		lt = len(t.s) - t.i
	}
	raw := t.s[t.i : t.i+lt]
	t.i += lt
	return decodeEntities(raw)
}

func (t *tokenizer) skip(prefix string) bool {
	if strings.HasPrefix(t.s[t.i:], prefix) {
		t.i += len(prefix)
		return true
	}
	return false
}

// until moves past the next occurrence of sep, or to the end of the document.
func (t *tokenizer) until(sep string) {
	if j := strings.Index(t.s[t.i:], sep); j >= 0 {
		t.i += j + len(sep)
		return
	}
	t.i = len(t.s)
}

// name reads a tag name, lower-cased.
func (t *tokenizer) name() string {
	start := t.i
	for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '>' && t.s[t.i] != '/' {
		t.i++
	}
	return strings.ToLower(t.s[start:t.i])
}

// attributes reads the attributes of a tag and leaves the cursor just after
// its '>'. Unquoted, single-quoted and double-quoted values are all read, and
// an attribute without a value is kept with an empty one: data-yanked says
// what it says by being there.
func (t *tokenizer) attributes() []attr {
	var out []attr
	for {
		t.spaces()
		if t.i >= len(t.s) {
			return out
		}
		switch t.s[t.i] {
		case '>':
			t.i++
			return out
		case '/', '=':
			// A stray '/' ends a self-closing tag; a stray '=' belongs to
			// nothing. Neither is a name.
			t.i++
			continue
		}
		start := t.i
		for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '=' && t.s[t.i] != '>' && t.s[t.i] != '/' {
			t.i++
		}
		name := strings.ToLower(t.s[start:t.i])
		if name == "" {
			continue
		}
		a := attr{name: name}
		save := t.i
		t.spaces()
		if t.i < len(t.s) && t.s[t.i] == '=' {
			t.i++
			a.value = t.value()
		} else {
			t.i = save // the space belongs to the next attribute
		}
		out = append(out, a)
	}
}

// value reads an attribute value, quoted or not, and decodes its entities.
func (t *tokenizer) value() string {
	t.spaces()
	if t.i >= len(t.s) {
		return ""
	}
	if q := t.s[t.i]; q == '"' || q == '\'' {
		t.i++
		start := t.i
		for t.i < len(t.s) && t.s[t.i] != q {
			t.i++
		}
		v := t.s[start:t.i]
		if t.i < len(t.s) {
			t.i++ // the closing quote
		}
		return decodeEntities(v)
	}
	start := t.i
	for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '>' {
		t.i++
	}
	return decodeEntities(t.s[start:t.i])
}

func (t *tokenizer) spaces() {
	for t.i < len(t.s) && isSpace(t.s[t.i]) {
		t.i++
	}
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// namedEntities are the five entities XML defines, plus the two spellings of
// the apostrophe and the non-breaking space, which is what repository
// managers actually emit. Anything else is left as it stands: a link is more
// useful slightly wrong than dropped.
var namedEntities = map[string]rune{
	"amp": '&', "lt": '<', "gt": '>', "quot": '"', "apos": '\'', "nbsp": ' ',
}

// decodeEntities expands character references. An unterminated or unknown
// reference is copied through unchanged.
func decodeEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		// A reference is short; a '&' followed by a distant ';' is just an
		// ampersand in the text. The scan stops where the answer would be
		// rejected anyway, or a run of '&' would cost a scan to the end of
		// the page for each one of them.
		semi := strings.IndexByte(s[i:min(i+14, len(s))], ';')
		if semi < 0 || semi > 12 {
			b.WriteByte('&')
			i++
			continue
		}
		ref := s[i+1 : i+semi]
		if r, ok := decodeReference(ref); ok {
			b.WriteRune(r)
			i += semi + 1
			continue
		}
		b.WriteByte('&')
		i++
	}
	return b.String()
}

// decodeReference reads the inside of a character reference: a name, or a
// decimal or hexadecimal code point.
func decodeReference(ref string) (rune, bool) {
	if ref == "" {
		return 0, false
	}
	if ref[0] != '#' {
		r, ok := namedEntities[strings.ToLower(ref)]
		return r, ok
	}
	digits, base := ref[1:], 10
	if len(digits) > 0 && (digits[0] == 'x' || digits[0] == 'X') {
		digits, base = digits[1:], 16
	}
	if digits == "" || len(digits) > 7 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(digits); i++ {
		d := int64(-1)
		switch c := digits[i]; {
		case '0' <= c && c <= '9':
			d = int64(c - '0')
		case base == 16 && 'a' <= c && c <= 'f':
			d = int64(c-'a') + 10
		case base == 16 && 'A' <= c && c <= 'F':
			d = int64(c-'A') + 10
		}
		if d < 0 {
			return 0, false
		}
		v = v*int64(base) + d
	}
	// Surrogates and out-of-range code points would become U+FFFD, which in a
	// file name is worse than the reference as written.
	if v <= 0 || v > 0x10FFFF || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, false
	}
	return rune(v), true
}
```

Create `internal/format/pypi/filter.go`:

```go
package pypi

import (
	"net/url"
	"strings"
	"sync"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Reporter is where Filter says what it dropped: *metrics.Events, or the
// deduplicating wrapper the format puts in front of one.
type Reporter interface {
	Add(metrics.Event)
}

// Filter removes from a page the files KissMirror will not serve (spec §8.3):
//
//   - a file whose host is neither the upstream's own nor one of its
//     file_hosts. This is what makes KissMirror unusable as an open proxy: it
//     only ever fetches URLs an upstream listed, on a host the configuration
//     allows. One event is raised per foreign host, not per file.
//   - a file whose name cannot be a key segment, which could therefore not be
//     stored, and whose name in a link would be a path of its own.
//   - a file the repo's deny list matches.
//
// The page is filtered in place.
func Filter(p *Page, up *config.Upstream, repo *config.Repo, events Reporter) {
	base, err := url.Parse(up.URL)
	if err != nil {
		// An upstream URL that does not parse cannot allow any host: the
		// configuration validated it, so this is a bug, and dropping every
		// file is the safe way to be wrong.
		base = &url.URL{}
	}
	kept := p.Files[:0]
	var foreign []string
	for _, f := range p.Files {
		u, err := url.Parse(f.URL)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https"):
			continue
		case u.User != nil:
			// https://user:pw@host/… passes the host check, and Go's client
			// turns userinfo into a Basic header on a request that carries
			// none: an upstream page could hand KissMirror a credential to
			// send, or borrow one. The configuration refuses credentials in
			// `url` (config.normaliseURL) and a link is no different.
			continue
		case !allowedHost(u, base, up.FileHosts):
			if host := u.Hostname(); !contains(foreign, host) {
				foreign = append(foreign, host)
			}
			continue
		case store.ValidateKey(f.Filename) != nil || strings.Contains(f.Filename, "/"):
			continue
		case cache.Denied(repo, f.Filename):
			continue
		}
		kept = append(kept, f)
	}
	// The tail of the original slice still points at the dropped files; it is
	// cleared so that they are not kept alive by a page that outlives them.
	for i := len(kept); i < len(p.Files); i++ {
		p.Files[i] = File{}
	}
	p.Files = kept
	if events == nil {
		return
	}
	for _, host := range foreign {
		events.Add(metrics.Event{
			Level: "warn", Repo: repo.Name, Upstream: up.Name,
			Message: "files hosted on " + host + " are not served: add it to file_hosts if it belongs to this upstream",
		})
	}
}

// allowedHost is the rule the upstream client enforces again before it
// fetches anything (internal/upstream): the upstream's own host, port
// included, or one of the file_hosts by host name.
func allowedHost(u, base *url.URL, fileHosts []string) bool {
	if base.Host != "" && strings.EqualFold(u.Host, base.Host) {
		return true
	}
	for _, h := range fileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// onceEvents raises each distinct event once. A page holding a hundred files
// on a host that is not allowed is one line for an operator, not a hundred,
// and not one per request for as long as the misconfiguration lasts.
type onceEvents struct {
	to   Reporter
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to Reporter) *onceEvents {
	return &onceEvents{to: to, seen: map[string]bool{}}
}

func (o *onceEvents) Add(ev metrics.Event) {
	if o.to == nil {
		return
	}
	k := ev.Level + "\x00" + ev.Repo + "\x00" + ev.Upstream + "\x00" + ev.Message
	o.mu.Lock()
	first := !o.seen[k]
	// The map is bounded by the number of distinct misconfigurations, which
	// is small; a page that keeps inventing hosts is itself the problem, so
	// the map is cleared rather than allowed to grow without end.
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/pypi/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/pypi internal/format/pypi/testdata/fuzz/FuzzParseHTML
git commit -m "feat(pypi): PEP 691 and PEP 503 page parsers, and the open-proxy filter"
```

---

### Task 6: PyPI: rendering and the rendered-page LRU

`RenderJSON` re-emits a JSON upstream's document with only `url` rewritten to the relative `../../files/<upstream>/<project>/<filename>#sha256=…` form, the `files` array rebuilt from the filtered list, and the PEP 708 `tracks` and `alternate-locations` keys removed; from an HTML upstream it declares `api-version` 1.0. `RenderHTML` writes the PEP 503 page with `data-requires-python`, `data-yanked`, and both `data-core-metadata` and `data-dist-info-metadata`. `ETag` is derived from the rendered body; `CacheControl` caps `max-age` at 600. The LRU keeps 256 rendered pages keyed by repo, upstream, project, output and `fetched_at`. The four fuzz targets of §13.1 live in `fuzz_test.go`.

**Files:**
- Create: `internal/format/pypi/render.go`
- Create: `internal/format/pypi/lru.go`
- Test: `internal/format/pypi/render_test.go`
- Test: `internal/format/pypi/lru_test.go`
- Test: `internal/format/pypi/fuzz_test.go`

**Interfaces:**
- Consumes: Tasks 4 and 5; `config.TTL`.
- Produces: `RenderJSON(p *Page, upstreamName string) ([]byte, error)`; `RenderHTML(p *Page, upstreamName string) []byte`; `ETag(body []byte) string`; `CacheControl(ttl config.TTL) string`. Package-private: `pageKey`, `rendered`, `pageCache` with `Get`/`Put`, `newPageCache(n)`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/pypi/render_test.go`:

```go
package pypi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

func TestRenderJSONPassesTheUpstreamDocumentThrough(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/requests/")
	body := []byte(`{
      "meta": {"api-version": "1.1"},
      "name": "requests",
      "versions": ["2.32.3"],
      "tracks": ["https://pypi.org/simple/requests/"],
      "alternate-locations": ["https://mirror.example/simple/requests/"],
      "files": [{
        "filename": "requests-2.32.3-py3-none-any.whl",
        "url": "https://pypi.example/p/requests-2.32.3-py3-none-any.whl",
        "hashes": {"sha256": "aa"},
        "size": 64928,
        "upload-time": "2024-05-29T15:37:47.123456Z",
        "provenance": "https://pypi.example/integrity/x/provenance",
        "a-field-from-a-future-pep": {"kept": true}
      }]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderJSON(p, "pypi.org")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["tracks"]; ok {
		t.Error("PEP 708 tracks survived")
	}
	if _, ok := doc["alternate-locations"]; ok {
		t.Error("PEP 708 alternate-locations survived")
	}
	if doc["versions"] == nil || doc["meta"].(map[string]any)["api-version"] != "1.1" {
		t.Errorf("PEP 700 fields lost: %v", doc)
	}
	f := doc["files"].([]any)[0].(map[string]any)
	if f["url"] != "../../files/pypi.org/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %v", f["url"])
	}
	if f["a-field-from-a-future-pep"] == nil {
		t.Error("an unknown field was dropped")
	}
	if f["provenance"] != "https://pypi.example/integrity/x/provenance" {
		t.Errorf("PEP 740 provenance rewritten: %v", f["provenance"])
	}
	if f["size"] == nil || f["upload-time"] == nil {
		t.Errorf("PEP 700 file fields lost: %v", f)
	}
}

func TestRenderJSONDropsFilteredFiles(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	body := []byte(`{"files":[
      {"filename":"keep.whl","url":"https://pypi.example/keep.whl"},
      {"filename":"drop.whl","url":"https://evil.example/drop.whl"}]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	Filter(p, &config.Upstream{Name: "u", URL: "https://pypi.example/simple/"}, &config.Repo{Name: "pypi"}, nil)
	out, err := RenderJSON(p, "u")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "drop.whl") {
		t.Errorf("a filtered file came back through the original document: %s", out)
	}
}

func TestRenderJSONFromAnHTMLUpstreamDeclares10(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	p, err := ParseHTML([]byte(`<a href="x-1.whl#sha256=aa" data-requires-python=">=3.8" data-yanked="why" data-core-metadata="sha256=bb">x-1.whl</a>`), base)
	if err != nil {
		t.Fatal(err)
	}
	p.Name = "x"
	out, err := RenderJSON(p, "nexus")
	if err != nil {
		t.Fatal(err)
	}
	var doc jsonPage
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" {
		t.Errorf("api-version = %q, want 1.0: sizes and versions are not knowable from HTML", doc.Meta.APIVersion)
	}
	if len(doc.Files) != 1 {
		t.Fatalf("files: %+v", doc.Files)
	}
	f := doc.Files[0]
	if f.URL != "../../files/nexus/x/x-1.whl#sha256=aa" || f.Requires != ">=3.8" || f.Yanked != "why" {
		t.Errorf("file: %+v", f)
	}
	if f.CoreMetadata == nil || f.DistInfoMetadata == nil {
		t.Errorf("both core-metadata spellings are written: %+v", f)
	}
}

func TestRenderHTMLCarriesTheAttributes(t *testing.T) {
	p := &Page{Name: "Requests", Files: []File{
		{Filename: "x-1.whl", URL: "https://p/x-1.whl", Hashes: map[string]string{"sha256": "aa"},
			RequiresPython: ">=3.8", Yanked: true, YankedReason: "broken & gone",
			CoreMetadata: &MetadataRef{Hashes: map[string]string{"sha256": "bb"}}},
		{Filename: "y&z-1.tar.gz", URL: "https://p/y.tar.gz", Hashes: map[string]string{"md5": "cc"}},
	}}
	out := string(RenderHTML(p, "up"))
	for _, want := range []string{
		`<meta name="pypi:repository-version" content="1.0">`,
		`href="../../files/up/requests/x-1.whl#sha256=aa"`,
		`data-requires-python="&gt;=3.8"`,
		`data-yanked="broken &amp; gone"`,
		`data-core-metadata="sha256=bb"`,
		`data-dist-info-metadata="sha256=bb"`,
		`>x-1.whl</a>`,
		`href="../../files/up/requests/y&amp;z-1.tar.gz#md5=cc"`,
		`>y&amp;z-1.tar.gz</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered page does not carry %s:\n%s", want, out)
		}
	}
	// The name in the links is the normalised one, whatever the upstream said.
	if strings.Contains(out, "files/up/Requests/") {
		t.Errorf("a link carries a name that is not normalised:\n%s", out)
	}
	// A page with no core metadata advertises none.
	if strings.Count(out, "data-core-metadata") != 1 {
		t.Errorf("core metadata advertised where the upstream advertised none:\n%s", out)
	}
}

func TestRenderHTMLIsStable(t *testing.T) {
	p := &Page{Name: "x", Files: []File{{Filename: "x-1.whl", URL: "https://p/x", Hashes: map[string]string{"md5": "b", "blake2b": "a"}}}}
	first := string(RenderHTML(p, "up"))
	for range 20 {
		if got := string(RenderHTML(p, "up")); got != first {
			t.Fatalf("two renderings differ:\n%s\n%s", first, got)
		}
	}
	// sha256 is preferred when it is there; else the first name in order.
	if !strings.Contains(first, "#blake2b=a") {
		t.Errorf("hash choice is not stable: %s", first)
	}
}

func TestETagFollowsTheBody(t *testing.T) {
	a, b := ETag([]byte("one")), ETag([]byte("two"))
	if a == b {
		t.Error("two bodies share an ETag")
	}
	if a != ETag([]byte("one")) {
		t.Error("the ETag of a body is not stable")
	}
	if !strings.HasPrefix(a, `"`) || !strings.HasSuffix(a, `"`) || len(a) != 66 {
		t.Errorf("ETag is not a quoted sha256: %s", a)
	}
}

func TestCacheControlIsCapped(t *testing.T) {
	cases := []struct {
		ttl  config.TTL
		want string
	}{
		{config.TTL{D: time.Minute}, "max-age=60"},
		{config.TTL{D: 24 * time.Hour}, "max-age=600"},
		{config.TTL{Forever: true}, "max-age=600"},
		{config.TTL{D: 0}, "max-age=0"},
		{config.TTL{D: 900 * time.Millisecond}, "max-age=0"},
	}
	for _, c := range cases {
		if got := CacheControl(c.ttl); got != c.want {
			t.Errorf("CacheControl(%v) = %q, want %q", c.ttl, got, c.want)
		}
	}
}

func TestFileLinkEscapesTheSegments(t *testing.T) {
	f := File{Filename: "a b;c,d?e.whl"}
	got := fileLink("up-1", "proj", f)
	if strings.ContainsAny(strings.TrimPrefix(got, "../../files/up-1/proj/"), " ;,?") {
		t.Errorf("link segment not escaped: %s", got)
	}
}
```

Create `internal/format/pypi/lru_test.go`:

```go
package pypi

import (
	"strconv"
	"sync"
	"testing"
)

func key(project string, fetchedAt int64) pageKey {
	return pageKey{repo: "pypi", upstream: "u", project: project, fetchedAt: fetchedAt}
}

func TestPageCacheKeepsTheMostRecentlyUsed(t *testing.T) {
	c := newPageCache(2)
	a, b, d := key("a", 1), key("b", 1), key("d", 1)
	c.Put(a, &rendered{etag: "a"})
	c.Put(b, &rendered{etag: "b"})
	if _, ok := c.Get(a); !ok { // a is now the most recently used
		t.Fatal("a was evicted too early")
	}
	c.Put(d, &rendered{etag: "d"})
	if _, ok := c.Get(b); ok {
		t.Error("b should have been evicted, not a")
	}
	if _, ok := c.Get(a); !ok {
		t.Error("a was evicted although it was used last")
	}
	if c.len() != 2 {
		t.Errorf("len = %d, want 2", c.len())
	}
}

func TestPageCacheKeysOnEverythingThatChangesABody(t *testing.T) {
	c := newPageCache(8)
	base := key("x", 1)
	c.Put(base, &rendered{etag: "first"})

	other := base
	other.fetchedAt = 2
	if _, ok := c.Get(other); ok {
		t.Error("a new body was answered with the old rendering")
	}
	for _, v := range []pageKey{
		{repo: "other", upstream: "u", project: "x", fetchedAt: 1},
		{repo: "pypi", upstream: "other", project: "x", fetchedAt: 1},
		{repo: "pypi", upstream: "u", project: "other", fetchedAt: 1},
		{repo: "pypi", upstream: "u", project: "x", json: true, fetchedAt: 1},
	} {
		if _, ok := c.Get(v); ok {
			t.Errorf("%+v shares an entry with %+v", v, base)
		}
	}
}

func TestPageCacheReplacesAnEntry(t *testing.T) {
	c := newPageCache(4)
	k := key("x", 1)
	c.Put(k, &rendered{etag: "one"})
	c.Put(k, &rendered{etag: "two"})
	v, ok := c.Get(k)
	if !ok || v.etag != "two" {
		t.Fatalf("got %+v, %v", v, ok)
	}
	if c.len() != 1 {
		t.Errorf("len = %d after replacing one entry", c.len())
	}
}

func TestPageCacheIsConcurrent(t *testing.T) {
	c := newPageCache(16)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := key(strconv.Itoa(i%8), int64(i))
			c.Put(k, &rendered{etag: strconv.Itoa(i)})
			c.Get(k)
		}()
	}
	wg.Wait()
	if c.len() > 16 {
		t.Errorf("len = %d, over the maximum", c.len())
	}
}

func TestPageCacheHasAFloor(t *testing.T) {
	c := newPageCache(0)
	c.Put(key("a", 1), &rendered{})
	if c.len() != 1 {
		t.Errorf("len = %d, want 1: a cache of nothing renders every page twice", c.len())
	}
}
```

Create `internal/format/pypi/fuzz_test.go`:

```go
package pypi

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// fuzzBase is the page URL the two parsers resolve relative links against.
var fuzzBase = &url.URL{Scheme: "https", Host: "pypi.example", Path: "/simple/requests/"}

// fuzzUpstream is what the fuzzed pages are filtered against: a file is kept
// only if its host is one of these two.
var fuzzUpstream = &config.Upstream{Name: "up", URL: "https://pypi.example/simple/", FileHosts: []string{"files.example"}}

var fuzzRepo = &config.Repo{Name: "pypi", Deny: []string{"denied-*"}}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"", "requests", "Zope.Interface", "a__b", "---", "A-.-B", "ä", "\x00", strings.Repeat("-", 100)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got := Normalize(name)
		if again := Normalize(got); again != got {
			t.Fatalf("Normalize(%q) = %q, then %q: not idempotent", name, got, again)
		}
		if !IsNormalized(got) {
			t.Fatalf("Normalize(%q) = %q, which IsNormalized rejects", name, got)
		}
		if IsNormalized(name) != (got == name) {
			t.Fatalf("IsNormalized(%q) = %v but Normalize gives %q", name, IsNormalized(name), got)
		}
		if strings.ContainsAny(got, "._") || strings.Contains(got, "--") {
			t.Fatalf("Normalize(%q) = %q, which is not a PEP 503 name", name, got)
		}
		if len(got) > len(name) {
			t.Fatalf("Normalize(%q) grew to %q", name, got)
		}
	})
}

func FuzzParseJSON(f *testing.F) {
	f.Add(`{"meta":{"api-version":"1.1"},"name":"requests","versions":["1"],"tracks":["x"],` +
		`"files":[{"filename":"a-1.whl","url":"https://pypi.example/a-1.whl","hashes":{"sha256":"aa"},"yanked":"why","core-metadata":true,"unknown":{"deep":[1,2]}}]}`)
	f.Add(`{"files":[{"filename":"a","url":"//files.example/a"}]}`)
	// Regression: an entry with no url, or one whose url is only a fragment,
	// resolves to the page itself and must be dropped, never rendered as a
	// link that would download the page as a wheel.
	f.Add(`{"files":[{"filename":"a-1.whl"},{"filename":"b-1.whl","url":""},{"filename":"c-1.whl","url":"#sha256=aa"},{"filename":"d-1.whl","url":"?x=1"}]}`)
	f.Add(`{"files":[]}`)
	f.Add(`{}`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, body string) {
		p, err := ParseJSON([]byte(body), fuzzBase)
		if err != nil {
			return
		}
		checkParsed(t, p)
		Filter(p, fuzzUpstream, fuzzRepo, nil)
		checkFiltered(t, p)
		p.Name = "requests"
		out, err := RenderJSON(p, "up")
		if err != nil {
			t.Fatalf("a page that parsed did not render: %v (%q)", err, body)
		}
		if !json.Valid(out) {
			t.Fatalf("the rendered page is not JSON: %q from %q", out, body)
		}
		// Two renderings of one page must be byte for byte the same, or the
		// ETag of a page would move without its body moving.
		again, err := RenderJSON(p, "up")
		if err != nil || string(again) != string(out) {
			t.Fatalf("rendering is not stable: %v", err)
		}
		checkLinks(t, out)
		checkHTML(t, p)
	})
}

func FuzzParseHTML(f *testing.F) {
	f.Add(`<a href="a-1.whl#sha256=aa" data-requires-python="&gt;=3.8" data-yanked>a-1.whl</a>`)
	f.Add(`<html><head><base href="https://files.example/"></head><body><A HREF='x'>x</A>`)
	f.Add(`<!-- <a href=x>y</a> --><a href=z>z</a>`)
	f.Add(`<a href="&#65;&#x42;&amp;">&quot;</a>`)
	// Regression: an href that names no file of its own — only a fragment,
	// only a query, or the page's own URL — resolves to the page itself.
	f.Add(`<a href="#sha256=aa">a-1.whl</a><a href="?x=1">b-1.whl</a><a href="./">c-1.whl</a>`)
	f.Add(`<a`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, body string) {
		p, err := ParseHTML([]byte(body), fuzzBase)
		if err != nil {
			return
		}
		checkParsed(t, p)
		Filter(p, fuzzUpstream, fuzzRepo, nil)
		checkFiltered(t, p)
		p.Name = "requests"
		checkHTML(t, p)
		// A page parsed from HTML renders as JSON too, and that JSON is valid.
		out, err := RenderJSON(p, "up")
		if err != nil {
			t.Fatalf("a page that parsed did not render as JSON: %v", err)
		}
		if !json.Valid(out) {
			t.Fatalf("the rendered page is not JSON: %q", out)
		}
	})
}

func FuzzNegotiate(f *testing.F) {
	for _, s := range []string{"", "*/*", "text/html", mediaJSON, mediaHTMLv1,
		mediaJSON + ";q=0.9, text/html;q=0.1", "application/*;q=x", ";;;", ",,,", "a/b;q=0.5;c=d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, accept string) {
		got, ok := Negotiate(accept)
		if again, okAgain := Negotiate(accept); again != got || okAgain != ok {
			t.Fatalf("Negotiate(%q) is not deterministic", accept)
		}
		if !ok {
			// A refusal is a 406: the output is not used, but it must still be
			// a value the rest of the package understands.
			if got != OutputHTML {
				t.Fatalf("Negotiate(%q) refused with output %v", accept, got)
			}
			return
		}
		if ct := got.ContentType(); ct == "" {
			t.Fatalf("Negotiate(%q) = %v, whose content type is empty", accept, got)
		}
		if got != OutputHTML && got != OutputHTMLv1 && got != OutputJSON {
			t.Fatalf("Negotiate(%q) = %v, which is not an output", accept, got)
		}
		// An empty header, or one that only says */*, always gives HTML: that
		// is what every installer written before PEP 691 expects.
		if strings.TrimSpace(accept) == "" && got != OutputHTML {
			t.Fatalf("an empty Accept gave %v", got)
		}
	})
}

// checkParsed holds for every page either parser returns.
func checkParsed(t *testing.T, p *Page) {
	t.Helper()
	if p == nil {
		t.Fatal("a parser returned no page and no error")
	}
	for _, f := range p.Files {
		if f.Filename == "" {
			t.Fatalf("a file with no name: %+v", f)
		}
		u, err := url.Parse(f.URL)
		if err != nil {
			t.Fatalf("a file URL that does not parse: %q", f.URL)
		}
		if !u.IsAbs() {
			t.Fatalf("a file URL that was not resolved against the page: %q", f.URL)
		}
		// An entry that resolves to the page itself would be downloaded as a
		// distribution file on the first miss (review I4).
		if u.Host == fuzzBase.Host && u.Path == fuzzBase.Path {
			t.Fatalf("a file entry points at the page itself: %q", f.URL)
		}
	}
}

// checkFiltered holds for every page that went through Filter: nothing is
// left that KissMirror would refuse to fetch or could not store.
func checkFiltered(t *testing.T, p *Page) {
	t.Helper()
	for _, f := range p.Files {
		if store.ValidateKey(f.Filename) != nil || strings.Contains(f.Filename, "/") {
			t.Fatalf("a file whose name cannot be a key segment survived: %q", f.Filename)
		}
		u, err := url.Parse(f.URL)
		if err != nil {
			t.Fatalf("a URL that does not parse survived: %q", f.URL)
		}
		host := strings.ToLower(u.Host)
		if host != "pypi.example" && host != "files.example" {
			t.Fatalf("a file on %q survived the filter", u.Host)
		}
		if strings.HasPrefix(f.Filename, "denied-") {
			t.Fatalf("a denied file survived: %q", f.Filename)
		}
	}
}

// checkHTML renders the page as HTML and checks that what comes out can be
// read back: the links of a rendered page are what every installer follows.
func checkHTML(t *testing.T, p *Page) {
	t.Helper()
	out := RenderHTML(p, "up")
	if string(out) != string(RenderHTML(p, "up")) {
		t.Fatal("rendering HTML is not stable")
	}
	back, err := ParseHTML(out, fuzzBase)
	if err != nil {
		t.Fatalf("a rendered page does not parse: %v", err)
	}
	if len(back.Files) != len(p.Files) {
		t.Fatalf("a rendered page has %d links for %d files", len(back.Files), len(p.Files))
	}
}

// checkLinks makes sure every url in a rendered JSON page is the relative
// link of spec §8.3 and not something an upstream slipped in.
func checkLinks(t *testing.T, out []byte) {
	t.Helper()
	var doc struct {
		Files []struct {
			URL string `json:"url"`
		} `json:"files"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("the rendered page does not read back: %v", err)
	}
	for _, f := range doc.Files {
		if !strings.HasPrefix(f.URL, "../../files/up/requests/") {
			t.Fatalf("a rendered link points elsewhere: %q", f.URL)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/pypi/`
Expected: FAIL to build with `undefined: RenderJSON`, `undefined: RenderHTML`, `undefined: newPageCache`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/pypi/render.go`:

```go
package pypi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

// maxPageMaxAge caps what a page may be cached for by the client (spec §8.3).
// An upstream ttl of a day is right for KissMirror, which revalidates; it is
// not right for a client, which would then not see a new release for a day.
const maxPageMaxAge = 600 * time.Second

// pageAPIVersion is what a page rendered from an HTML upstream declares:
// sizes and versions (PEP 700) are not knowable from HTML (spec §8.3).
const pageAPIVersion = "1.0"

// The PEP 708 keys, which describe the upstream repository and not this one.
// A client that followed them would leave the mirror, and the pins of §6.1
// with it.
var pep708Keys = []string{"tracks", "alternate-locations"}

// fileLink is the link a rendered page carries: relative, so that the page
// works behind any reverse proxy and needs no base URL setting (spec §8.3).
// From /<repo>/simple/<project>/ it resolves to /<repo>/files/<upstream>/…
func fileLink(upstream, project string, f File) string {
	link := "../../files/" + url.PathEscape(upstream) + "/" + url.PathEscape(project) + "/" + url.PathEscape(f.Filename)
	if name, value := f.Hash(); name != "" {
		link += "#" + name + "=" + value
	}
	return link
}

// RenderJSON produces the PEP 691 JSON page.
//
// From a JSON upstream it is the document the upstream sent, with only the
// file URLs rewritten and the PEP 708 keys removed: every other field, known
// or not, reaches the client as it was written (spec §2, §8.3). Key order is
// not preserved — Go writes object keys sorted — which no JSON reader cares
// about.
func RenderJSON(p *Page, upstreamName string) ([]byte, error) {
	if !p.FromJSON() {
		return renderJSONFromHTML(p, upstreamName)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(p.JSON, &doc); err != nil {
		return nil, fmt.Errorf("pypi: the stored page could not be re-read: %w", err)
	}
	for _, k := range pep708Keys {
		delete(doc, k)
	}
	project := Normalize(p.Name)
	files := make([]json.RawMessage, 0, len(p.Files))
	for _, f := range p.Files {
		raw, err := rewriteFileURL(f, upstreamName, project)
		if err != nil {
			return nil, err
		}
		files = append(files, raw)
	}
	// The files array is rebuilt from the filtered list: an entry dropped by
	// spec §8.3 must not come back through the original document.
	encoded, err := json.Marshal(files)
	if err != nil {
		return nil, fmt.Errorf("pypi: the file list could not be written: %w", err)
	}
	doc["files"] = encoded
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("pypi: the page could not be written: %w", err)
	}
	return out, nil
}

// rewriteFileURL replaces the url of one file entry and leaves the rest of it
// alone.
func rewriteFileURL(f File, upstreamName, project string) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if len(f.raw) > 0 {
		if err := json.Unmarshal(f.raw, &obj); err != nil {
			return nil, fmt.Errorf("pypi: a file entry could not be re-read: %w", err)
		}
	}
	link, err := json.Marshal(fileLink(upstreamName, project, f))
	if err != nil {
		return nil, fmt.Errorf("pypi: a file link could not be written: %w", err)
	}
	obj["url"] = link
	for _, k := range pep708Keys {
		delete(obj, k)
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("pypi: a file entry could not be written: %w", err)
	}
	return raw, nil
}

// jsonPage and jsonFile are the document rendered for a page that came from
// an HTML upstream, where there is nothing to pass through.
type jsonPage struct {
	Meta  jsonMeta   `json:"meta"`
	Name  string     `json:"name"`
	Files []jsonFile `json:"files"`
}

type jsonMeta struct {
	APIVersion string `json:"api-version"`
}

type jsonFile struct {
	Filename string            `json:"filename"`
	URL      string            `json:"url"`
	Hashes   map[string]string `json:"hashes"`
	Requires string            `json:"requires-python,omitempty"`
	// Both spellings are written, as in HTML: PEP 714 renamed the key and
	// clients in the field read one or the other.
	CoreMetadata     any   `json:"core-metadata,omitempty"`
	DistInfoMetadata any   `json:"dist-info-metadata,omitempty"`
	Yanked           any   `json:"yanked,omitempty"`
	GPGSig           *bool `json:"gpg-sig,omitempty"`
}

func renderJSONFromHTML(p *Page, upstreamName string) ([]byte, error) {
	project := Normalize(p.Name)
	doc := jsonPage{Meta: jsonMeta{APIVersion: pageAPIVersion}, Name: project, Files: []jsonFile{}}
	for _, f := range p.Files {
		jf := jsonFile{
			Filename: f.Filename,
			URL:      fileLink(upstreamName, project, f),
			Hashes:   f.Hashes,
			Requires: f.RequiresPython,
			GPGSig:   f.GPGSig,
		}
		if jf.Hashes == nil {
			jf.Hashes = map[string]string{}
		}
		if m := f.CoreMetadata; m != nil {
			var v any = true
			if len(m.Hashes) > 0 {
				v = m.Hashes
			}
			jf.CoreMetadata, jf.DistInfoMetadata = v, v
		}
		switch {
		case f.Yanked && f.YankedReason != "":
			jf.Yanked = f.YankedReason
		case f.Yanked:
			jf.Yanked = true
		}
		doc.Files = append(doc.Files, jf)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("pypi: the page could not be written: %w", err)
	}
	return out, nil
}

// RenderHTML produces the PEP 503 page, with the attributes of spec §8.3:
// data-requires-python, data-yanked, and both spellings of the core-metadata
// attribute.
func RenderHTML(p *Page, upstreamName string) []byte {
	project := Normalize(p.Name)
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"" + pageAPIVersion + "\">\n    <title>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</title>\n  </head>\n  <body>\n    <h1>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</h1>\n")
	for _, f := range p.Files {
		b.WriteString("    <a href=\"")
		b.WriteString(html.EscapeString(fileLink(upstreamName, project, f)))
		b.WriteString("\"")
		if f.RequiresPython != "" {
			b.WriteString(" data-requires-python=\"" + html.EscapeString(f.RequiresPython) + "\"")
		}
		if f.Yanked {
			b.WriteString(" data-yanked=\"" + html.EscapeString(f.YankedReason) + "\"")
		}
		if m := f.CoreMetadata; m != nil {
			v := "true"
			if name, value := firstHash(m.Hashes); name != "" {
				v = name + "=" + value
			}
			v = html.EscapeString(v)
			b.WriteString(" data-core-metadata=\"" + v + "\" data-dist-info-metadata=\"" + v + "\"")
		}
		if f.GPGSig != nil {
			b.WriteString(" data-gpg-sig=\"" + strconv.FormatBool(*f.GPGSig) + "\"")
		}
		b.WriteString(">")
		b.WriteString(html.EscapeString(f.Filename))
		b.WriteString("</a><br/>\n")
	}
	b.WriteString("  </body>\n</html>\n")
	return []byte(b.String())
}

// firstHash picks the hash an attribute advertises: sha256 when there is one,
// else the first by name, so that two renderings agree.
func firstHash(h map[string]string) (string, string) {
	return File{Hashes: h}.Hash()
}

// ETag is the validator of a rendered body: its sha256, quoted. It changes
// when the body does and not when anything else does, so a client that comes
// back with If-None-Match gets a 304 across restarts and across nodes.
func ETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// CacheControl is how long a client may keep a rendered page: the upstream's
// ttl, capped at ten minutes (spec §8.3).
func CacheControl(ttl config.TTL) string {
	d := maxPageMaxAge
	if !ttl.Forever && ttl.D < d {
		d = ttl.D
	}
	if d < 0 {
		d = 0
	}
	return "max-age=" + strconv.FormatInt(int64(d/time.Second), 10)
}
```

Create `internal/format/pypi/lru.go`:

```go
package pypi

import (
	"container/list"
	"sync"
)

// renderedPages is how many rendered pages are kept in memory (spec §8.3).
// A page is a few kilobytes and rendering one costs a parse: 256 covers the
// projects a build touches over and over without giving the cache a size
// worth configuring.
const renderedPages = 256

// pageKey identifies a rendered page. fetchedAt is the nanosecond stamp of
// the stored body: it changes exactly when the upstream's bytes change, so an
// entry can never be stale — a new body is a new key, and the old one falls
// out of the list on its own (spec §4.5, the stamp check).
type pageKey struct {
	repo      string
	upstream  string
	project   string
	json      bool // the two HTML outputs share one body
	fetchedAt int64
}

// rendered is one page as it goes out: the body and its validator, computed
// once.
type rendered struct {
	body []byte
	etag string
}

// pageCache is a small LRU of rendered pages, safe for concurrent use.
type pageCache struct {
	mu    sync.Mutex
	max   int
	order *list.List // front is the most recently used; values are pageKey
	items map[pageKey]*list.Element
	vals  map[pageKey]*rendered
}

func newPageCache(max int) *pageCache {
	if max < 1 {
		max = 1
	}
	return &pageCache{max: max, order: list.New(), items: map[pageKey]*list.Element{}, vals: map[pageKey]*rendered{}}
}

func (c *pageCache) Get(k pageKey) (*rendered, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return c.vals[k], true
}

// Put stores a rendered page. The value is treated as read-only from here on:
// every request for the same body shares the one slice.
func (c *pageCache) Put(k pageKey, v *rendered) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		c.order.MoveToFront(el)
		c.vals[k] = v
		return
	}
	c.items[k] = c.order.PushFront(k)
	c.vals[k] = v
	for c.order.Len() > c.max {
		last := c.order.Back()
		old := last.Value.(pageKey)
		c.order.Remove(last)
		delete(c.items, old)
		delete(c.vals, old)
	}
}

func (c *pageCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/pypi/ && go test ./internal/format/pypi/ -run '^$' -fuzz FuzzParseHTML -fuzztime 10s`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The fuzz run prints its statistics and ends with PASS; run the other three targets the same way once.

- [ ] **Step 5: Commit**

```bash
git add internal/format/pypi
git commit -m "feat(pypi): page rendering with relative links, ETag and cache control, the rendered-page LRU, the fuzz targets"
```

---

### Task 7: PyPI: the handler — pages, files, the listing, the guides

The format itself. Routing under `/<repo>/`: `GET`/`HEAD /simple/` (the listing, from `index.Names`, cached 30 s, empty with `Cache-Control: no-store` while there is no index, denied names filtered out), `/simple/<project>/` (the project page: `engine.Page` with the §8.3 Accept header, the parser chosen by the content type, `Filter`, the rendered output of the negotiation, the LRU, `Vary: Accept`, `ETag`/`If-None-Match` → 304, `Cache-Control`; a non-normalised name or a missing slash is a relative 301), `/files/<upstream>/<project>/<filename>[.metadata]` (§8.4: the upstream must exist and be a candidate for the project, the deny list applies, then `engine.ServeFile` with a `Resolve` that is called only on a miss: the page of that one upstream through `PageFrom`, revalidated once when the filename is absent and the page was not asked during this request, `ErrReplaced` retried once; the URL and the sha256 the page gives; for `.metadata` the URL plus `.metadata` and the hash from the core-metadata attribute); 405 otherwise; 400 with no result for a segment that cannot be a key. Every answer is recorded exactly once. The seven guides of §11.7 (pip, uv, poetry, Dockerfile on the official `python` image, GitLab CI, GitHub Actions, Jenkins) with the fixed snippet identifiers `pip.conf`, `pip.env`, `uv.toml`, `uv.env`, `poetry.config`, `dockerfile.python`, `gitlab-ci`, `github-actions`, `jenkins`; plain http renders `trusted-host` as the hostname alone (pip 9.0.3 rejects a port); a pinned repo leads with the single-index setup.

**Files:**
- Create: `internal/format/pypi/handler.go`
- Create: `internal/format/pypi/page.go`
- Create: `internal/format/pypi/files.go`
- Create: `internal/format/pypi/root.go`
- Create: `internal/format/pypi/guides.go`
- Create: `internal/format/pypi/guides/pip.tmpl`
- Create: `internal/format/pypi/guides/uv.tmpl`
- Create: `internal/format/pypi/guides/poetry.tmpl`
- Create: `internal/format/pypi/guides/docker.tmpl`
- Create: `internal/format/pypi/guides/gitlab-ci.tmpl`
- Create: `internal/format/pypi/guides/github-actions.tmpl`
- Create: `internal/format/pypi/guides/jenkins.tmpl`
- Test: `internal/format/pypi/harness_test.go`
- Test: `internal/format/pypi/handler_test.go`
- Test: `internal/format/pypi/page_test.go`
- Test: `internal/format/pypi/files_test.go`
- Test: `internal/format/pypi/root_test.go`
- Test: `internal/format/pypi/guides_test.go`

**Interfaces:**
- Consumes: Tasks 3–6; `cache.Engine.Page`, `PageFrom`, `ServeFile`, `Record`, `Fail`, `Candidate`, `Denied`, `CacheHeader`, `ErrReplaced` (Plan B).
- Produces: `pypi.Format`, `New(d format.Deps) *Format` implementing `format.Format` (`Name()` = `config.FormatPyPI`, `Handler(repo)`, `PackageName(key)`, `Guides()`); `Guides() []guides.Template`. Test rig (package-private): `newRig`, `fakeUpstream` (JSON and HTML modes), `recordedOnce`, `eventually`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/pypi/harness_test.go`:

```go
package pypi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// fakeUpstream is a scriptable upstream: one handler per path, and a count of
// the requests each path received, which is how the tests of spec §8.4 show
// that a hit reads no page.
type fakeUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	hits     map[string]int
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{handlers: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		h := u.handlers[r.URL.Path]
		u.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

func (u *fakeUpstream) hitsOf(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

// page serves a project page of the given content type, honouring
// If-None-Match so that a revalidation can end in a 304.
func (u *fakeUpstream) page(project, contentType, body string) {
	u.handle("/simple/"+project+"/", func(w http.ResponseWriter, r *http.Request) {
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", contentType)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
}

// file serves a distribution file.
func (u *fakeUpstream) file(path, body string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// clock is a time source the tests move by hand: the ten-second floor of
// spec §8.4 and the thirty seconds of the listing are not worth waiting for.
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

// noIndexer is the engine's index. The format never reads it, and what it
// writes is not what these tests are about.
type noIndexer struct{}

func (noIndexer) Upsert(index.Row) error      { return nil }
func (noIndexer) Delete(_, _, _ string) error { return nil }

// fakeLister stands in for the index's listing (spec §8.2).
type fakeLister struct {
	mu    sync.Mutex
	names []string
	ready bool
	calls int
	err   error
}

func (l *fakeLister) Names(string) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return append([]string(nil), l.names...), l.err
}

func (l *fakeLister) Ready() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ready
}

func (l *fakeLister) set(names []string, ready bool) {
	l.mu.Lock()
	l.names, l.ready = names, ready
	l.mu.Unlock()
}

func (l *fakeLister) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// answer is one call of cache.Options.OnRequest: what the tests count to
// check that every request is recorded exactly once.
type answer struct {
	path   string
	out    cache.Outcome
	method string
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name     string
	names    []string // pinned names
	hosts    []string // file_hosts
	ttl      config.TTL
	notFound time.Duration
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix the way the server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	fmt     *Format
	ups     map[string]*fakeUpstream
	lister  *fakeLister
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, lister: &fakeLister{},
		events: metrics.NewEvents(), clock: &clock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)},
		repo: &config.Repo{Name: "pypi", Format: config.FormatPyPI},
	}
	for _, s := range specs {
		u := newUpstream(t)
		g.ups[s.name] = u
		ttl := s.ttl
		if ttl.D == 0 && !ttl.Forever {
			ttl.D = time.Hour
		}
		nf := s.notFound
		if nf == 0 {
			nf = 10 * time.Minute
		}
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			// The url of a pypi upstream is the root of the simple index
			// (spec §5.3), which is what the fake upstream serves under
			// /simple/<project>/ — the same shape as https://pypi.org/simple/.
			Name: s.name, URL: u.URL + "/simple/", Names: s.names, FileHosts: s.hosts,
			TTL: ttl, NotFoundTTL: config.Duration(nf), MaxDownloads: 8,
		})
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: noIndexer{}, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, o cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, out: o, method: r.Method})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.fmt = New(format.Deps{Engine: g.eng, Index: g.lister, Events: g.events, Now: g.clock.now})
	g.front = httptest.NewServer(http.StripPrefix("/pypi", g.fmt.Handler(g.repo)))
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
func (g *rig) do(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	// Redirects are the answers under test: they are never followed here.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.do(http.MethodGet, path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

// settle waits until the engine has no work in progress: a fill leaves the
// table a moment after the client was answered, and a request that arrives in
// between would join it instead of asking the upstream.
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

// prime fetches a path and waits for the object to be committed.
func (g *rig) prime(path string, id store.ID) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.get(path)
	eventually(g.t, "the commit of "+id.String(), func() bool {
		_, err := g.st.Stat(ctx, id)
		return err == nil
	})
	g.settle()
	return resp, body
}

func (g *rig) held(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

func (g *rig) heldCount() int {
	n := 0
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		n++
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	return n
}

// recorded returns the answers recorded for a path, in order. The path is
// the one a client asks for; what the handler saw has the repo prefix
// stripped, exactly as the server strips it.
func (g *rig) recorded(path string) []answer {
	path = strings.TrimPrefix(path, "/pypi")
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

// recordedOnce asserts that a path was answered exactly once and returns it.
func (g *rig) recordedOnce(path string) answer {
	g.t.Helper()
	eventually(g.t, "the answer for "+path+" to be recorded", func() bool {
		return len(g.recorded(path)) >= 1
	})
	got := g.recorded(path)
	if len(got) != 1 {
		g.t.Fatalf("%s: recorded %d times, want once: %+v", path, len(got), got)
	}
	return got[0]
}

func (g *rig) forget() {
	g.mu.Lock()
	g.answers = nil
	g.mu.Unlock()
}

func id(upstream, key string) store.ID {
	return store.ID{Repo: "pypi", Upstream: upstream, Key: key}
}

// eventually waits for a condition another goroutine brings about. Nothing in
// these tests sleeps to synchronise.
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

// jsonPageBody is a PEP 691 page with one file, an unknown field and the two
// PEP 708 keys.
func jsonPageBody(u *fakeUpstream, project, filename, digest string) string {
	return `{
  "meta": {"api-version": "1.1"},
  "name": "` + project + `",
  "versions": ["1.0"],
  "tracks": ["https://pypi.org/simple/` + project + `/"],
  "alternate-locations": ["https://mirror.example/simple/` + project + `/"],
  "files": [
    {
      "filename": "` + filename + `",
      "url": "` + u.URL + `/packages/` + filename + `",
      "hashes": {"sha256": "` + digest + `"},
      "requires-python": ">=3.8",
      "core-metadata": {"sha256": "` + sum("metadata of "+filename) + `"},
      "size": ` + strconv.Itoa(len("body of "+filename)) + `,
      "upload-time": "2026-09-01T10:00:00.000000Z",
      "yanked": false,
      "provenance": "https://pypi.org/integrity/` + filename + `/provenance",
      "a-future-field": {"kept": true}
    }
  ]
}`
}

// errListing is the failure of a listing read.
var errListing = errors.New("pypi: the index is unhappy")
```

Create `internal/format/pypi/handler_test.go`:

```go
package pypi

import (
	"net/http"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
)

func TestFormatIsAFormat(t *testing.T) {
	var _ format.Format = New(format.Deps{})
	if got := New(format.Deps{}).Name(); got != config.FormatPyPI {
		t.Errorf("Name = %q", got)
	}
}

func TestPackageName(t *testing.T) {
	f := New(format.Deps{})
	cases := map[string]string{
		"simple/requests/page":                           "requests",
		"files/requests/requests-2.32.3.whl":             "requests",
		"files/requests/requests-2.32.3.whl.metadata":    "requests",
		"files/zope-interface/zope.interface-5.0.tar.gz": "zope-interface",
		"files/requests":                                 "",
		"simple/requests":                                "",
		"":                                               "",
		"whatever":                                       "",
	}
	for key, want := range cases {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestMethodOtherThanGETOrHEADIs405(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, _, err := g.do(method, "/pypi/simple/requests/")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", method, resp.StatusCode)
		}
		if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s: Allow = %q", method, got)
		}
	}
	// A refused method is counted as a request with no result (spec §6.8).
	for _, a := range g.recorded("/pypi/simple/requests/") {
		if a.out.Result != "" {
			t.Errorf("a 405 was recorded with result %q", a.out.Result)
		}
	}
	if n := len(g.recorded("/pypi/simple/requests/")); n != 3 {
		t.Errorf("%d answers recorded for 3 requests", n)
	}
}

func TestRedirectsToTheCanonicalURL(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	cases := map[string]string{
		"/pypi/simple/requests":       "requests/",    // the trailing slash
		"/pypi/simple/Requests/":      "../requests/", // the normalised name
		"/pypi/simple/zope.interface": "zope-interface/",
		"/pypi/simple/A_b/":           "../a-b/",
		"/pypi/simple":                "simple/",
	}
	for path, want := range cases {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Errorf("%s: status %d, want 301", path, resp.StatusCode)
			continue
		}
		if got := resp.Header.Get("Location"); got != want {
			t.Errorf("%s: Location = %q, want %q", path, got, want)
		}
		// Relative, so that the page works behind any reverse proxy.
		if len(want) > 0 && want[0] == '/' {
			t.Errorf("%s: an absolute redirect leaks the instance's own prefix", path)
		}
		if out := g.recordedOnce(path).out; out.Status != http.StatusMovedPermanently || out.Result != "" {
			t.Errorf("%s: recorded %+v", path, out)
		}
		g.forget()
	}
}

func TestRedirectResolvesToTheCanonicalPath(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("zope-interface", mediaJSON, jsonPageBody(u, "zope-interface", "z-1.whl", "aa"))

	// The client follows the redirect, as a real one does.
	client := &http.Client{}
	resp, err := client.Get(g.front.URL + "/pypi/simple/Zope.Interface")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Request.URL.Path; got != "/pypi/simple/zope-interface/" {
		t.Errorf("the redirect landed on %q", got)
	}
}

func TestUnknownPathsAre404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	for _, path := range []string{
		"/pypi/", "/pypi/other", "/pypi/simple/a/b/", "/pypi/files/", "/pypi/files/main/",
		"/pypi/files/main/requests/", "/pypi/files/main/requests/a/b", "/pypi/files/main/Requests/x.whl",
	} {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestEtagMatches(t *testing.T) {
	cases := []struct {
		header, etag string
		want         bool
	}{
		{`"a"`, `"a"`, true},
		{`"b", "a"`, `"a"`, true},
		{`W/"a"`, `"a"`, true},
		{"*", `"a"`, true},
		{`"b"`, `"a"`, false},
		{"", `"a"`, false},
	}
	for _, c := range cases {
		if got := etagMatches(c.header, c.etag); got != c.want {
			t.Errorf("etagMatches(%q, %q) = %v", c.header, c.etag, got)
		}
	}
}

func TestEveryAnswerIsRecordedExactlyOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", wheel, sum("body")))
	u.file("/packages/"+wheel, "body")
	g.lister.set([]string{"requests"}, true)

	paths := []string{
		"/pypi/simple/",
		"/pypi/simple/requests/",
		"/pypi/simple/Requests/",
		"/pypi/simple/absent/",
		"/pypi/files/main/requests/" + wheel,
		"/pypi/files/nowhere/requests/" + wheel,
		"/pypi/nothing-here",
	}
	for _, path := range paths {
		g.forget()
		g.get(path)
		if a := g.recordedOnce(path); a.out.Status == 0 {
			t.Errorf("%s: recorded with no status: %+v", path, a.out)
		}
	}
	// A 406 is counted too, with no result.
	g.forget()
	g.get("/pypi/simple/requests/", "Accept", "application/xml")
	if out := g.recordedOnce("/pypi/simple/requests/").out; out.Status != http.StatusNotAcceptable || out.Result != "" {
		t.Errorf("406 recorded as %+v", out)
	}
}

func TestFailuresCarryTheCacheHeader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	resp, _ := g.get("/pypi/simple/absent/")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.NotFound) {
		t.Errorf("cache header on a 404 = %q", got)
	}
}
```

Create `internal/format/pypi/page_test.go`:

```go
package pypi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

// htmlPageBody is the kind of page a Nexus-like upstream serves: HTML only,
// with relative links.
const htmlPageBody = `<!DOCTYPE html>
<html><head><meta name="pypi:repository-version" content="1.0"></head><body>
<a href="../../packages/requests-2.32.3-py3-none-any.whl#sha256=aa" data-requires-python="&gt;=3.8" data-dist-info-metadata="sha256=bb">requests-2.32.3-py3-none-any.whl</a><br/>
<a href="../../packages/requests-2.31.0.tar.gz#sha256=cc" data-yanked="broken">requests-2.31.0.tar.gz</a><br/>
</body></html>`

func TestPageFromAJSONUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "requests-2.32.3-py3-none-any.whl", "aa"))

	resp, body := g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != mediaJSON {
		t.Errorf("content type = %q", got)
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("Vary = %q", got)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("cache header = %q", got)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	// Unknown fields pass through, only the URL is rewritten (spec §8.3).
	f := doc["files"].([]any)[0].(map[string]any)
	if f["url"] != "../../files/main/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %v", f["url"])
	}
	if f["a-future-field"] == nil || f["provenance"] == nil || f["size"] == nil {
		t.Errorf("a field was dropped: %v", f)
	}
	if doc["versions"] == nil || doc["meta"].(map[string]any)["api-version"] != "1.1" {
		t.Errorf("PEP 700 fields lost: %v", doc)
	}
	// PEP 708 keys are removed: they point away from this mirror.
	if doc["tracks"] != nil || doc["alternate-locations"] != nil {
		t.Errorf("PEP 708 keys survived: %v", doc)
	}
	if out := g.recordedOnce("/pypi/simple/requests/").out; out.Result != cache.Miss || out.Status != 200 {
		t.Errorf("recorded %+v", out)
	}
}

func TestPageFromAnHTMLUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "nexus"})
	g.ups["nexus"].page("requests", "text/html; charset=utf-8", htmlPageBody)

	resp, body := g.get("/pypi/simple/requests/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != htmlCharset {
		t.Errorf("content type = %q", got)
	}
	// Links are relative and point back at this instance.
	if !strings.Contains(body, `href="../../files/nexus/requests/requests-2.32.3-py3-none-any.whl#sha256=aa"`) {
		t.Errorf("link not rewritten:\n%s", body)
	}
	if !strings.Contains(body, `data-requires-python="&gt;=3.8"`) || !strings.Contains(body, `data-yanked="broken"`) {
		t.Errorf("attributes lost:\n%s", body)
	}
	// The old spelling is read and both spellings are written.
	if !strings.Contains(body, `data-core-metadata="sha256=bb"`) || !strings.Contains(body, `data-dist-info-metadata="sha256=bb"`) {
		t.Errorf("core metadata:\n%s", body)
	}

	// The same page as JSON declares api-version 1.0.
	resp, body = g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var doc jsonPage
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" || doc.Name != "requests" || len(doc.Files) != 2 {
		t.Fatalf("json from an HTML upstream: %+v", doc)
	}
	if doc.Files[0].URL != "../../files/nexus/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %q", doc.Files[0].URL)
	}
}

func TestPageDropsFilesOfAForeignHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, `{"meta":{"api-version":"1.0"},"name":"requests","files":[
      {"filename":"good-1.whl","url":"`+u.URL+`/p/good-1.whl","hashes":{}},
      {"filename":"evil-1.whl","url":"https://evil.example/p/evil-1.whl","hashes":{}},
      {"filename":"evil-2.whl","url":"https://evil.example/p/evil-2.whl","hashes":{}},
      {"filename":"a/b.whl","url":"`+u.URL+`/p/ab.whl","hashes":{}},
      {"filename":"blocked-1.whl","url":"`+u.URL+`/p/blocked-1.whl","hashes":{}}]}`)
	g.repo.Deny = []string{"blocked-*"}

	_, body := g.get("/pypi/simple/requests/")
	for _, gone := range []string{"evil-1.whl", "evil-2.whl", "a/b.whl", "blocked-1.whl"} {
		if strings.Contains(body, gone) {
			t.Errorf("%s was served:\n%s", gone, body)
		}
	}
	if !strings.Contains(body, "good-1.whl") {
		t.Errorf("the good file was dropped too:\n%s", body)
	}
	// One event per upstream and host, not one per file.
	var events []string
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "evil.example") {
			events = append(events, ev.Message)
		}
	}
	if len(events) != 1 {
		t.Fatalf("%d events for one foreign host: %v", len(events), events)
	}
	// And not one per request either.
	g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	n := 0
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "evil.example") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the same misconfiguration was announced %d times", n)
	}
}

func TestPageNegotiation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	cases := []struct {
		accept, contentType string
	}{
		{"", htmlCharset},
		{"*/*", htmlCharset},
		{"text/html", htmlCharset},
		{mediaHTMLv1, mediaHTMLv1},
		{mediaJSON, mediaJSON},
		{mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, text/html;q=0.01", mediaJSON},
	}
	for _, c := range cases {
		resp, body := g.get("/pypi/simple/requests/", "Accept", c.accept)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Accept %q: status %d: %s", c.accept, resp.StatusCode, body)
		}
		if got := resp.Header.Get("Content-Type"); got != c.contentType {
			t.Errorf("Accept %q: content type %q, want %q", c.accept, got, c.contentType)
		}
		if got := resp.Header.Get("Vary"); got != "Accept" {
			t.Errorf("Accept %q: Vary = %q", c.accept, got)
		}
	}

	// Nothing acceptable is a 406, which still says that the answer varies.
	resp, _ := g.get("/pypi/simple/requests/", "Accept", "application/xml")
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("status %d, want 406", resp.StatusCode)
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("406 Vary = %q", got)
	}
}

func TestPageETagAndConditionalRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	resp, body := g.get("/pypi/simple/requests/")
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=600" {
		t.Errorf("Cache-Control = %q, want the 600 s cap", got)
	}
	resp2, body2 := g.get("/pypi/simple/requests/", "If-None-Match", etag)
	if resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("status %d, want 304", resp2.StatusCode)
	}
	if body2 != "" {
		t.Errorf("a 304 carried a body: %q", body2)
	}
	if resp2.Header.Get("ETag") != etag {
		t.Errorf("the 304 lost the ETag")
	}
	// The JSON representation has its own validator.
	resp3, _ := g.get("/pypi/simple/requests/", "Accept", mediaJSON, "If-None-Match", etag)
	if resp3.StatusCode != http.StatusOK {
		t.Errorf("the JSON page was answered 304 with the HTML validator")
	}
	if len(body) == 0 {
		t.Error("empty page")
	}
}

func TestPageCacheControlFollowsAShortTTL(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: 90 * time.Second}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))
	resp, _ := g.get("/pypi/simple/requests/")
	if got := resp.Header.Get("Cache-Control"); got != "max-age=90" {
		t.Errorf("Cache-Control = %q", got)
	}
}

func TestPageIsRenderedOncePerStoredBody(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	g.get("/pypi/simple/requests/")
	g.settle()
	if n := g.fmt.pages.len(); n != 1 {
		t.Fatalf("%d rendered pages after one request", n)
	}
	// The same body in the other representation is a second entry.
	g.get("/pypi/simple/requests/", "Accept", mediaJSON)
	if n := g.fmt.pages.len(); n != 2 {
		t.Fatalf("%d rendered pages for two representations", n)
	}
	// The same request again renders nothing new.
	g.get("/pypi/simple/requests/")
	if n := g.fmt.pages.len(); n != 2 {
		t.Fatalf("%d rendered pages: a hit re-rendered the page", n)
	}

	// A new body upstream is a new key: fetched_at moved.
	g.clock.advance(2 * time.Hour)
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-2.whl", "bb"))
	_, body := g.get("/pypi/simple/requests/")
	if !strings.Contains(body, "r-2.whl") {
		t.Fatalf("the old rendering was served:\n%s", body)
	}
	if n := g.fmt.pages.len(); n != 3 {
		t.Fatalf("%d rendered pages after the body changed", n)
	}
}

func TestPageIsServedFromTheStoreWithoutAskingTheUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	g.get("/pypi/simple/requests/")
	g.settle()
	before := u.hitsOf("/simple/requests/")
	resp, _ := g.get("/pypi/simple/requests/")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("cache header = %q, want hit", got)
	}
	if after := u.hitsOf("/simple/requests/"); after != before {
		t.Errorf("a fresh page was fetched again: %d then %d", before, after)
	}
}

func TestPageErrorsAreAnsweredAndCountedOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked"}

	// 404: the upstream does not have it.
	resp, _ := g.get("/pypi/simple/absent/")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/absent/").out; out.Result != cache.NotFound {
		t.Errorf("recorded %+v", out)
	}
	// 403: the deny list.
	resp, _ = g.get("/pypi/simple/blocked/")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/blocked/").out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestHEADOnAPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", "r-1.whl", "aa"))

	resp, body, err := g.do(http.MethodHead, "/pypi/simple/requests/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") == "" || resp.Header.Get("Content-Length") == "0" {
		t.Errorf("a HEAD must describe the body it does not send: %v", resp.Header)
	}
	if a := g.recordedOnce("/pypi/simple/requests/"); a.method != http.MethodHead || a.out.Result != cache.Miss {
		t.Errorf("recorded %+v", a)
	}
}

// A pypi upstream's url is the root of the simple index, exactly what one
// would give pip as --index-url (spec §5.3): the shipped preset is
// https://pypi.org/simple/, so the page of a project is that URL plus the
// project. Nothing here asks the network: the URL the engine would fetch is
// the one LookupRequest.URL builds.
func TestPageURLIsTheUpstreamURLPlusTheProject(t *testing.T) {
	for _, c := range []struct{ upstream, project, want string }{
		{"https://pypi.org/simple/", "requests", "https://pypi.org/simple/requests/"},
		{"https://nexus.corp/repository/pypi-hosted/simple/", "zope-interface", "https://nexus.corp/repository/pypi-hosted/simple/zope-interface/"},
	} {
		up := &config.Upstream{Name: "u", URL: c.upstream}
		h := &repoHandler{repo: &config.Repo{Name: "pypi", Upstreams: []*config.Upstream{up}}}
		if got := h.pageRequest(c.project, pageKeyFor(c.project)).URL(up); got != c.want {
			t.Errorf("page URL for %s of %s = %s, want %s", c.project, c.upstream, got, c.want)
		}
	}
}

// The store key keeps the "simple/" prefix of spec §4.2 even though the URL
// does not: the two are unrelated spellings.
func TestPageKeyKeepsTheSimplePrefix(t *testing.T) {
	if got := pageKeyFor("requests"); got != "simple/requests/page" {
		t.Errorf("page key = %s", got)
	}
}
```

Create `internal/format/pypi/files_test.go`:

```go
package pypi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

const wheel = "requests-2.32.3-py3-none-any.whl"

// oneFilePage sets an upstream up with a project page and the file it lists.
func oneFilePage(g *rig, upstream, project, filename, body string) {
	u := g.ups[upstream]
	u.page(project, mediaJSON, jsonPageBody(u, project, filename, sum(body)))
	u.file("/packages/"+filename, body)
	u.file("/packages/"+filename+".metadata", "metadata of "+filename)
}

func TestFileIsDownloadedThenServedFromTheStore(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	oneFilePage(g, "main", "requests", wheel, "body of "+wheel)
	path := "/pypi/files/main/requests/" + wheel

	resp, body := g.prime(path, id("main", "files/requests/"+wheel))
	if resp.StatusCode != http.StatusOK || body != "body of "+wheel {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("cache header = %q", got)
	}

	// A hit reads no page: the count of page requests does not move (§8.4.2).
	pages := g.ups["main"].hitsOf("/simple/requests/")
	g.forget()
	resp, body = g.get(path)
	if resp.StatusCode != http.StatusOK || body != "body of "+wheel {
		t.Fatalf("second request: status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("cache header = %q, want hit", got)
	}
	if now := g.ups["main"].hitsOf("/simple/requests/"); now != pages {
		t.Errorf("a hit read the page: %d then %d", pages, now)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Hit {
		t.Errorf("recorded %+v", out)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("Cache-Control = %q: a distribution file never changes", got)
	}
}

func TestFileResolvesThroughThePageOfItsOwnUpstreamOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	oneFilePage(g, "second", "requests", wheel, "from second")
	// The first upstream has the project too, with another file.
	u1 := g.ups["first"]
	u1.page("requests", mediaJSON, jsonPageBody(u1, "requests", "other-1.whl", "aa"))

	resp, body := g.get("/pypi/files/second/requests/" + wheel)
	if resp.StatusCode != http.StatusOK || body != "from second" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if n := u1.hitsOf("/simple/requests/"); n != 0 {
		t.Errorf("the page of another upstream was read %d times", n)
	}
}

func TestFileAbsentFromAFreshPageRevalidatesOnceAndNotAgainWithinTenSeconds(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main", ttl: config.TTL{D: time.Hour}})
	oneFilePage(g, "main", "requests", wheel, "body")
	u := g.ups["main"]
	path := "/pypi/simple/requests/"

	// Warm the page up, so that the copy is fresh, and step past the floor:
	// a page checked a moment ago is not asked about at all.
	g.get(path)
	g.settle()
	g.clock.advance(11 * time.Second)
	after := u.hitsOf("/simple/requests/")

	// A name that is not on the fresh page: one revalidation, then 404.
	resp, _ := g.get("/pypi/files/main/requests/absent-1.whl")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 1 {
		t.Fatalf("%d revalidations, want exactly one", got)
	}
	after = u.hitsOf("/simple/requests/")

	// Again, within ten seconds: the upstream is left alone (§8.4 step 3).
	for range 3 {
		resp, _ = g.get("/pypi/files/main/requests/absent-1.whl")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status %d, want 404", resp.StatusCode)
		}
	}
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 0 {
		t.Errorf("%d more upstream requests within the ten-second floor", got)
	}

	// Past the floor, one more revalidation is allowed.
	g.clock.advance(11 * time.Second)
	g.get("/pypi/files/main/requests/absent-1.whl")
	g.settle()
	if got := u.hitsOf("/simple/requests/") - after; got != 1 {
		t.Errorf("%d revalidations past the floor, want one", got)
	}
}

func TestFileFromAPinnedNameOnTheWrongUpstreamIsRefused(t *testing.T) {
	g := newRig(t,
		upstreamSpec{name: "public"},
		upstreamSpec{name: "internal", names: []string{"acme-*"}},
	)
	oneFilePage(g, "internal", "acme-tools", "acme-tools-1.0.whl", "internal body")
	// The public upstream serves a file of the same name: a hand-made URL
	// must not be able to pull it (spec §8.4 step 1).
	pu := g.ups["public"]
	pu.page("acme-tools", mediaJSON, jsonPageBody(pu, "acme-tools", "acme-tools-1.0.whl", "aa"))
	pu.file("/packages/acme-tools-1.0.whl", "public body")

	path := "/pypi/files/public/acme-tools/acme-tools-1.0.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if n := pu.hitsOf("/simple/acme-tools/"); n != 0 {
		t.Errorf("the wrong upstream was asked %d times", n)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
	// The right upstream serves it.
	resp, body := g.get("/pypi/files/internal/acme-tools/acme-tools-1.0.whl")
	if resp.StatusCode != http.StatusOK || body != "internal body" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestFileOfAnUnknownUpstreamIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/files/nowhere/requests/" + wheel
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestFileOnTheDenyListIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked*"}
	oneFilePage(g, "main", "blocked-tool", "blocked-tool-1.whl", "body")
	path := "/pypi/files/main/blocked-tool/blocked-tool-1.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.Refused {
		t.Errorf("recorded %+v", out)
	}
}

func TestMetadataURLAndHashComeFromCoreMetadata(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	oneFilePage(g, "main", "requests", wheel, "body of "+wheel)
	path := "/pypi/files/main/requests/" + wheel + ".metadata"

	resp, body := g.prime(path, id("main", "files/requests/"+wheel+".metadata"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if body != "metadata of "+wheel {
		t.Errorf("body = %q", body)
	}
	// The hash of the page's core-metadata attribute was checked: a body that
	// did not match would never have been stored.
	if !g.held(id("main", "files/requests/"+wheel+".metadata")) {
		t.Error("the metadata document was not cached")
	}
}

func TestMetadataThatTheUpstreamDoesNotAdvertiseIs404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	u.page("requests", mediaJSON, `{"meta":{"api-version":"1.0"},"name":"requests","files":[
      {"filename":"`+wheel+`","url":"`+u.URL+`/packages/`+wheel+`","hashes":{}}]}`)
	u.file("/packages/"+wheel+".metadata", "should never be fetched")

	resp, _ := g.get("/pypi/files/main/requests/" + wheel + ".metadata")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	if n := u.hitsOf("/packages/" + wheel + ".metadata"); n != 0 {
		t.Errorf("an unadvertised metadata document was fetched %d times", n)
	}
}

func TestAHashMismatchNeverCaches(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	u := g.ups["main"]
	// The page promises one hash and the upstream serves other bytes.
	u.page("requests", mediaJSON, jsonPageBody(u, "requests", wheel, sum("what the page promises")))
	u.file("/packages/"+wheel, "something else entirely")

	// The transfer is cut rather than finished with bytes nobody vouched for.
	_, _, _ = g.do(http.MethodGet, "/pypi/files/main/requests/"+wheel)
	g.settle()
	if g.held(id("main", "files/requests/"+wheel)) {
		t.Fatal("a body whose hash did not match entered the cache")
	}
	if g.heldCount() > 1 {
		t.Errorf("%d objects held: only the page should be", g.heldCount())
	}
	var warned bool
	for _, ev := range g.events.Recent() {
		warned = warned || strings.Contains(ev.Message, "hash mismatch")
	}
	if !warned {
		t.Error("no event announced the hash mismatch")
	}
}

func TestFileOfANameTheUpstreamDoesNotHaveIs404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/files/main/absent/absent-1.whl"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != cache.NotFound {
		t.Errorf("recorded %+v", out)
	}
}

// A filename the store could never hold is a malformed request (spec §4.3):
// 400, with no result, and no upstream is asked. A 404 would say that the
// upstream was asked and had nothing.
func TestFileWithAnUnusableKeyIs400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	long := strings.Repeat("n", 300) + ".whl"
	path := "/pypi/files/main/requests/" + long
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != "" {
		t.Errorf("recorded %+v, want no result", out)
	}
	if n := g.ups["main"].hitsOf("/simple/requests/"); n != 0 {
		t.Errorf("a key that cannot be stored reached the upstream %d times", n)
	}
}

// The same rule on the page path: a project name that cannot be a key segment
// is a 400 and never reaches an upstream.
func TestPageWithAnUnusableKeyIs400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	path := "/pypi/simple/" + strings.Repeat("n", 300) + "/"
	resp, _ := g.get(path)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	if out := g.recordedOnce(path).out; out.Result != "" {
		t.Errorf("recorded %+v, want no result", out)
	}
}

// The .metadata URL is the file URL with the suffix on its path (PEP 658, what
// uv asks for); a query string stays after it.
func TestMetadataURLIsBuiltOnThePath(t *testing.T) {
	for in, want := range map[string]string{
		"https://files.example/p/a-1.0.whl":         "https://files.example/p/a-1.0.whl.metadata",
		"https://files.example/p/a-1.0.whl?sig=abc": "https://files.example/p/a-1.0.whl.metadata?sig=abc",
		"https://files.example/p/a%201.0.whl?x=1":   "https://files.example/p/a%201.0.whl.metadata?x=1",
	} {
		if got := metadataURL(in); got != want {
			t.Errorf("metadataURL(%q) = %q, want %q", in, got, want)
		}
	}
}
```

Create `internal/format/pypi/root_test.go`:

```go
package pypi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

func TestRootListingFromTheIndex(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests", "Zope.Interface", "requests", "flask"}, true)

	resp, body := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != htmlCharset {
		t.Errorf("content type = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "max-age=30" {
		t.Errorf("Cache-Control = %q", got)
	}
	// The listing has no result, so it carries no cache header at all: the
	// guides tell users the header reads hit, miss, stale or passthrough, and
	// an empty value says none of those.
	if _, ok := resp.Header[http.CanonicalHeaderKey(cache.CacheHeader)]; ok {
		t.Errorf("%s = %q on an answer with no result", cache.CacheHeader, resp.Header.Get(cache.CacheHeader))
	}
	// Normalised, sorted and without duplicates.
	for _, want := range []string{`<a href="flask/">flask</a>`, `<a href="requests/">requests</a>`, `<a href="zope-interface/">zope-interface</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("listing does not carry %s:\n%s", want, body)
		}
	}
	if strings.Count(body, "requests/") != 1 {
		t.Errorf("a duplicate name was listed twice:\n%s", body)
	}
	if strings.Index(body, "flask") > strings.Index(body, "requests") {
		t.Errorf("the listing is not sorted:\n%s", body)
	}
	// A listing is neither served from the cache nor missed in it: it is
	// recorded with no result, so that it never moves the hit ratio.
	if out := g.recordedOnce("/pypi/simple/").out; out.Result != "" || out.Status != 200 {
		t.Errorf("recorded %+v", out)
	}

	// The same listing as JSON.
	resp, body = g.get("/pypi/simple/", "Accept", mediaJSON)
	if got := resp.Header.Get("Content-Type"); got != mediaJSON {
		t.Errorf("content type = %q", got)
	}
	var doc rootDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" || len(doc.Projects) != 3 || doc.Projects[0].Name != "flask" {
		t.Errorf("listing: %+v", doc)
	}
}

func TestRootListingIsCachedForThirtySeconds(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)

	g.get("/pypi/simple/")
	if n := g.lister.count(); n != 1 {
		t.Fatalf("%d reads of the index for the first listing", n)
	}
	for range 5 {
		g.get("/pypi/simple/")
		g.get("/pypi/simple/", "Accept", mediaJSON)
	}
	if n := g.lister.count(); n != 1 {
		t.Errorf("%d reads of the index within thirty seconds", n)
	}

	g.clock.advance(31 * time.Second)
	g.lister.set([]string{"requests", "flask"}, true)
	_, body := g.get("/pypi/simple/")
	if !strings.Contains(body, "flask") {
		t.Errorf("the listing was not read again after thirty seconds:\n%s", body)
	}
	if n := g.lister.count(); n != 2 {
		t.Errorf("%d reads of the index", n)
	}
}

func TestRootListingWithoutAnIndex(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set(nil, false) // the index is not ready yet

	resp, body := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store while there is no index", got)
	}
	if strings.Contains(body, "<a href") {
		t.Errorf("the listing is not empty:\n%s", body)
	}
	if n := g.lister.count(); n != 0 {
		t.Errorf("an index that is not ready was read %d times", n)
	}
	// And the same for a format built with no index at all.
	g.fmt.deps.Index = nil
	resp, _ = g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d with no index at all", resp.StatusCode)
	}
}

func TestRootListingIsNegotiatedAndConditional(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)

	resp, _ := g.get("/pypi/simple/")
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("the listing has no ETag")
	}
	if got := resp.Header.Get("Vary"); got != "Accept" {
		t.Errorf("Vary = %q", got)
	}
	resp, _ = g.get("/pypi/simple/", "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("status %d, want 304", resp.StatusCode)
	}
	resp, _ = g.get("/pypi/simple/", "Accept", "application/xml")
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Errorf("status %d, want 406", resp.StatusCode)
	}
}

func TestRootListingFailureIsA500(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)
	g.lister.err = errListing

	resp, _ := g.get("/pypi/simple/")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", resp.StatusCode)
	}
	if out := g.recordedOnce("/pypi/simple/").out; out.Result != cache.Failed {
		t.Errorf("recorded %+v", out)
	}
}

func TestHEADOnTheRootListing(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.lister.set([]string{"requests"}, true)
	resp, body, err := g.do(http.MethodHead, "/pypi/simple/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Length") == "" {
		t.Error("a HEAD must describe the body it does not send")
	}
}

// A denied project may still be in the index — cached before the rule was
// added — and listing it would advertise a name whose page answers 403.
func TestListingDropsDeniedNames(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "main"})
	g.repo.Deny = []string{"blocked", "acme-*"}
	g.lister.set([]string{"requests", "blocked", "acme-tools", "urllib3"}, true)

	_, body := g.get("/pypi/simple/")
	for _, name := range []string{"blocked", "acme-tools"} {
		if strings.Contains(body, name) {
			t.Errorf("the listing advertises the denied project %q:\n%s", name, body)
		}
	}
	for _, name := range []string{"requests", "urllib3"} {
		if !strings.Contains(body, name) {
			t.Errorf("the listing lost %q:\n%s", name, body)
		}
	}
	// And in JSON, which is rendered from the same list.
	_, jsonBody := g.get("/pypi/simple/", "Accept", mediaJSON)
	if strings.Contains(jsonBody, "blocked") || strings.Contains(jsonBody, "acme-tools") {
		t.Errorf("the JSON listing advertises a denied project:\n%s", jsonBody)
	}
}
```

Create `internal/format/pypi/guides_test.go`:

```go
package pypi

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of spec §11.7: the client matrix runs
// each of these identifiers, so a guide that loses one breaks the matrix.
var wantSnippets = map[string][]string{
	"pip":            {"pip.conf", "pip.env"},
	"uv":             {"uv.toml", "uv.env"},
	"poetry":         {"poetry.config"},
	"docker":         {"dockerfile.python"},
	"gitlab-ci":      {"gitlab-ci"},
	"github-actions": {"github-actions"},
	"jenkins":        {"jenkins"},
}

func guideData(host string, pinned bool) guides.Data {
	repo := &config.Repo{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{
		{Name: "pypi.org", URL: "https://pypi.org/simple/"},
	}}
	if pinned {
		repo.Upstreams = append(repo.Upstreams, &config.Upstream{Name: "internal", URL: "https://nexus/", Names: []string{"acme-*"}})
	}
	return guides.Data{Host: host, Repo: repo, Insecure: strings.HasPrefix(host, "http://"), Pinned: pinned}
}

func TestGuidesCoverTheSevenEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Guides() {
		reg.Add(config.FormatPyPI, tpl)
	}
	envs := reg.Envs(config.FormatPyPI)
	if len(envs) != len(wantSnippets) {
		t.Fatalf("environments: %v", envs)
	}
	for _, env := range envs {
		if _, ok := wantSnippets[env]; !ok {
			t.Errorf("unexpected environment %q", env)
		}
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	d := guideData("https://mirror.example:8443", false)
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
			t.Errorf("%s: purpose %q, check %q, %d pitfalls", tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
		}
		var ids []string
		for _, s := range g.Snippets {
			if s.Body == "" || s.Title == "" || s.Lang == "" {
				t.Errorf("%s/%s: incomplete snippet %+v", tpl.Env(), s.ID, s)
			}
			if strings.Contains(s.Body, "&amp;") || strings.Contains(s.Body, "&#") {
				t.Errorf("%s/%s: the body is HTML-escaped, and users copy it as it stands:\n%s", tpl.Env(), s.ID, s.Body)
			}
			ids = append(ids, s.ID)
		}
		want := wantSnippets[tpl.Env()]
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("%s: snippets %v, want %v", tpl.Env(), ids, want)
		}
		// Every guide points at this instance's own index URL.
		joined := g.Purpose + strings.Join(ids, "") + g.Check
		for _, s := range g.Snippets {
			joined += s.Body
		}
		if !strings.Contains(joined, "https://mirror.example:8443/pypi/simple/") {
			t.Errorf("%s: the guide never gives the index URL", tpl.Env())
		}
	}
}

func TestGuidesAddTheInsecureVariant(t *testing.T) {
	secure := renderAll(t, guideData("https://mirror.example", false))
	insecure := renderAll(t, guideData("http://mirror.example:8080", false))
	// The host name alone, never host:port. pip 9.0.3 (RHEL 8) compares a
	// trusted host with the URL's host name and never splits a port off, so
	// `trusted-host = mirror.example:8080` disables the index outright; a host
	// without a port trusts every port in pip 9 and in every later pip.
	if !strings.Contains(insecure["pip"]["pip.conf"]+"\n", "trusted-host = mirror.example\n") {
		t.Errorf("pip.conf over plain http:\n%s", insecure["pip"]["pip.conf"])
	}
	if !strings.Contains(insecure["pip"]["pip.env"]+"\n", "PIP_TRUSTED_HOST=mirror.example\n") {
		t.Errorf("pip.env over plain http:\n%s", insecure["pip"]["pip.env"])
	}
	if !strings.Contains(insecure["uv"]["uv.toml"], `allow-insecure-host = ["mirror.example"]`) {
		t.Errorf("uv.toml over plain http:\n%s", insecure["uv"]["uv.toml"])
	}
	if !strings.Contains(insecure["uv"]["uv.env"], "UV_INSECURE_HOST=mirror.example") {
		t.Errorf("uv.env over plain http:\n%s", insecure["uv"]["uv.env"])
	}
	// Over TLS none of it appears, and the private-CA pitfall takes its place.
	for env, snippets := range secure {
		for id, body := range snippets {
			if strings.Contains(body, "trusted-host") || strings.Contains(body, "allow-insecure-host") || strings.Contains(body, "INSECURE") {
				t.Errorf("%s/%s carries the plain-http variant over TLS:\n%s", env, id, body)
			}
		}
	}
	// The TOML stays valid: a top-level key cannot follow a table header.
	toml := insecure["uv"]["uv.toml"]
	if strings.Index(toml, "allow-insecure-host") > strings.Index(toml, "[[index]]") {
		t.Errorf("allow-insecure-host is inside the index table:\n%s", toml)
	}
}

func TestGuidesLeadWithTheSingleIndexSetupWhenNamesArePinned(t *testing.T) {
	for _, tpl := range Guides() {
		plain, err := tpl.Render(guideData("https://m.example", false))
		if err != nil {
			t.Fatal(err)
		}
		pinned, err := tpl.Render(guideData("https://m.example", true))
		if err != nil {
			t.Fatal(err)
		}
		if pinned.Purpose == plain.Purpose {
			t.Errorf("%s: a repo with pinned names reads the same as one without", tpl.Env())
		}
		if !strings.Contains(strings.ToLower(pinned.Purpose), "pin") {
			t.Errorf("%s: the purpose does not say that names are pinned: %s", tpl.Env(), pinned.Purpose)
		}
	}
}

func TestGuidePitfallsCoverTheFourOfSpec117(t *testing.T) {
	insecure := allText(t, guideData("http://m.example:8080", true))
	secure := allText(t, guideData("https://m.example", true))
	// One index, never extra-index-url.
	if !strings.Contains(insecure, "extra-index-url") {
		t.Error("no guide warns against extra-index-url")
	}
	// uv's default = true and poetry's --priority=primary.
	if !strings.Contains(insecure, "default = true") || !strings.Contains(insecure, "--priority=primary") {
		t.Error("the uv and poetry priority pitfalls are missing")
	}
	// ARG or a BuildKit secret, never ENV, in a multi-stage build.
	for _, want := range []string{"ARG", "BuildKit secret", "multi-stage"} {
		if !strings.Contains(insecure, want) {
			t.Errorf("the image pitfall does not mention %q", want)
		}
	}
	// Plain HTTP needs trusted-host; TLS with a private CA needs the CA.
	if !strings.Contains(insecure, "trusted-host") {
		t.Error("the plain-http pitfall is missing")
	}
	if !strings.Contains(secure, "certificate authority") {
		t.Error("the private-CA pitfall is missing")
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range Guides() {
		if _, err := tpl.Render(guides.Data{Host: "https://m.example"}); err == nil {
			t.Errorf("%s: rendered without a repo", tpl.Env())
		}
	}
}

func TestGuideHostWithoutASchemeStillRenders(t *testing.T) {
	g, err := Guides()[0].Render(guideData("mirror.example", false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.Snippets[0].Body, "mirror.example/pypi/simple/") {
		t.Errorf("index URL: %s", g.Snippets[0].Body)
	}
}

// renderAll renders every guide into env -> snippet id -> body.
func renderAll(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// allText is everything the guides say, for the checks that only care that
// something somewhere says it.
func allText(t *testing.T, d guides.Data) string {
	t.Helper()
	var b strings.Builder
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n") + "\n")
		for _, s := range g.Snippets {
			b.WriteString(s.Body + "\n")
		}
	}
	return b.String()
}

// Every place a guide names a trusted or insecure host must name the host
// alone. pip 9.0.3 (the RHEL 8 client of the support policy) turns each
// trusted-host into ("*", host, "*") without splitting a port off and compares
// it with the URL's host name, so a value with a port silently disables the
// index; a host without a port trusts every port, in pip 9 and in every later
// pip alike. uv accepts both forms, and renders the same one here so that
// there is a single rule to explain.
func TestTrustedHostNeverCarriesAPort(t *testing.T) {
	// Every spelling of the setting, across the seven environments: an ini
	// key, a shell export, a YAML value, a Groovy string, a TOML list and the
	// --build-arg of the Dockerfile comment.
	markers := []string{
		"trusted-host = ", "PIP_TRUSTED_HOST=", `PIP_TRUSTED_HOST: "`, "PIP_TRUSTED_HOST = '",
		"allow-insecure-host = [\"", "UV_INSECURE_HOST=",
	}
	seen := 0
	for _, tpl := range Guides() {
		g, err := tpl.Render(guideData("http://mirror.example:8080", false))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range g.Snippets {
			for _, m := range markers {
				rest := s.Body
				for {
					i := strings.Index(rest, m)
					if i < 0 {
						break
					}
					rest = rest[i+len(m):]
					value := rest
					if j := strings.IndexAny(value, " \t\n\"']"); j >= 0 {
						value = value[:j]
					}
					seen++
					if value != "mirror.example" {
						t.Errorf("%s/%s: %s%s — want the host name alone, without the port", tpl.Env(), s.ID, m, value)
					}
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no guide renders a trusted host over plain HTTP")
	}
}

func TestHostnameDropsThePort(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"mirror.corp:8080", "mirror.corp"},
		{"mirror.corp", "mirror.corp"},
		{"127.0.0.1:8080", "127.0.0.1"},
		{"[::1]:8080", "::1"},
		{"host.docker.internal:8080", "host.docker.internal"},
		{"", ""},
	} {
		if got := hostname(c.in); got != c.want {
			t.Errorf("hostname(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A GitHub-hosted runner cannot reach an instance inside the network the
// guide's own pitfall describes: the snippet must not say ubuntu-latest.
func TestGitHubActionsRunsOnASelfHostedRunner(t *testing.T) {
	body := renderAll(t, guideData("https://mirror.example", false))["github-actions"]["github-actions"]
	if strings.Contains(body, "ubuntu-latest") || !strings.Contains(body, "self-hosted") {
		t.Errorf("the workflow contradicts its own pitfall:\n%s", body)
	}
}

// Every uv in the support policy is 0.4.23 or later, which reads
// UV_DEFAULT_INDEX; the deprecated spelling belongs in a pitfall, not in the
// snippet, where it can add a second index entry.
func TestUVEnvSetsOnlyTheCurrentVariables(t *testing.T) {
	body := renderAll(t, guideData("http://mirror.example:8080", false))["uv"]["uv.env"]
	if strings.Contains(body, "UV_INDEX_URL") {
		t.Errorf("uv.env still sets the deprecated variable:\n%s", body)
	}
	if !strings.Contains(body, "UV_DEFAULT_INDEX") || !strings.Contains(body, "UV_INSECURE_HOST") {
		t.Errorf("uv.env:\n%s", body)
	}
	if !strings.Contains(allText(t, guideData("https://mirror.example", false)), "UV_INDEX_URL") {
		t.Error("no pitfall names UV_INDEX_URL for uv before 0.4.23")
	}
}

// A `# syntax=` line makes docker build fetch a frontend image from Docker
// Hub, which an air-gapped build cannot do; nothing in these snippets needs
// one (BuildKit's built-in frontend understands --mount=type=secret).
func TestDockerfileSnippetNeedsNoExternalFrontend(t *testing.T) {
	body := renderAll(t, guideData("https://mirror.example", false))["docker"]["dockerfile.python"]
	if strings.Contains(body, "# syntax=") {
		t.Errorf("the Dockerfile asks for an external frontend:\n%s", body)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/pypi/`
Expected: FAIL to build with `undefined: New`, `undefined: Guides` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/format/pypi/handler.go`:

```go
package pypi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Key prefixes of spec §4.2. The page key ends in a segment of its own so
// that the page of a project and the files of that project can live in the
// same tree without a name ever being both a file and a directory.
const (
	pagePrefix = "simple/"
	pageSuffix = "/page"
	filePrefix = "files/"
	// metadataSuffix is what a PEP 658 metadata document adds to the name of
	// the distribution file it describes.
	metadataSuffix = ".metadata"
)

// Format is the pypi repository format (spec §8.2–8.4).
type Format struct {
	deps   format.Deps
	events Reporter   // deduplicated: one line per misconfiguration, not per request
	pages  *pageCache // rendered pages (spec §8.3)
	roots  *rootCache // the /simple/ listing of each repo (30 s, decision 6)
	now    func() time.Time
}

// New builds the format. Deps.Index may be nil, and may become readable
// later: the listing is the only thing that needs it, and it says so rather
// than failing (plan decision 1).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	// A typed nil in an interface is not nil: the ring is left out entirely
	// rather than wrapped, so that Add is never called on nothing.
	var events Reporter
	if d.Events != nil {
		events = newOnceEvents(d.Events)
	}
	return &Format{deps: d, events: events, pages: newPageCache(renderedPages), roots: newRootCache(), now: now}
}

func (f *Format) Name() string { return config.FormatPyPI }

// PackageName is the project a key belongs to, for the index (spec §12).
func (f *Format) PackageName(key string) string {
	switch {
	case strings.HasPrefix(key, pagePrefix) && strings.HasSuffix(key, pageSuffix):
		return strings.TrimSuffix(strings.TrimPrefix(key, pagePrefix), pageSuffix)
	case strings.HasPrefix(key, filePrefix):
		project, _, ok := strings.Cut(strings.TrimPrefix(key, filePrefix), "/")
		if ok {
			return project
		}
	}
	return ""
}

// Handler serves one repo. The repo prefix is already stripped, so every path
// starts at "/simple/" or "/files/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		// A refused method has no result: it touches neither the hit ratio nor
		// the error rate (spec §6.8).
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	path := r.URL.Path
	switch {
	case path == "/simple/":
		h.serveRoot(w, r, start)
	case path == "/simple":
		h.redirect(w, r, "simple/", start)
	case strings.HasPrefix(path, pageURLPrefix):
		h.servePage(w, r, strings.TrimPrefix(path, pageURLPrefix), start)
	case strings.HasPrefix(path, fileURLPrefix):
		h.serveFile(w, r, strings.TrimPrefix(path, fileURLPrefix), start)
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

const (
	pageURLPrefix = "/simple/"
	fileURLPrefix = "/files/"
)

// servePage routes the project page: rest is what follows /simple/.
func (h *repoHandler) servePage(w http.ResponseWriter, r *http.Request, rest string, start time.Time) {
	name, slash := strings.CutSuffix(rest, "/")
	if name == "" || strings.Contains(name, "/") {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	// A name that is not normalised, or a missing trailing slash, is a 301 to
	// the canonical URL (spec §8.2). The target is relative, like the links of
	// a page: the instance does not know what prefix a reverse proxy gave it.
	if !slash || !IsNormalized(name) {
		to := url.PathEscape(Normalize(name)) + "/"
		if slash {
			to = "../" + to
		}
		h.redirect(w, r, to, start)
		return
	}
	h.page(w, r, name, start)
}

// serveFile routes a distribution file: rest is <upstream>/<project>/<file>.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, rest string, start time.Time) {
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	upstreamName, project, filename := parts[0], parts[1], parts[2]
	// Only the links this format renders are supported, and they carry the
	// normalised name: another spelling would be a second key for one file.
	if !IsNormalized(project) {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	h.file(w, r, upstreamName, project, filename, start)
}

// redirect answers a 301 to a relative target. A redirect is an answer the
// format gives without asking the cache anything: it is counted as a request
// with no result, like a refused method.
func (h *repoHandler) redirect(w http.ResponseWriter, r *http.Request, to string, start time.Time) {
	w.Header().Set("Location", to)
	w.Header().Set("Cache-Control", "max-age=600")
	w.WriteHeader(http.StatusMovedPermanently)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("moved permanently\n"))
	}
	h.record(r, cache.Outcome{Status: http.StatusMovedPermanently}, start)
}

// fail answers with a status and counts it once.
func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	out := cache.Fail(w, status, res, "", msg)
	h.record(r, out, start)
}

// badRequest answers a path that cannot name anything this repo could hold: a
// project or a filename with a segment the store refuses. Spec §4.3 calls that
// a malformed request, which is a 400 — not a 404, which would claim an
// upstream was asked and had nothing. Like a 405, it has no result: it is an
// answer about the request, and it never touches the cache.
func (h *repoHandler) badRequest(w http.ResponseWriter, r *http.Request, start time.Time) {
	h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// upstream returns the repo's upstream of that name, or nil.
func (h *repoHandler) upstream(name string) *config.Upstream {
	for _, up := range h.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	return nil
}

// pageKeyFor is the store key of a project page (spec §4.2).
func pageKeyFor(project string) string { return pagePrefix + project + pageSuffix }

// fileKeyFor is the store key of a distribution file or of its metadata.
func fileKeyFor(project, filename string) string { return filePrefix + project + "/" + filename }

// validKey reports whether a key can be stored at all. An invalid key never
// reaches the store (spec §4.3).
func validKey(key string) bool { return store.ValidateKey(key) == nil }

// etagMatches reports whether an If-None-Match header covers etag. Weak
// validators compare equal to strong ones here: the format's ETag is derived
// from the body, so a weak match is a match.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		v := strings.TrimSpace(part)
		if v == "*" {
			return true
		}
		if strings.EqualFold(strings.TrimPrefix(v, "W/"), etag) {
			return true
		}
	}
	return false
}

// send writes a rendered document, honouring If-None-Match and HEAD. It is
// the one place a page or a listing leaves the process, so that every one of
// them carries the same headers.
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, body []byte, etag, contentType, cacheControl string, res cache.Result, upstream string) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", contentType)
	head.Set("Vary", "Accept")
	head.Set("Cache-Control", cacheControl)
	if res != "" {
		// An answer with no result (the listing) says nothing about the
		// cache, so it carries no cache header rather than an empty one: the
		// guides tell users the header reads hit|miss|stale|passthrough.
		// cache.Fail follows the same rule.
		head.Set(cache.CacheHeader, string(res))
	}
	if etag != "" {
		head.Set("ETag", etag)
	}
	if etag != "" && etagMatches(r.Header.Get("If-None-Match"), etag) {
		// A 304 is still a hit, a miss or a stale answer: what the client was
		// spared is the body, not the lookup (spec §6.8).
		w.WriteHeader(http.StatusNotModified)
		return cache.Outcome{Result: res, Status: http.StatusNotModified, Upstream: upstream}
	}
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream}
	}
	n, _ := w.Write(body)
	return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream, Bytes: int64(n)}
}

// Guides are the seven pypi environments of spec §11.7.
func (f *Format) Guides() []guides.Template { return Guides() }
```

Create `internal/format/pypi/page.go`:

```go
package pypi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// upstreamHeader is what every page request carries upstream (spec §8.3).
// It is built once: it never varies with the client, on purpose — one stored
// body answers every client, whatever each of them asked for.
var upstreamHeader = http.Header{"Accept": []string{UpstreamAccept}}

// page answers GET /<repo>/simple/<project>/ (spec §8.3).
func (h *repoHandler) page(w http.ResponseWriter, r *http.Request, project string, start time.Time) {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		// Nothing the format can produce is acceptable. Like a 301, this is an
		// answer about the request itself and not about the cache: no result.
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		h.record(r, cache.Outcome{Status: http.StatusNotAcceptable}, start)
		return
	}
	key := pageKeyFor(project)
	if !validKey(key) {
		h.badRequest(w, r, start)
		return
	}
	q := h.pageRequest(project, key)

	// Two rounds at most: a copy replaced between the lookup that described it
	// and the read of its bytes is looked up once more (cache.ErrReplaced).
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), q, upstreamHeader)
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		doc, err := h.render(pg, project, out)
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			h.f.deps.Logger.Error("pypi: page not rendered", "repo", h.repo.Name, "upstream", pg.Upstream.Name, "project", project, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, pg.Upstream.Name, "the page could not be rendered", start)
			return
		}
		res := h.send(w, r, doc.body, doc.etag, out.ContentType(), CacheControl(pg.Upstream.TTL), pg.Result, pg.Upstream.Name)
		h.record(r, res, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the page kept changing while it was read", start)
}

// pageRequest describes the project page of a repo to the engine.
func (h *repoHandler) pageRequest(project, key string) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: project, Key: key, Kind: store.KindPage, Package: project,
		// An upstream's url is the root of the simple index, exactly what one
		// would give pip as --index-url (spec §5.3), and it always ends in "/":
		// the project's page is that URL plus the project and a slash. The
		// "simple/" of the store key (§4.2) is a key prefix and nothing else —
		// appending it here would ask https://pypi.org/simple/simple/requests/.
		URL: func(up *config.Upstream) string {
			return up.URL + url.PathEscape(project) + "/"
		},
		// An upstream that sends no content type is an HTML index: that is
		// what every repository manager did before PEP 691.
		ContentType: htmlCharset,
	}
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

// failUp is fail for an answer that names the upstream it came from.
func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

// render returns the page as the client asked for it, from the rendered-page
// cache when the upstream's bytes have not changed since it was rendered.
func (h *repoHandler) render(pg *cache.Page, project string, out Output) (*rendered, error) {
	k := pageKey{
		repo: h.repo.Name, upstream: pg.Upstream.Name, project: project,
		json: out.IsJSON(), fetchedAt: pg.Meta.FetchedAt.UnixNano(),
	}
	if v, ok := h.f.pages.Get(k); ok {
		return v, nil
	}
	parsed, err := h.parse(pg, project)
	if err != nil {
		return nil, err
	}
	var body []byte
	if out.IsJSON() {
		if body, err = RenderJSON(parsed, pg.Upstream.Name); err != nil {
			return nil, err
		}
	} else {
		body = RenderHTML(parsed, pg.Upstream.Name)
	}
	v := &rendered{body: body, etag: ETag(body)}
	h.f.pages.Put(k, v)
	return v, nil
}

// parse reads the stored body with the parser its content type calls for, and
// drops what the repo will not serve (spec §8.3).
func (h *repoHandler) parse(pg *cache.Page, project string) (*Page, error) {
	body, err := pg.Body()
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(pg.Meta.URL)
	if err != nil {
		return nil, err
	}
	var parsed *Page
	if isJSONContentType(pg.Meta.ContentType) {
		parsed, err = ParseJSON(body, base)
	} else {
		parsed, err = ParseHTML(body, base)
	}
	if err != nil {
		return nil, err
	}
	// The name of the rendered page is the one that was asked for: it is what
	// the links must point at, whatever spelling the upstream used.
	parsed.Name = project
	Filter(parsed, pg.Upstream, h.repo, h.f.events)
	return parsed, nil
}
```

Create `internal/format/pypi/files.go`:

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
// file, and the hash its page gives for it.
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

// sha256Of is the digest the engine checks a download against: the same value
// the rendered page advertises, and only when it is really a sha256. The page
// falls back to another hash when the upstream's sha256 is not a token, and
// handing the engine that value anyway would make every download mismatch —
// the file would never become cacheable, quietly, for as long as the upstream
// writes it that way.
func sha256Of(hashes map[string]string) string {
	if name, value := (File{Hashes: hashes}).Hash(); name == "sha256" {
		return value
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

Create `internal/format/pypi/root.go`:

```go
package pypi

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// rootTTL is how long the listing of a repo is kept (plan decision 6). The
// listing is read from the index, which the cleanup and rebuild workers
// write: a few seconds of lag costs nothing, and a rebuild that walks a large
// store must not be asked for the same listing once per client.
const rootTTL = 30 * time.Second

// rootCache holds the rendered listing of each repo.
type rootCache struct {
	mu      sync.Mutex
	entries map[string]*rootEntry
}

type rootEntry struct {
	at             time.Time
	html, jsonBody []byte
	htmlETag       string
	jsonETag       string
}

func newRootCache() *rootCache { return &rootCache{entries: map[string]*rootEntry{}} }

func (c *rootCache) get(repo string, now time.Time) *rootEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[repo]
	if e == nil || now.Sub(e.at) >= rootTTL {
		return nil
	}
	return e
}

func (c *rootCache) put(repo string, e *rootEntry) {
	c.mu.Lock()
	c.entries[repo] = e
	c.mu.Unlock()
}

// serveRoot answers GET /<repo>/simple/: the projects the cache holds, from
// the index (spec §8.2). The upstream's own listing is never fetched.
func (h *repoHandler) serveRoot(w http.ResponseWriter, r *http.Request, start time.Time) {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		h.record(r, cache.Outcome{Status: http.StatusNotAcceptable}, start)
		return
	}
	index := h.f.deps.Index
	if index == nil || !index.Ready() {
		// Serving never needs the index (spec §2), so an index that is not
		// there yet is not an error: the listing is empty and says, by not
		// being cacheable, that it will be worth asking again.
		e := h.renderRoot(nil)
		body, etag := e.pick(out)
		h.record(r, h.send(w, r, body, etag, out.ContentType(), "no-store", cache.Result(""), ""), start)
		return
	}
	now := h.f.now()
	e := h.f.roots.get(h.repo.Name, now)
	if e == nil {
		names, err := index.Names(h.repo.Name)
		if err != nil {
			h.f.deps.Logger.Error("pypi: listing not read", "repo", h.repo.Name, "err", err)
			h.fail(w, r, http.StatusInternalServerError, cache.Failed, "the listing could not be read", start)
			return
		}
		e = h.renderRoot(names)
		e.at = now
		h.f.roots.put(h.repo.Name, e)
	}
	body, etag := e.pick(out)
	// A listing is neither served from the cache nor missed in it: no result,
	// so that it never moves the hit ratio (spec §6.8 results are for objects).
	h.record(r, h.send(w, r, body, etag, out.ContentType(), "max-age=30", cache.Result(""), ""), start)
}

func (e *rootEntry) pick(out Output) ([]byte, string) {
	if out.IsJSON() {
		return e.jsonBody, e.jsonETag
	}
	return e.html, e.htmlETag
}

// renderRoot renders both representations of a listing at once: they are
// small, and a repo whose clients ask for both then parses the names once.
//
// The deny list is applied here too. A denied project may still be in the
// index — it was cached before the rule was added, or the rule names one of
// its files — and listing it would advertise a name whose page answers 403.
func (h *repoHandler) renderRoot(names []string) *rootEntry {
	projects := h.allowedNames(normalizedNames(names))
	e := &rootEntry{html: rootHTML(projects), jsonBody: rootJSON(projects)}
	e.htmlETag, e.jsonETag = ETag(e.html), ETag(e.jsonBody)
	return e
}

// normalizedNames puts the names in their normal form, without duplicates and
// in a stable order: what the index holds comes from keys written over years
// by several versions.
func normalizedNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, n := range names {
		p := Normalize(n)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// allowedNames drops the projects the repo's deny list matches, which is the
// same rule the page path applies (cache.Denied).
func (h *repoHandler) allowedNames(projects []string) []string {
	out := projects[:0]
	for _, p := range projects {
		if cache.Denied(h.repo, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func rootHTML(projects []string) []byte {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"" + pageAPIVersion + "\">\n    <title>Simple index</title>\n  </head>\n  <body>\n")
	for _, p := range projects {
		b.WriteString("    <a href=\"" + html.EscapeString(url.PathEscape(p)) + "/\">" + html.EscapeString(p) + "</a><br/>\n")
	}
	b.WriteString("  </body>\n</html>\n")
	return []byte(b.String())
}

type rootDoc struct {
	Meta     jsonMeta      `json:"meta"`
	Projects []rootProject `json:"projects"`
}

type rootProject struct {
	Name string `json:"name"`
}

func rootJSON(projects []string) []byte {
	doc := rootDoc{Meta: jsonMeta{APIVersion: pageAPIVersion}, Projects: []rootProject{}}
	for _, p := range projects {
		doc.Projects = append(doc.Projects, rootProject{Name: p})
	}
	// The document holds nothing but strings this package made: it cannot
	// fail to encode.
	body, _ := json.Marshal(doc)
	return body
}
```

Create `internal/format/pypi/guides.go`:

```go
package pypi

import (
	"embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation (spec §11.7).
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// The templates are text, not html/template, although §11.7 says html: what
// they render is the body of a snippet — an ini file, a shell line, a
// Dockerfile — which a user copies and runs. HTML escaping belongs to the
// page that shows them, and the guides package does it there; doing it here
// would put &amp; in a URL a user pastes into a terminal.

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (spec §11.7, §13.1).
type snippetSpec struct {
	id, title, lang string
}

// guideSpec declares one environment: its template file, and the snippets it
// renders, in the order they are shown.
type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the seven pypi environments of spec §11.7, in the order the
// index lists them: the two installers first, then the build environments.
var specs = []guideSpec{
	{env: "pip", title: "pip", snippets: []snippetSpec{
		{id: "pip.conf", title: "pip.conf", lang: "ini"},
		{id: "pip.env", title: "Environment variables", lang: "bash"},
	}},
	{env: "uv", title: "uv", snippets: []snippetSpec{
		{id: "uv.toml", title: "uv.toml", lang: "toml"},
		{id: "uv.env", title: "Environment variables", lang: "bash"},
	}},
	{env: "poetry", title: "Poetry", snippets: []snippetSpec{
		{id: "poetry.config", title: "Source configuration", lang: "bash"},
	}},
	{env: "docker", title: "Docker (official python image)", snippets: []snippetSpec{
		{id: "dockerfile.python", title: "Dockerfile", lang: "dockerfile"},
	}},
	{env: "gitlab-ci", title: "GitLab CI", snippets: []snippetSpec{
		{id: "gitlab-ci", title: ".gitlab-ci.yml", lang: "yaml"},
	}},
	{env: "github-actions", title: "GitHub Actions", snippets: []snippetSpec{
		{id: "github-actions", title: "Workflow", lang: "yaml"},
	}},
	{env: "jenkins", title: "Jenkins", snippets: []snippetSpec{
		{id: "jenkins", title: "Pipeline", lang: "groovy"},
	}},
}

// Guides returns the pypi guide templates, one per environment.
func Guides() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

// guideTemplate renders one environment's guide.
type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// newGuideTemplate parses an environment's template file. A template that
// does not parse, or that is missing a block a snippet needs, is a
// programming error caught by the package's tests, never at run time.
func newGuideTemplate(s guideSpec) *guideTemplate {
	body, err := guideFiles.ReadFile("guides/" + s.env + ".tmpl")
	if err != nil {
		panic(fmt.Sprintf("pypi: guide %s: %v", s.env, err))
	}
	t, err := template.New(s.env).Parse(string(body))
	if err != nil {
		panic(fmt.Sprintf("pypi: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: "pypi", Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("pypi: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("pypi: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("pypi: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees. It holds the strings a user copies, so
// that no template has to assemble a URL itself and get the slashes wrong.
type view struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]: what a reader recognises the instance by
	Hostname string // host alone, without the port: pip's trusted-host
	Repo     string
	Index    string // the index-url: <host>/<repo>/simple/
	Insecure bool   // plain http
	Pinned   bool   // some names are pinned to an upstream: this is the only index
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("pypi: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	hostPort := host
	if _, rest, ok := strings.Cut(host, "://"); ok {
		hostPort = rest
	}
	return view{
		Host: host, HostPort: hostPort, Hostname: hostname(hostPort), Repo: d.Repo.Name,
		Index:    host + "/" + d.Repo.Name + "/simple/",
		Insecure: d.Insecure, Pinned: d.Pinned,
	}, nil
}

// hostname is host[:port] without the port. pip 9.0.3 — the RHEL 8 client of
// the support policy — compares a trusted-host with the URL's hostname as a
// string and never splits a port off, so `trusted-host = mirror.corp:8080`
// silently disables the index and every install fails. A host without a port
// trusts every port there and in every later pip, so the hostname alone is the
// one spelling that works for all of them. uv accepts either form; the guides
// render the hostname there too, so there is one rule to explain.
func hostname(hostPort string) string {
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return h
	}
	return hostPort
}
```

Create `internal/format/pypi/guides/pip.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so KissMirror must be pip's single index: with a second index configured, a pinned name can still be resolved from the public one. {{end}}Point pip at {{.Index}} as its only package index, so that every install goes through the cache.
{{end}}

{{define "snippet:pip.conf"}}
# /etc/pip.conf (system), ~/.config/pip/pip.conf (user) or $VIRTUAL_ENV/pip.conf
{{- if .Pinned}}
# This index is the only one: do not add extra-index-url next to it.
{{- end}}
[global]
index-url = {{.Index}}
{{- if .Insecure}}
trusted-host = {{.Hostname}}
{{- end}}
{{end}}

{{define "snippet:pip.env"}}
export PIP_INDEX_URL={{.Index}}
{{- if .Insecure}}
export PIP_TRUSTED_HOST={{.Hostname}}
{{- end}}
{{end}}

{{define "check"}}
`pip config debug` (pip 20.1+) lists the configuration files pip reads and the
`index-url` in force; on pip 10 to 20.0, `pip config list` names the settings; on
pip 9, `pip install -v` shows the index it uses. `pip install -v <project>` prints the index it downloads from. And
`curl -sI {{.Index}}pip/ | grep -i x-kissmirror-cache` shows `hit`, `miss` or
`stale` for the page KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
Use `index-url`, never `extra-index-url`: with a second index, a name this repo pins to an internal upstream can still be resolved from the public one, which is what dependency confusion attacks rely on.
{{if .Insecure}}This instance is served over plain HTTP, so pip needs `trusted-host = {{.Hostname}}` — the host name alone, never `host:port`: pip 9 (RHEL 8) compares the trusted host with the URL's host name and ignores an index whose trusted host carries a port. Without the line pip refuses the index. Put the instance behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, that CA must be in the trust store of the machine or image (`pip config set global.cert /path/ca.pem`, or `REQUESTS_CA_BUNDLE`), or pip refuses the index.{{end}}
Do not bake `PIP_INDEX_URL` into an image with `ENV`: it ships with the image and points at a host nobody outside your network can reach. Pass it with `ARG` or a BuildKit secret in a multi-stage build; the Docker guide of this repo shows how.
A `pip.conf` inside a virtualenv wins over the user file, which wins over the system file. `pip config debug` (pip 20.1+) says which one is in force when an install goes somewhere unexpected.
{{end}}
```

Create `internal/format/pypi/guides/uv.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so KissMirror must be uv's single index, marked `default = true`: an index that is not the default leaves uv free to reach the public one. {{end}}Point uv at {{.Index}} as its default index, so that every resolution and every download goes through the cache.
{{end}}

{{define "snippet:uv.toml"}}
# uv.toml next to pyproject.toml, or ~/.config/uv/uv.toml
{{- if .Insecure}}
allow-insecure-host = ["{{.Hostname}}"]
{{- end}}

[[index]]
name = "kissmirror"
url = "{{.Index}}"
# default = true replaces PyPI; without it uv still reaches the public index.
default = true
{{end}}

{{define "snippet:uv.env"}}
export UV_DEFAULT_INDEX={{.Index}}
{{- if .Insecure}}
export UV_INSECURE_HOST={{.Hostname}}
{{- end}}
{{end}}

{{define "check"}}
`uv pip install -v <project>` prints the index it resolves from, and
`uv cache clean` forces a cold run when a warm one tells you nothing. From the
shell, `curl -sI {{.Index}}httpx/ | grep -i x-kissmirror-cache` shows `hit`,
`miss` or `stale` for the page KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
An index without `default = true` is an extra index, not a replacement: uv keeps PyPI as well, and a name this repo pins to an internal upstream can still be resolved from the public one.
Use one index. `--extra-index-url`, and a second `[[index]]` entry, both reopen the door that the pins of this repo close.
`UV_DEFAULT_INDEX` needs uv 0.4.23 or later. An older uv reads `UV_INDEX_URL` instead: set that one there, never both, or uv may end up with two index entries.
{{if .Insecure}}This instance is served over plain HTTP, so uv needs `allow-insecure-host = ["{{.Hostname}}"]` (or `UV_INSECURE_HOST`). Put the instance behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, point uv at it with `SSL_CERT_FILE=/path/ca.pem`, or add the CA to the image's trust store.{{end}}
Do not bake `UV_DEFAULT_INDEX` into an image with `ENV`: it ships with the image and points at a host nobody outside your network can reach. Pass it with `ARG` or a BuildKit secret in a multi-stage build.
{{end}}
```

Create `internal/format/pypi/guides/poetry.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so KissMirror must be Poetry's primary source: as long as PyPI stays configured, a pinned name can still be resolved from it. {{end}}Make {{.Index}} the primary source of the project, so that Poetry resolves and downloads through the cache.
{{end}}

{{define "snippet:poetry.config"}}
# Poetry 1.5 and later. The name is yours; --priority=primary is not:
# it is what stops Poetry from also reaching the public index.
poetry source add --priority=primary kissmirror {{.Index}}
{{- if .Insecure}}
# Plain HTTP: Poetry warns, and installs. Prefer TLS.
{{- end}}
poetry lock
{{end}}

{{define "check"}}
`poetry source show` lists the sources of the project and their priority;
`kissmirror` must be `primary`. `poetry install -vv` prints the URLs it
downloads from, and `curl -sI {{.Index}}requests/ | grep -i x-kissmirror-cache`
shows `hit`, `miss` or `stale` for the page KissMirror just answered with.
{{end}}

{{define "pitfalls"}}
`--priority=primary` is what matters: a `supplemental` or `explicit` source leaves PyPI in place, and a name this repo pins to an internal upstream can still be resolved from the public one.
On Poetry 1.4 and older the flag does not exist; `poetry source add --default kissmirror {{.Index}}` is its ancestor. Check `poetry --version` before copying a snippet from the internet.
After changing the source, `poetry lock` must be run again: `poetry.lock` records the URL each file came from, and an old lock file sends Poetry straight back to the public index.
{{if .Insecure}}This instance is served over plain HTTP. Poetry accepts it with a warning; put the instance behind TLS before it carries anything that matters.{{else}}If this instance uses a private certificate authority, give Poetry the CA with `poetry config certificates.kissmirror.cert /path/ca.pem`, or add it to the image's trust store.{{end}}
{{end}}
```

Create `internal/format/pypi/guides/docker.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so the build must use KissMirror as its single index. {{end}}Build on the official `python` image through {{.Index}}, without the index setting ever reaching the image you ship.
{{end}}

{{define "snippet:dockerfile.python"}}
# Build with:
#   docker build --build-arg PIP_INDEX_URL={{.Index}} {{if .Insecure}}--build-arg PIP_TRUSTED_HOST={{.Hostname}} {{end}}.
FROM python:3.13-slim AS build
# ARG, never ENV: an ARG is not kept in the image that is shipped.
ARG PIP_INDEX_URL
{{- if .Insecure}}
ARG PIP_TRUSTED_HOST
{{- end}}
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir --prefix=/install -r requirements.txt

# The final stage never sees the index setting, so nothing of it ships.
FROM python:3.13-slim
COPY --from=build /install /usr/local
COPY . /app
WORKDIR /app
CMD ["python", "-c", "print('ok')"]
{{end}}

{{define "check"}}
`docker history <image>` and `docker inspect <image>` show what shipped: neither
should mention {{.HostPort}}. During the build, `pip install -v` prints the index
it downloads from, and a second build of the same requirements should be much
faster — that is the cache doing its work.
{{end}}

{{define "pitfalls"}}
`ENV PIP_INDEX_URL=…` ships with the image: it points at a host nobody outside your network can reach, and it tells anyone who pulls the image where your mirror lives. Use `ARG`, or a BuildKit secret (`RUN --mount=type=secret,id=pipconf …`) when the index needs credentials. That mount needs BuildKit, which every supported Docker uses by default; its built-in frontend understands it, so this Dockerfile carries no `# syntax=` line and the build needs nothing from a registry.
Keep the build multi-stage. Even an `ARG` used in the last stage leaves the value in the image's build history.
Use `index-url` alone, never `extra-index-url`: a second index lets a name this repo pins to an internal upstream be resolved from the public one.
{{if .Insecure}}This instance is served over plain HTTP, so the build needs `PIP_TRUSTED_HOST={{.Hostname}}` as well — the host name alone, without the port, which is the only form pip 9 accepts.{{else}}If this instance uses a private certificate authority, copy the CA into the build stage and set `PIP_CERT`, or the build fails at the first download.{{end}}
{{end}}
```

Create `internal/format/pypi/guides/gitlab-ci.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so the pipeline must use KissMirror as its single index. {{end}}Run GitLab CI jobs through {{.Index}}, so that every pipeline installs from the cache instead of the public index.
{{end}}

{{define "snippet:gitlab-ci"}}
variables:
  PIP_INDEX_URL: "{{.Index}}"
{{- if .Insecure}}
  PIP_TRUSTED_HOST: "{{.Hostname}}"
{{- end}}

install:
  image: python:3.13-slim
  script:
    - pip install --no-cache-dir -r requirements.txt
{{end}}

{{define "check"}}
The job log shows `Looking in indexes: {{.Index}}` on the first `pip install`.
A job that runs `curl -sI {{.Index}}requests/ | grep -i x-kissmirror-cache`
prints `hit`, `miss` or `stale`, which tells you the runner really reaches this
instance and not something else on the way.
{{end}}

{{define "pitfalls"}}
`variables:` at the top level reaches every job, including jobs that build images. A `docker build` in one of them must still pass the index with `--build-arg`, never with `ENV`, or the setting ships inside the image.
Use `index-url` alone, never `extra-index-url`: a second index lets a name this repo pins to an internal upstream be resolved from the public one.
Runners must be able to reach {{.HostPort}}. A shared runner outside your network cannot, and every job then fails at the first install; give those jobs a runner that can, rather than a second index.
{{if .Insecure}}This instance is served over plain HTTP, so the job needs `PIP_TRUSTED_HOST` as well.{{else}}If this instance uses a private certificate authority, add the CA to the job image and point `PIP_CERT` at it.{{end}}
{{end}}
```

Create `internal/format/pypi/guides/github-actions.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so the workflow must use KissMirror as its single index. {{end}}Run GitHub Actions jobs through {{.Index}}, so that every workflow installs from the cache instead of the public index.
{{end}}

{{define "snippet:github-actions"}}
name: install
on: [push]

jobs:
  install:
    # A GitHub-hosted runner cannot reach an instance inside your network.
    runs-on: [self-hosted, linux]
    env:
      PIP_INDEX_URL: "{{.Index}}"
{{- if .Insecure}}
      PIP_TRUSTED_HOST: "{{.Hostname}}"
{{- end}}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-python@v5
        with:
          python-version: "3.13"
      - run: pip install --no-cache-dir -r requirements.txt
{{end}}

{{define "check"}}
The step log shows `Looking in indexes: {{.Index}}` on the first `pip install`.
Adding a step that runs
`curl -sI {{.Index}}requests/ | grep -i x-kissmirror-cache` prints `hit`, `miss`
or `stale`, which tells you the runner really reaches this instance.
{{end}}

{{define "pitfalls"}}
GitHub-hosted runners live outside your network and cannot reach {{.HostPort}}. Use a self-hosted runner, or expose the instance to them; do not add the public index back as a second index to work around it.
Set the index at job level with `env:`, not in a Dockerfile with `ENV`: a step that builds an image must pass it with `--build-arg` in a multi-stage build, or the setting ships inside the image.
Use `index-url` alone, never `extra-index-url`: a second index lets a name this repo pins to an internal upstream be resolved from the public one.
{{if .Insecure}}This instance is served over plain HTTP, so the job needs `PIP_TRUSTED_HOST` as well.{{else}}If this instance uses a private certificate authority, add the CA to the runner's trust store, or point `PIP_CERT` at it in the job.{{end}}
{{end}}
```

Create `internal/format/pypi/guides/jenkins.tmpl`:

```
{{define "purpose"}}
{{if .Pinned}}This repo pins some names to an internal upstream, so the pipeline must use KissMirror as its single index. {{end}}Run a Jenkins pipeline through {{.Index}}, so that every build installs from the cache instead of the public index.
{{end}}

{{define "snippet:jenkins"}}
pipeline {
  agent { docker { image 'python:3.13-slim' } }
  environment {
    PIP_INDEX_URL = '{{.Index}}'
{{- if .Insecure}}
    PIP_TRUSTED_HOST = '{{.Hostname}}'
{{- end}}
  }
  stages {
    stage('install') {
      steps {
        sh 'pip install --no-cache-dir -r requirements.txt'
      }
    }
  }
}
{{end}}

{{define "check"}}
The console output shows `Looking in indexes: {{.Index}}` on the first
`pip install`. A step that runs
`sh 'curl -sI {{.Index}}requests/ | grep -i x-kissmirror-cache'` prints `hit`,
`miss` or `stale`, which tells you the agent really reaches this instance.
{{end}}

{{define "pitfalls"}}
An `environment` block is inherited by every stage, the ones that build images included: such a stage must pass the index with `--build-arg` in a multi-stage build, never with `ENV`, or the setting ships inside the image.
Use `index-url` alone, never `extra-index-url`: a second index lets a name this repo pins to an internal upstream be resolved from the public one.
Every agent that runs this pipeline must be able to reach {{.HostPort}}, including the ones in another network segment; a build that cannot reach it must fail, not fall back to the public index.
{{if .Insecure}}This instance is served over plain HTTP, so the pipeline needs `PIP_TRUSTED_HOST` as well.{{else}}If this instance uses a private certificate authority, add the CA to the agent image and point `PIP_CERT` at it.{{end}}
{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=3 ./internal/format/pypi/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/pypi internal/format/pypi/guides
git commit -m "feat(pypi): the handler: project pages, files and metadata, the listing, the seven guides"
```

---

### Task 8: Raw: the format and its guides

`GET`/`HEAD /<repo>/<path>` maps to `<upstream url><path>` (§8.5): the key is the decoded path and the upstream URL is derived from the key, so that two spellings of one path cannot share a key and name two upstream objects; the query is neither part of the key nor forwarded; a path that ends in `/` is passed through (`ServePassthrough`); an empty segment or a path that cannot be a key is 400 with no result; everything else goes through `ServeRevalidated`. Three guides — `curl`, `wget`, `dockerfile.download` — share the documented limits (listings, the query string, the file-and-directory conflict, an upstream 401/403 relayed through pass-through, `Content-Encoding` refused, an encoded slash unreachable). `ExamplePath` is the path the guides show and the fixture serves.

**Files:**
- Create: `internal/format/raw/handler.go`
- Create: `internal/format/raw/guides.go`
- Create: `internal/format/raw/guides/common.tmpl`
- Create: `internal/format/raw/guides/curl.tmpl`
- Create: `internal/format/raw/guides/wget.tmpl`
- Create: `internal/format/raw/guides/dockerfile.tmpl`
- Test: `internal/format/raw/harness_test.go`
- Test: `internal/format/raw/handler_test.go`
- Test: `internal/format/raw/guides_test.go`

**Interfaces:**
- Consumes: Task 3, `format.Format` (Task 4); `cache.Engine.ServeRevalidated`, `ServePassthrough`, `Record`, `Fail`, `LookupRequest` (Plan B).
- Produces: `raw.Format`, `New(deps format.Deps) *Format` implementing `format.Format` (`Name()` = `config.FormatRaw`, `PackageName` = `""`); `const ExamplePath = "example/1.0/example-1.0.tar.gz"`; `Templates() []guides.Template`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/raw/harness_test.go`:

```go
package raw

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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

// nopIndex is the engine's index in these tests: the format never reads it,
// and a real SQLite file would only slow them down.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error         { return nil }
func (nopIndex) Delete(_, _, _ string) error    { return nil }
func (nopIndex) Names(string) ([]string, error) { return nil, nil }
func (nopIndex) Ready() bool                    { return true }

// rig is the raw format over a real engine, a real store and a fake
// upstream, behind a front server that mounts it the way the server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	repo    *config.Repo
	tallies *metrics.Tallies
	front   *httptest.Server

	mu      sync.Mutex
	files   map[string]string // upstream path (with a leading "/") -> body
	hits    map[string]int
	queries []string // the raw query of every request the upstream received
	uris    []string // the request-URI of every request, before decoding
}

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, files: map[string]string{}, hits: map[string]int{}, tallies: metrics.NewTallies()}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		g.queries = append(g.queries, r.URL.RawQuery)
		g.uris = append(g.uris, r.RequestURI)
		body, ok := g.files[r.URL.Path]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-test")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(up.Close)

	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g.st = st
	g.repo = &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
		Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
		NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
	}}}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: nopIndex{}, Registry: metrics.NewRegistry(),
		Tallies: g.tallies, Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := New(format.Deps{Engine: g.eng, Index: nopIndex{}})
	g.front = httptest.NewServer(http.StripPrefix("/tools", f.Handler(g.repo)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

// serveFile makes the upstream answer path with body.
func (g *rig) serveFile(path, body string) {
	g.mu.Lock()
	g.files[path] = body
	g.mu.Unlock()
}

func (g *rig) hitsOf(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits[path]
}

// requestURIs is what the upstream was asked for, as it was sent on the wire:
// the tests of the key/URL identity care about the escaping, which r.URL.Path
// has already undone.
func (g *rig) requestURIs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.uris...)
}

func (g *rig) rawQueries() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.queries...)
}

// do performs one request on the front server and reads the whole body.
func (g *rig) do(method, path string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: body: %v", method, path, err)
	}
	return resp, string(b)
}

func (g *rig) get(path string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path)
}

// awaitCommit waits until the object is in the store. A fill commits a moment
// after its last byte reached the client — the reader is finished as soon as
// every declared byte is out, and the hash check and the commit outlive the
// response — so a test whose next request must be a hit waits for the copy,
// not for the answer.
func (g *rig) awaitCommit(key string) {
	g.t.Helper()
	id := store.ID{Repo: "tools", Upstream: "up", Key: key}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := g.st.Stat(context.Background(), id); err == nil {
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for the commit of %s", id.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// counts waits until n client requests have been recorded and returns the
// repo's tallies: a request is counted when its handler returns, which can be
// a moment after the client saw the last byte.
func (g *rig) counts(n int64) metrics.Counts {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.tallies.Snapshot()["tools"].ClientRequests < n {
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for %d counted requests, have %d", n, g.tallies.Snapshot()["tools"].ClientRequests)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return g.tallies.Snapshot()["tools"]
}
```

Create `internal/format/raw/handler_test.go`:

```go
package raw

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/format"
)

// The raw format must satisfy the interface the server builds on.
var _ format.Format = (*Format)(nil)

func TestFormatIdentity(t *testing.T) {
	f := New(format.Deps{})
	if f.Name() != "raw" {
		t.Errorf("name %q", f.Name())
	}
	// A raw repo has no packages: nothing it stores has a name.
	for _, key := range []string{"", "a", "a/b/c.tar.gz"} {
		if got := f.PackageName(key); got != "" {
			t.Errorf("PackageName(%q) = %q, want empty", key, got)
		}
	}
	if len(f.Guides()) == 0 {
		t.Error("the raw format ships guides")
	}
}

func TestDownloadIsCachedOnce(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/v1/tool.tar.gz", "the bytes")

	resp, body := g.get("/tools/dist/v1/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("first answer %q, want miss", got)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-test" {
		t.Errorf("the upstream's content type must be served back, got %q", ct)
	}
	g.counts(1)
	g.awaitCommit("dist/v1/tool.tar.gz")

	resp, body = g.get("/tools/dist/v1/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("second answer %q, want hit", got)
	}
	if n := g.hitsOf("/dist/v1/tool.tar.gz"); n != 1 {
		t.Errorf("the upstream was asked %d times, want 1", n)
	}
}

// The query string is neither part of the key nor forwarded (spec §8.5): two
// URLs that differ only by it name the same object.
func TestQueryStringIsNeitherKeyedNorForwarded(t *testing.T) {
	g := newRig(t)
	g.serveFile("/tool.txt", "x")

	if resp, _ := g.get("/tools/tool.txt?token=secret"); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	g.counts(1)
	g.awaitCommit("tool.txt")
	resp, _ := g.get("/tools/tool.txt?token=other")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("the second answer is %q, want hit: the query is not part of the key", got)
	}
	for _, q := range g.rawQueries() {
		if q != "" {
			t.Errorf("the upstream was sent a query string %q", q)
		}
	}
}

// A path that ends in "/" is a directory listing: proxied every time, never
// cached (spec §8.5).
func TestDirectoryListingIsPassedThrough(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/", "<html>a listing</html>")

	for i := range 2 {
		resp, body := g.get("/tools/dist/")
		if resp.StatusCode != http.StatusOK || body != "<html>a listing</html>" {
			t.Fatalf("round %d: status %d, body %q", i, resp.StatusCode, body)
		}
		if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Passthrough) {
			t.Errorf("round %d: %q, want passthrough", i, got)
		}
	}
	if n := g.hitsOf("/dist/"); n != 2 {
		t.Errorf("a listing must be fetched every time, upstream asked %d times", n)
	}
	// The root of the repo is a listing too.
	g.serveFile("/", "<html>the root</html>")
	if resp, body := g.get("/tools/"); resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) || body != "<html>the root</html>" {
		t.Errorf("the repo root must be passed through: %q, body %q", resp.Header.Get(cache.CacheHeader), body)
	}
}

func TestNotFound(t *testing.T) {
	g := newRig(t)
	resp, _ := g.get("/tools/nowhere.txt")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if c := g.counts(1); c.NotFound != 1 {
		t.Errorf("counts %+v, want one notfound", c)
	}
}

func TestDenyList(t *testing.T) {
	g := newRig(t)
	g.repo.Deny = []string{"secret/*"}
	g.serveFile("/secret/key.txt", "shh")

	resp, _ := g.get("/tools/secret/key.txt")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if n := g.hitsOf("/secret/key.txt"); n != 0 {
		t.Errorf("a denied path must never reach the upstream, asked %d times", n)
	}
	if c := g.counts(1); c.Denied != 1 {
		t.Errorf("counts %+v, want one denied", c)
	}
}

// A path that cannot be a key names nothing this repo can hold, and could
// name something outside the upstream's base URL. Spec §4.3: the request is
// malformed, so it is a 400 with no result — not a 404, which would claim the
// upstream was asked and had nothing. "//" is refused before the pass-through
// branch as well: it is an empty segment, not the upstream's own root.
func TestMalformedPathsAreRefused(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a/b.txt", "x")
	paths := []string{"/tools//b.txt", "/tools/a/../../etc/passwd", "/tools/a/./b.txt", "/tools//", "/tools//a/"}
	for _, path := range paths {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: status %d, want 400", path, resp.StatusCode)
		}
	}
	if n := len(g.rawQueries()); n != 0 {
		t.Errorf("a malformed path must never reach the upstream, %d requests", n)
	}
	// A malformed request is about the request, not about the cache: it moves
	// neither the hit ratio nor the error rate (spec §6.8).
	c := g.counts(int64(len(paths)))
	if c.Hits+c.Misses+c.NotFound+c.Denied+c.Errors+c.Passthrough != 0 {
		t.Errorf("counts %+v, want no result", c)
	}
}

// The upstream URL is derived from the key, so a key with a space in it still
// names one URL.
func TestEscapedPath(t *testing.T) {
	g := newRig(t)
	g.serveFile("/two words.txt", "spaced")
	resp, body := g.get("/tools/two%20words.txt")
	if resp.StatusCode != http.StatusOK || body != "spaced" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// Two client URLs that decode to one key must name one upstream object. The
// URL is therefore derived from the key and never from the request's own
// spelling: otherwise GET /tools/a%2Fb would fill the key "a/b" from the
// upstream's /a%2Fb, and whoever asked first would decide what every later
// client gets for /tools/a/b.
func TestEncodedSlashNamesTheSameObjectAsTheKey(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a/b", "the real a/b")

	if resp, body := g.get("/tools/a%2Fb"); resp.StatusCode != http.StatusOK || body != "the real a/b" {
		t.Fatalf("GET /tools/a%%2Fb: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := g.get("/tools/a/b"); resp.StatusCode != http.StatusOK || body != "the real a/b" {
		t.Fatalf("GET /tools/a/b: status %d, body %q", resp.StatusCode, body)
	}
	// The upstream is asked for /a/b both times: the object whose own name
	// carries an encoded slash is unreachable, which is a documented limit —
	// it could not be a cache key either.
	for _, uri := range g.requestURIs() {
		if uri != "/a/b" {
			t.Errorf("the upstream was asked for %q, want /a/b every time", uri)
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	g := newRig(t)
	resp, _ := g.do(http.MethodPost, "/tools/a.txt")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); allow != "GET, HEAD" {
		t.Errorf("Allow %q", allow)
	}
	// A refused method is a client request with no result (spec §6.8).
	c := g.counts(1)
	if c.ClientRequests != 1 || c.Hits+c.Misses+c.NotFound+c.Denied+c.Errors+c.Passthrough != 0 {
		t.Errorf("counts %+v, want one request and no result", c)
	}
}

// HEAD for an object that is not cached is proxied and caches nothing; the
// first plain GET is what fills the cache (a documented pitfall).
func TestHeadIsPassedThrough(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "body")
	resp, body := g.do(http.MethodHead, "/tools/a.txt")
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Passthrough) {
		t.Errorf("%q, want passthrough", got)
	}
	g.counts(1)
	if _, body := g.get("/tools/a.txt"); body != "body" {
		t.Fatalf("body %q", body)
	}
	g.counts(2)
	g.awaitCommit("a.txt")
	resp, _ = g.do(http.MethodHead, "/tools/a.txt")
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Hit) {
		t.Errorf("a HEAD for a cached object is a hit, got %q", got)
	}
}

// A repo whose paths are pinned never asks an upstream that pins nothing for
// a pinned path, and never asks a pinning upstream for anything else.
func TestPinsRoutePaths(t *testing.T) {
	g := newRig(t)
	g.repo.Upstreams[0].Names = []string{"internal/*"}
	g.serveFile("/internal/a.txt", "inside")
	if resp, body := g.get("/tools/internal/a.txt"); resp.StatusCode != http.StatusOK || body != "inside" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	g.counts(1)
	g.serveFile("/public/a.txt", "outside")
	if resp, _ := g.get("/tools/public/a.txt"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a path that matches no pin has no candidate: status %d, want 404", resp.StatusCode)
	}
	if n := g.hitsOf("/public/a.txt"); n != 0 {
		t.Errorf("the pinned upstream was asked for an unpinned path %d times", n)
	}
}

func TestExamplePathIsAValidKey(t *testing.T) {
	// The guides tell users to fetch this path, and the client matrix runs
	// them: it must be a path this format can serve.
	if strings.HasPrefix(ExamplePath, "/") || strings.HasSuffix(ExamplePath, "/") {
		t.Fatalf("the example path %q must be a plain key", ExamplePath)
	}
	g := newRig(t)
	g.serveFile("/"+ExamplePath, "archive")
	if resp, body := g.get("/tools/" + ExamplePath); resp.StatusCode != http.StatusOK || body != "archive" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}
```

Create `internal/format/raw/guides_test.go`:

```go
package raw

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of the raw guides: the client matrix
// runs every identifier, so one that disappears breaks the matrix.
var wantSnippets = map[string][]string{
	"curl":       {"curl"},
	"wget":       {"wget"},
	"dockerfile": {"dockerfile.download"},
}

func testData(insecure, pinned bool) guides.Data {
	host := "https://mirror.example"
	if insecure {
		host = "http://mirror.example:8080"
	}
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}}
	if pinned {
		repo.Upstreams[0].Names = []string{"internal/*"}
	}
	return guides.Data{Host: host, Repo: repo, Insecure: insecure, Pinned: pinned}
}

func TestEveryGuideRenders(t *testing.T) {
	d := testData(false, false)
	seen := map[string]bool{}
	for _, tmpl := range Templates() {
		seen[tmpl.Env()] = true
		if tmpl.Title() == "" {
			t.Errorf("%s: no title", tmpl.Env())
		}
		g, err := tmpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tmpl.Env(), err)
		}
		if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
			t.Errorf("%s: purpose %q, check %q, %d pitfalls", tmpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
		}
		var ids []string
		for _, s := range g.Snippets {
			ids = append(ids, s.ID)
			if s.Body == "" || s.Title == "" || s.Lang == "" {
				t.Errorf("%s/%s: %+v", tmpl.Env(), s.ID, s)
			}
			if !strings.Contains(s.Body, d.Host) {
				t.Errorf("%s/%s does not name the instance:\n%s", tmpl.Env(), s.ID, s.Body)
			}
			if !strings.Contains(s.Body, d.Repo.Name) {
				t.Errorf("%s/%s does not name the repo:\n%s", tmpl.Env(), s.ID, s.Body)
			}
		}
		want := wantSnippets[tmpl.Env()]
		if want == nil {
			t.Errorf("unexpected environment %q", tmpl.Env())
		} else if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("%s: snippets %v, want %v", tmpl.Env(), ids, want)
		}
	}
	for env := range wantSnippets {
		if !seen[env] {
			t.Errorf("no guide for %q", env)
		}
	}
}

// A template that names a field that does not exist renders "<no value>"
// instead of failing, so every rendering is checked for it.
func TestNoTemplateLeavesAHole(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		for _, pinned := range []bool{false, true} {
			d := testData(insecure, pinned)
			for _, tmpl := range Templates() {
				g, err := tmpl.Render(d)
				if err != nil {
					t.Fatalf("%s: %v", tmpl.Env(), err)
				}
				text := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
				for _, s := range g.Snippets {
					text += "\n" + s.Body
				}
				if strings.Contains(text, "<no value>") {
					t.Errorf("%s (insecure=%v pinned=%v) has a hole:\n%s", tmpl.Env(), insecure, pinned, text)
				}
			}
		}
	}
}

// The variants of §11.7: plain HTTP and pinned upstreams add their own
// pitfalls, and nothing else changes.
func TestVariantsAddPitfalls(t *testing.T) {
	plain, err := Templates()[0].Render(testData(false, false))
	if err != nil {
		t.Fatal(err)
	}
	insecure, err := Templates()[0].Render(testData(true, false))
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := Templates()[0].Render(testData(false, true))
	if err != nil {
		t.Fatal(err)
	}
	if len(insecure.Pitfalls) != len(plain.Pitfalls)+1 {
		t.Errorf("plain HTTP adds one pitfall: %d -> %d", len(plain.Pitfalls), len(insecure.Pitfalls))
	}
	if len(pinned.Pitfalls) != len(plain.Pitfalls)+1 {
		t.Errorf("pinned upstreams add one pitfall: %d -> %d", len(plain.Pitfalls), len(pinned.Pitfalls))
	}
	if !strings.Contains(strings.Join(insecure.Pitfalls, "\n"), "plain HTTP") {
		t.Errorf("the plain-HTTP pitfall is missing: %v", insecure.Pitfalls)
	}
}

// Every guide states the documented limits of §8.5 and the two answers a
// user is most likely to be surprised by.
func TestGuidesDocumentTheLimits(t *testing.T) {
	for _, tmpl := range Templates() {
		g, err := tmpl.Render(testData(false, false))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{"query string", `ends in "/"`, "401", "Content-Encoding"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls do not mention %q:\n%s", tmpl.Env(), want, text)
			}
		}
	}
}

// The registry is what the server and the client matrix go through.
func TestRegistryServesEverySnippet(t *testing.T) {
	reg := guides.New()
	for _, tmpl := range Templates() {
		reg.Add(config.FormatRaw, tmpl)
	}
	d := testData(false, false)
	for env, ids := range wantSnippets {
		for _, id := range ids {
			s, err := reg.Snippet(env, id, d)
			if err != nil {
				t.Fatalf("%s/%s: %v", env, id, err)
			}
			if !strings.Contains(s.Body, d.Host) {
				t.Errorf("%s/%s: %q", env, id, s.Body)
			}
		}
	}
	if _, err := reg.Snippet("curl", "nope", d); err == nil {
		t.Error("an unknown identifier must be an error")
	}
	if got := len(reg.Envs(config.FormatRaw)); got != len(wantSnippets) {
		t.Errorf("%d environments, want %d", got, len(wantSnippets))
	}
}

// A "# syntax=" line makes docker build fetch a frontend image from Docker
// Hub before it reads the file, which is exactly what an offline host cannot
// do — and nothing in this snippet needs one.
func TestDockerfileSnippetNeedsNoExternalFrontend(t *testing.T) {
	for _, tmpl := range Templates() {
		g, err := tmpl.Render(testData(false, false))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range g.Snippets {
			if strings.Contains(s.Body, "# syntax=") {
				t.Errorf("%s/%s asks for an external frontend:\n%s", tmpl.Env(), s.ID, s.Body)
			}
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/raw/`
Expected: FAIL to build with `undefined: New`, `undefined: Templates`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/raw/handler.go`:

```go
// Package raw is the raw repository format (spec §8.5): every path under
// /<repo>/ maps to the same path under the upstream's URL, with the
// revalidate rule of §6.3 and a default TTL of a day. It understands nothing
// about what it serves, which is the point: it mirrors release archives,
// installer scripts and anything else that is fetched by URL.
package raw

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Format is the raw format (format.Format).
type Format struct {
	deps format.Deps
}

// New builds the raw format over the engine it serves from.
func New(deps format.Deps) *Format { return &Format{deps: deps} }

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatRaw }

// PackageName is empty for every key: a raw repo has no notion of package,
// so its objects are indexed under no name and never appear in a listing of
// packages (spec §8.1).
func (f *Format) PackageName(string) string { return "" }

// Guides are the raw integration guides of spec §11.7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one raw repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(w, r, repo)
	})
}

func (f *Format) serve(w http.ResponseWriter, r *http.Request, repo *config.Repo) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		// A refused method has no result (spec §6.8).
		f.deps.Engine.Record(r, repo.Name, cache.Outcome{Status: http.StatusMethodNotAllowed}, time.Since(start))
		return
	}
	// The key is the decoded path, and the upstream URL is derived from that
	// key — never from the request's own spelling. Two URLs that decode to one
	// key must name one upstream object: were the URL taken from
	// r.URL.EscapedPath(), a request for /a%2Fb would fill the key "a/b" from
	// the upstream's /a%2Fb, and the next client asking for /a/b would be
	// served those bytes. Whoever reaches the listener first would decide what
	// every key holds.
	path := strings.TrimPrefix(r.URL.Path, "/")

	// A path with an empty, "." or ".." segment, a control character or a
	// segment longer than the store allows is not a key of this repo. An empty
	// segment is refused before the pass-through branch as well: "//" is not
	// the directory "/" of the upstream, and TrimSuffix only strips one slash.
	// Such a path is refused here rather than sent on: it could name an object
	// outside the upstream's base URL, and nothing could ever be stored under
	// it (spec §4.3).
	// The one trailing slash of a directory listing is not part of the key;
	// what is left of "//" is, which is how an empty segment is caught here
	// too. The repo root ("" after the prefix) is the only empty path.
	if key := strings.TrimSuffix(path, "/"); key != "" || path != "" {
		if err := store.ValidateKey(key); err != nil {
			f.deps.Engine.Record(r, repo.Name,
				cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), time.Since(start))
			return
		}
	}

	// The escaped form of the key: "/" stays a separator, and a space, a '#'
	// or a '?' in a name is escaped so that the upstream is asked for the one
	// object the key names.
	escaped := (&url.URL{Path: path}).EscapedPath()

	q := cache.LookupRequest{
		Repo: repo,
		// Pins and the deny list match the path (spec §8.5).
		Name: path,
		Key:  path,
		Kind: store.KindRaw,
		// The query string is neither part of the key nor forwarded: two
		// requests that differ only by it are the same object here.
		URL: func(up *config.Upstream) string { return up.URL + escaped },
	}
	// A path that ends in "/" is a directory listing and not an object: it is
	// proxied on every request and never cached (spec §8.5).
	if path == "" || strings.HasSuffix(path, "/") {
		f.deps.Engine.ServePassthrough(w, r, q)
		return
	}
	f.deps.Engine.ServeRevalidated(w, r, q)
}
```

Create `internal/format/raw/guides.go`:

```go
package raw

import (
	"embed"
	"fmt"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// ExamplePath is the path every raw guide downloads. The offline client
// matrix runs the snippets exactly as a user reads them (spec §2: what is
// documented is what is tested), so its fixture serves this path; changing it
// means changing the fixture.
const ExamplePath = "example/1.0/example-1.0.tar.gz"

//go:embed guides/*.tmpl
var files embed.FS

// Templates are the raw guides of spec §11.7: curl, wget and a download step
// in a Dockerfile.
func Templates() []guides.Template {
	return []guides.Template{
		newGuide("curl", "curl", snippet{"curl", "Download a file", "bash"}),
		newGuide("wget", "wget", snippet{"wget", "Download a file", "bash"}),
		newGuide("dockerfile", "Dockerfile download step", snippet{"dockerfile.download", "Download in a build stage", "dockerfile"}),
	}
}

// snippet declares one unit of a guide. Its identifier is also the name of
// the template block that renders it.
type snippet struct{ id, title, lang string }

// guide is one environment's guide. Everything a user reads lives in
// guides/<env>.tmpl, as one block per part: "purpose", one per snippet
// identifier, "check" and "pitfalls" (one per line). guides/common.tmpl holds
// what every raw environment shares, so that the documented limits of §8.5
// are written once. A translation adds files and never touches this code.
type guide struct {
	env, title string
	snippets   []snippet
	t          *template.Template
}

func newGuide(env, title string, snippets ...snippet) *guide {
	return &guide{
		env: env, title: title, snippets: snippets,
		t: template.Must(template.ParseFS(files, "guides/common.tmpl", "guides/"+env+".tmpl")),
	}
}

func (g *guide) Env() string   { return g.env }
func (g *guide) Title() string { return g.title }

// data is what the templates see: the instance, whose fields are promoted
// ({{.Host}}, {{.Repo.Name}}, {{.Insecure}}), and the example path.
type data struct {
	guides.Data
	Path string
}

// Render fills the guide for one instance.
func (g *guide) Render(d guides.Data) (guides.Guide, error) {
	td := data{Data: d, Path: ExamplePath}
	out := guides.Guide{}
	var err error
	if out.Purpose, err = g.block("purpose", td); err != nil {
		return guides.Guide{}, err
	}
	for _, s := range g.snippets {
		body, err := g.block(s.id, td)
		if err != nil {
			return guides.Guide{}, err
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	if out.Check, err = g.block("check", td); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", td)
	if err != nil {
		return guides.Guide{}, err
	}
	out.Pitfalls = lines(pitfalls)
	return out, nil
}

// block renders one named block of the guide's template set.
func (g *guide) block(name string, d data) (string, error) {
	var b strings.Builder
	if err := g.t.ExecuteTemplate(&b, name, d); err != nil {
		return "", fmt.Errorf("raw: guide %s: block %q: %w", g.env, name, err)
	}
	return strings.TrimSpace(b.String()), nil
}

// lines is how a template writes a list: one entry per non-empty line, which
// keeps conditional entries ({{if .Insecure}}) readable in the template.
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
```

Create `internal/format/raw/guides/common.tmpl`:

```
{{/* What every raw environment shares: the documented limits of spec §8.5
and the two rulings of Plan C. One pitfall per line. */}}

{{define "limits" -}}
A path that ends in "/" is a directory listing, not an object: it is proxied to the upstream on every request and is never cached.
The query string is not part of the cache key and is not sent to the upstream: a URL that only works with "?token=..." cannot be mirrored. Put the credential on the upstream (auth:) instead.
An upstream that holds both a file "x" and a directory "x/..." cannot have both stored under the same name: the one that loses is proxied on every request.
A 401 or a 403 from the upstream is a failure of that upstream, not an answer: KissMirror serves the copy it already holds, or answers 502. Only a pass-through (a HEAD, a Range on an object that is not cached yet, a directory listing) relays it to you.
A file the upstream sends with Content-Encoding (some object stores set it from stored metadata) cannot be cached, because those bytes are not the file: the download is refused with 502. Serve raw files with no content encoding.
A HEAD, or a Range request for a file that is not cached yet, is proxied and caches nothing: the first plain GET is what fills the cache.
The path you ask for is the path that is asked of the upstream, after decoding: an upstream object whose own name contains an encoded slash ("%2F" inside one name) cannot be reached through KissMirror, because that name could not be a cache key either. Everything else — spaces, "#", "?" in a name — is escaped again on the way out and works.
{{- end}}

{{define "insecure" -}}
{{if .Insecure}}This instance is reached over plain HTTP, so nothing authenticates what you download: check the publisher's sha256, or put TLS in front of KissMirror (tls: in the configuration).{{end}}
{{- end}}

{{define "pinned" -}}
{{if .Pinned}}Some paths of this repo are pinned to one upstream: a path that matches no pin is looked for only in the upstreams that pin nothing, and never in a pinned one.{{end}}
{{- end}}
```

Create `internal/format/raw/guides/curl.tmpl`:

```
{{define "purpose" -}}
Download files from {{.Repo.Name}} through KissMirror instead of reaching the upstream yourself: the first download is kept on this instance's disk, and every later one is served from it, at local speed and even while the upstream is down.
{{- end}}

{{define "curl" -}}
# One file. -f turns an error status into a failure instead of a saved error
# page, -L follows redirects, -O keeps the name the URL ends with.
curl -fLO {{.Host}}/{{.Repo.Name}}/{{.Path}}

# To a name you choose, retrying and resuming an interrupted transfer:
curl -fL --retry 3 -C - -o example-resumed.tar.gz {{.Host}}/{{.Repo.Name}}/{{.Path}}
{{- end}}

{{define "check" -}}
# Every answer carries X-KissMirror-Cache: hit (served from this instance's
# disk), miss (downloaded for you now), stale (the upstream is down and a held
# copy was served) or passthrough (relayed and not cached).
curl -fsSI {{.Host}}/{{.Repo.Name}}/{{.Path}} | grep -i '^x-kissmirror-cache:'
{{- end}}

{{define "pitfalls" -}}
Always pass -f (--fail): without it curl saves the upstream's error page under the name of the file you asked for, and the build fails much later.
-O keeps only the last segment of the URL, so two files with the same name in different directories overwrite each other; use -o with a path you choose.
{{template "insecure" .}}
{{template "pinned" .}}
{{template "limits" .}}
{{- end}}
```

Create `internal/format/raw/guides/wget.tmpl`:

```
{{define "purpose" -}}
Download files from {{.Repo.Name}} with wget through KissMirror: the same URLs as upstream, with this instance's host in front, kept on local disk once fetched.
{{- end}}

{{define "wget" -}}
# One file, to a name you choose. --tries and --timeout keep a build from
# hanging on a slow link; -c resumes an interrupted transfer.
wget --tries=3 --timeout=30 -c -O example-1.0.tar.gz {{.Host}}/{{.Repo.Name}}/{{.Path}}
{{- end}}

{{define "check" -}}
# -S prints the answer's headers, --spider asks for them without downloading.
# X-KissMirror-Cache says hit, miss, stale or passthrough.
wget -S --spider {{.Host}}/{{.Repo.Name}}/{{.Path}} 2>&1 | grep -i 'X-KissMirror-Cache:'
{{- end}}

{{define "pitfalls" -}}
wget prints its headers on standard error, so a check that greps them needs 2>&1; curl -I prints them on standard output.
Do not mirror a tree with -r/--recursive: it walks the directory listings, which are proxied on every request and never cached, and it hammers the upstream through KissMirror instead of using it.
-c (--continue) against a file that is already complete asks for a range past the end and fails; delete the local file, or drop -c, when you want a fresh copy.
Never pass --no-check-certificate to work around a private certificate authority: give wget the CA instead (--ca-certificate=/path/ca.crt), or the download is no longer authenticated.
{{template "insecure" .}}
{{template "pinned" .}}
{{template "limits" .}}
{{- end}}
```

Create `internal/format/raw/guides/dockerfile.tmpl`:

```
{{define "purpose" -}}
Download a file from {{.Repo.Name}} inside an image build, without baking this instance's URL into the image that ships: the mirror is a build argument, and only the artifact leaves the build stage.
{{- end}}

{{define "dockerfile.download" -}}
# The mirror is passed at build time and is never an ENV: an ENV stays in the
# image, and an image shipped outside would carry an internal URL.
#   docker build --build-arg MIRROR={{.Host}}/{{.Repo.Name}} -t example .
ARG MIRROR={{.Host}}/{{.Repo.Name}}

FROM alpine:3 AS download
ARG MIRROR
RUN wget -q -O /tmp/example.tar.gz "$MIRROR/{{.Path}}"

# The final stage copies the artifact and nothing else: no build argument, no
# mirror URL, no credential.
FROM alpine:3
COPY --from=download /tmp/example.tar.gz /opt/example-1.0.tar.gz
{{- end}}

{{define "check" -}}
# Build with the mirror, then look at what KissMirror answered:
docker build --build-arg MIRROR={{.Host}}/{{.Repo.Name}} -t example .
curl -fsSI {{.Host}}/{{.Repo.Name}}/{{.Path}} | grep -i '^x-kissmirror-cache:'
{{- end}}

{{define "pitfalls" -}}
Never ENV the mirror: an ENV is part of the image and leaks an internal URL to whoever runs it. ARG is build-time only, and a BuildKit secret (RUN --mount=type=secret) is what a credential needs. BuildKit is the default builder of every supported Docker and its built-in frontend understands that mount, so this file needs no "# syntax=docker/dockerfile:1" line — and without one the build fetches nothing from a registry, which is what an air-gapped host needs.
An ARG declared before the first FROM is global, but every stage that uses it must declare it again with a bare "ARG MIRROR"; a stage that forgets gets an empty value.
The final stage must not inherit the build stage's arguments: copy the artifact out with COPY --from and start from a clean base.
Docker's build cache does not notice that the file changed upstream: pin the version in the path, or check a sha256 in the same RUN, or a rebuilt image keeps the old file.
{{if .Insecure}}The mirror is reached over plain HTTP here: busybox wget accepts it, but nothing authenticates the bytes. Check a sha256 in the build stage, or put TLS in front of KissMirror.{{end}}
{{if not .Insecure}}If this instance serves HTTPS with a private certificate authority, the build stage needs that CA (COPY ca.crt /usr/local/share/ca-certificates/ and update-ca-certificates); do not disable the check instead.{{end}}
{{template "pinned" .}}
{{template "limits" .}}
{{- end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/raw/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/raw internal/format/raw/guides
git commit -m "feat(raw): the raw format and its guides"
```

---

### Task 9: Server: routing, the writer that keeps sendfile, the request log, health, TLS and the shutdown drain

`server.New` builds the public handler: `/<repo>/…` to the repo's format (an unknown or disabled repo is 404, a format with no handler refuses to start), `/<repo>` rewritten to `/<repo>/`, `/_health`, `/_metrics` (the registry's text), `/_guides/…`, `/` (one line), paths under `_` reserved. One `ResponseWriter` wrapper does everything the server needs — status and byte counting, `io.ReaderFrom` by delegation so that a hit reaches `sendfile`, and the rolling write deadline of `now + 60 s + size/(64 KiB/s)` armed before every write and per 8 MiB chunk of a `ReadFrom` (a stalled client is dropped within about a minute of its last progress; a client at 64 KiB/s never is). The recover middleware re-panics `http.ErrAbortHandler`; a panic after the header becomes a dropped connection, before it a 500. `RequestLog` is the engine's `OnRequest` hook: one line per request (repo, path without query, status, result, bytes, duration, upstream, client from `X-Forwarded-For`, `remote` when it replaced the client). `Listen` binds (`Addr`, `URL` report the port), `Serve` runs HTTP or HTTPS (HTTP/1.1 only in this step), `Shutdown(ctx, drain, grace)` answers 503 on `/_health` for `drain` while still serving, then stops accepting and gives requests `grace`; a cancelled context skips the drain.

**Files:**
- Create: `internal/server/writer.go`
- Create: `internal/server/middleware.go`
- Create: `internal/server/log.go`
- Create: `internal/server/health.go`
- Create: `internal/server/server.go`
- Test: `internal/server/harness_test.go`
- Test: `internal/server/writer_test.go`
- Test: `internal/server/middleware_test.go`
- Test: `internal/server/log_test.go`
- Test: `internal/server/server_test.go`
- Test: `internal/server/shutdown_test.go`
- Test: `internal/server/tls_test.go`

**Interfaces:**
- Consumes: Tasks 3, 4 (`format.Format`), 8 (the raw format in tests); `cache.Engine`, `cache.Outcome` (Plan B); `metrics.Registry.WriteText`; `config.Config`, `config.TLS`.
- Produces: `server.Options{Config *config.Config; Engine *cache.Engine; Formats map[string]format.Format; Guides *guides.Registry; Registry *metrics.Registry; Logger *slog.Logger; Health func() bool; Now func() time.Time; WriteGrace time.Duration; WriteRate, WriteChunk int64}` (the last three default to 60 s, 64 KiB/s, 8 MiB); `New(o Options) (*Server, error)`; `(*Server).Handler() http.Handler`, `Listen() error`, `Addr() string`, `URL() string`, `Serve(ctx) error`, `Shutdown(ctx, drain, grace time.Duration) error`, `Draining() bool`; `RequestLog(log *slog.Logger) func(*http.Request, string, cache.Outcome, time.Duration)`; `ClientAddr(r) string`, `RemoteAddr(r) string`, `RequestPath(r) string`.

- [ ] **Step 1: Write the failing tests**

Create `internal/server/harness_test.go`:

```go
package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// nopIndex is the engine's index here: the server never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error         { return nil }
func (nopIndex) Delete(_, _, _ string) error    { return nil }
func (nopIndex) Names(string) ([]string, error) { return nil, nil }
func (nopIndex) Ready() bool                    { return true }

// stubFormat stands for a format the server does not need to know about: the
// tests of the front door (panics, a stalled client) drive it directly.
type stubFormat struct {
	h *atomic.Pointer[http.HandlerFunc]
}

func (f stubFormat) Name() string              { return "stub" }
func (f stubFormat) PackageName(string) string { return "" }
func (f stubFormat) Guides() []guides.Template { return nil }
func (f stubFormat) Handler(*config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*f.h.Load())(w, r) })
}

// logRecorder keeps the records a test asserts on.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *logRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *logRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *logRecorder) WithGroup(string) slog.Handler            { return h }

func (h *logRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

// find returns the attributes of the last record with that message.
func (h *logRecorder) find(msg string) (map[string]any, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.records) - 1; i >= 0; i-- {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		return attrs, true
	}
	return nil, false
}

// rigOptions are what a test changes about the instance under it.
type rigOptions struct {
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
	Health     func() bool
	TLS        bool
}

// rig is a whole instance: a real engine over a real store, the raw format,
// the guides, and the server on a port the kernel chose.
type rig struct {
	t    *testing.T
	cfg  *config.Config
	eng  *cache.Engine
	st   *store.FS
	srv  *Server
	logs *logRecorder
	stub atomic.Pointer[http.HandlerFunc]

	mu       sync.Mutex
	files    map[string]string
	hits     map[string]int
	outcomes []cache.Outcome

	client *http.Client
	served chan error
}

func newRig(t *testing.T, opts ...func(*rigOptions)) *rig {
	t.Helper()
	var o rigOptions
	for _, fn := range opts {
		fn(&o)
	}
	g := &rig{t: t, logs: &logRecorder{}, files: map[string]string{}, hits: map[string]int{}}
	def := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "stub\n") })
	g.stub.Store(&def)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		body, ok := g.files[r.URL.Path]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-test")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(up.Close)

	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g.st = st
	g.cfg = &config.Config{
		Listen: "127.0.0.1:0",
		Repos: []*config.Repo{
			{Name: "stubs", Format: "stub"},
			{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
				Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
				NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
			}}},
		},
	}
	var caPEM []byte
	if o.TLS {
		var cert, key string
		cert, key, caPEM = selfSignedCert(t)
		g.cfg.TLS = config.TLS{Cert: cert, Key: key}
	}
	logger := slog.New(g.logs)
	reg := metrics.NewRegistry()
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: st, Index: nopIndex{}, Registry: reg,
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
		Logger: logger, OnRequest: g.record(RequestLog(logger)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rawFormat := raw.New(format.Deps{Engine: g.eng, Index: nopIndex{}, Logger: logger})
	guideReg := guides.New()
	for _, tmpl := range rawFormat.Guides() {
		guideReg.Add(rawFormat.Name(), tmpl)
	}
	g.srv, err = New(Options{
		Config: g.cfg, Engine: g.eng, Registry: reg, Logger: logger, Guides: guideReg,
		Formats:    map[string]format.Format{config.FormatRaw: rawFormat, "stub": stubFormat{h: &g.stub}},
		Health:     o.Health,
		WriteGrace: o.WriteGrace, WriteRate: o.WriteRate, WriteChunk: o.WriteChunk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.srv.Listen(); err != nil {
		t.Fatal(err)
	}
	g.served = make(chan error, 1)
	go func() { g.served <- g.srv.Serve(ctx) }()
	g.client = newClient(t, caPEM)
	t.Cleanup(func() {
		g.srv.Shutdown(ctx, 0, 5*time.Second)
		<-g.served
		g.eng.Close()
		st.Close()
	})
	return g
}

// serveFile makes the upstream answer path with body.
func (g *rig) serveFile(path, body string) {
	g.mu.Lock()
	g.files[path] = body
	g.mu.Unlock()
}

func (g *rig) setStub(h http.HandlerFunc) { g.stub.Store(&h) }

func (g *rig) url(path string) string { return g.srv.URL() + path }

// get performs a GET on the instance and reads the whole body.
func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.try(http.MethodGet, path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

func (g *rig) try(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.url(path), nil)
	if err != nil {
		return nil, "", err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// prime fetches a raw path and waits for the object to be committed, so that
// the next request is a hit served from an *os.File.
func (g *rig) prime(repoPath, key string) {
	g.t.Helper()
	if resp, _ := g.get(repoPath); resp.StatusCode != http.StatusOK {
		g.t.Fatalf("GET %s: status %d", repoPath, resp.StatusCode)
	}
	id := store.ID{Repo: "tools", Upstream: "up", Key: key}
	eventually(g.t, "the commit of "+id.String(), func() bool {
		_, err := g.st.Stat(ctx, id)
		return err == nil
	})
}

// record keeps every outcome the engine reports before passing it to the
// real hook: a test about a transfer that was cut asserts what was recorded
// (the bytes, the abort), not only that a line was logged.
func (g *rig) record(next func(*http.Request, string, cache.Outcome, time.Duration)) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		g.mu.Lock()
		g.outcomes = append(g.outcomes, o)
		g.mu.Unlock()
		next(r, repo, o, took)
	}
}

// lastOutcome is what the engine recorded for the request that was answered
// last. It is read after the log line it belongs to has appeared, which is
// what requestLines waits for: the outcome is kept before the line is
// written.
func (g *rig) lastOutcome() cache.Outcome {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.outcomes) == 0 {
		g.t.Fatal("no request was answered")
	}
	return g.outcomes[len(g.outcomes)-1]
}

// requestLines is how many requests the log has recorded: what a test waits
// for when the client is the one that went away and has nothing to read.
func (g *rig) requestLines() int {
	g.logs.mu.Lock()
	defer g.logs.mu.Unlock()
	n := 0
	for _, r := range g.logs.records {
		if r.Message == "request" {
			n++
		}
	}
	return n
}

// eventually waits for something another goroutine brings about.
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

Create `internal/server/writer_test.go`:

```go
package server

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed: what the kernel would be given for sendfile.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

func TestWriterCountsAndKeepsTheFirstStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	w := newWriter(rec, time.Minute, 1<<16, defaultWriteChunk)
	w.WriteHeader(http.StatusPartialContent)
	w.WriteHeader(http.StatusOK) // the first status is the one that was sent
	io.WriteString(w, "abc")
	io.WriteString(w, "de")
	w.Flush()
	if w.status != http.StatusPartialContent || w.n != 5 || rec.Body.String() != "abcde" {
		t.Fatalf("status %d, %d bytes, body %q", w.status, w.n, rec.Body)
	}
	if w.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap must give the underlying writer")
	}
	implicit := newWriter(httptest.NewRecorder(), time.Minute, 1<<16, defaultWriteChunk)
	io.WriteString(implicit, "x")
	if implicit.status != http.StatusOK {
		t.Errorf("a body without WriteHeader is a 200, got %d", implicit.status)
	}
}

func TestWriterReadFromPassesTheSourceOn(t *testing.T) {
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<16, defaultWriteChunk)
	src := &io.LimitedReader{R: strings.NewReader("0123456789"), N: 10}
	n, err := w.ReadFrom(src)
	if err != nil || n != 10 || w.n != 10 {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.source != io.Reader(src) {
		t.Fatalf("the underlying writer was given a %T, not the source itself", spy.source)
	}
	// A writer without ReadFrom still gets the bytes.
	plain := httptest.NewRecorder()
	w = newWriter(struct{ http.ResponseWriter }{plain}, time.Minute, 1<<16, defaultWriteChunk)
	if n, err := w.ReadFrom(strings.NewReader("abc")); err != nil || n != 3 || plain.Body.String() != "abc" {
		t.Fatalf("n %d, body %q, %v", n, plain.Body, err)
	}
}

// The whole point of the wrappers: a cache hit that goes through the server's
// front door still hands the underlying writer the file itself, which is what
// lets net/http use sendfile (spec §6.7, HA design §8).
func TestHitFromTheFrontDoorKeepsSendfile(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/big.bin", strings.Repeat("kissmirror", 4096))
	g.prime("/tools/dist/big.bin", "dist/big.bin")

	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/tools/dist/big.bin", nil)
	g.srv.Handler().ServeHTTP(spy, r)

	if spy.Code != http.StatusOK {
		t.Fatalf("status %d", spy.Code)
	}
	lr, ok := spy.source.(*io.LimitedReader)
	if !ok {
		t.Fatalf("the underlying writer was given a %T, want an *io.LimitedReader around the file", spy.source)
	}
	if _, ok := lr.R.(*os.File); !ok {
		t.Fatalf("the limited reader wraps a %T, want the *os.File of the store", lr.R)
	}
}

// A client that stops reading is dropped about a grace period after its last
// progress, instead of holding a goroutine for ever (ruling 3).
func TestStalledClientIsDropped(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace = 50 * time.Millisecond
		o.WriteRate = 1 << 30 // the size adds nothing worth waiting for
	})
	failed := make(chan error, 1)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		for range 1024 { // 64 MiB is far more than any socket buffer holds
			if _, err := w.Write(chunk); err != nil {
				failed <- err
				return
			}
		}
		failed <- nil
	})

	// A client that sends its request and never reads the answer.
	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /stubs/stall HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	err = <-failed
	if err == nil {
		t.Fatal("the whole body was written to a client that read nothing")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the write failed with %v, want a write deadline", err)
	}
}

// The same promise on the hit path, which is where it is hardest to keep: a
// hit is served with one ReadFrom over the whole file, so a deadline armed
// once would cover the entire transfer — with the defaults, an hour and a half
// for a 1 GiB file that the client stopped reading after a megabyte. The copy
// is made in chunks with a deadline each, so the client is dropped about one
// chunk's budget after its last progress, not one file's.
func TestStalledClientOnTheHitPathIsDroppedWithinAChunk(t *testing.T) {
	const (
		grace = 100 * time.Millisecond
		rate  = 1 << 20 // bytes per second
		chunk = 256 << 10
		// Sixty-four chunks, and more than a Linux send buffer autotunes to:
		// a 4 MiB body can be swallowed whole by the kernel, and then nothing
		// ever blocks and the coverage assertion below has nothing to see.
		// The pass-through twin above writes 64 MiB for the same reason.
		size = 16 << 20
	)
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace, o.WriteRate, o.WriteChunk = grace, rate, chunk
	})
	g.serveFile("/big.bin", strings.Repeat("0123456789abcdef", size/16))
	g.prime("/tools/big.bin", "big.bin")
	before := g.requestLines()

	// A client that asks for the file, reads a little and then stops.
	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := io.WriteString(conn, "GET /tools/big.bin HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "the stalled request to end", func() bool { return g.requestLines() > before })
	// One chunk's budget is grace + chunk/rate = 350 ms; the whole file's is
	// grace + size/rate = 16.1 s. The bound here is half of the file's, 8.1 s:
	// well above one chunk even on a loaded machine, and far below the one
	// deadline an unchunked copy would have armed.
	wantUnder := grace + size/rate*time.Second/2
	if took := time.Since(start); took > wantUnder {
		t.Fatalf("the stalled client was held for %v; one chunk's budget is %v, the whole file's %v",
			took, grace+chunk*time.Second/rate, grace+size*time.Second/rate)
	}
	// The verdict above is stable, the coverage is not: if the kernel swallows
	// the whole file into the send buffer, nothing ever blocks and the request
	// ends in milliseconds without a deadline firing. What was recorded says
	// which of the two happened, and only a transfer that was really cut short
	// exercises what this test is about.
	if out := g.lastOutcome(); !out.Aborted() && out.Bytes >= size {
		t.Fatalf("the whole file (%d bytes) reached a client that stopped reading: the chunked deadline never fired", out.Bytes)
	}
}

// Chunking must not cost the fast path: every chunk is still an
// *io.LimitedReader around the *os.File, which is what net.TCPConn.ReadFrom
// unwraps into a sendfile.
func TestChunkedReadFromStillHandsOverTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, []byte(strings.Repeat("kissmirror", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<20, 1024) // 1 KiB chunks, ten thousand bytes
	n, err := w.ReadFrom(&io.LimitedReader{R: f, N: 10000})
	if err != nil || n != 10000 || w.n != 10000 {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.body.Len() != 10000 || !strings.HasPrefix(spy.body.String(), "kissmirror") {
		t.Fatalf("the body is %d bytes: %q…", spy.body.Len(), spy.body.String()[:min(20, spy.body.Len())])
	}
	if len(spy.sources) != 10 {
		t.Fatalf("%d chunks, want ten of 1 KiB", len(spy.sources))
	}
	for i, src := range spy.sources {
		lr, ok := src.(*io.LimitedReader)
		if !ok {
			t.Fatalf("chunk %d is a %T, want an *io.LimitedReader", i, src)
		}
		if _, ok := lr.R.(*os.File); !ok {
			t.Fatalf("chunk %d wraps a %T, want the *os.File", i, lr.R)
		}
	}
}

// The pass-through path of the engine (internal/cache/passthrough.go) copies
// the upstream's body into this writer with io.Copy, which reaches ReadFrom
// with a source of unknown length. It must be chunked like a file: a single
// deadline armed on the grace alone would drop a client that is keeping up,
// a grace period into the transfer, because nothing underneath ever re-arms
// it (ruling 3: a client at the rate is never dropped).
func TestReadFromOfAnUnknownLengthIsChunkedToo(t *testing.T) {
	const chunk = 1024
	body := strings.Repeat("kissmirror", 317) // 3170 bytes: three chunks and a tail
	spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<20, chunk)

	// A plain reader, the shape of an upstream's body: not an *io.LimitedReader.
	n, err := w.ReadFrom(bytes.NewReader([]byte(body)))
	if err != nil || n != int64(len(body)) || w.n != int64(len(body)) {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.body.String() != body {
		t.Fatalf("the body is %d bytes, want %d", spy.body.Len(), len(body))
	}
	if len(spy.sources) != 4 {
		t.Fatalf("%d copies, want four: three full chunks and the tail", len(spy.sources))
	}
	// One deadline per chunk is the whole point: the client is given a chunk's
	// budget again for every chunk, not once for the entire stream.
	if len(spy.deadlines) != len(spy.sources) {
		t.Fatalf("%d deadlines for %d chunks", len(spy.deadlines), len(spy.sources))
	}
}

// A source that ends before the length it promised is a body the client will
// not get whole. Reporting it is what makes the request log say so, instead
// of recording a cut transfer as a clean 200.
func TestAShortChunkIsAnUnexpectedEOF(t *testing.T) {
	body := strings.Repeat("x", 1500)
	for _, tc := range []struct {
		name           string
		chunk, promise int64
	}{
		{"chunked", 1024, 10000}, // more than one chunk: the loop
		{"in one", 4096, 2000},   // one chunk, delegated whole
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
			w := newWriter(spy, time.Minute, 1<<20, tc.chunk)
			n, err := w.ReadFrom(&io.LimitedReader{R: strings.NewReader(body), N: tc.promise})
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("err %v, want io.ErrUnexpectedEOF", err)
			}
			if n != int64(len(body)) || w.n != int64(len(body)) {
				t.Fatalf("n %d, counted %d, want %d", n, w.n, len(body))
			}
		})
	}
}

// A stalled client on the pass-through path — the one that carries the
// objects too large to cache — is dropped within a chunk's budget, like one
// on the hit path. A Range on an object that is not cached is a pass-through
// (internal/cache/file.go, mustPassThrough).
func TestStalledClientOnAPassthroughIsDroppedWithinAChunk(t *testing.T) {
	const (
		grace = 100 * time.Millisecond
		rate  = 4 << 20 // bytes per second
		chunk = 1 << 20
		size  = 16 << 20 // far more than a socket buffer holds
	)
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace, o.WriteRate, o.WriteChunk = grace, rate, chunk
	})
	g.serveFile("/huge.bin", strings.Repeat("0123456789abcdef", size/16))
	before := g.requestLines()

	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	// The Range makes this a pass-through: nothing is cached, and the body is
	// relayed from the upstream instead of being stored.
	if _, err := io.WriteString(conn, "GET /tools/huge.bin HTTP/1.1\r\nHost: x\r\nRange: bytes=0-\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "the stalled pass-through to end", func() bool { return g.requestLines() > before })
	// A chunk's budget is grace + chunk/rate = 350 ms; the bound is a quarter
	// of the whole body's 4.1 s.
	if took, wantUnder := time.Since(start), grace+size/rate*time.Second/4; took > wantUnder {
		t.Fatalf("the stalled client was held for %v, want less than %v (one chunk's budget is %v)",
			took, wantUnder, grace+chunk*time.Second/rate)
	}
	out := g.lastOutcome()
	if out.Result != cache.Passthrough {
		t.Fatalf("result %q, want a pass-through", out.Result)
	}
	if !out.Aborted() && out.Bytes >= size {
		t.Fatalf("the whole body (%d bytes) reached a client that stopped reading", out.Bytes)
	}
}

// sourceRecorder records every source its ReadFrom was handed, and every
// deadline the writer armed: SetWriteDeadline is what http.ResponseController
// finds on it, where a bare recorder supports none.
type sourceRecorder struct {
	*httptest.ResponseRecorder
	sources   []io.Reader
	deadlines []time.Time
	body      strings.Builder
}

func (s *sourceRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.sources = append(s.sources, src)
	return io.Copy(&s.body, src)
}

func (s *sourceRecorder) SetWriteDeadline(t time.Time) error {
	s.deadlines = append(s.deadlines, t)
	return nil
}
```

Create `internal/server/middleware_test.go`:

```go
package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A handler that panics must not take the process with it, and must not tell
// the client what broke.
func TestPanicBecomesA500(t *testing.T) {
	g := newRig(t)
	g.setStub(func(http.ResponseWriter, *http.Request) { panic("the secret is 42") })
	resp, body := g.get("/stubs/boom")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if strings.Contains(body, "42") {
		t.Errorf("the panic reached the client: %q", body)
	}
	if attrs, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	} else if attrs["stack"] == nil || attrs["path"] != "/stubs/boom" {
		t.Errorf("attrs %v", attrs)
	}
	// The server is still there.
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// A panic after the header was sent cannot be turned into a 500: the client
// must see a broken transfer, never a short body that looks complete.
func TestPanicAfterTheHeaderBreaksTheTransfer(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "half")
		panic("too late")
	})
	if _, _, err := g.try(http.MethodGet, "/stubs/boom"); err == nil {
		t.Error("the client was given a body that looks complete")
	}
	if _, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// A flush commits the header even when no byte of the body was written: a
// panic after one is as late as a panic after a Write, and must break the
// transfer rather than write a 500 the client reads as the body of the 200 it
// already has.
func TestPanicAfterAFlushBreaksTheTransfer(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		panic("too late")
	})
	resp, body, err := g.try(http.MethodGet, "/stubs/boom")
	if err == nil {
		t.Errorf("status %d, body %q: the client was given an answer that looks complete", resp.StatusCode, body)
	}
	if strings.Contains(body, "internal error") {
		t.Errorf("a 500 was written after the header: %q", body)
	}
	if _, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// http.ErrAbortHandler is how the engine drops a connection on purpose, when
// a body could not be delivered whole: it must reach net/http untouched, and
// leave no panic in the log.
func TestAbortHandlerIsRePanicked(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "short")
		panic(http.ErrAbortHandler)
	})
	_, _, err := g.try(http.MethodGet, "/stubs/abort")
	if err == nil {
		t.Fatal("an aborted body must break the transfer")
	}
	if _, ok := g.logs.find("panic while answering a request"); ok {
		t.Error("a deliberate abort must not be logged as a panic")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after an abort: /_health is %d", resp.StatusCode)
	}
}

func TestAllowGetHead(t *testing.T) {
	g := newRig(t)
	// HEAD reaches the fixed endpoints and carries no body.
	for _, path := range []string{"/", "/_health", "/_metrics"} {
		resp, body, err := g.try(http.MethodHead, path)
		if err != nil {
			t.Fatalf("HEAD %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK || body != "" {
			t.Errorf("HEAD %s: status %d, body %q", path, resp.StatusCode, body)
		}
	}
}
```

Create `internal/server/log_test.go`:

```go
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

// One line per client request, with no query string and the client the
// reverse proxy named (spec §11.5).
func TestRequestLogLine(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/tool.tar.gz", "the bytes")
	g.get("/tools/dist/tool.tar.gz?token=secret&v=2", "X-Forwarded-For", "203.0.113.7, 10.0.0.1")

	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["repo"] != "tools" {
		t.Errorf("repo %v", attrs["repo"])
	}
	if attrs["path"] != "/tools/dist/tool.tar.gz" {
		t.Errorf("path %v: the query string must never be logged", attrs["path"])
	}
	if attrs["status"] != int64(200) || attrs["result"] != "miss" || attrs["bytes"] != int64(9) {
		t.Errorf("status %v, result %v, bytes %v", attrs["status"], attrs["result"], attrs["bytes"])
	}
	if attrs["upstream"] != "up" || attrs["method"] != http.MethodGet {
		t.Errorf("upstream %v, method %v", attrs["upstream"], attrs["method"])
	}
	if attrs["client"] != "203.0.113.7" {
		t.Errorf("client %v, want the first X-Forwarded-For value", attrs["client"])
	}
	// The header is trusted from anyone, so the line must still say who
	// really connected: a spoofed X-Forwarded-For cannot erase that.
	if remote, ok := attrs["remote"].(string); !ok || remote == "" || remote == "203.0.113.7" {
		t.Errorf("remote %v, want the connection's own address beside the header's", attrs["remote"])
	}
	if _, ok := attrs["duration_ms"]; !ok {
		t.Error("no duration")
	}
	// Nothing that could hold a credential is in the line.
	for k, v := range attrs {
		if s, ok := v.(string); ok && strings.Contains(s, "secret") {
			t.Errorf("%s = %q leaks the query string", k, s)
		}
	}
}

// Without a forwarding header there is nothing to compare the client against,
// and the line carries no "remote": it would only repeat "client".
func TestRequestLogOmitsRemoteWithoutAForwardedHeader(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if _, ok := attrs["remote"]; ok {
		t.Errorf("remote %v: it repeats client %v", attrs["remote"], attrs["client"])
	}
}

// A request with no result (a refused method, a client that left) is logged
// as such, never as an empty string.
func TestRequestLogOfARefusedMethod(t *testing.T) {
	g := newRig(t)
	if _, _, err := g.try(http.MethodPut, "/tools/a.txt"); err != nil {
		t.Fatal(err)
	}
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["result"] != "none" || attrs["status"] != int64(405) {
		t.Errorf("result %v, status %v", attrs["result"], attrs["status"])
	}
}

func TestClientAddr(t *testing.T) {
	for _, tc := range []struct{ remote, xff, want string }{
		{"10.1.2.3:4567", "", "10.1.2.3"},
		{"10.1.2.3:4567", "203.0.113.7", "203.0.113.7"},
		{"10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "203.0.113.7"},
		{"10.1.2.3:4567", ",10.0.0.1", "10.1.2.3"},
		{"a-unix-socket", "", "a-unix-socket"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientAddr(r); got != tc.want {
			t.Errorf("remote %q xff %q: %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}

// A client decides how long its own request line is — net/http accepts one up
// to MaxHeaderBytes — so the path a log line carries is bounded.
func TestRequestLogBoundsThePath(t *testing.T) {
	g := newRig(t)
	g.get("/tools/" + strings.Repeat("a", 3000))
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	path, _ := attrs["path"].(string)
	if len(path) > maxLoggedPath+8 {
		t.Errorf("the log line carries %d bytes of path", len(path))
	}
	if !strings.HasPrefix(path, "/tools/aaa") || !strings.HasSuffix(path, "…") {
		t.Errorf("path %q, want the head of the request's path and a cut marker", path)
	}
}

func TestBoundPath(t *testing.T) {
	if got := boundPath("/short"); got != "/short" {
		t.Errorf("a short path was changed: %q", got)
	}
	exact := "/" + strings.Repeat("a", maxLoggedPath-1)
	if got := boundPath(exact); got != exact {
		t.Errorf("a path of exactly the bound was cut to %d bytes", len(got))
	}
	// The cut falls inside a two-byte rune here, and must not leave half of
	// one in the log.
	got := boundPath("/" + strings.Repeat("é", 2000))
	if !strings.HasSuffix(got, "…") || len(got) > maxLoggedPath+len("…") {
		t.Errorf("%q (%d bytes)", got[max(0, len(got)-16):], len(got))
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut left an invalid rune: %q", got[max(0, len(got)-16):])
	}
}
```

Create `internal/server/server_test.go`:

```go
package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

func TestRootIsOneLine(t *testing.T) {
	g := newRig(t)
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	if !strings.HasPrefix(body, "KissMirror ") || !strings.Contains(body, guides.Path) || strings.Count(body, "\n") != 1 {
		t.Errorf("body %q", body)
	}
}

// An unknown or disabled repo answers 404 (spec §8.1), and it never reaches
// a format.
func TestUnknownRepoIsNotFound(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/nope", "/nope/", "/nope/a/b", "/toolsx/a"} {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, resp.StatusCode)
		}
	}
}

// A repo without its trailing slash is the repo's root, not a missing page:
// the format answers it.
func TestRepoWithoutTrailingSlash(t *testing.T) {
	g := newRig(t)
	g.serveFile("/", "the listing")
	resp, body := g.get("/tools")
	if resp.StatusCode != http.StatusOK || body != "the listing" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// The reserved paths of §8.1: /_status and the dashboard are a later step.
func TestReservedPaths(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/_health", http.StatusOK},
		{"/_metrics", http.StatusOK},
		{guides.Path, http.StatusOK},
		{"/_status", http.StatusNotFound},
		{"/_", http.StatusNotFound},
		{"/_anything/else", http.StatusNotFound},
	} {
		if resp, _ := g.get(tc.path); resp.StatusCode != tc.want {
			t.Errorf("GET %s: status %d, want %d", tc.path, resp.StatusCode, tc.want)
		}
	}
}

func TestFixedEndpointsRefuseOtherMethods(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/", "/_health", "/_metrics", guides.Path} {
		resp, _, err := g.try(http.MethodPost, path)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("POST %s: status %d, allow %q", path, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestHealth(t *testing.T) {
	writable := true
	g := newRig(t, func(o *rigOptions) { o.Health = func() bool { return writable } })
	resp, body := g.get("/_health")
	if resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("a health answer must never be cached: %q", cc)
	}
	writable = false
	if resp, body := g.get("/_health"); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "not writable") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestMetricsAreTheTextFormat(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	resp, body := g.get("/_metrics")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	for _, want := range []string{
		"# TYPE kissmirror_client_requests_total counter",
		`kissmirror_client_requests_total{repo="tools",format="raw",result="miss"}`,
		"# TYPE kissmirror_client_request_duration_seconds histogram",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics do not contain %q:\n%s", want, body)
		}
	}
}

// The guides are served from the front door, rendered for the host the
// client used.
func TestGuidesAreServed(t *testing.T) {
	g := newRig(t)
	if resp, body := g.get(guides.Path); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/tools/curl") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	resp, body := g.get(guides.Path + "tools/curl")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, g.srv.URL()+"/tools/") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	// A repo whose format ships no guide has none.
	if resp, _ := g.get(guides.Path + "stubs/curl"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
}

// A repo whose format this build does not serve is a wiring mistake: it must
// be seen at start.
func TestMissingFormatIsAStartupError(t *testing.T) {
	_, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", Repos: []*config.Repo{{Name: "pypi", Format: "pypi"}}},
		Registry: metrics.NewRegistry(),
		Formats:  map[string]format.Format{},
	})
	if err == nil || !strings.Contains(err.Error(), `format "pypi"`) {
		t.Fatalf("err %v", err)
	}
}

func TestNewRequiresConfigAndRegistry(t *testing.T) {
	if _, err := New(Options{Registry: metrics.NewRegistry()}); err == nil {
		t.Error("a server without a configuration must be refused")
	}
	if _, err := New(Options{Config: &config.Config{}}); err == nil {
		t.Error("a server without a registry must be refused")
	}
}

// The engine and the formats answer through the same front door: what a repo
// serves carries the cache header and is counted once.
func TestRepoIsServedThroughTheFrontDoor(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/tool.tar.gz", "the bytes")
	resp, body := g.get("/tools/dist/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("%s: %q", cache.CacheHeader, got)
	}
}

// The metric families /_metrics exposes are those of spec §11.4 and no
// others: a label or a name invented here would be a contract change nobody
// asked for, and a duplicate registration would be a panic at start.
// kissmirror_build_info and kissmirror_index_rebuilds_total are registered by
// the command and by the index, not by this rig.
func TestMetricsExposesTheFamiliesOfTheSpec(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.prime("/tools/a.txt", "a.txt")
	g.get("/tools/a.txt")
	g.get("/tools/missing.txt")

	_, body := g.get("/_metrics")
	var got []string
	for _, line := range strings.Split(body, "\n") {
		if name, ok := strings.CutPrefix(line, "# TYPE "); ok {
			got = append(got, strings.Fields(name)[0])
		}
	}
	want := []string{
		"kissmirror_client_request_duration_seconds",
		"kissmirror_client_requests_total",
		"kissmirror_client_response_bytes_total",
		"kissmirror_download_readers_coalesced_total",
		"kissmirror_downloads_in_flight",
		"kissmirror_hash_mismatch_total",
		"kissmirror_index_write_errors_total",
		"kissmirror_negative_cache_entries",
		"kissmirror_negative_cache_hits_total",
		"kissmirror_upstream_breaker_open",
		"kissmirror_upstream_bytes_total",
		"kissmirror_upstream_request_duration_seconds",
		"kissmirror_upstream_requests_total",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("families:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A repo's requests are labelled by repo, format and result, and nothing
	// carries a package name or a path (spec §11.4).
	if !strings.Contains(body, `kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 1`) {
		t.Errorf("the hit was not counted for the repo:\n%s", body)
	}
}
```

Create `internal/server/shutdown_test.go`:

```go
package server

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// Shutdown of spec §11.1: /_health answers 503 for the drain while requests
// are still served, so that a load balancer takes this node out; then the
// listener closes and the requests in flight finish. A second signal — here a
// cancelled context — skips the drain.
func TestShutdownDrainsThenStops(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "still served")

	// One request that is in flight when the shutdown begins.
	release := make(chan struct{})
	inFlight := make(chan struct{})
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		io.WriteString(w, "finished\n")
	})
	slow := make(chan string, 1)
	go func() {
		_, body := g.get("/stubs/slow")
		slow <- body
	}()
	<-inFlight

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	// A drain long enough that nothing below can race it; the cancel below is
	// what ends it.
	go func() { done <- g.srv.Shutdown(ctx, time.Minute, 5*time.Second) }()

	eventually(t, "the drain to begin", g.srv.Draining)
	if resp, body := g.get("/_health"); resp.StatusCode != http.StatusServiceUnavailable || body != "draining\n" {
		t.Fatalf("during the drain: status %d, body %q", resp.StatusCode, body)
	}
	// Requests are still served during the drain: that is the whole point.
	if resp, body := g.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "still served" {
		t.Fatalf("during the drain: status %d, body %q", resp.StatusCode, body)
	}

	cancel() // the second signal
	// A negative assertion: the shutdown must NOT return while a request is in
	// flight. There is nothing to wait for — the property is that nothing
	// happens — so this is the one place a duration stands in for a condition.
	// 50 ms is far longer than the shutdown would take if it were wrong, and
	// the test fails on the fast side, not the slow one: a loaded machine
	// makes it more patient, never flaky.
	select {
	case err := <-done:
		t.Fatalf("the shutdown ended before the request in flight did: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if body := <-slow; body != "finished\n" {
		t.Errorf("the request in flight did not finish: %q", body)
	}
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	// Nothing is accepted any more.
	if _, _, err := g.try(http.MethodGet, "/_health"); err == nil {
		t.Error("the listener is still accepting after the shutdown")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil // the rig's cleanup waits on it too
}

// A drain that is not interrupted simply elapses.
func TestShutdownWithoutASecondSignal(t *testing.T) {
	g := newRig(t)
	if err := g.srv.Shutdown(context.Background(), time.Millisecond, 5*time.Second); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if !g.srv.Draining() {
		t.Error("the server must stay marked as draining")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil
}

// A request that outlasts the grace period is dropped, so that the process
// can exit and give the data directory's lock back.
func TestShutdownGraceIsBounded(t *testing.T) {
	g := newRig(t)
	release := make(chan struct{})
	defer close(release)
	inFlight := make(chan struct{})
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
	})
	go g.try(http.MethodGet, "/stubs/forever")
	<-inFlight

	err := g.srv.Shutdown(context.Background(), 0, 20*time.Millisecond)
	if err == nil {
		t.Fatal("a request that outlasts the grace period must be reported")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil
}
```

Create `internal/server/tls_test.go`:

```go
package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// selfSignedCert writes a certificate and its key for the loopback address
// and returns the two paths and the certificate in PEM, which the test's
// client trusts. Nothing outside the test ever sees it.
func selfSignedCert(t *testing.T) (certFile, keyFile string, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kissmirror-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, certPEM
}

// newClient trusts the test's own certificate and nothing else; a nil
// certificate means plain HTTP.
func newClient(t *testing.T, certPEM []byte) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	if certPEM != nil {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(certPEM) {
			t.Fatal("the test certificate is not a certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// The public listener is HTTP, or HTTPS when tls is set (spec §11.1).
func TestHTTPListener(t *testing.T) {
	g := newRig(t)
	if !strings.HasPrefix(g.srv.URL(), "http://") {
		t.Fatalf("URL %q", g.srv.URL())
	}
	if resp, body := g.get("/"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestHTTPSListener(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.TLS = true })
	if !strings.HasPrefix(g.srv.URL(), "https://") {
		t.Fatalf("URL %q", g.srv.URL())
	}
	g.serveFile("/a.txt", "over tls")
	resp, body := g.get("/tools/a.txt")
	if resp.StatusCode != http.StatusOK || body != "over tls" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.TLS == nil {
		t.Error("the answer did not come over TLS")
	}
	// A client that does not trust the certificate is refused, which is the
	// only evidence that the listener really negotiates TLS.
	plain := newClient(t, nil)
	if _, err := plain.Get(g.srv.URL() + "/"); err == nil {
		t.Error("an untrusted client must not be served")
	}
}

// A certificate that cannot be read must stop the process at start, not at
// the first request.
func TestBadCertificateFailsAtStart(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "nope.pem")
	_, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", TLS: config.TLS{Cert: bad, Key: bad}},
		Registry: metrics.NewRegistry(),
	})
	if err == nil || !strings.Contains(err.Error(), "server: tls") {
		t.Fatalf("err %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/server/`
Expected: FAIL to build with `undefined: New`, `undefined: Options` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/server/writer.go`:

```go
package server

import (
	"io"
	"net/http"
	"time"
)

// The rolling write deadline of Plan C ruling 3. Before every write the
// connection is given `grace` plus the time the bytes need at `rate`: a
// client that keeps up is never dropped, and one that stopped reading is
// dropped about a minute after its last progress, instead of holding a
// goroutine, a file descriptor and a download slot for ever.
const (
	defaultWriteGrace = 60 * time.Second
	defaultWriteRate  = 64 << 10 // bytes per second
	maxWriteDeadline  = 24 * time.Hour

	// defaultWriteChunk is how much of a file is covered by one deadline. A hit is
	// served with a single ReadFrom over the whole file, so a deadline armed
	// once would be grace + size/rate for the entire transfer: 4.6 hours for a
	// 1 GiB file, during which a client that stopped reading after the first
	// megabyte still holds a goroutine, a descriptor and the connection. The
	// copy is therefore made in chunks, each with its own deadline, which
	// brings the promise of ruling 3 — "dropped about a minute after its last
	// progress" — back to the hit path: a chunk is 8 MiB, so the budget is a
	// minute plus about two more, and a client keeping up at the rate never
	// sees it. net.TCPConn.ReadFrom unwraps an *io.LimitedReader around an
	// *os.File, so each chunk is still one sendfile.
	defaultWriteChunk = 8 << 20
)

// writer is the front door's ResponseWriter: it records the status and the
// body bytes that the request log and the tallies report, and it moves the
// connection's write deadline forward before every write.
//
// It hands every byte to the underlying writer as it was given: ReadFrom
// passes the source through, so a cached file still goes out through
// sendfile (spec §6.7, HA design §8). Bytes are counted from what the writer
// reports, never by wrapping the file in a counting reader.
type writer struct {
	http.ResponseWriter
	rc     *http.ResponseController
	grace  time.Duration
	rate   int64
	chunk  int64
	status int
	n      int64
}

func newWriter(w http.ResponseWriter, grace time.Duration, rate, chunk int64) *writer {
	if chunk <= 0 {
		// A chunk of zero would make the copy loop below spin without ever
		// moving a byte. New resolves it too; the clamp belongs here as well,
		// so that no caller of this constructor can build that writer.
		chunk = defaultWriteChunk
	}
	return &writer{ResponseWriter: w, rc: http.NewResponseController(w), grace: grace, rate: rate, chunk: chunk}
}

// deadline gives the connection enough time to send size bytes at rate. A
// size that is not known yet (a header, a chunk of an unknown body) gets the
// grace alone, which is renewed by the next write.
func (w *writer) deadline(size int64) {
	d := w.grace
	if size > 0 && w.rate > 0 {
		d += time.Duration(float64(size) / float64(w.rate) * float64(time.Second))
	}
	if d <= 0 || d > maxWriteDeadline {
		d = maxWriteDeadline // an overflow must never shorten a deadline
	}
	// A ResponseWriter that has no deadline to set says so; nothing here
	// depends on it, and a test recorder is one of them.
	_ = w.rc.SetWriteDeadline(time.Now().Add(d))
}

func (w *writer) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.deadline(0)
	w.ResponseWriter.WriteHeader(status)
}

func (w *writer) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.deadline(int64(len(p)))
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

// ReadFrom keeps the fast path. net/http serves a file with io.CopyN, which
// hands this an *io.LimitedReader around the *os.File: its N is what is about
// to be written, and the reader itself is passed on untouched.
//
// A file larger than writeChunk is copied in chunks, each wrapped in a
// LimitedReader of its own so that the deadline is armed again before every
// one of them; the source is the same reader throughout, so the copy is
// continuous and no byte is read twice. A source whose length is not known
// is chunked the same way, for the same reason: see readFromUnknown.
func (w *writer) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	lr, ok := src.(*io.LimitedReader)
	if !ok {
		return w.readFromUnknown(src)
	}
	if lr.N <= w.chunk {
		want := lr.N
		w.deadline(want)
		n, err := w.readFrom(src)
		w.n += n
		if err == nil && n < want {
			return n, io.ErrUnexpectedEOF
		}
		return n, err
	}
	var total int64
	for lr.N > 0 {
		part := &io.LimitedReader{R: lr.R, N: min(lr.N, w.chunk)}
		want := part.N
		w.deadline(want)
		n, err := w.readFrom(part)
		total += n
		w.n += n
		lr.N -= n
		if err != nil {
			return total, err
		}
		if n < want {
			// The source ended before the length it promised: the client is
			// getting a cut body. io.CopyN, which net/http serves a file with,
			// turns this into io.EOF and http.ServeContent then discards it,
			// so a silent (total, nil) is recorded as a clean 200 for a
			// transfer that was cut. Naming it is what makes the request log
			// say what the client actually got; net/http's own Content-Length
			// accounting drops the connection either way.
			return total, io.ErrUnexpectedEOF
		}
	}
	return total, nil
}

// readFromUnknown copies a source whose length is not known — the pass-through
// path, where cache.countingWriter hands this the upstream's body — one chunk
// at a time.
//
// Arming the grace once and handing the whole stream to the writer underneath
// would drop a client that is keeping up perfectly, a grace period into any
// transfer longer than that: nothing below re-arms the deadline, because
// net/http's own ReadFrom copies straight to the connection and never comes
// back through Write. Chunking costs nothing here — sendfile applies to a
// file, not to an upstream's body — and it brings this path back to the
// promise of ruling 3: dropped about a chunk's budget after the last
// progress, never while making any.
func (w *writer) readFromUnknown(src io.Reader) (int64, error) {
	var total int64
	for {
		w.deadline(w.chunk)
		n, err := w.readFrom(&io.LimitedReader{R: src, N: w.chunk})
		total += n
		w.n += n
		if err != nil {
			return total, err
		}
		if n < w.chunk {
			// The source is exhausted: an unknown length promised nothing, so
			// this is the end of the body and not a short one.
			return total, nil
		}
	}
}

// readFrom hands the source to the writer underneath, unchanged.
func (w *writer) readFrom(src io.Reader) (int64, error) {
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	// struct{io.Writer} hides this ReadFrom from io.Copy, which would
	// otherwise call it back.
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
}

func (w *writer) Flush() {
	if w.status == 0 {
		// A flush commits the header, body or no body: from here on the
		// answer is on its way, and a panic after it must break the transfer
		// rather than write a 500 behind a header the client already has
		// (middleware.go, recoverer).
		w.status = http.StatusOK
	}
	_ = w.rc.Flush()
}

// Unwrap lets http.ResponseController, in this package and in the engine,
// reach the connection underneath.
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
```

Create `internal/server/middleware.go`:

```go
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
)

// origPathKey carries the path the client asked for past the strip of the
// repo prefix. A format sees the path from its own root, which is what it
// needs; the request log must name the URL the client used.
type origPathKey struct{}

// RequestPath is the path the client asked for, without its query string. It
// is what the request log and the panic log name, bounded by boundedPath.
func RequestPath(r *http.Request) string {
	if p, ok := r.Context().Value(origPathKey{}).(string); ok {
		return p
	}
	return r.URL.Path
}

// instrument wraps every request in the front door's ResponseWriter, so that
// the status, the bytes and the write deadline are the same for every
// endpoint, formats included, and remembers the path the client asked for.
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), origPathKey{}, r.URL.Path))
		cw := newWriter(w, s.grace, s.rate, s.chunk)
		// net/http does not clear a write deadline between two requests of
		// the same connection, and it flushes the end of the response after
		// the handler returns: the deadline is set once more here, so that
		// neither that flush nor the next request inherits a deadline this
		// one set for a large write long ago.
		defer cw.deadline(0)
		next.ServeHTTP(cw, r)
	})
}

// recoverer keeps one broken request from taking the process with it.
//
// http.ErrAbortHandler is re-panicked untouched: the engine drops a
// connection that way on purpose, when a body could not be delivered whole
// and the client must see a broken transfer rather than a short file
// (spec §6.6). net/http understands that panic and says nothing about it.
func recoverer(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				log.Error("panic while answering a request",
					"method", r.Method, "path", boundedPath(r), "client", ClientAddr(r),
					"panic", v, "stack", string(debug.Stack()))
				if cw, ok := w.(*writer); ok && cw.status != 0 {
					// The header is already gone. Finishing the response
					// would hand the client a truncated body that looks
					// complete, which is exactly what §6.7 refuses; the
					// connection is dropped instead, the way the engine
					// drops a transfer it could not finish.
					panic(http.ErrAbortHandler)
				}
				http.Error(w, "internal error", http.StatusInternalServerError)
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// allowGetHead answers 405 to anything but a GET or a HEAD on the fixed
// endpoints. The repos answer it themselves, through the engine, because
// only they can count it against their repo.
func allowGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}
```

Create `internal/server/log.go`:

```go
package server

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// RequestLog returns the hook the engine calls once per answered request
// (cache.Options.OnRequest): one line per client request, with the repo, the
// path, the status, the result, the bytes, the duration, the upstream that
// answered and the client's address (spec §11.5).
//
// The path is logged without its query string: a client's query is not part
// of what KissMirror serves, and an upstream's can carry the signature of a
// pre-signed URL (spec §11.5). Nothing here reads a header that could hold a
// credential.
func RequestLog(log *slog.Logger) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		result := string(o.Result)
		if result == "" {
			// A refused method or a client that left has no result; the
			// histogram labels it the same way (spec §6.8).
			result = "none"
		}
		client := ClientAddr(r)
		attrs := []any{
			"repo", repo,
			"method", r.Method,
			"path", boundedPath(r),
			"status", o.Status,
			"result", result,
			"bytes", o.Bytes,
			"duration_ms", float64(took.Microseconds()) / 1000,
			"client", client,
		}
		// X-Forwarded-For is trusted from anyone, which is right for a log
		// behind a reverse proxy and wrong for anyone who reaches the listener
		// directly. So whenever a header replaced the client address, the
		// connection's own address is logged beside it: a spoofed header adds
		// a line to the log, it never erases who really connected. (A
		// trusted_proxies setting is a later step.)
		if remote := RemoteAddr(r); remote != client {
			attrs = append(attrs, "remote", remote)
		}
		if o.Upstream != "" {
			attrs = append(attrs, "upstream", o.Upstream)
		}
		if o.Aborted() {
			// The body could not be delivered whole and the connection was
			// dropped: the status alone would say 200.
			attrs = append(attrs, "aborted", true)
		}
		log.Info("request", attrs...)
	}
}

// maxLoggedPath bounds what one log line spends on a path. net/http accepts
// a request line up to MaxHeaderBytes (1 MiB by default), so without a bound
// an anonymous client decides how large every line of the log is.
const maxLoggedPath = 1024

// boundedPath is RequestPath truncated to maxLoggedPath bytes, with a marker
// where it was cut. The cut is made on a rune boundary, so that the line
// stays valid UTF-8 whatever the client sent.
func boundedPath(r *http.Request) string {
	return boundPath(RequestPath(r))
}

func boundPath(p string) string {
	if len(p) <= maxLoggedPath {
		return p
	}
	cut := p[:maxLoggedPath]
	// A truncated or invalid rune at the end is dropped rather than logged as
	// a replacement character.
	for len(cut) > 0 {
		if c, size := utf8.DecodeLastRuneInString(cut); c == utf8.RuneError && size <= 1 {
			cut = cut[:len(cut)-1]
			continue
		}
		break
	}
	return cut + "…"
}

// ClientAddr is the client as the logs name it: the first value of
// X-Forwarded-For when a reverse proxy set one, the connection's address
// otherwise. The port is dropped; it says nothing and changes every request.
func ClientAddr(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	return RemoteAddr(r)
}

// RemoteAddr is the address the connection really came from, without its
// port. Nothing a client sends can change it.
func RemoteAddr(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
```

Create `internal/server/health.go`:

```go
package server

import (
	"io"
	"net/http"
)

// serveHealth answers /_health: 200 once the listener is up and the store is
// writable, 503 otherwise and during the shutdown drain, so that a load
// balancer takes this node out before it stops accepting (spec §11.1, §11.5).
//
// It is never cached: a cached health check is a lie by one polling interval.
func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	status, body := http.StatusOK, "ok\n"
	switch {
	case s.draining.Load():
		status, body = http.StatusServiceUnavailable, "draining\n"
	case s.health != nil && !s.health():
		status, body = http.StatusServiceUnavailable, "the store is not writable\n"
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		io.WriteString(w, body)
	}
}

// Draining reports whether the shutdown drain has begun.
func (s *Server) Draining() bool { return s.draining.Load() }
```

Create `internal/server/server.go`:

```go
// Package server is the public listener of spec §11.1: the routing of
// /<repo>/… to the repo's format, the fixed endpoints (/, /_health,
// /_metrics, /_guides/), the request log, and the shutdown with a drain.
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

	// engine and now are not read by any endpoint of this step. /_status and
	// the dashboard of §11.3 read them, and the Options they arrive in are
	// fixed, so they are kept here rather than dropped and added back.
	engine *cache.Engine
	now    func() time.Time

	mu sync.Mutex
	ln net.Listener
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
	}

	repos := map[string]http.Handler{}
	for _, repo := range o.Config.Repos {
		f := o.Formats[repo.Format]
		if f == nil {
			return nil, fmt.Errorf("server: repo %q has format %q, which this build does not serve", repo.Name, repo.Format)
		}
		repos[repo.Name] = repoHandler(repo.Name, f.Handler(repo))
	}
	var guideHandler http.Handler
	if o.Guides != nil {
		guideHandler = guides.Handler(o.Guides, o.Config)
	}
	s.handler = s.instrument(recoverer(o.Logger)(s.router(repos, guideHandler, o.Registry)))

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
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// router dispatches a request to a repo or to a fixed endpoint. Repo names
// cannot begin with '_' (store.ValidateRepo), so the reserved paths of spec
// §8.1 collide with nothing.
func (s *Server) router(repos map[string]http.Handler, guideHandler http.Handler, reg *metrics.Registry) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			s.serveRoot(w, r)
		case strings.HasPrefix(p, "/_"):
			switch {
			case p == "/_health":
				s.serveHealth(w, r)
			case p == "/_metrics":
				serveMetrics(w, r, reg)
			case guideHandler != nil && (p == strings.TrimSuffix(guides.Path, "/") || strings.HasPrefix(p, guides.Path)):
				guideHandler.ServeHTTP(w, r)
			default:
				// /_status and the dashboard belong to a later step.
				http.NotFound(w, r)
			}
		default:
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if h := repos[name]; h != nil {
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

// Listen binds the public listener. It is separate from Serve so that the
// bound address is known before the first request: `listen` may name port 0,
// and the operator — or a test — reads the port that was chosen.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("server: listen on %q: %w", s.cfg.Listen, err)
	}
	if s.tlsCfg != nil {
		// HTTP/1.1 only, on purpose: see the package comment. srv.Serve on a
		// TLS listener negotiates nothing else, where srv.ServeTLS would add
		// h2 and with it a second deadline model.
		ln = tls.NewListener(ln, s.tlsCfg)
	}
	s.ln = ln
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

// Serve accepts until Shutdown is called. A cancelled ctx is not an orderly
// stop: it closes the listener and drops what is in flight, which is what a
// caller that has given up wants.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			s.srv.Close()
		case <-done:
		}
	}()
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
	if err := s.srv.Shutdown(stop); err != nil {
		// The grace period ran out: what is left is dropped, so that the
		// process can exit and the data directory's lock is released.
		s.srv.Close()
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/server/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/server
git commit -m "feat(server): routing, the sendfile-keeping writer with a rolling deadline, request log, health, TLS, shutdown drain"
```

---

### Task 10: Commands: serve and client-config

`kissmirror serve [--config file] [--data dir] [--allow-case-insensitive-fs]` (spec §11.2): the configuration, the logger (`log.level`, `log.format`), the store, `index.Late` (started, never awaited), the registry, tallies and events, the engine with the request log as its hook, the formats (`newFormats`: pypi and raw — the one place a format is added to the binary), the guides registry, the server; the bound address is logged first; `SIGTERM`/`SIGINT` drain for `shutdown_drain` then give requests 30 s; a second signal skips the drain; `kissmirror_build_info`. `kissmirror client-config <repo> [--env name] [--config file] [--host URL]` lists the environments of a repo or prints one guide as text, with `--host` defaulting from `listen` (`0.0.0.0`, `::` and an empty host become `localhost`). Tests run `serve` in-process with hooks for the signals and the ready address.

**Files:**
- Create: `cmd/kissmirror/formats.go`
- Create: `cmd/kissmirror/serve_cmd.go`
- Create: `cmd/kissmirror/client_config_cmd.go`
- Test: `cmd/kissmirror/serve_cmd_test.go`
- Test: `cmd/kissmirror/client_config_cmd_test.go`

**Interfaces:**
- Consumes: Tasks 2, 3, 7, 8, 9; `config.Load`, `store.OpenFS`, `cache.New`, `metrics` (Plans A and B); `register` (`main.go`).
- Produces: the `serve` and `client-config` commands. Package-private: `newFormats(deps) map[string]format.Format`, `newGuides(formats) *guides.Registry`, `registerBuildInfo(reg)`, `serveWith(args, stdout, stderr, serveHooks) int`, `serveHooks{signals <-chan os.Signal; ready func(addr string)}`, `newLogger`, `writable`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/kissmirror/serve_cmd_test.go`:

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
	t      *testing.T
	addr   string
	data   string
	signal chan os.Signal
	code   chan int
	out    *syncBuffer
	log    *syncBuffer

	stopped bool
	exit    int
}

// startServe writes a configuration with a raw repo pointing at up, and runs
// `serve` until the test signals it.
func startServe(t *testing.T, data, upURL string, extra ...string) *instance {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  tools:
    format: raw
    upstreams:
      - name: up
        url: %q
`, data, upURL+"/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	in := &instance{
		t: t, data: data, signal: make(chan os.Signal, 2), code: make(chan int, 1),
		out: &syncBuffer{}, log: &syncBuffer{},
	}
	args := append([]string{"--config", cfg, "--allow-case-insensitive-fs"}, extra...)
	ready := make(chan string, 1)
	go func() {
		in.code <- serveWith(args, in.out, in.log, serveHooks{
			signals: in.signal,
			ready:   func(addr string) { ready <- addr },
		})
	}()
	select {
	case in.addr = <-ready:
	case code := <-in.code:
		t.Fatalf("serve exited with %d before listening: %s", code, in.log.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })
	return in
}

func (in *instance) get(path string) (*http.Response, string) {
	in.t.Helper()
	resp, err := http.Get("http://" + in.addr + path)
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
	if resp, body := in.get("/"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") {
		t.Fatalf("root: status %d, body %q", resp.StatusCode, body)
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
			serveHooks{signals: signals, ready: func(a string) { ready <- a }})
	}()
	addr := <-ready

	signals <- syscall.SIGTERM
	// The drain is ten minutes: the server answers 503 and keeps serving.
	eventually(t, "the drain to begin", func() bool {
		resp, err := http.Get("http://" + addr + "/_health")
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
		resp, err := http.Get("http://" + in.addr + "/tools/slow.bin")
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
```

Create `cmd/kissmirror/client_config_cmd_test.go`:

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
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: FAIL to build with `undefined: serveWith`, `undefined: serveHooks` and others.

- [ ] **Step 3: Write the implementation**

Create `cmd/kissmirror/formats.go`:

```go
package main

import (
	"runtime"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/format"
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

Create `cmd/kissmirror/serve_cmd.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/server"
	"github.com/jonhicks/kissmirror/internal/store"
)

// shutdownGrace is what requests in flight are given once the listener has
// closed (spec §11.1). The drain before it comes from the configuration. It
// is a variable so that a test can shorten it; nothing else writes it.
var shutdownGrace = 30 * time.Second

func init() {
	register("serve", "serve the configured repositories", runServe)
}

// serveHooks are what a test replaces: the signals that stop the server, and
// a callback once it is listening, which is how a test finds the port when
// `listen` names port 0. A real run leaves both nil.
type serveHooks struct {
	signals <-chan os.Signal
	ready   func(addr string)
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
// thing to go.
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
		Logger: log, OnRequest: server.RequestLog(log),
	})
	if err != nil {
		return err
	}
	defer eng.Close()

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now})
	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: newGuides(formats),
		Registry: reg, Logger: log,
		Health: func() bool { return writable(st) },
		Now:    time.Now,
	})
	if err != nil {
		return err
	}
	// The listener is bound before anything is served, so that the address it
	// really took — `listen` may name port 0 — is in the first log line.
	if err := srv.Listen(); err != nil {
		return err
	}
	log.Info("listening", "addr", srv.Addr(), "url", srv.URL(), "version", buildinfo.Version,
		"repos", len(cfg.Repos), "data", st.Root(), "tls", cfg.TLS.Enabled())
	if hooks.ready != nil {
		hooks.ready(srv.Addr())
	}

	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	ix.Start(background)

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
	log.Info("stopped")
	return err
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

Create `cmd/kissmirror/client_config_cmd.go`:

```go
package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

func init() {
	register("client-config", "print how to point a tool at a repository", runClientConfig)
}

// runClientConfig prints the guide of §11.7 for one environment as text, with
// the same content the instance serves at /_guides/ (spec §11.2). It reads
// the configuration and nothing else: it works before the server is started,
// and on a machine that is not the server.
func runClientConfig(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror client-config <repo> [--env name] [--config file] [--host URL]"
	// The repo comes first, as the spec spells the command; the flag package
	// stops at the first argument that is not a flag, so it is taken here.
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	name := args[0]
	fs := flag.NewFlagSet("client-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "the environment to print; without it, the environments are listed")
	path := fs.String("config", "", "configuration file")
	host := fs.String("host", "", "the URL clients use to reach this instance; defaults to `listen`")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	// The guides are templates over the configuration; nothing here opens the
	// store, so a missing `data` must not stop the command — this is the one
	// deployment the spec promises works with no configuration file at all.
	cfg, err := config.Load(config.Options{Path: *path, DataOptional: true})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	repo := cfg.Repo(name)
	if repo == nil {
		fmt.Fprintf(stderr, "kissmirror: no repo %q is enabled; enabled repos: %s\n", name, repoNames(cfg))
		return 1
	}
	// The guides need no engine and no store: they are templates over the
	// configuration.
	formats := newFormats(format.Deps{})
	if formats[repo.Format] == nil {
		fmt.Fprintf(stderr, "kissmirror: this build does not serve the %q format\n", repo.Format)
		return 1
	}
	reg := newGuides(formats)
	entries := entriesOf(reg, cfg, repo.Name)
	if *env == "" {
		listEnvironments(stdout, repo, entries)
		return 0
	}
	g, err := reg.Render(repo.Format, *env, guides.DataForHost(hostURL(*host, cfg), repo))
	if err != nil {
		fmt.Fprintf(stderr, "kissmirror: %s has no guide for %q; it has: %s\n", repo.Name, *env, envNames(entries))
		return 1
	}
	io.WriteString(stdout, guides.Text(g))
	return 0
}

// entriesOf is the guides of one repo, in the order the registry lists them.
func entriesOf(reg *guides.Registry, cfg *config.Config, repo string) []guides.Entry {
	var out []guides.Entry
	for _, e := range reg.List(cfg) {
		if e.Repo == repo {
			out = append(out, e)
		}
	}
	return out
}

func listEnvironments(w io.Writer, repo *config.Repo, entries []guides.Entry) {
	if len(entries) == 0 {
		fmt.Fprintf(w, "%s (%s) has no guide.\n", repo.Name, repo.Format)
		return
	}
	fmt.Fprintf(w, "Guides for %s (%s):\n\n", repo.Name, repo.Format)
	width := 0
	for _, e := range entries {
		width = max(width, len(e.Env))
	}
	for _, e := range entries {
		fmt.Fprintf(w, "  %-*s  %s\n", width, e.Env, e.Title)
	}
	fmt.Fprintf(w, "\nPrint one with: kissmirror client-config %s --env %s\n", repo.Name, entries[0].Env)
}

func envNames(entries []guides.Entry) string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Env)
	}
	return strings.Join(names, ", ")
}

func repoNames(cfg *config.Config) string {
	if len(cfg.Repos) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	return strings.Join(names, ", ")
}

// hostURL is the instance as its clients see it: --host when it is given,
// otherwise `listen` turned into a URL that works from this host. A listen
// address with no host, or one that binds everything, becomes localhost:
// "http://:8080" is not a URL a user can paste.
func hostURL(flagHost string, cfg *config.Config) string {
	scheme := "http"
	if cfg.TLS.Enabled() {
		scheme = "https"
	}
	if flagHost != "" {
		h := strings.TrimSuffix(flagHost, "/")
		if !strings.Contains(h, "://") {
			h = scheme + "://" + h
		}
		return h
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return scheme + "://" + cfg.Listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=3 ./cmd/kissmirror/ && CGO_ENABLED=0 go build ./...`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror
git commit -m "feat(cmd): serve and client-config"
```

---

### Task 11: The offline client matrix

Spec §13.1. The fixture upstream generates small pure-Python wheels at start (a dependency graph, two versions of one project, PEP 658 metadata advertised for one, `requires-python` for one) and serves `/simple/` in JSON mode and in HTML-only basic-auth relative-link "Nexus-like" mode, plus a raw tree with `raw.ExamplePath` and a few-MiB blob; it counts requests per path. `matrix.yaml` is the data: 20 rows, each an image pinned by digest (the tag and date in a comment), the guide environment and the snippet identifiers it runs, the shell, the assertions, and a `tier` (`quick`: the oldest network-free pip, the latest pip, one raw row; `full`: the rest, including rows that install a distribution package at run time). The harness (build tag `e2e`) starts the fixtures and the real `bin/kissmirror serve` with a generated configuration (a pypi repo with the Nexus-like fixture pinned to `internal-*` first, then the public fixture; a raw repo), renders each row's snippets through the guides registry for the host as the container sees it (Linux `--network host`; macOS `host.docker.internal`), runs one `docker run --rm` per row in parallel, checks that the build arguments a row passes are the ones the snippet publishes, asserts, and fails when a snippet of any guide is run by no row. Covered: cold and warm installs for pip, uv and poetry; `--require-hashes`; PEP 658; the pinning test with the internal fixture stopped; curl with Range and HEAD; wget; both Dockerfile snippets through `docker build`; the three CI snippets parsed then executed. The Makefile gains `e2e`, `e2e-quick`, `vet` with `-tags e2e`, and the four new fuzz targets.

**Files:**
- Create: `test/e2e/fixture/fixture.go`
- Create: `test/e2e/fixture/pages.go`
- Create: `test/e2e/fixture/raw.go`
- Create: `test/e2e/fixture/wheels.go`
- Create: `test/e2e/matrix.yaml`
- Create: `test/e2e/e2e_test.go`
- Create: `test/e2e/instance_test.go`
- Create: `test/e2e/rows_test.go`
- Create: `test/e2e/docker_test.go`
- Create: `test/e2e/ci_test.go`
- Create: `test/e2e/matrix_test.go`
- Replace: `Makefile`
- Test: `test/e2e/fixture/fixture_test.go`

**Interfaces:**
- Consumes: `guides.Registry` (Task 3), the guides of Tasks 7 and 8, `raw.ExamplePath`, the `serve` command (Task 10), `bin/kissmirror` from `make build`.
- Produces: `test/e2e/fixture`: `ModeJSON`, `ModeNexus`, `Options`, `Upstream` (`New`, `Start(t, o)`, `URL`, `SimpleURL`, `RawURL`, `Stop`, `Project`, `Dist`, `Snapshot`, `Handler`), `Counts` (`Since`, `Matching`, `WithPrefix`, `Containing`, `Paths`), `PackagePrefix`, `PagePath`; the harness's `TestE2E` (rows as sub-tests) and `TestMatrixRunsEverySnippet`; `KISSMIRROR_E2E_TIER=quick`, `KISSMIRROR_E2E_REQUIRE=1`, `KISSMIRROR_BIN`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/fixture_test.go`:

```go
package fixture_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The fixture is what every row of the client matrix believes; a broken
// wheel or an unparsable page would read as a client failure, so the fixture
// is tested with KissMirror's own parsers.

func TestWheelIsAValidArchive(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	d := u.Project("demo-lib").Dists[0]
	zr, err := zip.NewReader(bytes.NewReader(d.Bytes), int64(len(d.Bytes)))
	if err != nil {
		t.Fatalf("the wheel is not a zip: %v", err)
	}
	want := map[string]bool{
		"demo_lib/__init__.py":              false,
		"demo_lib-1.0.0.dist-info/METADATA": false,
		"demo_lib-1.0.0.dist-info/WHEEL":    false,
		"demo_lib-1.0.0.dist-info/RECORD":   false,
	}
	for _, f := range zr.File {
		if _, ok := want[f.Name]; !ok {
			t.Errorf("unexpected member %q", f.Name)
			continue
		}
		want[f.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("%s is missing from the wheel", name)
		}
	}
	if d.Filename != "demo_lib-1.0.0-py3-none-any.whl" {
		t.Errorf("filename = %q", d.Filename)
	}
	if !strings.Contains(string(d.Metadata), "Requires-Dist: demo-core") {
		t.Errorf("the dependency is missing from METADATA:\n%s", d.Metadata)
	}
}

func TestRecordCoversEveryMember(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	d := u.Project("demo-core").Dists[0]
	zr, err := zip.NewReader(bytes.NewReader(d.Bytes), int64(len(d.Bytes)))
	if err != nil {
		t.Fatal(err)
	}
	var record string
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/RECORD") {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			record = string(b)
		}
	}
	for _, f := range zr.File {
		if !strings.Contains(record, f.Name+",") {
			t.Errorf("RECORD does not name %q:\n%s", f.Name, record)
		}
	}
}

func TestJSONPageIsPEP691(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: []string{"demo"}})
	body, ctype := get(t, u.SimpleURL()+"demo-lib/", "")
	if ctype != "application/vnd.pypi.simple.v1+json" {
		t.Fatalf("content type = %q", ctype)
	}
	base, _ := url.Parse(u.SimpleURL() + "demo-lib/")
	page, err := pypi.ParseJSON(body, base)
	if err != nil {
		t.Fatalf("KissMirror cannot parse the page: %v", err)
	}
	if len(page.Files) != 1 {
		t.Fatalf("files = %d", len(page.Files))
	}
	f := page.Files[0]
	if f.CoreMetadata == nil || f.CoreMetadata.Hashes["sha256"] == "" {
		t.Errorf("demo-lib must advertise core metadata: %+v", f.CoreMetadata)
	}
	if f.Size == 0 || f.UploadTime == "" {
		t.Errorf("size and upload time must be there: %d %q", f.Size, f.UploadTime)
	}
	if !strings.HasPrefix(f.URL, u.URL()+"/packages/") {
		t.Errorf("url = %q", f.URL)
	}
}

func TestNexusPageIsHTMLWithRelativeLinksBehindAuth(t *testing.T) {
	u := fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: []string{"demo"},
		Username: "kiss", Password: "s3cret",
	})
	resp, err := http.Get(u.SimpleURL() + "demo-core/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without credentials: status = %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, u.SimpleURL()+"demo-core/", nil)
	req.SetBasicAuth("kiss", "s3cret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type = %q", ct)
	}
	if !bytes.Contains(body, []byte(`href="../../packages/`)) {
		t.Fatalf("the links must be relative:\n%s", body)
	}
	base, _ := url.Parse(u.SimpleURL() + "demo-core/")
	page, err := pypi.ParseHTML(body, base)
	if err != nil {
		t.Fatalf("KissMirror cannot parse the page: %v", err)
	}
	if len(page.Files) != 1 {
		t.Fatalf("files = %d", len(page.Files))
	}
	if want := u.URL() + "/packages/demo-core/" + page.Files[0].Filename; page.Files[0].URL != want {
		t.Errorf("url = %q, want %q", page.Files[0].URL, want)
	}
	if page.Files[0].RequiresPython != ">=3.6" {
		t.Errorf("requires-python = %q", page.Files[0].RequiresPython)
	}
}

func TestTwoVersionsAndAGraph(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	if got := u.Project("demo-app").Versions(); len(got) != 2 {
		t.Fatalf("versions = %v", got)
	}
	if !strings.Contains(string(u.Project("demo-app").Dists[0].Metadata), "Requires-Dist: demo-lib>=1.0") {
		t.Errorf("demo-app must depend on demo-lib")
	}
}

func TestMetadataIsServedOnlyWhereAdvertised(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Families: []string{"demo"}})
	lib := u.Project("demo-lib").Dists[0]
	body, _ := get(t, u.URL()+fixture.PackagePrefix("demo-lib")+lib.Filename+".metadata", "")
	if !bytes.Equal(body, lib.Metadata) {
		t.Errorf("the .metadata document must be the METADATA document")
	}
	core := u.Project("demo-core").Dists[0]
	resp, err := http.Get(u.URL() + fixture.PackagePrefix("demo-core") + core.Filename + ".metadata")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unadvertised .metadata must be 404, got %d", resp.StatusCode)
	}
}

func TestRawTreeRangeAndCounts(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Families: []string{"demo"}, Raw: true, LargeMiB: 1})
	before := u.Snapshot()

	body, _ := get(t, u.RawURL()+fixture.RawExamplePath, "")
	if len(body) == 0 || body[0] != 0x1f {
		t.Errorf("the example must be a gzip stream")
	}

	req, _ := http.NewRequest(http.MethodGet, u.RawURL()+fixture.RawLargePath, nil)
	req.Header.Set("Range", "bytes=0-1023")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(part) != 1024 {
		t.Fatalf("range: status %d, %d bytes", resp.StatusCode, len(part))
	}
	if !bytes.Equal(part, u.Blob(fixture.RawLargePath)[:1024]) {
		t.Errorf("the range does not match the file")
	}

	delta := u.Snapshot().Since(before)
	if n := delta["/raw/"+fixture.RawExamplePath]; n != 1 {
		t.Errorf("example requests = %d, want 1 (%v)", n, delta.Paths())
	}
	if n := delta["/raw/"+fixture.RawLargePath]; n != 1 {
		t.Errorf("large requests = %d, want 1", n)
	}
}

func TestDirectoryListing(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Raw: true, LargeMiB: 1})
	body, ctype := get(t, u.RawURL()+"example/1.0/", "")
	if !strings.HasPrefix(ctype, "text/html") {
		t.Fatalf("content type = %q", ctype)
	}
	if !bytes.Contains(body, []byte("example-1.0.tar.gz")) {
		t.Errorf("listing:\n%s", body)
	}
}

func get(t *testing.T, u, accept string) ([]byte, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", u, resp.StatusCode)
	}
	return body, resp.Header.Get("Content-Type")
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: FAIL to build with `undefined: Start` and others in `./test/e2e/fixture/`.

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/fixture.go`:

```go
// Package fixture is the upstream the offline client matrix runs against
// (spec §13.1): a Go server that generates small pure-Python wheels with
// dependencies between them, serves them as a PEP 503/691 Simple index in one
// of two shapes, and serves a small raw tree. It never reaches the network,
// and it counts every request so that a test can assert what a client made
// KissMirror ask for.
package fixture

import (
	"crypto/subtle"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Mode is the shape of the Simple index.
const (
	// ModeJSON is a modern index: PEP 691 JSON with core-metadata hashes,
	// sizes and upload times, and absolute file URLs. It is what pypi.org
	// looks like.
	ModeJSON = "json"
	// ModeNexus is what a great many private mirrors look like: PEP 503 HTML
	// only, behind basic auth, with relative links. Every one of those three
	// has broken a mirror at some point, so the pinned upstream of the matrix
	// is this one.
	ModeNexus = "nexus"
)

// Options configures an upstream.
type Options struct {
	Mode     string   // ModeJSON (the default) or ModeNexus
	Families []string // each one becomes three projects: -app (two versions), -lib, -core
	Username string   // when set, every request needs basic auth
	Password string
	Raw      bool  // serve the raw tree under /raw/
	LargeMiB int64 // size of the raw tree's large file; 0 means 4
}

// Upstream is a running fixture.
type Upstream struct {
	opts     Options
	projects map[string]*Project
	names    []string // normalised project names, sorted
	dists    map[string]*Dist
	raw      *tree

	mu     sync.Mutex
	counts map[string]int

	srv *httptest.Server
}

// Counts is a snapshot of the request counter, keyed by request path.
type Counts map[string]int

// Since is what happened between an earlier snapshot and this one.
func (c Counts) Since(prev Counts) Counts {
	out := Counts{}
	for k, v := range c {
		if d := v - prev[k]; d != 0 {
			out[k] = d
		}
	}
	return out
}

// Matching totals the paths for which keep returns true.
func (c Counts) Matching(keep func(path string) bool) int {
	n := 0
	for k, v := range c {
		if keep(k) {
			n += v
		}
	}
	return n
}

// WithPrefix totals the paths under a prefix.
func (c Counts) WithPrefix(p string) int {
	return c.Matching(func(path string) bool { return strings.HasPrefix(path, p) })
}

// Containing totals the paths that contain a substring.
func (c Counts) Containing(s string) int {
	return c.Matching(func(path string) bool { return strings.Contains(path, s) })
}

// Paths lists the paths the snapshot holds, sorted, which is what an error
// message needs.
func (c Counts) Paths() []string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// New builds an upstream and its content without starting a listener.
func New(o Options) *Upstream {
	if o.Mode == "" {
		o.Mode = ModeJSON
	}
	if o.LargeMiB == 0 {
		o.LargeMiB = 4
	}
	u := &Upstream{
		opts:     o,
		projects: map[string]*Project{},
		dists:    map[string]*Dist{},
		counts:   map[string]int{},
	}
	for _, f := range o.Families {
		for _, p := range family(f) {
			u.projects[p.Name] = p
			u.names = append(u.names, p.Name)
			for _, d := range p.Dists {
				u.dists[d.Project+"/"+d.Filename] = d
			}
		}
	}
	sort.Strings(u.names)
	if o.Raw {
		u.raw = newTree(o.LargeMiB)
	}
	return u
}

// Start runs the upstream on a loopback listener for the duration of the
// test. Only KissMirror talks to it — clients reach the mirror — so loopback
// is enough even when the containers are on another network.
func Start(t testing.TB, o Options) *Upstream {
	t.Helper()
	u := New(o)
	u.srv = httptest.NewServer(u.Handler())
	t.Cleanup(u.Stop)
	return u
}

// URL is the base URL of a started upstream.
func (u *Upstream) URL() string {
	if u.srv == nil {
		return ""
	}
	return u.srv.URL
}

// SimpleURL is what an upstream entry of the configuration points at.
func (u *Upstream) SimpleURL() string { return u.URL() + "/simple/" }

// RawURL is what a raw upstream entry points at.
func (u *Upstream) RawURL() string { return u.URL() + "/raw/" }

// Stop closes the listener. The counters stay readable afterwards, which is
// what the outage test asserts against.
func (u *Upstream) Stop() {
	if u.srv != nil {
		u.srv.Close()
		u.srv = nil
	}
}

// Project returns one project by its normalised name.
func (u *Upstream) Project(name string) *Project { return u.projects[name] }

// Dist returns one distribution file.
func (u *Upstream) Dist(project, filename string) *Dist { return u.dists[project+"/"+filename] }

// Snapshot is the request counter as it stands.
func (u *Upstream) Snapshot() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.counts))
}

// PackagePrefix is where the files of a project live, which is the prefix a
// test counts downloads under.
func PackagePrefix(project string) string { return "/packages/" + project + "/" }

// PagePath is the Simple page of a project.
func PagePath(project string) string { return "/simple/" + project + "/" }

func (u *Upstream) count(path string) {
	u.mu.Lock()
	u.counts[path]++
	u.mu.Unlock()
}

// Handler is the upstream as an http.Handler, so that a unit test can drive
// it without a listener.
func (u *Upstream) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/simple/", u.serveSimple)
	mux.HandleFunc("/packages/", u.servePackage)
	if u.raw != nil {
		mux.HandleFunc("/raw/", u.serveRaw)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.count(r.URL.Path)
		if !u.authorised(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// authorised is the basic auth of the Nexus-like mode. A mirror that only
// fails at the first download, and not at the index, is a mirror whose
// credentials were never really tested, so every path is behind it.
func (u *Upstream) authorised(w http.ResponseWriter, r *http.Request) bool {
	if u.opts.Username == "" {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if ok && subtle.ConstantTimeCompare([]byte(user), []byte(u.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(u.opts.Password)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

func (u *Upstream) serveSimple(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/simple/")
	switch {
	case rest == "":
		u.serveRoot(w, r)
	case !strings.HasSuffix(rest, "/"):
		http.Redirect(w, r, "/simple/"+rest+"/", http.StatusMovedPermanently)
	default:
		name := strings.TrimSuffix(rest, "/")
		p := u.projects[name]
		if p == nil {
			http.NotFound(w, r)
			return
		}
		u.servePage(w, r, p)
	}
}

func (u *Upstream) servePage(w http.ResponseWriter, r *http.Request, p *Project) {
	var body []byte
	var ctype string
	if u.opts.Mode == ModeNexus {
		body, ctype = u.pageHTML(p), "text/html; charset=utf-8"
	} else {
		body, ctype = u.pageJSON(r, p), "application/vnd.pypi.simple.v1+json"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	if match := r.Header.Get("If-None-Match"); match != "" && match == w.Header().Get("ETag") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

func (u *Upstream) serveRoot(w http.ResponseWriter, r *http.Request) {
	if u.opts.Mode == ModeNexus {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>\n<html><head><title>Simple index</title></head><body>\n")
		for _, n := range u.names {
			fmt.Fprintf(&b, "<a href=\"%s/\">%s</a><br/>\n", n, n)
		}
		b.WriteString("</body></html>\n")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(b.String()))
		return
	}
	var b strings.Builder
	b.WriteString(`{"meta":{"api-version":"1.1"},"projects":[`)
	for i, n := range u.names {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"name":%q}`, n)
	}
	b.WriteString("]}")
	w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
	w.Write([]byte(b.String()))
}

// servePackage answers a distribution file and its PEP 658 companion.
// ServeContent is what answers, so that Range and HEAD behave as they do on a
// real file host.
func (u *Upstream) servePackage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/packages/")
	project, filename, ok := strings.Cut(rest, "/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if name, isMeta := strings.CutSuffix(filename, ".metadata"); isMeta {
		d := u.dists[project+"/"+name]
		// Only what the page advertises exists: a mirror that invents a
		// .metadata document would hide the case where a client asks for one
		// that is not there.
		if d == nil || !d.CoreMetadata {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", d.UploadTime, strings.NewReader(string(d.Metadata)))
		return
	}
	d := u.dists[project+"/"+filename]
	if d == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", d.UploadTime, strings.NewReader(string(d.Bytes)))
}
```

Create `test/e2e/fixture/pages.go`:

```go
package fixture

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
)

// pageJSON is a PEP 691 page: absolute file URLs on the fixture's own host
// (which is what the file-host filter of §8.3 accepts), core-metadata hashes,
// sizes, upload times and the PEP 700 version list.
func (u *Upstream) pageJSON(r *http.Request, p *Project) []byte {
	base := "http://" + r.Host
	type meta struct {
		APIVersion string `json:"api-version"`
	}
	type file struct {
		Filename       string            `json:"filename"`
		URL            string            `json:"url"`
		Hashes         map[string]string `json:"hashes"`
		RequiresPython string            `json:"requires-python,omitempty"`
		CoreMetadata   map[string]string `json:"core-metadata,omitempty"`
		Size           int64             `json:"size"`
		UploadTime     string            `json:"upload-time"`
		Yanked         bool              `json:"yanked"`
	}
	doc := struct {
		Meta     meta     `json:"meta"`
		Name     string   `json:"name"`
		Versions []string `json:"versions"`
		Files    []file   `json:"files"`
	}{Meta: meta{APIVersion: "1.1"}, Name: p.Name, Versions: p.Versions()}
	for _, d := range p.Dists {
		f := file{
			Filename:       d.Filename,
			URL:            base + PackagePrefix(d.Project) + d.Filename,
			Hashes:         map[string]string{"sha256": d.SHA256},
			RequiresPython: d.RequiresPython,
			Size:           int64(len(d.Bytes)),
			UploadTime:     d.UploadTime.UTC().Format("2006-01-02T15:04:05.000000Z"),
		}
		if d.CoreMetadata {
			f.CoreMetadata = map[string]string{"sha256": d.MetadataSHA256}
		}
		doc.Files = append(doc.Files, f)
	}
	body, err := json.Marshal(doc)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return body
}

// pageHTML is a PEP 503 page as a Nexus-like mirror writes it: no JSON, and
// links relative to the page, which is the case that breaks a mirror that
// resolves them against the wrong base.
func (u *Upstream) pageHTML(p *Project) []byte {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n<head>\n")
	fmt.Fprintf(&b, "  <meta name=\"pypi:repository-version\" content=\"1.0\">\n  <title>Links for %s</title>\n", html.EscapeString(p.Name))
	b.WriteString("</head>\n<body>\n")
	fmt.Fprintf(&b, "<h1>Links for %s</h1>\n", html.EscapeString(p.Name))
	for _, d := range p.Dists {
		// "../../packages/…" resolves against /simple/<project>/, which is
		// what a client — and KissMirror's parser — must do with it.
		link := "../../packages/" + d.Project + "/" + d.Filename + "#sha256=" + d.SHA256
		b.WriteString("<a href=\"" + html.EscapeString(link) + "\"")
		if d.RequiresPython != "" {
			fmt.Fprintf(&b, " data-requires-python=\"%s\"", html.EscapeString(d.RequiresPython))
		}
		if d.CoreMetadata {
			fmt.Fprintf(&b, " data-core-metadata=\"sha256=%s\" data-dist-info-metadata=\"sha256=%s\"",
				d.MetadataSHA256, d.MetadataSHA256)
		}
		fmt.Fprintf(&b, ">%s</a><br/>\n", html.EscapeString(d.Filename))
	}
	b.WriteString("</body>\n</html>\n")
	return []byte(b.String())
}
```

Create `test/e2e/fixture/raw.go`:

```go
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strings"

	rawfmt "github.com/jonhicks/kissmirror/internal/format/raw"
)

// RawExamplePath is the path every raw guide downloads. It is the format
// package's own constant, so that a guide and this fixture cannot drift
// apart: spec §2 wants the published snippet run as published.
const RawExamplePath = rawfmt.ExamplePath

// RawLargePath is a few megabytes of deterministic bytes: what a Range
// request and a HEAD are asked about, and what makes "downloaded once" worth
// asserting.
const RawLargePath = "large/blob.bin"

// tree is the raw repository the fixture serves under /raw/.
type tree struct {
	files map[string][]byte
	dirs  map[string][]string
}

func newTree(largeMiB int64) *tree {
	t := &tree{files: map[string][]byte{}, dirs: map[string][]string{}}
	t.add(RawExamplePath, exampleTarball())
	t.add(RawLargePath, blob(largeMiB<<20))
	t.add("notes/README.txt", []byte("The KissMirror offline client matrix serves this tree.\n"))
	return t
}

func (t *tree) add(path string, body []byte) {
	t.files[path] = body
	// Every ancestor becomes a listing, so that the pass-through case of
	// §8.5 (a path that ends in "/") has something to relay.
	for {
		dir, base, ok := cut(path)
		if !ok {
			t.dirs[""] = append(t.dirs[""], base)
			return
		}
		t.dirs[dir] = append(t.dirs[dir], base)
		path = strings.TrimSuffix(dir, "/")
	}
}

// cut splits "a/b/c" into "a/b/" and "c".
func cut(path string) (dir, base string, ok bool) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", path, false
	}
	return path[:i+1], path[i+1:], true
}

// Blob returns the bytes of a raw file, so that a test can assert what a
// client downloaded without reading the fixture's fields.
func (u *Upstream) Blob(path string) []byte {
	if u.raw == nil {
		return nil
	}
	return u.raw.files[path]
}

func (u *Upstream) serveRaw(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/raw/")
	if body, ok := u.raw.files[rest]; ok {
		w.Header().Set("Content-Type", contentType(rest))
		http.ServeContent(w, r, "", wheelEpoch, bytes.NewReader(body))
		return
	}
	if !strings.HasSuffix(rest, "/") && rest != "" {
		http.NotFound(w, r)
		return
	}
	entries, ok := u.raw.dirs[rest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	names := append([]string(nil), entries...)
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html><body>\n")
	for _, n := range names {
		suffix := ""
		if _, isFile := u.raw.files[rest+n]; !isFile {
			suffix = "/"
		}
		fmt.Fprintf(&b, "<a href=\"%s%s\">%s%s</a><br/>\n", html.EscapeString(n), suffix, html.EscapeString(n), suffix)
	}
	b.WriteString("</body></html>\n")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(b.String()))
}

func contentType(path string) string {
	switch {
	case strings.HasSuffix(path, ".tar.gz"):
		return "application/gzip"
	case strings.HasSuffix(path, ".txt"):
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// exampleTarball is a real gzipped tar, so that a row can unpack what it
// downloaded and prove the bytes survived the mirror.
func exampleTarball() []byte {
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	body := "KissMirror raw fixture, example 1.0\n"
	hdr := &tar.Header{Name: "example-1.0/VERSION", Mode: 0o644, Size: int64(len(body)), ModTime: wheelEpoch}
	if err := tw.WriteHeader(hdr); err != nil {
		panic("fixture: " + err.Error())
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := tw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := gz.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	return raw.Bytes()
}

// blob is n deterministic bytes: a counter, so that a Range request can be
// checked against what the offset should hold.
func blob(n int64) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte('a' + i%26)
	}
	return out
}
```

Create `test/e2e/fixture/wheels.go`:

```go
package fixture

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// wheelEpoch is the modification time every generated file carries, so that
// two runs of the suite produce byte-identical wheels and therefore identical
// hashes: a --require-hashes row can then be written from what the fixture
// reports without the hashes moving under it.
var wheelEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Dist is one distribution file the fixture serves: the wheel itself, the
// core metadata document of PEP 658, and everything a Simple page says about
// them.
type Dist struct {
	Project        string // normalised project name, as PEP 503 spells it
	Version        string
	Filename       string // <escaped name>-<version>-py3-none-any.whl
	Module         string // the Python module the wheel installs
	Bytes          []byte
	SHA256         string
	Metadata       []byte // the METADATA document, served as <file>.metadata
	MetadataSHA256 string
	// CoreMetadata says whether the Simple page advertises the .metadata
	// document (PEP 658). One project per family advertises it, so that a row
	// can assert that a client used it and another that a client managed
	// without.
	CoreMetadata   bool
	RequiresPython string
	UploadTime     time.Time
}

// Project is one project of the fixture, newest version last.
type Project struct {
	Name  string
	Dists []*Dist
}

// Versions lists the project's versions in page order.
func (p *Project) Versions() []string {
	out := make([]string, 0, len(p.Dists))
	for _, d := range p.Dists {
		out = append(out, d.Version)
	}
	return out
}

// distSpec is what buildDist needs to make one wheel.
type distSpec struct {
	project, version string
	requires         []string // Requires-Dist lines
	requiresPython   string
	coreMetadata     bool
	upload           time.Time
}

// family builds the three projects of one family: an application with two
// versions that depends on a library, the library, which depends on a core
// package and is the one that advertises PEP 658 metadata, and the core
// package, which is the one that declares Requires-Python. A resolver
// therefore has a graph to walk and a version to choose (spec §13.1).
func family(name string) []*Project {
	app, lib, core := name+"-app", name+"-lib", name+"-core"
	return []*Project{
		{Name: app, Dists: []*Dist{
			buildDist(distSpec{project: app, version: "1.0.0", requires: []string{lib + ">=1.0"}, upload: wheelEpoch}),
			buildDist(distSpec{project: app, version: "1.1.0", requires: []string{lib + ">=1.0"}, upload: wheelEpoch.Add(24 * time.Hour)}),
		}},
		{Name: lib, Dists: []*Dist{
			buildDist(distSpec{project: lib, version: "1.0.0", requires: []string{core}, coreMetadata: true, upload: wheelEpoch}),
		}},
		{Name: core, Dists: []*Dist{
			buildDist(distSpec{project: core, version: "1.0.0", requiresPython: ">=3.6", upload: wheelEpoch}),
		}},
	}
}

// escape is the wheel filename form of a project name (PEP 427): every run of
// "-", "_" and "." becomes one "_".
func escape(name string) string {
	var b strings.Builder
	prev := false
	for _, r := range name {
		if r == '-' || r == '_' || r == '.' {
			if !prev {
				b.WriteByte('_')
			}
			prev = true
			continue
		}
		prev = false
		b.WriteRune(r)
	}
	return b.String()
}

// buildDist generates one pure-Python wheel. It is a real zip with a correct
// METADATA, WHEEL and RECORD, because pip — from 9.0.3 to the current one —
// verifies all three; a hand-waved archive would fail in the oldest row only,
// and long after the install looked fine.
func buildDist(s distSpec) *Dist {
	module := strings.ReplaceAll(escape(s.project), "-", "_")
	dist := escape(s.project)
	info := fmt.Sprintf("%s-%s.dist-info", dist, s.version)

	files := []struct{ name, body string }{
		{module + "/__init__.py", pyInit(s.project, s.version)},
		{info + "/METADATA", metadataDoc(s)},
		{info + "/WHEEL", wheelDoc()},
	}
	var record strings.Builder
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		write(zw, f.name, f.body)
		sum := sha256.Sum256([]byte(f.body))
		fmt.Fprintf(&record, "%s,sha256=%s,%d\n", f.name,
			base64.RawURLEncoding.EncodeToString(sum[:]), len(f.body))
	}
	// RECORD names itself with neither a hash nor a size: it cannot hash its
	// own contents (PEP 376).
	fmt.Fprintf(&record, "%s/RECORD,,\n", info)
	write(zw, info+"/RECORD", record.String())
	if err := zw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}

	meta := []byte(metadataDoc(s))
	body := buf.Bytes()
	return &Dist{
		Project: s.project, Version: s.version, Module: module,
		Filename:       fmt.Sprintf("%s-%s-py3-none-any.whl", dist, s.version),
		Bytes:          body,
		SHA256:         hexSum(body),
		Metadata:       meta,
		MetadataSHA256: hexSum(meta),
		CoreMetadata:   s.coreMetadata,
		RequiresPython: s.requiresPython,
		UploadTime:     s.upload,
	}
}

func write(zw *zip.Writer, name, body string) {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: wheelEpoch}
	w, err := zw.CreateHeader(h)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	if _, err := w.Write([]byte(body)); err != nil {
		panic("fixture: " + err.Error())
	}
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func pyInit(project, version string) string {
	return fmt.Sprintf("# KissMirror end-to-end fixture package.\n__version__ = %q\nPROJECT = %q\n", version, project)
}

// metadataDoc is the METADATA of the wheel and, byte for byte, the document
// served as <file>.metadata: PEP 658 says they are the same document.
func metadataDoc(s distSpec) string {
	var b strings.Builder
	b.WriteString("Metadata-Version: 2.1\n")
	fmt.Fprintf(&b, "Name: %s\n", s.project)
	fmt.Fprintf(&b, "Version: %s\n", s.version)
	b.WriteString("Summary: A KissMirror end-to-end fixture package.\n")
	b.WriteString("Author: KissMirror\n")
	b.WriteString("License: MIT\n")
	if s.requiresPython != "" {
		fmt.Fprintf(&b, "Requires-Python: %s\n", s.requiresPython)
	}
	for _, r := range s.requires {
		fmt.Fprintf(&b, "Requires-Dist: %s\n", r)
	}
	b.WriteString("\nGenerated by the KissMirror offline client matrix.\n")
	return b.String()
}

func wheelDoc() string {
	return "Wheel-Version: 1.0\nGenerator: kissmirror-fixture 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n"
}
```

Create `test/e2e/matrix.yaml`:

```yaml
# KissMirror offline client matrix (spec §13.1).
#
# A row is a container image pinned by digest, the guide snippets it runs —
# rendered for the test instance exactly as users read them (§2, §11.7) — the
# shell that runs them, and what must be true afterwards. The harness
# (e2e_test.go) starts the real binary and two fixture upstreams, then runs one
# `docker run` (or `docker build`) per row, in parallel.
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
```

Create `test/e2e/e2e_test.go`:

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
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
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
		for _, id := range r.Snippets {
			run[r.Format+"/"+r.GuideEnv+"/"+id] = true
		}
	}
	reg, repos := referenceRegistry()
	for format, repo := range repos {
		for _, env := range reg.Envs(format) {
			g, err := reg.Render(format, env, guides.DataForHost("http://mirror.example:8080", repo))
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
		for _, id := range r.Snippets {
			if _, err := reg.Snippet(r.GuideEnv, id, guides.DataForHost("http://mirror.example:8080", repo)); err != nil {
				t.Errorf("row %s: %v", r.ID, err)
			}
		}
	}
}

// referenceRegistry is the guides of this build, with a repo shaped like the
// test instance's: plain HTTP and a pinned upstream, so that the variants of
// §11.7 are the ones the matrix runs.
func referenceRegistry() (*guides.Registry, map[string]*config.Repo) {
	reg := guides.New()
	for _, tpl := range pypi.Guides() {
		reg.Add("pypi", tpl)
	}
	for _, tpl := range raw.Templates() {
		reg.Add("raw", tpl)
	}
	pinned := []*config.Upstream{{Name: "internal", Names: []string{"internal-*"}}, {Name: "public"}}
	return reg, map[string]*config.Repo{
		"pypi": {Name: "pypi", Format: "pypi", Upstreams: pinned},
		"raw":  {Name: "raw", Format: "raw", Upstreams: []*config.Upstream{{Name: "files"}}},
	}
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
	in := start(t, m)

	// Rows that take a fixture down run last and on their own; everything
	// else runs at the same time, which is what makes the matrix bearable.
	var last []*Row
	t.Run("rows", func(t *testing.T) {
		for _, r := range m.Rows {
			if quick && r.Tier != "quick" {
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
	u := in.fixtureFor(r)
	start := u.Snapshot()
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		if i > 0 && r.StopInternal {
			in.stopInternalUpstream(t)
		}
		before := u.Snapshot()
		out, code := docker(t, fmt.Sprintf("%s#%d", r.ID, i+1), script, in.runArgs(r)...)
		assertOutput(t, r, out, code, i+1)
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	assertFixture(t, r, v, first, last, u.Snapshot().Since(start))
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

	u := in.fixtureFor(r)
	before := u.Snapshot()
	out, code := docker(t, r.ID, "", buildCommand(r, args, dir, image)...)
	if r.Build.RunAfter != "" && code == 0 {
		after, rc := docker(t, r.ID+"#run", "",
			"run", "--rm", "--entrypoint", "/bin/sh", image, "-c", render(t, r.ID+".run_after", r.Build.RunAfter, v))
		out += after
		if rc != 0 {
			code = rc
		}
	}
	assertOutput(t, r, out, code, 1)
	delta := u.Snapshot().Since(before)
	assertFixture(t, r, v, delta, delta, delta)
}
```

Create `test/e2e/instance_test.go`:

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
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// internalPassword is the credential of the Nexus-like fixture. It reaches
// the binary through the environment, the way §5.3 says a secret does, so
// that the configuration file the suite writes holds no secret either.
const (
	internalUser     = "kissmirror"
	internalPassword = "e2e-not-a-real-secret"
	passwordEnv      = "KM_E2E_INTERNAL_PASSWORD"
)

// instance is one running KissMirror with its two fixture upstreams, and
// everything a row needs to be rendered and executed against it.
type instance struct {
	public   *fixture.Upstream // the JSON index, unpinned
	internal *fixture.Upstream // the HTML-only, basic-auth, relative-link index, pinned to internal-*

	cfg  *config.Config
	reg  *guides.Registry
	repo map[string]*config.Repo // by format name

	addr    string // 127.0.0.1:port, as the harness reaches it
	host    string // scheme://host:port, as a container reaches it
	netArgs []string

	stopInternal sync.Once
}

// start brings the whole instance up for the duration of the test.
func start(t *testing.T, m *Matrix) *instance {
	t.Helper()
	in := &instance{repo: map[string]*config.Repo{}}

	// Every row owns a project family, so that two rows running at the same
	// time never see each other's downloads in the fixture's counters.
	var public, internalFamilies []string
	for _, r := range m.Rows {
		if r.Format != "pypi" {
			continue
		}
		if r.Upstream == "internal" {
			internalFamilies = append(internalFamilies, r.Family)
		} else {
			public = append(public, r.Family)
		}
	}
	in.public = fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: public, Raw: true})
	in.internal = fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: internalFamilies,
		Username: internalUser, Password: internalPassword,
	})

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(cfgPath, []byte(in.configFile(filepath.Join(dir, "data"))), 0o644); err != nil {
		t.Fatal(err)
	}
	// The harness reads the same file the binary does, for the repos the
	// guides are rendered with. The credential is handed over explicitly
	// rather than put in this process's environment: only the child needs it.
	cfg, err := config.Load(config.Options{Path: cfgPath, Getenv: func(name string) (string, bool) {
		if name == passwordEnv {
			return internalPassword, true
		}
		return os.LookupEnv(name)
	}})
	if err != nil {
		t.Fatalf("the generated configuration is not valid: %v", err)
	}
	in.cfg = cfg
	for _, r := range cfg.Repos {
		in.repo[r.Format] = r
	}

	in.reg = guides.New()
	for _, tpl := range pypi.Guides() {
		in.reg.Add("pypi", tpl)
	}
	for _, tpl := range raw.Templates() {
		in.reg.Add("raw", tpl)
	}

	in.serve(t, cfgPath)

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
func (in *instance) configFile(data string) string {
	return fmt.Sprintf(`# Generated by test/e2e. Nothing here reaches the internet.
listen: "0.0.0.0:0"
data: %q
dashboard: false
builtin_repos: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  pypi:
    format: pypi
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
`, data, in.internal.SimpleURL(), internalUser, passwordEnv, in.public.SimpleURL(), in.public.RawURL())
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
	cmd.Env = append(os.Environ(), passwordEnv+"="+internalPassword)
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
		log      strings.Builder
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
			log.WriteString(line)
			log.WriteByte('\n')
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
		t.Logf("kissmirror serve log:\n%s", log.String())
	})

	select {
	case addr := <-listened:
		// The wildcard address is where it listens ("[::]:54321" on a
		// dual-stack machine); the harness itself talks to it on loopback.
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", addr, err)
		}
		in.addr = "127.0.0.1:" + port
	case <-done:
		// stderr closed before a listening line: the binary refused to start,
		// and the log the cleanup prints says why.
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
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

Create `test/e2e/rows_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"text/template"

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
}

func (in *instance) varsFor(r *Row) vars {
	hostPort := strings.TrimPrefix(in.host, "http://")
	app, lib, core := r.Family+"-app", r.Family+"-lib", r.Family+"-core"
	hostname, _, _ := net.SplitHostPort(hostPort)
	v := vars{
		Host: in.host, HostPort: hostPort, Hostname: hostname,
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
	repo := in.repo[r.Format]
	if repo == nil {
		t.Fatalf("no repo of format %q in the configuration", r.Format)
	}
	d := guides.DataForHost(in.host, repo)
	out := map[string]guides.Snippet{}
	for _, id := range r.Snippets {
		s, err := in.reg.Snippet(r.GuideEnv, id, d)
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", r.GuideEnv, id, err)
		}
		out[id] = s
	}
	return out
}

// checkBlock is the guide's "how to check that traffic goes through
// KissMirror" (§11.7). The raw guides write it as shell, so a row can run it.
func (in *instance) checkBlock(t *testing.T, r *Row) string {
	t.Helper()
	g, err := in.reg.Render(r.Format, r.GuideEnv, guides.DataForHost(in.host, in.repo[r.Format]))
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
	for _, id := range r.Snippets {
		heredoc(&b, workDir+"/snippets/"+id, snips[id].Body+"\n")
	}
	if r.Check {
		heredoc(&b, workDir+"/snippets/check.sh", in.checkBlock(t, r)+"\n")
	}
	if r.Format == "pypi" {
		heredoc(&b, workDir+"/requirements.txt", v.App+"\n")
		heredoc(&b, workDir+"/requirements-hashes.txt", in.hashedRequirements(t, r, v))
	}
	for id, where := range r.Place {
		if _, ok := snips[id]; !ok {
			t.Fatalf("row %s places snippet %q, which it does not run", r.ID, id)
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\ncp %s/snippets/%s %s\n", where, workDir, id, where)
	}
	if r.Setup != "" {
		b.WriteString(render(t, r.ID+".setup", r.Setup, v) + "\n")
	}
	return b.String()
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

Create `test/e2e/docker_test.go`:

```go
//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// perStep is what one docker invocation is given. A pull of an image the
// machine has never seen is the slow part; the installs themselves take
// seconds.
const perStep = 15 * time.Minute

// logWriter streams a container's output into the test log line by line, so
// that a row that hangs still shows what it had reached, and keeps the whole
// thing for the assertions.
type logWriter struct {
	t   *testing.T
	tag string

	mu      sync.Mutex
	buf     bytes.Buffer
	partial []byte
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.t.Logf("[%s] %s", w.tag, strings.TrimRight(string(w.partial[:i]), "\r"))
		w.partial = w.partial[i+1:]
	}
}

func (w *logWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.t.Logf("[%s] %s", w.tag, string(w.partial))
		w.partial = nil
	}
}

func (w *logWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// docker runs one docker command, streaming its output, and returns what it
// printed and the exit code.
func docker(t *testing.T, tag string, stdin string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	w := &logWriter{t: t, tag: tag}
	cmd.Stdout, cmd.Stderr = w, w
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	t.Logf("[%s] docker %s", tag, strings.Join(args, " "))
	err := cmd.Run()
	w.flush()
	code := 0
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatalf("[%s] docker %s: %v", tag, strings.Join(args, " "), err)
	}
	if ctx.Err() != nil {
		t.Fatalf("[%s] docker %s: timed out after %s", tag, strings.Join(args, " "), perStep)
	}
	return w.String(), code
}

// pull fetches an image and fails the row if it cannot: a pull failure is not
// a client failure, and saying so saves a long hunt.
func pull(t *testing.T, tag, ref string) {
	t.Helper()
	if out, code := docker(t, tag, "", "pull", "--quiet", ref); code != 0 {
		t.Fatalf("docker pull %s failed (%d):\n%s", ref, code, out)
	}
}

// checkBases makes sure the images a snippet names in its own text still
// exist, and says so when the digest the matrix recorded has moved: spec
// §13.1 has a bot bump those, and a silent drift is what it must not be.
func checkBases(t *testing.T, r *Row, bodies []string) {
	t.Helper()
	joined := strings.Join(bodies, "\n")
	for _, b := range r.Bases {
		if !strings.Contains(joined, b.Ref) {
			t.Errorf("the snippet no longer names %s, which the matrix pins; update matrix.yaml or the guide", b.Ref)
			continue
		}
		pull(t, r.ID, b.Ref)
		out, code := docker(t, r.ID, "", "image", "inspect", "--format", "{{index .RepoDigests 0}}", b.Ref)
		if code != 0 {
			continue
		}
		got := strings.TrimSpace(out)
		if _, digest, ok := strings.Cut(got, "@"); ok && digest != b.Digest {
			t.Logf("note: %s now resolves to %s, the matrix records %s", b.Ref, digest, b.Digest)
		}
	}
}

// netArgs are the arguments that let a container reach the instance
// (ruling 7).
func (in *instance) runArgs(r *Row) []string {
	args := []string{"run", "--rm", "-i"}
	args = append(args, in.netArgs...)
	if r.User != "" {
		args = append(args, "--user", r.User)
	}
	for _, e := range r.Env {
		args = append(args, "-e", e)
	}
	args = append(args, "--entrypoint", r.Entrypoint, r.Ref(), "-s")
	return args
}

// buildCommand is the `docker build` a build row runs: the row's own build
// arguments, already rendered and already checked against what the snippet
// publishes, and the networking of ruling 7.
func buildCommand(r *Row, args map[string]string, ctx, image string) []string {
	out := []string{"build", "--no-cache", "--progress=plain", "-t", image}
	if runtime.GOOS == "linux" {
		out = append(out, "--network", "host")
	} else {
		out = append(out, "--add-host=host.docker.internal:host-gateway")
	}
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	sort.Strings(names) // one command, the same every time
	for _, k := range names {
		out = append(out, "--build-arg", k+"="+args[k])
	}
	return append(out, ctx)
}

// writeContext lays out a build context: the Dockerfile is the snippet's own
// body, and nothing else is there that the snippet does not ask for.
func writeContext(t *testing.T, dir, dockerfile string, files map[string]string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// assertOutput checks the exit code and what the row's own script printed.
func assertOutput(t *testing.T, r *Row, out string, code, run int) {
	t.Helper()
	if code != r.Assert.Exit {
		t.Fatalf("run %d exited %d, want %d", run, code, r.Assert.Exit)
	}
	for _, want := range r.Assert.StdoutContains {
		if !strings.Contains(out, want) {
			t.Errorf("run %d: %q is not in the output", run, want)
		}
	}
	for _, bad := range r.Assert.StdoutAbsent {
		if strings.Contains(out, bad) {
			t.Errorf("run %d: %q must not be in the output", run, bad)
		}
	}
}

// checkBuildArgs is the guard against the matrix and a guide drifting apart:
// a Dockerfile snippet tells the reader which --build-arg to pass, so what the
// row passes must be what the snippet publishes. This is how a change like
// "trusted-host is a host name, not host:port" reaches the matrix by itself.
func checkBuildArgs(t *testing.T, r *Row, body string, args map[string]string) {
	t.Helper()
	for name, want := range args {
		i := strings.Index(body, "--build-arg "+name+"=")
		if i < 0 {
			t.Errorf("the snippet never tells the reader to pass --build-arg %s", name)
			continue
		}
		rest := body[i+len("--build-arg "+name+"="):]
		got := rest
		if j := strings.IndexAny(rest, " \t\n"); j >= 0 {
			got = rest[:j]
		}
		if got != want {
			t.Errorf("the snippet publishes --build-arg %s=%s, the row passes %s", name, got, want)
		}
	}
}
```

Create `test/e2e/ci_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A CI snippet is not run by its own CI system here. Spec §11.7 says what to
// do instead: check the surrounding syntax with a parser, then run the
// snippet's own variables and commands in the image the snippet names. A
// typo in the YAML, a variable spelled wrong or a command that does not
// install are all caught; only the CI system's own scheduling is not.

// ciSnippet is what a CI snippet says to do.
type ciSnippet struct {
	Env      map[string]string
	Commands []string
	Image    string
}

func parseCI(t *testing.T, flavour, body string) ciSnippet {
	t.Helper()
	switch flavour {
	case "gitlab":
		return parseGitLab(t, body)
	case "github":
		return parseGitHub(t, body)
	case "jenkins":
		return parseJenkins(t, body)
	}
	t.Fatalf("unknown CI flavour %q", flavour)
	return ciSnippet{}
}

func parseGitLab(t *testing.T, body string) ciSnippet {
	t.Helper()
	var doc map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("the .gitlab-ci.yml snippet is not YAML: %v", err)
	}
	out := ciSnippet{Env: map[string]string{}}
	if n, ok := doc["variables"]; ok {
		if err := n.Decode(&out.Env); err != nil {
			t.Fatalf("variables: %v", err)
		}
	}
	for name, n := range doc {
		if name == "variables" {
			continue
		}
		var job struct {
			Image  string   `yaml:"image"`
			Script []string `yaml:"script"`
		}
		if err := n.Decode(&job); err != nil || len(job.Script) == 0 {
			continue
		}
		out.Image, out.Commands = job.Image, job.Script
		break
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the snippet declares no job with a script:\n%s", body)
	}
	return out
}

func parseGitHub(t *testing.T, body string) ciSnippet {
	t.Helper()
	var doc struct {
		Name string `yaml:"name"`
		Jobs map[string]struct {
			// runs-on is a label or a list of labels; both are valid.
			RunsOn yaml.Node         `yaml:"runs-on"`
			Env    map[string]string `yaml:"env"`
			Steps  []struct {
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("the workflow snippet is not YAML: %v", err)
	}
	if len(doc.Jobs) == 0 {
		t.Fatalf("the workflow declares no job:\n%s", body)
	}
	out := ciSnippet{Env: map[string]string{}}
	uses := 0
	for _, job := range doc.Jobs {
		for k, v := range job.Env {
			out.Env[k] = v
		}
		if job.RunsOn.IsZero() {
			t.Errorf("a job has no runs-on")
		}
		for _, s := range job.Steps {
			switch {
			case s.Run != "":
				out.Commands = append(out.Commands, strings.TrimSpace(s.Run))
			case s.Uses != "":
				uses++
				if strings.HasPrefix(s.Uses, "actions/setup-python") && s.With["python-version"] == "" {
					t.Errorf("setup-python without a python-version")
				}
			}
		}
	}
	if uses == 0 {
		t.Errorf("the workflow uses no action, which no real workflow does")
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the workflow runs no command:\n%s", body)
	}
	return out
}

var (
	jenkinsImage = regexp.MustCompile(`image\s+'([^']+)'`)
	jenkinsSh    = regexp.MustCompile(`sh\s+'([^']+)'`)
	jenkinsEnv   = regexp.MustCompile(`(?m)^\s*([A-Z][A-Z0-9_]*)\s*=\s*'([^']*)'\s*$`)
)

func parseJenkins(t *testing.T, body string) ciSnippet {
	t.Helper()
	if err := balanced(body); err != nil {
		t.Fatalf("the pipeline snippet does not parse: %v", err)
	}
	for _, want := range []string{"pipeline {", "agent", "environment", "stages", "steps"} {
		if !strings.Contains(body, want) {
			t.Errorf("the pipeline has no %q block", want)
		}
	}
	out := ciSnippet{Env: map[string]string{}}
	if m := jenkinsImage.FindStringSubmatch(body); m != nil {
		out.Image = m[1]
	}
	// The environment block is the one place a bare NAME = 'value' appears at
	// the start of a line, so the pairs can be read without a Groovy parser.
	start := strings.Index(body, "environment")
	if start < 0 {
		t.Fatalf("no environment block:\n%s", body)
	}
	end := strings.Index(body[start:], "}")
	if end < 0 {
		t.Fatalf("the environment block is not closed:\n%s", body)
	}
	for _, m := range jenkinsEnv.FindAllStringSubmatch(body[start:start+end], -1) {
		out.Env[m[1]] = m[2]
	}
	for _, m := range jenkinsSh.FindAllStringSubmatch(body, -1) {
		out.Commands = append(out.Commands, m[1])
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the pipeline runs no sh step:\n%s", body)
	}
	return out
}

// balanced is the syntax check a Groovy pipeline gets: braces that match,
// ignoring what is inside single quotes.
func balanced(body string) error {
	depth, quoted := 0, false
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '\'':
			quoted = !quoted
		case '{':
			if !quoted {
				depth++
			}
		case '}':
			if !quoted {
				depth--
				if depth < 0 {
					return fmt.Errorf("a } closes nothing at byte %d", i)
				}
			}
		}
	}
	if quoted {
		return fmt.Errorf("an unterminated string")
	}
	if depth != 0 {
		return fmt.Errorf("%d unclosed {", depth)
	}
	return nil
}

// ciScript turns a parsed CI snippet into the shell the row runs: the
// snippet's own variables, then its own commands, in order.
func ciScript(c ciSnippet) string {
	var b strings.Builder
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	// Sorted, so that the script a failure prints is the same every time.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s='%s'\n", k, strings.ReplaceAll(c.Env[k], "'", `'"'"'`))
	}
	for _, cmd := range c.Commands {
		b.WriteString(cmd + "\n")
	}
	return b.String()
}
```

Create `test/e2e/matrix_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"os"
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

	Format   string            `yaml:"format"`   // "pypi" or "raw"
	GuideEnv string            `yaml:"guide"`    // the guide environment
	Snippets []string          `yaml:"snippets"` // the snippet identifiers this row runs
	Place    map[string]string `yaml:"place"`    // snippet id -> where its body belongs in the container
	Check    bool              `yaml:"check"`    // also run the guide's "how to check" block

	// Family is the fixture project family this row installs; it defaults to
	// the row's id, so that rows can run in parallel and still assert what
	// their own client made the fixture serve.
	Family string `yaml:"family"`
	// Upstream is which fixture holds the family: "public" (the default) or
	// "internal" (the pinned, Nexus-like one).
	Upstream string `yaml:"upstream"`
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
	Fixture        Fixture  `yaml:"fixture"`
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
	return nil
}

// Ref is the image as docker must be asked for it: pinned by digest, with the
// tag kept in the matrix's comment for the humans and the bot.
func (r *Row) Ref() string { return r.Image + "@" + r.Digest }

// TagRef is the image as its tag names it, which is what a snippet writes in
// a FROM line.
func (r *Row) TagRef() string { return r.Image + ":" + r.Tag }
```

Replace `Makefile`:

```makefile
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live bench

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs: the
# oldest and the newest pip rows and one raw row. Both need docker; without it
# the suite skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for
# the image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

e2e-live: build
	@echo "no live suite yet"

bench: build
	@echo "no benchmark yet"
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e ./test/... && CGO_ENABLED=1 go test -race -count=1 ./test/e2e/fixture/ && go test -tags e2e -count=1 -run TestMatrixRunsEverySnippet ./test/e2e/ && make build && make e2e-quick`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. `make e2e-quick` needs Docker and pulls three images the first time (about 20 s); then run `make e2e` once (20 rows, about a minute warm) and paste its tail in the report.

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e test/e2e/fixture
git commit -m "test(e2e): the offline client matrix: fixture upstream, 20 rows, the Docker harness"
```

---

## Done criteria for Plan C

- `make vet`, `make test`, `make fuzz` and `make build` pass on macOS and Linux; `CGO_ENABLED=1 go test -race -count=10 ./internal/cache/ ./internal/server/ ./internal/format/...` passes on both.
- `make e2e-quick` and `make e2e` pass on a machine with Docker (20 rows: the `python3-pip` of RHEL 8 and 9, Debian oldstable and stable, the two most recent Ubuntu LTS, the latest pip, uv, poetry, the official `python` image with the Dockerfile guide, curl and wget), and `TestMatrixRunsEverySnippet` proves that every snippet of every guide is run by a row. The Linux `--network host` branch of the harness is exercised at least once on a Linux host (the draft was run on macOS).
- `kissmirror serve --data <dir>` with no configuration file serves `/pypi/simple/<project>/` from pypi.org (a `curl` against a live instance; the live suite is Plan D).
- Acceptance criteria 2, 3 and 5 of spec §13.2 hold on the offline suite: the matrix passes using the guide snippets as published; fifty concurrent requests for one uncached file cause one upstream download (Plan B's engine test, now through the server); a pinned name never reaches the public fixture, including while the internal fixture is stopped.

## What later plans build on

| Plan | Uses from Plan C |
|---|---|
| D (workers, admin, dashboard) | `index.Late` (`Fill` is the rebuild the worker takes over; `Ready`, `Names`); `server.Options` (`Engine`, `Now` are stored for `/_status` and the dashboard, which replace the one-line `/`; add the admin listener beside `Listen`); `server.RequestLog`/`ClientAddr`/`RemoteAddr`; `guides.Registry.List` and `guides.Path` for the dashboard's links; `format.Format.PackageName` for the index; `cache.Engine.Status` and `metrics.Events.Recent` (Plan B); the `serve` wiring in `serve_cmd.go` (add the workers there); the fixture upstream and the harness (`test/e2e`) for the crash and live suites, `matrix.yaml`'s `tier` for the edge column. |
| Amendments after the reviews (already in the code above) | The plan was executed task by task with a review after each, a whole-branch review at the end and one fix wave; the code blocks above are the repository after every fix. What the reviews changed: the HTML entity decoder looks only as far as a reference can reach (it was quadratic: 88 s for 4 MiB of `&` from any upstream page); a pass-through body (an unknown-length source) is written in 8 MiB chunks with the write deadline re-armed per chunk, like a hit (it was armed once for the whole stream, so a long pass-through dropped a healthy client after a minute); `Flush` records the status so a panic after a flush drops the connection instead of writing a 500 behind a committed header; a short chunk is reported as `io.ErrUnexpectedEOF` so a cut copy is logged as cut; the request log's `remote` comparison is bound to the client value; the stalled-client tests assert the recorded outcome and use 16 MiB bodies; a reader of a fill is done once every declared byte is written and a hit whose copy failed is aborted (Task 1); `Page.Name` is documented as the handler's to set; `client-config` runs without a `data` line (`config.Options.DataOptional`); a shutdown whose 30 s grace cut a request is a warning and exit 0, not a failure; no empty `X-KissMirror-Cache` header on the listing; the logged path is bounded to 1 KiB; a forwarded host reaches a guide only when it is a valid host[:port]. |
| Deferred minors (the reviews' polish list, none blocking) | `parse_html`: the "resolves to the page itself" check compares against `<base href>` when one is set; `model.go`: a dead `base != nil` guard; `late_test`: the 1 ms retry may open a fresh index before the rename back (the test still passes, but then exercises `!Ready()` rather than `dirty`); uv's `allow-insecure-host` parser accepts no IPv6 literal (upstream limitation); the harness's `bases:` digests are logged, not enforced; poetry is unpinned in its row (`pip install poetry` of the day); the three raw rows share `ExamplePath`, so their assertions are about what the client got; seven rows install a distribution package at run time (full tier only). From execution: the reader's inner copy is bounded by `written - off`, not `size - off`; `countingWriter.fail` has no unit test; two overlapping `Fill` calls could rebuild concurrently (Plan D's worker guards it); `Registry.Envs`/`Snippet` are exercised only by the matrix; JSON `"yanked": ""` reads as not yanked; the tokenizer has no script/style raw-text mode (the filter bounds it); the foreign-host event dedupe is case-sensitive; a non-route path (`/pypi/other`) is a 404 recorded as `notfound`; a file miss re-parses the page from disk (twice when the filename is absent); `root_test.go` mutates `deps.Index` while the server runs; no test of a `stale` page result; `Guides()` re-parses the templates per call; dead `writer.n`/`Server.log`/`engine`/`now` fields (Plan D reads them); the stalled-client tests rely on the kernel not absorbing 16 MiB; no test of a foreign data directory or a port in use in `serve`; the two `docker build` rows build from the snippet's floating `FROM` tag (the base digests are logged, not enforced); `run_after` containers lack the network arguments; a hung row leaks its container past the client timeout; `docker build --network host` needs the embedded BuildKit; `finish` on a panic path records a zero outcome; `renderRoot(nil)` re-renders per request; `forwardedHostRE` rejects `_` and accepts `:::`. |
| Plan D will have to work around | the router is a hard-coded switch and `serveRoot` is inline (the dashboard and `/_status` replace them); the admin listener needs a second `Server` or `Listen`/`Serve`/`Shutdown` generalised over two listeners; `index.Late.Start` and `retry` call `Fill` themselves, so the rebuild worker adds a single-flight before it takes `Fill` over and reuses the `Late` (its counter is registered in `NewLate`); `format.Lister` is `Names`/`Ready` only (the dashboard reads the index directly); `RequestLog`'s `client` and the guides' `HostFrom` both want `trusted_proxies`; requests that name no repo (`/nope/`, `/_status`, `/_guides/`, `/_health`) are not logged (the log is the engine's hook); the rendered-page LRU is bounded by entries, not bytes (pypi.org's `numpy` page is 2.8 MB: a byte budget beside the 256 entries is a spec amendment); `Options.Health` probes the store per call. |
| Spec decisions recorded for Plan D | a `trusted_proxies` setting for `X-Forwarded-For`; `Content-Encoding` in the sidecar (today refused); HTTP/2 over TLS; pinning the image tags the Dockerfile guides name (`python:3.13-slim`, `alpine:3`, `actions/checkout@v4`, `actions/setup-python@v5`) with the matrix's digests and the live/edge column. |
