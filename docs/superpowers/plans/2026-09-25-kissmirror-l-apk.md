# KissMirror Plan L — apk Pull-Through Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 6 of KissMirror: `apk update` and `apk add` on Alpine Linux, Wolfi and Chainguard images, in CI jobs and Dockerfiles, go through the mirror to `dl-cdn.alpinelinux.org`, `packages.wolfi.dev` and `apk.cgr.dev`; a package file is fetched once, verified against an index the mirror served, and served from disk after.

**Architecture:** A new format, `internal/format/apk`, sorts every path into four classes (listing, index, package, other). `APKINDEX.tar.gz` is a revalidated page; each generation the mirror serves is noted per directory in an in-memory registry. A package miss looks its file name up in the tables of those generations (parsed on demand into an LRU keyed by the index's sha256, bounded by `apk.index_cache`), and fills the file through a **format-supplied streaming verifier**: an apk index gives no hash of the whole file, only its size and `Q1`, the SHA-1 of the control gzip member, whose `.PKGINFO` gives `datahash`, the sha256 of the data member. The engine gains that verifier (`cache.Verifier`, `FileRequest.ResolveVerifier`) and `Engine.Settle`, which waits for an index fill in progress so that a package asked for in the instant an index commits is still found. A package no served index lists is proxied uncached. Signatures pass through untouched: apk verifies them.

**Tech Stack:** Go 1.26; **no new module dependency** (`compress/gzip`, `archive/tar`, `crypto/sha1`, `crypto/sha256` from the standard library). The fixture repositories are built by `gen.sh` with `abuild-tar`, `abuild-sign` and `apk index` in a pinned Alpine container; its output is committed.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-apk-design.md`, with its §12 (the amendments made by the drafting, the integration and the review, authoritative where the sections above it differ). It extends the step-1 spec (store, engine, upstream client, guides §11.7, matrix §13.1), the OCI spec (aliases §4.4), the defaults spec (the catalogue, `init`, `presets`) and reuses the apt spec's lookup shape (§4.4).

**Base and landing:** drafted against `215696d` (main `fdabec4`, with Plans G, H and I, plus the apk spec), then rebased onto `fe0b518` (main with Plan M, the bench's package scenarios, whose `Makefile` lines this plan's `Makefile` keeps) and verified again task by task against it: the blocks below are the rebased code. Plan K (auth) is planned on an earlier main and not executed yet; this plan's shared files only gain lines, so whichever lands second rebases with one-line conflicts, then reruns its verifier.

**How this plan was made:** as Plans B to I: the code was written and tested first in a scratch copy, by three drafting agents in parallel (the engine; the format and configuration; the signed fixture, the rows and the live case), merged, integrated by a fourth against the real apk clients of the matrix (apk-tools 2 and 3) and the three live upstreams, which found two real defects (a directory that could never be stored, and a package asked for while its index committed), reviewed whole by Opus with probes on busybox, GNU sed, wolfi-base and the real CDNs, fixed in one wave, re-reviewed on the fixes and fixed once more (the registry's marks: a failed index request never evicts a known directory, and a mark that no serve confirmed is taken back whole), verified task by task on a clean checkout (each task's tests fail before its code and pass after; the end state equals the draft), race-run on macOS and on Linux as root and as uid 1000, and only then assembled: every code block below is a tested file, byte for byte, and the fixture repositories are one base64 block of the tested files.

**How it was executed:** subagent-driven on the branch `worktree-plan-l-apk` from `1de1599`: Haiku implementers transcribed each task byte for byte, Opus (Tasks 1, 3, 5) and Sonnet (Tasks 2, 4, 6) reviewers gated each task, and an Opus final review probed the branch with the race detector, one minute of fuzzing per target and the live case. The task reviews found three defects the drafting had missed, all fixed on the branch with a test that fails without the fix: a sparse tar entry could make the verifier allocate gigabytes and the index reader spin (Task 3: both now bound what they read from an entry), and a package lookup could bring back a registry entry a serve had just taken back (Task 5: the lookup notes and drops only the entry it saw). The final review made the unlisted-package event once per repo, as apt's, so a stream of unlisted names cannot flush the dashboard's events. This document was re-assembled from the branch afterwards, so its blocks are the executed code, verified again task by task.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new module dependency**: `go.mod` and `go.sum` stay as they are.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/cache` or `internal/format/apk` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests** (fake clocks, stalls released by the test, `eventually`).
- **Nothing unverified is stored** (apk spec §2, §4.4, §4.5): a package file is stored only when a verifier built from an index the mirror served accepts it: the size `S:`, the `Q1` SHA-1 of the control member and, when `.PKGINFO` has one, the `datahash` sha256 of every byte after it. A package no served index lists is proxied with `ServePassthrough`. A lookup never fetches an index. The mirror never verifies or rewrites a signature.
- **Listings are never stored**: a path ending in `/`, and a path whose last segment has no dot or only digits after its last dot (`v3.24`, `edge`, `x86_64`) (apk spec §12, §4.1).
- **Read-only.** Any method other than `GET` and `HEAD` answers 405 with `Allow: GET, HEAD`.
- Parsing is bounded: index text at 16 × `apk.index_cache`, lines at 4 KiB, a package's first two members inflated to 1 MiB each within a 4 MiB head, at most 8 signature members; an unreadable index is remembered (1024 at most).
- Events are bounded (`maxSeenEvents`, once per key per start).
- Errors are prefixed with the package name (`apk: …`, `cache: …`); configuration errors keep the key-name convention (`apk.index_cache: …`). Comments say why, in full sentences, with spec references (`apk spec §x`); English; no em-dashes.
- Shared files only gain lines (Plan K lands on the same base).
- Commit after every task with a conventional-commit message.
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. YAML, templates and goldens follow the same rule. The fixture repositories are unpacked from their block, never regenerated.

## Review Focus

- **A package asked for in the instant its index commits** (`apk add --no-cache` asks for packages right after the index, and a fill commits after the client has its last byte): the package must still be verified and stored, not proxied for good; a client that leaves while waiting, or a store error, must not make the mirror forget the directory. Pinned by `TestPackageWhileItsIndexIsStored`, `TestPackageLeavesWhileItsIndexIsStored`, `TestIndexCommittedBeforeSettle` (Task 5) and `TestSettleWaitsForAFillInProgress` (Task 1).
- **A bare directory URL** (`/alpine/v3.24`, typed in a browser; dl-cdn answers it with a redirect to the listing) must be a pass-through listing: stored, it would sit where the branch's directory must be and no index of that branch could ever be stored. Pinned by `TestDirectoryWithoutSlash` and the listing rows of `TestClassify` (Task 5).
- **A hostile package or index** from a configured host (a gzip bomb in the control member, thousands of signature members, a `.PKGINFO` without `datahash` and trailing bytes, a truncated file, a member boundary at every chunk size): refused or bounded, never stored unverified. Pinned by `TestVerifierRefuses`, `TestVerifierSignatureMembers`, `TestVerifierWithoutDatahash`, `TestIndexReaderBound`, `FuzzAPKVerify`, `FuzzAPKIndex` (Task 3) and `TestAFailingVerifierIsAHashMismatch` (Task 1).
- **The guides on real images**: `alpine:edge` names `cdn.alpinelinux.org`, wolfi-base names `apk.cgr.dev` and has neither `wget` nor `curl`, and a snippet for a repo that is not listed must not send traffic to it. Pinned by `TestSedRewritesTheRepositoriesFile`, `TestFetchWithWgetOrCurl`, `TestGuidesOnlyNameListedRepos` (Task 4) and every apk row of the matrix, which runs the snippets verbatim (Task 6).
- **A client whose index did not come through the mirror** (an image with a baked index, the first install after a restart): its packages are proxied, nothing is stored, no index is fetched for the lookup, one event per repo and path says so. Pinned by `TestUnlistedProxied` and `TestUnusableEntryProxied` (Task 5).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/cache/verifier_test.go                          Task 1
internal/cache/settle_test.go                            Task 1
internal/cache/verifier.go                               Task 1
internal/cache/engine.go                                 (replaced) Task 1
internal/cache/file.go                                   (replaced) Task 1
internal/cache/fill.go                                   (replaced) Task 1
internal/cache/open.go                                   (replaced) Task 1
internal/cache/settle.go                                 Task 1
internal/store/meta.go                                   (replaced) Task 1
internal/config/apk_test.go                              Task 2
internal/config/apt_test.go                              (replaced) Task 2
internal/config/catalogue_test.go                        (replaced) Task 2
internal/config/oci_test.go                              (replaced) Task 2
internal/config/resolve_test.go                          (replaced) Task 2
internal/config/starter_test.go                          (replaced) Task 2
cmd/kissmirror/init_cmd_test.go                          (replaced) Task 2
cmd/kissmirror/testdata/init.golden                      (replaced) Task 2
cmd/kissmirror/testdata/presets.golden                   (replaced) Task 2
internal/config/config.go                                (replaced) Task 2
internal/config/apk.go                                   Task 2
internal/config/raw.go                                   (replaced) Task 2
internal/config/resolve.go                               (replaced) Task 2
internal/config/show.go                                  (replaced) Task 2
internal/config/defaults.yaml                            (replaced) Task 2
internal/format/apk/build_test.go                        Task 3
internal/format/apk/index_test.go                        Task 3
internal/format/apk/verify_test.go                       Task 3
internal/format/apk/fuzz_test.go                         Task 3
internal/format/apk/index.go                             Task 3
internal/format/apk/verify.go                            Task 3
internal/format/apk/guides_test.go                       Task 4
internal/format/apk/guides.go                            Task 4
internal/format/apk/guides/alpine.tmpl                   Task 4
internal/format/apk/guides/chainguard.tmpl               Task 4
internal/format/apk/guides/common.tmpl                   Task 4
internal/format/apk/guides/dockerfile.tmpl               Task 4
internal/format/apk/guides/private.tmpl                  Task 4
internal/format/apk/guides/wolfi.tmpl                    Task 4
internal/format/apk/harness_test.go                      Task 5
internal/format/apk/handler_test.go                      Task 5
internal/format/apk/index_serve_test.go                  Task 5
internal/format/apk/lookup_test.go                       Task 5
internal/format/apk/package_test.go                      Task 5
internal/format/apk/sendfile_test.go                     Task 5
cmd/kissmirror/apk_cmd_test.go                           Task 5
cmd/kissmirror/serve_apk_test.go                         Task 5
internal/format/apk/apk.go                               Task 5
internal/format/apk/handler.go                           Task 5
internal/format/apk/lookup.go                            Task 5
internal/format/apk/package.go                           Task 5
internal/format/apk/events.go                            Task 5
cmd/kissmirror/formats.go                                (replaced) Task 5
test/e2e/fixture/apk_test.go                             Task 6
test/e2e/fixture/apk/gen.sh                              Task 6
test/e2e/fixture/apk.go                                  Task 6
test/e2e/apk_test.go                                     Task 6
test/e2e/e2e_test.go                                     (replaced) Task 6
test/e2e/instance_test.go                                (replaced) Task 6
test/e2e/matrix.yaml                                     (replaced) Task 6
test/e2e/matrix_test.go                                  (replaced) Task 6
test/e2e/oci_test.go                                     (replaced) Task 6
test/e2e/rows_test.go                                    (replaced) Task 6
test/live/apk_test.go                                    Task 6
Makefile                                                 (replaced) Task 6
test/e2e/fixture/apk/{empty,g1,g2,packages,tampered,kissmirror-test.rsa.pub} Task 6
```

---

### Task 1: Engine: a format-supplied verifier, and Settle

Two additions to the cache engine (apk spec §6, §12). **The verifier.** A `FileRequest` may set `ResolveVerifier` instead of `Resolve`: it returns the URL and a `cache.Verifier`, an `io.Writer` the fill feeds every body byte to, in order, with `Verify() error` called once after the last byte and `Name()` recorded as the sidecar's `verified`. It takes the place of the `"<algo>:<hex>"` check and uses the same gate: `withheld` keeps the last byte of a declared body from every reader until `Verify` returns nil, and a `Write` or `Verify` error takes exactly the hash-mismatch path (the temporary file discarded, `kissmirror_hash_mismatch_total` counted, a `warn` event naming the verifier's reason, the fill failed). A request that sets both resolvers is a 500 before the store is read; a `ResolveVerifier` that returns no verifier is a 502 with nothing fetched. **Settle.** `Engine.Settle(ctx, id)` waits for a fill of `id` in progress and reports whether there was one; it never starts a download and never joins one as a requester. The apk format uses it when a package lookup finds no stored copy of an index whose fill has not committed yet.

**Files:**
- Create: `internal/cache/verifier.go`
- Replace: `internal/cache/engine.go`
- Replace: `internal/cache/file.go`
- Replace: `internal/cache/fill.go`
- Replace: `internal/cache/open.go`
- Create: `internal/cache/settle.go`
- Replace: `internal/store/meta.go`
- Test: `internal/cache/verifier_test.go`
- Test: `internal/cache/settle_test.go`

**Interfaces:**
- Consumes: the fill machinery of `file.go`, `open.go`, `fill.go` and `engine.go` (`source`, `fill`, `withheld`, `receive`, the hash-mismatch block), `store.Discard`, `store.Meta.Verified`.
- Produces: `type Verifier interface { io.Writer; Verify() error; Name() string }`; `FileRequest.ResolveVerifier func(ctx context.Context) (url string, v Verifier, err error)`; `func (e *Engine) Settle(ctx context.Context, id store.ID) (bool, error)`. The refusal's event reads `hash mismatch on <key>, discarded: <verifier error>`; its error `cache: hash mismatch on <key>: the <Name()> verifier refused it: %w`, which wraps the verifier's error.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/verifier_test.go`:

```go
package cache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// fakeVerifier is a format's verifier (apk spec §6) that keeps every byte it
// was fed, in the order it came, and answers what its test tells it to.
type fakeVerifier struct {
	mu       sync.Mutex
	got      bytes.Buffer
	writes   int
	failAt   int64           // Write fails once this many bytes were fed; 0 for never
	verr     error           // what Verify returns
	hold     <-chan struct{} // Verify waits for it when set
	verifies atomic.Int32
	entered  chan struct{} // closed when Verify is called
	once     sync.Once
}

func newFakeVerifier() *fakeVerifier { return &fakeVerifier{entered: make(chan struct{})} }

func (v *fakeVerifier) Write(p []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.writes++
	if v.failAt > 0 && int64(v.got.Len()+len(p)) >= v.failAt {
		return 0, errors.New("fake: a fourth member")
	}
	return v.got.Write(p)
}

func (v *fakeVerifier) Verify() error {
	v.verifies.Add(1)
	v.once.Do(func() { close(v.entered) })
	if v.hold != nil {
		<-v.hold
	}
	return v.verr
}

func (v *fakeVerifier) Name() string { return "fake" }

func (v *fakeVerifier) fed() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.got.String()
}

// verifiers holds the verifier each /verified/ file is resolved with, by
// file name. A name with none resolves to no verifier at all.
var verifiers sync.Map

// /verified/<upstream>/<name> is an immutable file of the package "pkg" that
// ResolveVerifier hands to the fill with verifiers[name] (apk spec §6).
// verifierResolves counts the calls, which a hit must never make.
var verifierResolves atomic.Int32

func init() {
	testRoutes["/verified/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		g.eng.ServeFile(w, r, verifiedRequest(g, upName, name))
	}
}

// verifiedRequest is the FileRequest of /verified/.
func verifiedRequest(g *rig, upName, name string) FileRequest {
	up := g.upstream(upName)
	return FileRequest{
		Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
		ResolveVerifier: func(context.Context) (string, Verifier, error) {
			verifierResolves.Add(1)
			var v Verifier
			if fv, ok := verifiers.Load(name); ok {
				v = fv.(*fakeVerifier)
			}
			return up.URL + "files/" + name, v, nil
		},
	}
}

// useVerifier registers v for the file name until the end of the test.
func useVerifier(t *testing.T, name string, v *fakeVerifier) {
	verifiers.Store(name, v)
	t.Cleanup(func() { verifiers.Delete(name) })
}

// patterned is a body of n bytes that no reordering or loss leaves
// unchanged.
func patterned(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return string(b)
}

// Every byte of the body reaches the verifier, in order and once, over more
// than one copy buffer; Verify runs once; the sidecar records the verifier's
// name and the store's own sha256; a hit neither resolves nor verifies.
func TestAVerifierIsFedEveryByteInOrder(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(3*copyBuffer + 12345)
	g.ups["up"].serve("/files/pkg-1.0-r0.apk", body)
	v := newFakeVerifier()
	useVerifier(t, "pkg-1.0-r0.apk", v)
	id := rawID("up", "files/pkg/pkg-1.0-r0.apk")
	before := verifierResolves.Load()

	resp, got := g.prime("/verified/up/pkg-1.0-r0.apk", id)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("miss: %d, %s, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if fed := v.fed(); fed != body {
		t.Fatalf("the verifier was fed %d bytes that differ from the body's %d", len(fed), len(body))
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times", n)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Verified != "fake" || m.SHA256 != sum(body) || m.Size != int64(len(body)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}

	resp, got = g.mustGet("/verified/up/pkg-1.0-r0.apk")
	if got != body || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("hit: %s, %d bytes", resp.Header.Get(CacheHeader), len(got))
	}
	if n := verifierResolves.Load() - before; n != 1 {
		t.Errorf("resolved %d times: a hit must never read an index", n)
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times: a hit verifies nothing", n)
	}
	if ev := g.events.Recent(); len(ev) != 0 {
		t.Errorf("events: %+v", ev)
	}
}

// openReader starts a GET whose body the test reads by hand, as far as it
// chooses.
func openReader(t *testing.T, g *rig, path string) io.Reader {
	t.Helper()
	resp, err := noReuse.Get(g.front.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d", path, resp.StatusCode)
	}
	return resp.Body
}

// While Verify has not returned, no reader of a body whose length was
// declared is handed its last byte, however many readers there are; once it
// returns nil they all get it, and the end of the body.
func TestAVerifierHoldsTheLastByteFromEveryReader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	half := body[:100<<10]
	release, free := gate(t)
	g.ups["up"].handle("/files/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[len(half):])
	})
	v := newFakeVerifier()
	hold, open := gate(t)
	v.hold = hold
	useVerifier(t, "slow.apk", v)
	id := rawID("up", "files/pkg/slow.apk")

	a := openReader(t, g, "/verified/up/slow.apk")
	b := openReader(t, g, "/verified/up/slow.apk")
	eventually(t, "both readers to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[id]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()
	<-v.entered
	for i, rd := range []io.Reader{a, b} {
		buf := make([]byte, len(body)-1)
		if _, err := io.ReadFull(rd, buf); err != nil || string(buf) != body[:len(body)-1] {
			t.Fatalf("reader %d: all but the last byte: %v", i, err)
		}
	}
	g.eng.mu.Lock()
	f := g.eng.fills[id]
	g.eng.mu.Unlock()
	f.mu.Lock()
	servable, complete, written := f.servable(), f.complete(int64(len(body)-1)), f.written
	f.mu.Unlock()
	if written != int64(len(body)) || servable != written-1 || complete {
		t.Fatalf("while Verify runs: written %d, servable %d, complete %v", written, servable, complete)
	}
	open()
	for i, rd := range []io.Reader{a, b} {
		rest, err := io.ReadAll(rd)
		if err != nil || string(rest) != body[len(body)-1:] {
			t.Fatalf("reader %d: the last byte: %q, %v", i, rest, err)
		}
	}
	eventually(t, "the commit", func() bool { return g.held(id) })
}

// A Verify that fails is a hash mismatch (apk spec §4.4 step 4): the bytes
// are discarded, nothing is stored, the metric counts it, a warn event names
// the key and the verifier's reason, and neither the requester nor a waiter
// that joined its download is handed a body that looks whole: a client that
// cannot tell a truncated body gets a clean 502.
func TestAFailingVerifierIsAHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	half := body[:100<<10]
	release, free := gate(t)
	// No Content-Length: the HTTP/1.0 waiter is then answered from the store
	// once the fill is over (serveWhenStored), which is where a 502 shows.
	g.ups["up"].handle("/files/bad.apk", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[len(half):])
	})
	v := newFakeVerifier()
	v.verr = errors.New("fake: the control part does not match the index")
	useVerifier(t, "bad.apk", v)
	id := rawID("up", "files/pkg/bad.apk")

	type answer struct {
		resp *http.Response
		body string
		err  error
	}
	first, waiter := make(chan answer, 1), make(chan answer, 1)
	go func() {
		resp, body, err := g.getOnce("/verified/up/bad.apk")
		first <- answer{resp, body, err}
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/bad.apk") == 1 })
	go func() {
		resp, body, err := g.getHTTP10("/verified/up/bad.apk")
		waiter <- answer{resp, body, err}
	}()
	eventually(t, "the waiter to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[id]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()

	switch a := <-first; {
	case a.err != nil: // a broken transfer
	case a.resp.StatusCode == http.StatusBadGateway && a.body != body:
	default:
		t.Fatalf("requester: status %d, %d bytes", a.resp.StatusCode, len(a.body))
	}
	if a := <-waiter; a.err != nil || a.resp.StatusCode != http.StatusBadGateway || a.body == body {
		t.Fatalf("waiter: %+v", a)
	}
	g.settle()
	if g.held(id) {
		t.Fatal("a file its verifier refused must never enter the cache")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" ||
		ev[0].Message != "hash mismatch on files/pkg/bad.apk, discarded: fake: the control part does not match the index" {
		t.Errorf("events: %+v", ev)
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
		t.Errorf("metrics:\n%s", text.String())
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times", n)
	}
}

// The error of a fill its verifier refused names the key and the verifier,
// and wraps the verifier's error.
func TestAVerifierMismatchError(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/bad.apk", "sent")
	v := newFakeVerifier()
	v.verr = errors.New("fake: wrong size")
	f, err := g.eng.startFill(rawID("up", "files/pkg/bad.apk"), source{
		client: g.eng.client("tools", g.upstream("up")), url: g.upstream("up").URL + "files/bad.apk", verifier: v,
		meta: store.Meta{Kind: store.KindFile, Name: "pkg"},
	})
	if err != nil || f == nil {
		t.Fatalf("startFill: %v, %v", f, err)
	}
	defer f.release()
	got := f.waitDone(ctx)
	if got == nil || got.Error() != "cache: hash mismatch on files/pkg/bad.apk: the fake verifier refused it: fake: wrong size" ||
		!errors.Is(got, v.verr) {
		t.Errorf("error %v", got)
	}
}

// A verifier whose Write fails has refused the bytes already: the fill stops
// reading, never calls Verify, and ends as a mismatch does.
func TestAVerifierWriteErrorIsAHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(3 * copyBuffer)
	g.ups["up"].serve("/files/long.apk", body)
	v := newFakeVerifier()
	v.failAt = copyBuffer / 2
	useVerifier(t, "long.apk", v)
	id := rawID("up", "files/pkg/long.apk")

	resp, got, err := g.getOnce("/verified/up/long.apk")
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusBadGateway && got != body:
	default:
		t.Fatalf("status %d, %d bytes", resp.StatusCode, len(got))
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(id) {
		t.Fatal("nothing may be stored")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	if n := v.verifies.Load(); n != 0 {
		t.Errorf("Verify called %d times after a Write that failed", n)
	}
	if len(v.fed()) >= len(body) {
		t.Error("the fill must stop at the failed Write")
	}
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" || ev[0].Message != "hash mismatch on files/pkg/long.apk, discarded: fake: a fourth member" {
		t.Errorf("events: %+v", ev)
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("the mismatch is counted: %v", n)
	}
}

// A request that sets Resolve and ResolveVerifier both is a bug of its
// format: it is answered 500, a hit included, and nothing is resolved or
// fetched. OpenFile refuses it with an error.
func TestResolveAndResolveVerifierAtOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/both.apk", "bytes")
	var resolved atomic.Int32
	up := g.upstream("up")
	q := FileRequest{
		Repo: g.repo, Upstream: up, Key: "files/pkg/both.apk", Kind: store.KindFile, Package: "pkg",
		Resolve: func(context.Context) (string, string, error) {
			resolved.Add(1)
			return up.URL + "files/both.apk", "", nil
		},
		ResolveVerifier: func(context.Context) (string, Verifier, error) {
			resolved.Add(1)
			return up.URL + "files/both.apk", newFakeVerifier(), nil
		},
	}
	testRoutes["/both/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) { g.eng.ServeFile(w, r, q) }
	for _, held := range []bool{false, true} {
		if held {
			// Held now: the misuse is refused before the store is read.
			g.prime("/file/up/both.apk", rawID("up", q.Key))
		}
		resp, body := g.mustGet("/both/x")
		if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get(CacheHeader) != "error" ||
			!strings.Contains(body, "Resolve and ResolveVerifier") {
			t.Errorf("held %v: %d %s %q", held, resp.StatusCode, resp.Header.Get(CacheHeader), body)
		}
		obj, _, err := g.eng.OpenFile(ctx, q)
		if err == nil {
			obj.Close()
			t.Errorf("held %v: OpenFile must refuse the request", held)
		} else if !strings.Contains(err.Error(), "Resolve and ResolveVerifier") {
			t.Errorf("held %v: OpenFile: %v", held, err)
		}
	}
	if n := g.ups["up"].hitsOf("/files/both.apk"); n != 1 {
		t.Errorf("the upstream was asked %d times, only by the prime", n)
	}
	if n := resolved.Load(); n != 0 {
		t.Errorf("resolved %d times", n)
	}
}

// A ResolveVerifier that gives no verifier and no error fetches nothing:
// bytes nothing could check are never stored, as with a hash that does not
// read. Its errors map to answers as Resolve's do.
func TestResolveVerifierAnswers(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/unchecked.apk", "bytes")
	resp, _ := g.mustGet("/verified/up/unchecked.apk") // no verifier registered
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Errorf("no verifier: %d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	obj, _, err := g.eng.OpenFile(ctx, verifiedRequest(g, "up", "unchecked.apk"))
	if err == nil {
		obj.Close()
		t.Error("OpenFile with no verifier must fail")
	}
	if n := g.ups["up"].hitsOf("/files/unchecked.apk"); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if g.held(rawID("up", "files/pkg/unchecked.apk")) {
		t.Error("nothing may be stored")
	}

	for _, tc := range []struct {
		err    error
		status int
	}{
		{ErrNotFound, http.StatusNotFound},
		{ErrDenied, http.StatusForbidden},
		{ErrClosed, http.StatusServiceUnavailable},
		{errors.New("the index could not be read"), http.StatusBadGateway},
	} {
		testRoutes["/verr/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
			g.eng.ServeFile(w, r, FileRequest{
				Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.apk", Kind: store.KindFile, Package: "pkg",
				ResolveVerifier: func(context.Context) (string, Verifier, error) { return "", nil, tc.err },
			})
		}
		if resp, _ := g.mustGet("/verr/x"); resp.StatusCode != tc.status {
			t.Errorf("%v: %d, want %d", tc.err, resp.StatusCode, tc.status)
		}
	}
}

// OpenFile runs the same verified fill: a verifier that passes gives the
// stored object with its name in Verified, one that fails an error that is
// neither ErrNotFound nor ErrUnavailable, counted, with nothing stored.
func TestOpenFileWithAVerifier(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(copyBuffer + 7)
	g.ups["up"].serve("/files/good.apk", body)
	g.ups["up"].serve("/files/bad.apk", body)
	good := newFakeVerifier()
	useVerifier(t, "good.apk", good)
	bad := newFakeVerifier()
	bad.verr = errors.New("fake: bad datahash")
	useVerifier(t, "bad.apk", bad)

	obj, m, err := g.eng.OpenFile(ctx, verifiedRequest(g, "up", "good.apk"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body || good.fed() != body {
		t.Fatalf("read %d bytes, the verifier was fed %d, want %d", len(got), len(good.fed()), len(body))
	}
	if m.Verified != "fake" || m.SHA256 != sum(body) {
		t.Errorf("meta %+v", m)
	}

	obj, _, err = g.eng.OpenFile(ctx, verifiedRequest(g, "up", "bad.apk"))
	if err == nil {
		obj.Close()
		t.Fatal("a verifier that fails must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnavailable) || !errors.Is(err, bad.verr) ||
		!strings.Contains(err.Error(), "hash mismatch") {
		t.Errorf("err %v", err)
	}
	if g.held(rawID("up", "files/pkg/bad.apk")) {
		t.Error("nothing may be stored")
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("the mismatch is counted: %v", n)
	}
}
```

Create `internal/cache/settle_test.go`:

```go
package cache

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// Settle waits for a download in progress, until it committed, and starts
// nothing when there is none; a caller that leaves stops waiting.
func TestSettleWaitsForAFillInProgress(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	release, free := gate(t)
	g.ups["up"].handle("/files/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, body[:100<<10])
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[100<<10:])
	})
	useVerifier(t, "slow.apk", newFakeVerifier())
	id := rawID("up", "files/pkg/slow.apk")

	if waited, err := g.eng.Settle(ctx, id); waited || err != nil {
		t.Fatalf("with no download: %v, %v", waited, err)
	}
	rd := openReader(t, g, "/verified/up/slow.apk")
	eventually(t, "the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return g.eng.fills[id] != nil
	})

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if waited, err := g.eng.Settle(short, id); waited || err == nil {
		t.Fatalf("a caller that leaves: %v, %v", waited, err)
	}

	done := make(chan bool, 1)
	go func() {
		waited, _ := g.eng.Settle(ctx, id)
		done <- waited
	}()
	select {
	case <-done:
		t.Fatal("Settle returned while the download was still going")
	case <-time.After(50 * time.Millisecond):
	}
	free()
	if _, err := io.ReadAll(rd); err != nil {
		t.Fatal(err)
	}
	if !<-done {
		t.Fatal("Settle did not report the download it waited for")
	}
	if !g.held(id) {
		t.Fatal("Settle returned before the commit")
	}
	if waited, err := g.eng.Settle(ctx, id); waited || err != nil {
		t.Fatalf("after the download: %v, %v", waited, err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/ ./internal/store/`
Expected: build failure: `g.eng.Settle undefined (type *Engine has no field or method Settle)` and `unknown field ResolveVerifier in struct literal of type FileRequest`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/verifier.go`:

```go
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Verifier checks a fill's bytes where no single hash of the body can (apk
// spec §4.5, §6). The fill writes every byte of the body to it, in order, as
// they arrive, and calls Verify once after the last one: nil lets the file be
// stored, an error discards it as a hash mismatch does. Until Verify returns
// nil the readers of the fill are not handed the body's last byte.
type Verifier interface {
	io.Writer
	Verify() error
	// Name is what the sidecar's Verified records: "apk".
	Name() string
}

// errTwoResolves is what a FileRequest that sets both Resolve and
// ResolveVerifier gets: a bug of its format, refused on a hit too so that
// the format's own tests meet it.
var errTwoResolves = errors.New("cache: the request sets both Resolve and ResolveVerifier")

// resolve calls whichever of Resolve and ResolveVerifier the request sets.
// hash is "" when a verifier is returned. A ResolveVerifier that gives no
// verifier and no error is an error: the bytes would be stored as checked
// with nothing to check them, so nothing is fetched, as for a hash that does
// not read.
func (q FileRequest) resolve(ctx context.Context) (url, hash string, v Verifier, err error) {
	if q.ResolveVerifier == nil {
		url, hash, err = q.Resolve(ctx)
		return url, hash, nil, err
	}
	if url, v, err = q.ResolveVerifier(ctx); err == nil && v == nil {
		err = fmt.Errorf("cache: ResolveVerifier gave no verifier for %s", q.Key)
	}
	return url, "", v, err
}

// refused ends a fill whose bytes the format's verifier refused, from its
// Write or its Verify, exactly as a hash mismatch ends one (apk spec §4.4
// step 4, §6): the temporary file goes, the mismatch is counted, and the
// event names the verifier's reason, which no hash comparison can print.
func (e *Engine) refused(f *fill, tmp *os.File, err error) error {
	store.Discard(tmp)
	e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
	e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded: %v", f.id.Key, err)
	return fmt.Errorf("cache: hash mismatch on %s: the %s verifier refused it: %w", f.id.Key, f.src.verifier.Name(), err)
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

	// verifier is the format's check of the bytes in place of want (apk
	// spec §6); nil for none. A source has one or the other, never both.
	verifier Verifier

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
	// verified says that the bytes matched the expected hash, or that the
	// format's verifier accepted them (apk spec §6). Until then a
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
	// ResolveVerifier is Resolve for a file whose index gives no hash of the
	// whole body (apk spec §4.5, §6): it returns the URL and a Verifier that
	// the fill feeds every byte to, in order, in place of the hash check. A
	// request sets Resolve or ResolveVerifier, never both.
	ResolveVerifier func(ctx context.Context) (url string, v Verifier, err error)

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
	if q.Resolve != nil && q.ResolveVerifier != nil {
		e.log.Error("file request", "id", id.String(), "err", errTwoResolves)
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the format sets both Resolve and ResolveVerifier")
	}
	var rawurl string
	var want expected
	var verifier Verifier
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
			if rawurl, hash, verifier, err = q.resolve(r.Context()); err != nil {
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
			client: c, url: rawurl, want: want, verifier: verifier, name: q.negative, narrow: q.narrow,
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
	sum, check, verifier := sha256.New(), f.src.want.extra(), f.src.verifier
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
			if verifier != nil {
				// A Write that fails has refused the file already: nothing
				// more is read (apk spec §4.5: a file longer than the index
				// says, a control member that does not match).
				if _, verr := verifier.Write((*bufp)[:n]); verr != nil {
					return e.refused(f, tmp, verr)
				}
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
	if verifier != nil {
		if verr := verifier.Verify(); verr != nil {
			return e.refused(f, tmp, verr)
		}
	}
	f.mu.Lock()
	f.verified = true // the readers may have the last byte now, before the commit
	f.cond.Broadcast()
	f.mu.Unlock()

	m := f.src.meta
	m.URL, m.Size, m.SHA256, m.Verified = f.src.url, written, digest, f.src.want.algo
	if verifier != nil {
		m.Verified = verifier.Name()
	}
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
// readers: a hash is expected, or a format's verifier has the bytes (apk
// spec §6), and the check has not passed yet. f.mu is held.
func (f *fill) withheld() bool {
	return (f.src.want.algo != "" || f.src.verifier != nil) && !f.verified
}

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
// OCI blob or manifest, whose digest is its name), or that a format's
// verifier checks (an apk package, apk spec §6), keeps its last byte from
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

Replace `internal/cache/open.go`:

```go
package cache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
)

// ErrUnavailable is what OpenFile gives when the engine cannot keep the file
// now: a nearly full disk, a path found impossible to store, a store that
// failed. A download to memory is no answer for a file of any size, so the
// caller answers without the bytes instead; the apt format proxies the
// package file it was looking up (apt spec §4.4, "no match").
var ErrUnavailable = errors.New("cache: cannot hold the file now")

// OpenFile returns an immutable file's bytes for a format that parses the
// file before it answers (an apt index, apt spec §4.4): from the store, or
// through the same verified fill ServeFile runs, shared with concurrent
// requesters — a client of ServeFile and a lookup asking for one index at
// once cause one download. The caller closes the object.
//
// The errors are ErrNotFound (Resolve said so, or the upstream answered 404
// or 410), ErrDenied (the deny list or the pin check, as ServeFile checks
// them), ErrUnavailable (the file cannot be held now), the caller's context
// error, and any other error for an upstream or store failure: a hash
// mismatch is one of those, and it stores nothing, and so is a hash from
// Resolve that does not read as "<algo>:<hex>", which fetches nothing. A
// verifier from ResolveVerifier that refuses the bytes is a hash mismatch
// too, and wraps the verifier's error (apk spec §6).
//
// It answers no client, so nothing is counted as a request here; the
// object's access stamp is recorded, since an index that lookups read is an
// index in use (spec §6.7).
func (e *Engine) OpenFile(ctx context.Context, q FileRequest) (store.Object, *store.Meta, error) {
	// The checks of serveFile, for the same reason: an entry point that
	// trusts its caller to have checked is an entry point around them.
	names := []string{q.Package, lastSegment(q.Key)}
	if q.Kind == store.KindMetadata {
		names = append(names, strings.TrimSuffix(lastSegment(q.Key), ".metadata"))
	}
	if Denied(q.Repo, names...) {
		return nil, nil, ErrDenied
	}
	if Candidate(q.Repo, q.Upstream.Name, q.Package) == nil {
		return nil, nil, ErrDenied
	}
	id := store.ID{Repo: q.Repo.Name, Upstream: q.Upstream.Name, Key: q.Key}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return nil, nil, fmt.Errorf("cache: unknown upstream %s of %s", q.Upstream.Name, q.Repo.Name)
	}
	if q.Resolve != nil && q.ResolveVerifier != nil {
		return nil, nil, errTwoResolves
	}
	var rawurl string
	var want expected
	var verifier Verifier
	resolved := false
	// A second round only happens when an object appeared, or vanished,
	// between two looks at the store, as in serveFile.
	for round := 0; round < 3; round++ {
		obj, m, err := e.store.Open(ctx, id)
		if err == nil {
			e.stamps.Record(id, e.now())
			return obj, m, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if !resolved {
			var hash string
			if rawurl, hash, verifier, err = q.resolve(ctx); err != nil {
				return nil, nil, err
			}
			// The hash is read as serveFile reads it (npm spec §4.4): one
			// that does not read fetches nothing, since nothing could check
			// the bytes.
			if want, err = parseHash(hash); err != nil {
				e.log.Warn("file not fetched", "id", id.String(), "err", err)
				return nil, nil, err
			}
			resolved = true
		}
		if e.lowDisk.Load() || e.cannotStore(id) {
			return nil, nil, fmt.Errorf("%w: %s", ErrUnavailable, id.Key)
		}
		src := source{
			client: c, url: rawurl, want: want, verifier: verifier,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType},
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return nil, nil, err
		case f == nil:
			continue // the object is there now
		}
		// The fill runs on the engine's context: a caller that leaves stops
		// waiting, and the download goes on for the others.
		err = f.waitDone(ctx)
		f.mu.Lock()
		status := f.status
		f.mu.Unlock()
		f.release()
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.Is(err, errLocal):
			return nil, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		case err != nil:
			return nil, nil, err
		case status != http.StatusOK:
			return nil, nil, ErrNotFound // 404 or 410: download acts on no other answer
		}
		// The fill committed, or found the path impossible to store, or could
		// not keep bytes it verified (receive logs that and returns nil): only
		// the store says which. What it does not hold now cannot be held.
		obj, m, err = e.store.Open(ctx, id)
		switch {
		case err == nil:
			e.stamps.Record(id, e.now())
			return obj, m, nil
		case errors.Is(err, store.ErrNotFound):
			return nil, nil, fmt.Errorf("%w: %s was not stored", ErrUnavailable, id.Key)
		}
		return nil, nil, err
	}
	return nil, nil, fmt.Errorf("cache: %s could not be opened", id.Key)
}

// Held reports whether the store holds an object, and does nothing else: no
// Resolve, no upstream, no access stamp. The apt format asks it for each
// upstream of a repo before it reads an index (apt spec §4.4: a hit is
// served with no index read); the serve that follows records the hit's one
// stamp. A store that fails to answer holds nothing, for this question: the
// caller goes on as for a miss, and the serve meets the failure itself.
func (e *Engine) Held(ctx context.Context, id store.ID) bool {
	_, err := e.store.Stat(ctx, id)
	return err == nil
}
```

Create `internal/cache/settle.go`:

```go
package cache

import (
	"context"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Settle waits for the download of an object in progress, if there is one,
// and reports whether there was: once it returns true, the store holds what
// that download left, the committed copy or none. It starts nothing and
// joins nothing, so the fill's readers and its descriptor are not its
// concern. A caller that leaves stops waiting (false and its context's
// error), and the download goes on.
//
// The fill of a revalidated object commits after its last byte went to the
// client (streamFill), so a client that asks for a file the object lists
// can come back before the object is in the store. The apk format reads an
// index it served only from the store (apk spec §4.4) and settles its fill
// first, so that a package asked for right after its index is verified
// through that index rather than proxied.
func (e *Engine) Settle(ctx context.Context, id store.ID) (bool, error) {
	e.mu.Lock()
	f := e.fills[id]
	e.mu.Unlock()
	if f == nil {
		return false, nil
	}
	if err := f.waitDone(ctx); err != nil && ctx.Err() != nil {
		return false, err
	}
	return true, nil
}
```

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
	// format named it: sha256, sha512 or sha1 (npm spec §4.4), or the name
	// of a format's verifier, apk (apk spec §6). It is empty when the
	// format named no hash, and for an object that no file download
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/ ./internal/store/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache/engine.go internal/cache/file.go internal/cache/fill.go internal/cache/open.go internal/cache/settle.go internal/cache/settle_test.go internal/cache/verifier.go internal/cache/verifier_test.go internal/store/meta.go
git commit -m "feat(cache): a fill checks a file with a format-supplied verifier, and Settle waits for a fill in progress without starting one (apk spec §6, §12)"
```

---

### Task 2: Configuration: format apk, three presets and catalogue entries, apk.index_cache

`format: apk` is accepted, with a default `ttl` of 5 minutes (apk spec §5.2). Three presets go into the embedded defaults (`dl-cdn.alpinelinux.org`, `packages.wolfi.dev`, `apk.cgr.dev` with its Cloudflare R2 `file_hosts`), and three catalogue entries (`alpine`, `wolfi`, `chainguard`), each with its note, which exist only once listed under `repos:` (defaults spec). The top-level `apk:` block has one key, `index_cache`, a size, default `64MiB`, refused with a key-named message when it does not parse or is not positive. `file_hosts` becomes valid on apk upstreams. `config show` always writes the `apk:` block. `kissmirror init` and `kissmirror presets` pick the entries up with no code of their own, so their goldens change here.

**Files:**
- Replace: `internal/config/config.go`
- Create: `internal/config/apk.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Test: `internal/config/apk_test.go`
- Test: `internal/config/apt_test.go` (replace)
- Test: `internal/config/catalogue_test.go` (replace)
- Test: `internal/config/oci_test.go` (replace)
- Test: `internal/config/resolve_test.go` (replace)
- Test: `internal/config/starter_test.go` (replace)
- Test: `cmd/kissmirror/init_cmd_test.go` (replace)
- Test: `cmd/kissmirror/testdata/init.golden` (replace)
- Test: `cmd/kissmirror/testdata/presets.golden` (replace)

**Interfaces:**
- Consumes: `Size` and its parser, `resolveRepo`, `resolveUpstream`, `showDoc`, the catalogue of the defaults step.
- Produces: `const FormatAPK = "apk"`; `Config.APK APK`; `type APK struct{ IndexCache Size }`; `const DefaultAPKIndexCache = Size(64 << 20)`; `defaultTTL[FormatAPK] = 5m`; presets `dl-cdn.alpinelinux.org`, `packages.wolfi.dev`, `apk.cgr.dev`; catalogue entries `alpine`, `wolfi`, `chainguard`.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/apk_test.go`:

```go
package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// apkPresets are the three apk presets of the apk spec §5.1 and their URLs.
var apkPresets = map[string]string{
	"dl-cdn.alpinelinux.org": "https://dl-cdn.alpinelinux.org/alpine/",
	"packages.wolfi.dev":     "https://packages.wolfi.dev/os/",
	"apk.cgr.dev":            "https://apk.cgr.dev/chainguard/",
}

// apkFileHosts are where each apk preset's package downloads are redirected
// to: apk.cgr.dev answers them with a 303 to Cloudflare R2 (apk spec §5.1).
var apkFileHosts = map[string][]string{
	"apk.cgr.dev": {"9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com"},
}

// apkRepos are the three built-in apk repos of the apk spec §5.1, the preset
// each one proxies, and its note.
var apkRepos = map[string]struct{ preset, note string }{
	"alpine":     {"dl-cdn.alpinelinux.org", "Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)"},
	"wolfi":      {"packages.wolfi.dev", "Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi"},
	"chainguard": {"apk.cgr.dev", "Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard"},
}

// The three apk presets of the apk spec §5.1, each one in an apk repo of the
// user's own, and the default index cache.
func TestAPKPresets(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  a: { format: apk, upstreams: [ { preset: dl-cdn.alpinelinux.org } ] }
  w: { format: apk, upstreams: [ { preset: packages.wolfi.dev } ] }
  c: { format: apk, upstreams: [ { preset: apk.cgr.dev } ] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(apkPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatAPK || up.Name != up.Preset || up.URL != apkPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// Only apk.cgr.dev redirects its package downloads (§5.1), and
		// indexes are revalidated every five minutes (§5.2).
		if !slices.Equal(up.FileHosts, apkFileHosts[up.Preset]) || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.APK.IndexCache != DefaultAPKIndexCache || DefaultAPKIndexCache != 64<<20 {
		t.Errorf("apk.index_cache = %v, want 64MiB", cfg.APK.IndexCache)
	}
}

// The three built-in apk repos (apk spec §5.1) are catalogue entries: they
// exist only when listed under repos:, and each one listed bare is an apk
// repo on its preset.
func TestAPKBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:":    "data: /d\n",
		"repos: {}":    "data: /d\nrepos: {}\n",
		"debian alone": "data: /d\nrepos: { debian: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range apkRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}
	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatAPK {
			notes[e.Name] = e.Note
			preset := apkRepos[e.Name].preset
			want := append([]string{strings.Split(strings.TrimPrefix(apkPresets[preset], "https://"), "/")[0]}, apkFileHosts[preset]...)
			if hosts := e.EgressHosts(); !slices.Equal(hosts, want) {
				t.Errorf("%s: egress hosts %v", e.Name, hosts)
			}
		}
	}
	if len(notes) != len(apkRepos) {
		t.Errorf("the catalogue has %d apk entries, want %d: %v", len(notes), len(apkRepos), notes)
	}
	for repo, want := range apkRepos {
		if notes[repo] != want.note {
			t.Errorf("%s: note %q, want %q", repo, notes[repo], want.note)
		}
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatAPK ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != want.preset || r.Upstreams[0].URL != apkPresets[want.preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos:\n  alpine:\n  wolfi:\n  chainguard:\n", nil)
	if err != nil || len(cfg.Repos) != 3 {
		t.Fatalf("all three listed: %v, %v", cfg, err)
	}
}

// Every key an apk repo of the user's own takes (§5.2, §5.3): a company
// repository with auth, several upstreams with pins on paths, and the apk
// block.
func TestAPKKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
apk: { index_cache: 8MiB }
repos:
  alpine:
  acme-apk:
    format: apk
    aliases: ["/repository/apk-corp"]
    upstreams:
      - name: company
        url: https://apk.corp
        names: ["v3.24/acme/*"]
        auth: { username: ci, password_env: APK_PASSWORD }
      - { preset: dl-cdn.alpinelinux.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"APK_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APK.IndexCache != 8<<20 {
		t.Errorf("apk.index_cache = %v", cfg.APK.IndexCache)
	}
	corp := cfg.Repo("acme-apk")
	if corp == nil || corp.Format != FormatAPK || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("acme-apk: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://apk.corp/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		len(a.Names) != 1 || a.Names[0] != "v3.24/acme/*" {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
	// file_hosts: a company repository may send its package files from
	// another host, as apk.cgr.dev does (§5.1).
	cfg, err = loadString(t, "data: /d\nrepos: { corp: { format: apk, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", nil)
	if err != nil || !slices.Equal(cfg.Repo("corp").Upstreams[0].FileHosts, []string{"y"}) {
		t.Fatalf("file_hosts on apk: %v, %v", cfg, err)
	}
	cfg, err = loadString(t, "data: /d\napk: { index_cache: 1048576 }\n", nil)
	if err != nil || cfg.APK.IndexCache != 1<<20 {
		t.Fatalf("%v, %v", cfg, err)
	}
}

// config check refuses a bad apk.index_cache with a key-named message
// (acceptance 7), and the keys an apk repo does not take.
func TestAPKValidation(t *testing.T) {
	apk := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: apk\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\napk: { index_cache: 0 }\n", "apk.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\napk: { index_cache: lots }\n", "apk.index_cache: invalid size"},
		{"index_cache negative", "data: /d\napk: { index_cache: -1MiB }\n", "apk.index_cache: invalid size"},
		{"index_cache empty", "data: /d\napk: { index_cache: \"\" }\n", "apk.index_cache: invalid size"},
		{"unknown apk key", "data: /d\napk: { index: 1MiB }\n", "index"},
		{"forever on apk", apk(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"apk preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: packages.wolfi.dev } ] } }\n", "is for format"},
		{"apk preset on apt", "data: /d\nrepos: { tools: { format: apt, upstreams: [ { preset: dl-cdn.alpinelinux.org } ] } }\n", "is for format"},
		{"library_prefix on apk", apk(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"alpine as another format", "data: /d\nrepos: { alpine: { format: apt } }\n", "differs from the built-in repo alpine (apk)"},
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

// config show writes the apk block always, like apt's, so that a reload of
// its own output keeps this index cache whatever a later default is; and it
// lists the apk repos like the others.
func TestShowWritesAPK(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "apk:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\napk: { index_cache: 3MiB }\n": "apk:\n  index_cache: 3MiB\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := show(t, cfg)
		if !strings.Contains(out, want) {
			t.Fatalf("Show does not write %q:\n%s", want, out)
		}
		again, err := loadString(t, out, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.APK != cfg.APK || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("apk %+v, then %+v; %d repos, then %d", cfg.APK, again.APK, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { wolfi: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  wolfi:\n    format: apk\n", "preset: packages.wolfi.dev", "url: https://packages.wolfi.dev/os/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
```

Replace `internal/config/apt_test.go`:

```go
package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// aptPresets are the ten apt presets of the apt spec §5.1 and their URLs.
var aptPresets = map[string]string{
	"deb.debian.org":           "https://deb.debian.org/debian/",
	"deb.debian.org-security":  "https://deb.debian.org/debian-security/",
	"archive.ubuntu.com":       "http://archive.ubuntu.com/ubuntu/",
	"security.ubuntu.com":      "http://security.ubuntu.com/ubuntu/",
	"ports.ubuntu.com":         "http://ports.ubuntu.com/ubuntu-ports/",
	"download.docker.com":      "https://download.docker.com/linux/",
	"packages.microsoft.com":   "https://packages.microsoft.com/",
	"apt.postgresql.org":       "https://apt.postgresql.org/pub/repos/apt/",
	"deb.nodesource.com":       "https://deb.nodesource.com/",
	"ppa.launchpadcontent.net": "https://ppa.launchpadcontent.net/",
}

// aptRepos are the ten built-in apt repos of the apt spec §5.1 and the preset
// each one proxies.
var aptRepos = map[string]string{
	"debian":          "deb.debian.org",
	"debian-security": "deb.debian.org-security",
	"ubuntu":          "archive.ubuntu.com",
	"ubuntu-security": "security.ubuntu.com",
	"ubuntu-ports":    "ports.ubuntu.com",
	"docker-ce":       "download.docker.com",
	"microsoft":       "packages.microsoft.com",
	"postgresql":      "apt.postgresql.org",
	"nodesource":      "deb.nodesource.com",
	"ppa":             "ppa.launchpadcontent.net",
}

// The ten apt presets of the apt spec §5.1, each one in an apt repo of the
// user's own (the only repos the file lists), and the default index cache.
func TestAPTPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nrepos:\n")
	i := 0
	for preset := range aptPresets {
		fmt.Fprintf(&text, "  r%d: { format: apt, upstreams: [ { preset: %s } ] }\n", i, preset)
		i++
	}
	cfg, err := loadString(t, text.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatAPT || up.Name != up.Preset || up.URL != aptPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// No preset host redirects its package downloads (§5.1), and release
		// files are revalidated every five minutes (§5.2).
		if len(up.FileHosts) != 0 || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.APT.IndexCache != DefaultAPTIndexCache || DefaultAPTIndexCache != 64<<20 {
		t.Errorf("apt.index_cache = %v, want 64MiB", cfg.APT.IndexCache)
	}
}

// The ten built-in apt repos (apt spec §5.1) are catalogue entries: they
// exist only when listed under repos: (apt spec §10, as amended by the
// defaults first-run spec §8), and each one listed bare is an apt repo on
// its preset. Neither the demo set nor repos: {} has any of them.
func TestAPTBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:": "data: /d\n",
		"repos: {}": "data: /d\nrepos: {}\n",
		"npm alone": "data: /d\nrepos: { npm: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range aptRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}

	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatAPT {
			notes[e.Name] = e.Note
		}
	}
	if len(notes) != len(aptRepos) {
		t.Errorf("the catalogue has %d apt entries, want %d: %v", len(notes), len(aptRepos), notes)
	}

	var all strings.Builder
	all.WriteString("data: /d\nrepos:\n")
	for repo, preset := range aptRepos {
		if notes[repo] == "" {
			t.Errorf("%s: not in the catalogue, or no note", repo)
		}
		fmt.Fprintf(&all, "  %s:\n", repo)
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatAPT ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != preset || r.Upstreams[0].URL != aptPresets[preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, all.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptRepos) {
		t.Errorf("the ten listed: %s", cfg.ReposLine())
	}
}

// Every key an apt repo of the user's own takes (§5.2), the ones it refuses,
// and the apt block.
func TestAPTKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
apt: { index_cache: 8MiB }
repos:
  corp:
    format: apt
    aliases: ["/repository/apt-corp"]
    upstreams:
      - name: company
        url: https://apt.corp/ubuntu
        auth: { username: ci, password_env: APT_PASSWORD }
        file_hosts: [cdn.corp]
      - { preset: archive.ubuntu.com, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"APT_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APT.IndexCache != 8<<20 {
		t.Errorf("apt.index_cache = %v", cfg.APT.IndexCache)
	}
	corp := cfg.Repo("corp")
	if corp == nil || corp.Format != FormatAPT || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("corp: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://apt.corp/ubuntu/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		len(a.FileHosts) != 1 || a.FileHosts[0] != "cdn.corp" {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}

	// A number of bytes is a size too.
	cfg, err = loadString(t, "data: /d\napt: { index_cache: 1048576 }\n", nil)
	if err != nil || cfg.APT.IndexCache != 1<<20 {
		t.Fatalf("%v, %v", cfg, err)
	}
}

func TestAPTValidation(t *testing.T) {
	apt := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: apt\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\napt: { index_cache: 0 }\n", "apt.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\napt: { index_cache: lots }\n", "apt.index_cache: invalid size"},
		{"index_cache negative", "data: /d\napt: { index_cache: -1MiB }\n", "apt.index_cache: invalid size"},
		{"index_cache empty", "data: /d\napt: { index_cache: \"\" }\n", "apt.index_cache: invalid size"},
		{"unknown apt key", "data: /d\napt: { index: 1MiB }\n", "index"},
		// §5.3 as amended: one repo per archive, no pins.
		{"names on apt", apt(`{ name: a, url: "https://x/", names: ["acme-*"] }`), "repos.corp.upstreams[0].names: apt repos take no names; give a private archive a repo of its own"},
		{"names on a preset", apt(`{ preset: archive.ubuntu.com, names: [noble] }`), "repos.corp.upstreams[0].names: apt repos take no names"},
		{"forever on apt", apt(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"apt preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: deb.debian.org } ] } }\n", "is for format"},
		{"library_prefix on apt", apt(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"listen on apt", "data: /d\nrepos: { corp: { format: apt, listen: \":8082\", upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.corp.listen: only an oci repo"},
		{"file_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", "file_hosts only applies to pypi, npm, apt and apk repos"},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt" or "apk", not "maven"`},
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

// config show writes the apt block always, like oci and admin_ui, so that a
// reload of its own output keeps this index cache whatever a later default
// is; and it lists the apt repos like the others.
func TestShowWritesAPT(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "apt:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\napt: { index_cache: 3MiB }\n": "apt:\n  index_cache: 3MiB\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := show(t, cfg)
		if !strings.Contains(out, want) {
			t.Fatalf("Show does not write %q:\n%s", want, out)
		}
		again, err := loadString(t, out, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.APT != cfg.APT || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("apt %+v, then %+v; %d repos, then %d", cfg.APT, again.APT, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { ubuntu: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  ubuntu:\n    format: apt\n", "preset: archive.ubuntu.com", "url: http://archive.ubuntu.com/ubuntu/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
```

Replace `internal/config/catalogue_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
)

// The catalogue is defaults.yaml's catalogue:, in the order the file lists
// it, each entry with its note and its upstreams resolved through the
// presets (defaults first-run spec §2.2). Catalogue panics on invalid
// embedded defaults: this test is what proves they are not.
func TestCatalogue(t *testing.T) {
	cat := Catalogue()
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
		if e.Note == "" || strings.Contains(e.Note, "\n") {
			t.Errorf("%s: the note must be one line: %q", e.Name, e.Note)
		}
		if len(e.Upstreams) == 0 {
			t.Errorf("%s: no upstream", e.Name)
		}
		for _, u := range e.Upstreams {
			if !strings.HasSuffix(u.URL, "/") || u.Name == "" {
				t.Errorf("%s: upstream not resolved: %+v", e.Name, u)
			}
		}
	}
	want := []string{"pypi", "docker", "ghcr", "quay", "gcr", "mcr", "k8s", "ecr-public", "npm",
		"debian", "debian-security", "ubuntu", "ubuntu-security", "ubuntu-ports",
		"docker-ce", "microsoft", "postgresql", "nodesource", "ppa",
		"alpine", "wolfi", "chainguard"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("catalogue order: %v, want %v", names, want)
	}
	pypi, docker := cat[0], cat[1]
	if pypi.Format != FormatPyPI || pypi.Note != "the Python Package Index" ||
		pypi.Upstreams[0].URL != "https://pypi.org/simple/" || pypi.Upstreams[0].Preset != "pypi.org" {
		t.Errorf("pypi: %+v %+v", pypi, pypi.Upstreams[0])
	}
	if got := pypi.EgressHosts(); !reflect.DeepEqual(got, []string{"pypi.org", "files.pythonhosted.org"}) {
		t.Errorf("pypi egress hosts: %v", got)
	}
	if docker.Format != FormatOCI || docker.Note != "Docker Hub; the default repo for bare /v2/ paths" || !docker.Upstreams[0].LibraryPrefix {
		t.Errorf("docker: %+v %+v", docker, docker.Upstreams[0])
	}
	if got := docker.EgressHosts(); !reflect.DeepEqual(got, []string{"registry-1.docker.io", "production.cloudflare.docker.com"}) {
		t.Errorf("docker egress hosts: %v", got)
	}
}

// The formats are listed once each, in the order of their first entry: the
// order in which `presets` and `init` group the entries, and the list their
// errors give.
func TestCatalogueFormats(t *testing.T) {
	if got := CatalogueFormats(); !reflect.DeepEqual(got, []string{FormatPyPI, FormatOCI, FormatNPM, FormatAPT, FormatAPK}) {
		t.Errorf("formats: %v", got)
	}
	got := CatalogueFormats()
	got[0] = "changed"
	if CatalogueFormats()[0] != FormatPyPI {
		t.Error("a caller changed the formats")
	}
}

// An upstream reaches its URL's host, then its file_hosts and blob_hosts,
// each once; an entry reaches what its upstreams reach, each once.
func TestEgressHosts(t *testing.T) {
	a := &Upstream{URL: "https://a.example/simple/", FileHosts: []string{"b.example", "a.example"}, BlobHosts: []string{"c.example", "b.example"}}
	if got := a.EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example"}) {
		t.Errorf("upstream: %v", got)
	}
	b := &Upstream{URL: "https://d.example/", BlobHosts: []string{"a.example"}}
	if got := (CatalogueEntry{Upstreams: []*Upstream{a, b}}).EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example", "d.example"}) {
		t.Errorf("entry: %v", got)
	}
}

// Each call returns its own slice: a caller that sorts or trims what it got
// does not change what the next caller sees.
func TestCatalogueIsACopy(t *testing.T) {
	first := Catalogue()
	first[0] = CatalogueEntry{Name: "changed"}
	if Catalogue()[0].Name != "pypi" {
		t.Fatal("a caller changed the catalogue")
	}
}

// Every catalogue entry, listed alone by its bare name, loads and resolves to
// exactly the entry, marked built-in. A new entry is covered on the day it is
// added.
func TestEveryCatalogueEntryLoadsWhenListed(t *testing.T) {
	for _, e := range Catalogue() {
		t.Run(e.Name, func(t *testing.T) {
			text := "data: /d\nrepos:\n  " + e.Name + ":\n"
			if e.Format == FormatOCI && e.Name != "docker" {
				text += "oci: { default_repo: " + e.Name + " }\n"
			}
			cfg, err := loadString(t, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Repos) != 1 || cfg.Repos[0].Name != e.Name {
				t.Fatalf("repos: %+v", cfg.Repos)
			}
			r := cfg.Repos[0]
			if !r.Builtin || r.Format != e.Format || !reflect.DeepEqual(r.Upstreams, e.Upstreams) {
				t.Errorf("%s: builtin %v, format %q, upstreams %+v, want %+v", e.Name, r.Builtin, r.Format, r.Upstreams, e.Upstreams)
			}
		})
	}
}

// No file, a file without repos: and a file whose repos: is null (every line
// commented out) all give the demo set, pypi and docker (spec §2.1).
func TestDemoSet(t *testing.T) {
	check := func(name string, cfg *Config) {
		t.Helper()
		if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
			t.Errorf("%s: %s", name, got)
		}
		if cfg.OCI.DefaultRepo != "docker" {
			t.Errorf("%s: default_repo %q", name, cfg.OCI.DefaultRepo)
		}
	}
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	check("no file", cfg)
	for name, text := range map[string]string{
		"no repos:":   "data: /d\n",
		"null repos:": "data: /d\nrepos:\n  # pypi:\n  # ghcr:\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, cfg)
	}
}

// The user's repos: is the list of repos that exist: it replaces the demo
// set whole, and repos: {} leaves none (spec §2.1).
func TestUserReposReplaceTheDemoSet(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "tools (own)" {
		t.Errorf("repos: %s", got)
	}
	if cfg.OCI.DefaultRepo != "" {
		t.Errorf("default_repo %q with no oci repo", cfg.OCI.DefaultRepo)
	}
	cfg, err = loadString(t, "data: /d\nrepos: {}\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 || cfg.ReposLine() != "none" {
		t.Errorf("repos: {}: %+v", cfg.Repos)
	}
}

// A built-in name with fields is the catalogue's definition with those
// fields merged over it, lists replacing whole (spec §2.1).
func TestBuiltinRepoOverride(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
  ghcr:
    listen: ":8082"
    upstreams:
      - { name: mirror, url: "https://ghcr-mirror.corp/" }
      - { preset: ghcr.io, ttl: 5m }
  tools:
    format: raw
    upstreams: [ { name: a, url: "https://x/" } ]
oci: { default_repo: ghcr }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "ghcr (builtin), pypi (builtin), tools (own)" {
		t.Errorf("repos: %s", got)
	}
	ghcr := cfg.Repo("ghcr")
	if ghcr.Format != FormatOCI || ghcr.Listen != ":8082" || len(ghcr.Upstreams) != 2 {
		t.Fatalf("ghcr: %+v", ghcr)
	}
	if u := ghcr.Upstreams[1]; u.URL != "https://ghcr.io/" || !reflect.DeepEqual(u.BlobHosts, []string{"pkg-containers.githubusercontent.com"}) {
		t.Errorf("the preset upstream: %+v", u)
	}
}

// enabled: false keeps its meaning, and the names so listed are kept, sorted,
// for the dashboard (spec §5.3).
func TestDisabledRepos(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  quay: { enabled: false }
  pypi:
  tools: { enabled: false, format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  docker: { enabled: false }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
	if !reflect.DeepEqual(cfg.Disabled, []string{"docker", "quay", "tools"}) {
		t.Errorf("disabled: %v", cfg.Disabled)
	}
}

// catalogue: and builtin_repos are refused with their own sentences, not with
// the unknown-key error a strict decode would give (spec §2.2, §2.3).
func TestRemovedAndReservedKeys(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\nbuiltin_repos: false\n": "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\nbuiltin_repos: true\n":  "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\ncatalogue: { mine: { format: raw, note: x, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n": "catalogue: the built-in repo catalogue cannot be defined in a configuration file",
	} {
		_, err := loadString(t, text, nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

// note: belongs to a catalogue entry; under the user's repos: it is an
// unknown key (spec §2.2).
func TestNoteIsNotARepoKey(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { pypi: { note: mine } }\n", nil)
	if err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("got %v", err)
	}
}

// A name outside the catalogue is a new repo, which needs a format; within
// two edits of a catalogue name it is most likely that name mistyped, and
// the error says so (spec §2.1). One candidate, the closest, ties going to
// the first in catalogue order. A name the store refuses gets the hint too
// when its lower-case form is near a catalogue name; and a disabled name is
// held to the same rules, so that a typo in a repo one means to switch off
// is not silently accepted.
func TestCatalogueHint(t *testing.T) {
	cases := []struct{ text, want string }{
		{"repos: { dokcer: }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { pipy: { upstreams: [ { preset: pypi.org } ] } }", "repos.pipy: a new repo needs format and upstreams; did you mean the built-in repo pypi?"},
		{"repos: { ecr: { enabled: true } }", "repos.ecr: a new repo needs format and upstreams; did you mean the built-in repo gcr?"},
		{"repos: { xcr: { upstreams: [ { preset: gcr.io } ] } }", "; did you mean the built-in repo gcr?"},
		{"repos: { dokcer: { enabled: false } }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { Docker: }", `repos.Docker: invalid repo name "Docker" (lower-case letters, digits and '-', not starting with '-'); did you mean the built-in repo docker?`},
		{"repos: { PiPy: { enabled: false } }", "; did you mean the built-in repo pypi?"},
	}
	for _, c := range cases {
		_, err := loadString(t, "data: /d\n"+c.text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), c.want) {
			t.Errorf("%s: %v, want the suffix %q", c.text, err, c.want)
		}
	}
	// Far from every name, or with a format of its own: no hint.
	for text, want := range map[string]string{
		"repos: { tools: }":                                                 "repos.tools: a new repo needs format and upstreams",
		"repos: { tools: { enabled: false } }":                              "repos.tools: a new repo needs format and upstreams",
		"repos: { Tools: { format: raw } }":                                 `repos.Tools: invalid repo name "Tools"`,
		"repos: { dokcer: { format: raw } }":                                "repos.dokcer: at least one upstream is required",
		"repos: { internal-pypi: { upstreams: [ { preset: pypi.org } ] } }": "repos.internal-pypi: a new repo needs format and upstreams",
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q without a hint", text, err, want)
		}
	}
}

// A built-in name keeps its format. An entry that changes it is a repo of
// one's own under a name that is taken, and the error says that, rather
// than complaining about the catalogue's upstreams, which the user never
// wrote.
func TestBuiltinRepoKeepsItsFormat(t *testing.T) {
	for text, want := range map[string]string{
		"repos: { pypi: { format: raw } }":                  "repos.pypi: format raw differs from the built-in repo pypi (pypi); give your own repo another name",
		"repos: { quay: { format: pypi, enabled: false } }": "repos.quay: format pypi differs from the built-in repo quay (oci); give your own repo another name",
		// An empty format is not another format: it is the ordinary
		// invalid-format error, without an empty name in the sentence.
		`repos: { pypi: { format: "" } }`: `repos.pypi: format must be "pypi", "raw", "oci", "npm", "apt" or "apk", not ""`,
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
	for _, text := range []string{"repos: { pypi: { format: pypi } }", "repos: { ghcr: { format: oci, enabled: false } }"} {
		if _, err := loadString(t, "data: /d\n"+text+"\n", nil); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// repos: holds the names as keys. A list of names is the likely slip now
// that a bare name is how a built-in repo is listed, and it is told so in
// those words rather than in the decoder's (spec §2.1).
func TestReposMustBeAMapping(t *testing.T) {
	for _, text := range []string{"repos: [pypi, docker]", "repos:\n  - pypi\n  - docker", "repos: pypi"} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), ": repos: list each repo as a key (pypi:, docker:), not as a list") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"docker", "docker", 0}, {"dokcer", "docker", 2}, {"pipy", "pypi", 2},
		{"gcr", "ghcr", 1}, {"", "abc", 3}, {"k8s", "ecr-public", 10},
	} {
		if got := editDistance(c.a, c.b); got != c.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// ReposLine is the start-up line's list (spec §5.4).
func TestReposLine(t *testing.T) {
	cfg := &Config{Repos: []*Repo{{Name: "a", Builtin: true}, {Name: "b"}}}
	if got := cfg.ReposLine(); got != "a (builtin), b (own)" {
		t.Errorf("got %q", got)
	}
	if got := (&Config{}).ReposLine(); got != "none" {
		t.Errorf("no repo: %q", got)
	}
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
// carries its registry, all present once listed by name (defaults first-run
// spec §2.1), with docker as the repo that owns bare /v2/<name>.
func TestBuiltinOCIRepos(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: , docker: , ghcr: , quay: , gcr: , mcr: , k8s: , ecr-public: }\n", nil)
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
		if !repo.Builtin || repo.Format != FormatOCI || len(repo.Upstreams) != 1 || repo.Listen != "" || len(repo.Aliases) != 0 {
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
	if len(cfg.Repos) != len(want)+1 {
		t.Errorf("repos: %d, want the seven oci repos and pypi", len(cfg.Repos))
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

// A file that lists no oci repo, or lists them all disabled, has none, and an
// instance without one needs no default: bare /v2/<name> then has no owner
// and answers 404.
func TestDefaultRepoWithoutOCIRepos(t *testing.T) {
	for name, text := range map[string]string{
		"no repo":    "data: /d\nrepos: {}\n",
		"pypi alone": "data: /d\nrepos: { pypi: }\n",
		"every oci repo off": "data: /d\nrepos: { docker: { enabled: false }, ghcr: { enabled: false }, quay: { enabled: false }, " +
			"gcr: { enabled: false }, mcr: { enabled: false }, k8s: { enabled: false }, ecr-public: { enabled: false } }\n",
		"explicitly empty": "data: /d\nrepos: {}\noci: { default_repo: \"\" }\n",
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
	cfg, err := loadString(t, "data: /d\noci: { default_repo: ghcr }\nrepos: { docker: { enabled: false }, ghcr: }\n", nil)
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
	// alias gives the built-in pypi repo one alias, written as YAML, beside
	// the built-in docker repo.
	alias := func(a string) string {
		return "data: /d\nrepos: { docker: , pypi: { aliases: [" + a + "] } }\n"
	}
	cases := []struct{ name, yaml, want string }{
		// oci.default_repo
		{"default repo unknown", "data: /d\noci: { default_repo: nope }\n", `oci.default_repo: "nope" is not an enabled oci repo`},
		{"default repo not oci", "data: /d\noci: { default_repo: pypi }\n", `oci.default_repo: "pypi" is not an enabled oci repo`},
		{"default repo disabled", "data: /d\nrepos: { docker: { enabled: false }, ghcr: }\n", "oci.default_repo: required while an oci repo is enabled"},
		{"default repo not listed", "data: /d\nrepos: { ghcr: }\n", "oci.default_repo: required while an oci repo is enabled; name the repo that serves bare /v2/<name>, such as ghcr"},
		{"default repo empty with oci repos", "data: /d\noci: { default_repo: \"\" }\n", "oci.default_repo: required"},
		{"default repo missing with an own oci repo alone", oci(""), "oci.default_repo: required while an oci repo is enabled"},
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
		{"file_hosts on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, file_hosts: [cdn] } ] } }\n", "file_hosts only applies to pypi, npm, apt and apk repos"},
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

// With one oci repo of the user's own and docker not listed, the built-in
// default names a repo that does not exist. The user never wrote it, so the
// start says what is missing and names a repo that could be it, instead of
// refusing a key the file does not hold (OCI spec §5.2).
func TestDefaultRepoRequiredForOwnOCIRepos(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos:\n  hub:\n    format: oci\n    upstreams: [ { name: a, url: \"https://r.example/\" } ]\n", nil)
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
  docker:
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
		{"empty repo", "data: /d\nrepos: { tools: ~ }\n", "repos.tools: a new repo needs format and upstreams"},
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.tools: a new repo needs format and upstreams"},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt" or "apk"`},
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

Replace `internal/config/starter_test.go`:

```go
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// loadStarter loads what RenderStarter wrote, with serve's validation.
func loadStarter(t *testing.T, text []byte) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path})
	if err != nil {
		t.Fatalf("the starter does not load: %v\n%s", err, text)
	}
	return cfg
}

// The starter always loads, and resolves to exactly what was selected: for
// every format, every catalogue name and all (defaults first-run spec §4).
// The cases come from the catalogue, so a new entry is covered on the day it
// is added.
func TestEveryStarterLoads(t *testing.T) {
	cat := Catalogue()
	want := map[string][]string{"all": nil}
	for _, e := range cat {
		want[e.Format] = append(want[e.Format], e.Name)
		want["all"] = append(want["all"], e.Name)
	}
	// A name that is also a format (pypi) selects the format.
	for _, e := range cat {
		if _, ok := want[e.Name]; !ok {
			want[e.Name] = []string{e.Name}
		}
	}
	// Mixed items, in any order, repeats counted once.
	want["ghcr,pypi,ghcr"] = []string{"pypi", "ghcr"}
	for item, names := range want {
		t.Run(item, func(t *testing.T) {
			sel, err := SelectStarter(strings.Split(item, ","))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sel.Names, names) {
				t.Fatalf("selected %v, want %v", sel.Names, names)
			}
			cfg := loadStarter(t, RenderStarter(sel, "kissmirror init --formats "+item, "dev"))
			var got []string
			for _, r := range cfg.Repos {
				if !r.Builtin {
					t.Errorf("%s is not built-in", r.Name)
				}
				got = append(got, r.Name)
			}
			wantSorted := slices.Sorted(slices.Values(names))
			if !reflect.DeepEqual(got, wantSorted) {
				t.Errorf("repos %v, want %v", got, wantSorted)
			}
		})
	}
}

// No --formats is the demo set.
func TestStarterDefaultSelection(t *testing.T) {
	sel, err := SelectStarter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sel.Names, []string{"pypi", "docker"}) || sel.All {
		t.Fatalf("got %+v", sel)
	}
}

// The file's shape (spec §4): the header, every catalogue entry under its
// format, selected or commented out, the notes aligned, and oci.default_repo
// when an oci selection leaves docker out.
func TestStarterShape(t *testing.T) {
	sel, err := SelectStarter([]string{"pypi", "ghcr", "quay"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats pypi,ghcr,quay", "1.2.3"))
	lines := strings.Split(out, "\n")
	if lines[0] != "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr,quay` (kissmirror 1.2.3)." {
		t.Errorf("header: %q", lines[0])
	}
	for _, want := range []string{
		"\nrepos:\n  # pypi\n  pypi:", "\n  # oci\n  # docker:", "\n  ghcr:", "\n  quay:", "\n  # k8s:",
		"\noci: { default_repo: ghcr }\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the starter lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "all ") {
		t.Errorf("a warning without all:\n%s", out)
	}
	// Every note starts in the same column.
	col := -1
	for _, l := range lines {
		i := strings.Index(l, ":  ")
		if !strings.HasPrefix(l, "  ") || i < 0 {
			continue
		}
		c := i + strings.Index(l[i:], "#")
		if col < 0 {
			col = c
		} else if c != col {
			t.Errorf("the note of %q starts at %d, not %d", l, c, col)
		}
	}
	if col < 0 {
		t.Fatalf("no note found:\n%s", out)
	}
}

// With docker selected, it owns bare /v2/ as the defaults say, and the file
// does not repeat it.
func TestStarterWithDockerWritesNoDefaultRepo(t *testing.T) {
	sel, _ := SelectStarter([]string{"oci"})
	if out := string(RenderStarter(sel, "kissmirror init --formats oci", "dev")); strings.Contains(out, "default_repo") {
		t.Errorf("default_repo written with docker selected:\n%s", out)
	}
}

// all carries the warning, as a comment above repos: (cmd prints it on
// stderr too).
func TestStarterAll(t *testing.T) {
	sel, err := SelectStarter([]string{"oci", "all"})
	if err != nil {
		t.Fatal(err)
	}
	if !sel.All || len(sel.Names) != len(Catalogue()) {
		t.Fatalf("got %+v", sel)
	}
	warning := StarterAllWarning()
	if want := fmt.Sprintf("all %d built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.", len(Catalogue())); warning != want {
		t.Errorf("warning %q, want %q", warning, want)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats oci,all", "dev"))
	if !strings.Contains(out, "\n# "+warning+"\nrepos:\n") {
		t.Errorf("the warning is not above repos::\n%s", out)
	}
}

// An unknown item, an empty item or an empty list is refused with the valid
// names.
func TestSelectStarterErrors(t *testing.T) {
	for _, items := range [][]string{{}, {""}, {"pypi", ""}, {"npn"}, {"pypi", "Docker"}} {
		_, err := SelectStarter(items)
		if err == nil {
			t.Errorf("%q: want an error", items)
			continue
		}
		for _, want := range []string{
			"formats: pypi, oci, npm, apt, apk;",
			"repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, " +
				"ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard;",
			"or all",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q lacks %q", items, err, want)
			}
		}
	}
}
```

Replace `cmd/kissmirror/init_cmd_test.go`:

```go
package main

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// Without --formats, init prints the demo set's starter on stdout and nothing
// else (defaults first-run spec §4); the file loads as serve would load it.
func TestInit(t *testing.T) {
	code, out, errs := runCLI("init")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	golden(t, "init.golden", out)
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// The header names the command that was run, in a form that runs again.
func TestInitHeader(t *testing.T) {
	// However the list was spelt, the header gives it in the one form that
	// can be pasted back: items trimmed, joined by commas, nothing to quote.
	for _, args := range [][]string{{"--formats", "pypi,ghcr"}, {"--formats", "pypi, ghcr"}, {"--formats= pypi ,ghcr "}} {
		code, out, _ := runCLI(append([]string{"init"}, args...)...)
		if code != 0 || !strings.HasPrefix(out, "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr` (kissmirror dev).\n") {
			t.Fatalf("%q: code %d:\n%s", args, code, out)
		}
		if !strings.Contains(out, "\n  ghcr:") || !strings.Contains(out, "\noci: { default_repo: ghcr }\n") {
			t.Errorf("%q: the selection:\n%s", args, out)
		}
	}
}

// all warns on stderr and in the file.
func TestInitAll(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "all")
	warning := config.StarterAllWarning()
	if code != 0 || errs != "kissmirror: "+warning+"\n" || !strings.Contains(out, "# "+warning+"\nrepos:\n") {
		t.Fatalf("code %d, stderr %q:\n%s", code, errs, out)
	}
}

// An unknown item or an empty list: exit 2, the valid names on stderr,
// nothing on stdout.
func TestInitErrors(t *testing.T) {
	for _, args := range [][]string{
		{"init", "--formats", "npn"}, {"init", "--formats", ""}, {"init", "--formats=pypi,"},
	} {
		code, out, errs := runCLI(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk;") ||
			!strings.Contains(errs, "repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard;") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{{"init", "extra"}, {"init", "--nope"}} {
		if code, out, _ := runCLI(args...); code != 2 || out != "" {
			t.Errorf("%v: code %d, stdout %q", args, code, out)
		}
	}
}
```

Replace `cmd/kissmirror/testdata/init.golden`:

```
# KissMirror configuration, written by `kissmirror init` (kissmirror dev).
# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.
# A repo exists once it is listed under repos:; remove the # in front of a name to add it.
listen: ":8080"
data: /var/lib/kissmirror
repos:
  # pypi
  pypi:               # the Python Package Index
  # oci
  docker:             # Docker Hub; the default repo for bare /v2/ paths
  # ghcr:             # GitHub Container Registry
  # quay:             # Red Hat Quay (quay.io)
  # gcr:              # Google Container Registry (gcr.io)
  # mcr:              # Microsoft Container Registry
  # k8s:              # Kubernetes images (registry.k8s.io)
  # ecr-public:       # Amazon ECR Public Gallery
  # npm
  # npm:              # the public npm registry
  # apt
  # debian:           # the Debian archive, every architecture
  # debian-security:  # Debian security updates
  # ubuntu:           # Ubuntu amd64 and i386 (release, updates, backports)
  # ubuntu-security:  # Ubuntu amd64 and i386 security updates
  # ubuntu-ports:     # Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
  # docker-ce:        # Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
  # microsoft:        # Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
  # postgresql:       # PostgreSQL (PGDG), suites <codename>-pgdg
  # nodesource:       # NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
  # ppa:              # any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
  # apk
  # alpine:           # Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
  # wolfi:            # Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
  # chainguard:       # Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
```

Replace `cmd/kissmirror/testdata/presets.golden`:

```
FORMAT  REPO             UPSTREAM                                   EGRESS HOSTS                                                           NOTE
pypi    pypi             https://pypi.org/simple/                   pypi.org files.pythonhosted.org                                        the Python Package Index
oci     docker           https://registry-1.docker.io/              registry-1.docker.io production.cloudflare.docker.com                  Docker Hub; the default repo for bare /v2/ paths
oci     ghcr             https://ghcr.io/                           ghcr.io pkg-containers.githubusercontent.com                           GitHub Container Registry
oci     quay             https://quay.io/                           quay.io                                                                Red Hat Quay (quay.io)
oci     gcr              https://gcr.io/                            gcr.io storage.googleapis.com                                          Google Container Registry (gcr.io)
oci     mcr              https://mcr.microsoft.com/                 mcr.microsoft.com                                                      Microsoft Container Registry
oci     k8s              https://registry.k8s.io/                   registry.k8s.io                                                        Kubernetes images (registry.k8s.io)
oci     ecr-public       https://public.ecr.aws/                    public.ecr.aws                                                         Amazon ECR Public Gallery
npm     npm              https://registry.npmjs.org/                registry.npmjs.org                                                     the public npm registry
apt     debian           https://deb.debian.org/debian/             deb.debian.org                                                         the Debian archive, every architecture
apt     debian-security  https://deb.debian.org/debian-security/    deb.debian.org                                                         Debian security updates
apt     ubuntu           http://archive.ubuntu.com/ubuntu/          archive.ubuntu.com                                                     Ubuntu amd64 and i386 (release, updates, backports)
apt     ubuntu-security  http://security.ubuntu.com/ubuntu/         security.ubuntu.com                                                    Ubuntu amd64 and i386 security updates
apt     ubuntu-ports     http://ports.ubuntu.com/ubuntu-ports/      ports.ubuntu.com                                                       Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
apt     docker-ce        https://download.docker.com/linux/         download.docker.com                                                    Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
apt     microsoft        https://packages.microsoft.com/            packages.microsoft.com                                                 Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
apt     postgresql       https://apt.postgresql.org/pub/repos/apt/  apt.postgresql.org                                                     PostgreSQL (PGDG), suites <codename>-pgdg
apt     nodesource       https://deb.nodesource.com/                deb.nodesource.com                                                     NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
apt     ppa              https://ppa.launchpadcontent.net/          ppa.launchpadcontent.net                                               any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
apk     alpine           https://dl-cdn.alpinelinux.org/alpine/     dl-cdn.alpinelinux.org                                                 Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
apk     wolfi            https://packages.wolfi.dev/os/             packages.wolfi.dev                                                     Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
apk     chainguard       https://apk.cgr.dev/chainguard/            apk.cgr.dev 9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com  Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: build failure: `undefined: FormatAPK` and `cfg.APK undefined`; `TestInit` and `TestPresets` differ from their goldens.

- [ ] **Step 3: Write the implementation**

Replace `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
	FormatOCI  = "oci"
	FormatNPM  = "npm"
	FormatAPT  = "apt"
	FormatAPK  = "apk"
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
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	// TrustedProxies is the list of networks whose X-Forwarded-* headers are
	// believed, as it was written. Empty — the default — trusts nobody.
	// SetTrustedProxies is what fills it, because the parsed form beside it
	// has to stay in step.
	TrustedProxies []string
	Repos          []*Repo // enabled repos only, sorted by name
	// Disabled names the repos the file lists with `enabled: false`, sorted:
	// the dashboard tells an operator how to switch a built-in one back on
	// (defaults first-run spec §5.3).
	Disabled []string
	// OCI holds the format-wide settings of the OCI spec §5.2.
	OCI OCI
	// AdminUI is the admin web UI of the step-3 spec (§4): off unless a
	// password is configured.
	AdminUI AdminUI
	// APT holds the format-wide settings of the apt spec §5.2.
	APT APT
	// APK holds the format-wide settings of the apk spec §5.2.
	APK APK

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

// ReposLine is the start-up log's list of the active repos, in Repos order,
// each marked builtin or own (defaults first-run spec §5.4):
// "pypi (builtin), internal-raw (own)". "none" when there is no repo.
func (c *Config) ReposLine() string {
	if len(c.Repos) == 0 {
		return "none"
	}
	parts := make([]string, len(c.Repos))
	for i, r := range c.Repos {
		kind := "own"
		if r.Builtin {
			kind = "builtin"
		}
		parts[i] = r.Name + " (" + kind + ")"
	}
	return strings.Join(parts, ", ")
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
	Name string `yaml:"-"`
	// Builtin says that the name is a catalogue entry and the definition
	// came from it, overridden or not (defaults first-run spec §2.1).
	Builtin bool   `yaml:"-"`
	Format  string `yaml:"format"`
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

Create `internal/config/apk.go`:

```go
package config

import (
	"errors"
	"fmt"
)

// DefaultAPKIndexCache is apk.index_cache when the file does not set it
// (apk spec §5.2).
const DefaultAPKIndexCache = Size(64 << 20)

// APK holds the format-wide settings of the apk spec §5.2.
type APK struct {
	// IndexCache bounds the parsed APKINDEX tables kept in memory (apk spec
	// §4.4), counted as the bytes of their entries: the process takes two to
	// three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawAPK is the `apk` block as written. The size is decoded as text and
// parsed in resolveAPK, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawAPK struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveAPK checks the `apk` block (apk spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveAPK(raw rawAPK) (APK, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return APK{}, fmt.Errorf("apk.index_cache: %w", err)
	case size <= 0:
		return APK{}, errors.New("apk.index_cache: must be positive (the memory kept for parsed APKINDEX tables, such as 64MiB)")
	}
	return APK{IndexCache: size}, nil
}
```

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
	APT            rawAPT               `yaml:"apt"`
	APK            rawAPK               `yaml:"apk"`

	// userDefaultRepo says whether the user's own file sets
	// oci.default_repo. The built-in value names the built-in docker repo,
	// and an instance whose oci repos are all off must not fail on a default
	// it never wrote (OCI spec §5.2); a value the user wrote is always
	// checked. load sets it, from the user's text before the merge.
	userDefaultRepo bool

	// catalogue is the names of the built-in repo catalogue, in its order: a
	// repo of that name is built-in, and a new name close to one gets a hint.
	// load sets it, from the embedded defaults.
	catalogue []string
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
	// apt revalidates only its release files (InRelease) and the files
	// beside the archive; everything under InRelease is content-addressed
	// (apt spec §5.2).
	FormatAPT: {D: 5 * time.Minute},
	// apk revalidates its APKINDEX files and the files beside the
	// repositories; package files are immutable (apk spec §5.2).
	FormatAPK: {D: 5 * time.Minute},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain,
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
	if cfg.APT, err = resolveAPT(raw.APT); err != nil {
		return nil, err
	}
	if cfg.APK, err = resolveAPK(raw.APK); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		// A name the store refuses (Docker:) may still be a built-in one
		// with a capital: the hint compares its lower-case form.
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w%s", name, err, catalogueHint(strings.ToLower(name), raw.catalogue))
		}
		// A built-in name has been given its entry's definition by now; any
		// other name is a repo of one's own, which says its format. Checked
		// before enabled: false, so that a mistyped name one means to switch
		// off is not accepted in silence.
		builtin := slices.Contains(raw.catalogue, name)
		if !builtin && (rr == nil || rr.Format == "") {
			return nil, fmt.Errorf("repos.%s: a new repo needs format and upstreams%s", name, catalogueHint(name, raw.catalogue))
		}
		if rr.Enabled != nil && !*rr.Enabled {
			cfg.Disabled = append(cfg.Disabled, name)
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		repo.Builtin = builtin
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
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, rr.Format)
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
	// §5.2); a private apt archive may send its package files from another
	// host too (apt spec §5.2), and apk.cgr.dev sends its package files
	// from Cloudflare R2 (apk spec §5.1). The egress fence needs the list for
	// all.
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM && format != FormatAPT && format != FormatAPK {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi, npm, apt and apk repos", where)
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
	if err := checkAPTNames(where, format, u.Names); err != nil {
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
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string `yaml:"trusted_proxies"`
	Log            Log      `yaml:"log"`
	Egress         Egress   `yaml:"egress"`
	Cleanup        Cleanup  `yaml:"cleanup"`
	// APT is written always, like OCI and AdminUI below and for the same
	// reason: a reload of Show's own output keeps this index cache, not a
	// later default (apt spec §5.2).
	APT APT `yaml:"apt"`
	// APK is written always, for the same reason (apk spec §5.2).
	APK APK `yaml:"apk"`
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
// in full under repos:, which is the whole list of repos a file has, so
// loading it gives this same configuration whatever the catalogue of a later
// version (defaults first-run spec §2.5). Secrets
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
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, OCI: c.OCI, AdminUI: c.AdminUI, Repos: repos,
		APT: c.APT,
		APK: c.APK,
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
  # apt archives (apt spec §5.1): one preset per host a sources file names.
  # ttl is the freshness of InRelease and of the files beside the archive;
  # everything InRelease names is content-addressed. None of these hosts
  # redirects package downloads, so none has file_hosts. Ubuntu's archives
  # are plain HTTP: their mirror rotation serves HTTPS unevenly, and
  # integrity rests on the signed InRelease, as it does for apt itself.
  deb.debian.org:
    format: apt
    url: https://deb.debian.org/debian/
    ttl: 5m
  deb.debian.org-security:
    format: apt
    url: https://deb.debian.org/debian-security/
    ttl: 5m
  archive.ubuntu.com:
    format: apt
    url: http://archive.ubuntu.com/ubuntu/
    ttl: 5m
  security.ubuntu.com:
    format: apt
    url: http://security.ubuntu.com/ubuntu/
    ttl: 5m
  ports.ubuntu.com:
    format: apt
    url: http://ports.ubuntu.com/ubuntu-ports/
    ttl: 5m
  download.docker.com:
    format: apt
    url: https://download.docker.com/linux/
    ttl: 5m
  packages.microsoft.com:
    format: apt
    url: https://packages.microsoft.com/
    ttl: 5m
  apt.postgresql.org:
    format: apt
    url: https://apt.postgresql.org/pub/repos/apt/
    ttl: 5m
  deb.nodesource.com:
    format: apt
    url: https://deb.nodesource.com/
    ttl: 5m
  ppa.launchpadcontent.net:
    format: apt
    url: https://ppa.launchpadcontent.net/
    ttl: 5m
  # apk repositories (apk spec §5.1). ttl is the freshness of APKINDEX.tar.gz
  # and of the files beside the repositories; package files are immutable,
  # and verified through the index the mirror served. dl-cdn.alpinelinux.org
  # and packages.wolfi.dev serve package downloads themselves; apk.cgr.dev
  # answers them with a 303 to Cloudflare R2, the file_hosts an egress
  # firewall must allow.
  dl-cdn.alpinelinux.org:
    format: apk
    url: https://dl-cdn.alpinelinux.org/alpine/
    ttl: 5m
  packages.wolfi.dev:
    format: apk
    url: https://packages.wolfi.dev/os/
    ttl: 5m
  apk.cgr.dev:
    format: apk
    url: https://apk.cgr.dev/chainguard/
    ttl: 5m
    file_hosts: [9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com]

# The built-in repo catalogue (defaults first-run spec §2.2): the tested
# definition of each built-in repo. A catalogue entry exists on an instance
# only once its name is listed under repos:, so that an upgrade which adds an
# entry never opens a new path to the internet on its own. note is the one
# line `kissmirror presets`, `kissmirror init` and the dashboard print; it is
# not a repo setting. Names are frozen once released, because they appear in
# client URLs and in users' files. A configuration file cannot define this key.
catalogue:
  pypi:
    format: pypi
    note: the Python Package Index
    upstreams:
      - preset: pypi.org
  docker:
    format: oci
    note: Docker Hub; the default repo for bare /v2/ paths
    upstreams:
      - preset: docker.io
  ghcr:
    format: oci
    note: GitHub Container Registry
    upstreams:
      - preset: ghcr.io
  quay:
    format: oci
    note: Red Hat Quay (quay.io)
    upstreams:
      - preset: quay.io
  gcr:
    format: oci
    note: Google Container Registry (gcr.io)
    upstreams:
      - preset: gcr.io
  mcr:
    format: oci
    note: Microsoft Container Registry
    upstreams:
      - preset: mcr.microsoft.com
  k8s:
    format: oci
    note: Kubernetes images (registry.k8s.io)
    upstreams:
      - preset: registry.k8s.io
  ecr-public:
    format: oci
    note: Amazon ECR Public Gallery
    upstreams:
      - preset: public.ecr.aws
  npm:
    format: npm
    note: the public npm registry
    upstreams:
      - preset: registry.npmjs.org
  # apt archives (apt spec §5.1): one repo per host a sources file names, so
  # that a guide rewrites a host and a path and nothing else. Where a client
  # points at more than <mirror>/<repo>, the note says the path (the spec's
  # table), since presets and the dashboard are where a user reads it.
  debian:
    format: apt
    note: the Debian archive, every architecture
    upstreams:
      - preset: deb.debian.org
  debian-security:
    format: apt
    note: Debian security updates
    upstreams:
      - preset: deb.debian.org-security
  ubuntu:
    format: apt
    note: Ubuntu amd64 and i386 (release, updates, backports)
    upstreams:
      - preset: archive.ubuntu.com
  ubuntu-security:
    format: apt
    note: Ubuntu amd64 and i386 security updates
    upstreams:
      - preset: security.ubuntu.com
  ubuntu-ports:
    format: apt
    note: Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
    upstreams:
      - preset: ports.ubuntu.com
  docker-ce:
    format: apt
    note: Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
    upstreams:
      - preset: download.docker.com
  microsoft:
    format: apt
    note: Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
    upstreams:
      - preset: packages.microsoft.com
  postgresql:
    format: apt
    note: PostgreSQL (PGDG), suites <codename>-pgdg
    upstreams:
      - preset: apt.postgresql.org
  nodesource:
    format: apt
    note: NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
    upstreams:
      - preset: deb.nodesource.com
  ppa:
    format: apt
    note: any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
    upstreams:
      - preset: ppa.launchpadcontent.net
  # apk repositories (apk spec §5.1): one repo per upstream, since signed
  # indexes cannot be merged. Where a client points at more than
  # <mirror>/<repo>, the note says the path.
  alpine:
    format: apk
    note: Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
    upstreams:
      - preset: dl-cdn.alpinelinux.org
  wolfi:
    format: apk
    note: Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
    upstreams:
      - preset: packages.wolfi.dev
  chainguard:
    format: apk
    note: Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
    upstreams:
      - preset: apk.cgr.dev

# The repos of an instance with no configuration file, or with a file that
# has no repos: of its own: a working demo. A user's repos: replaces this map
# whole; a bare catalogue name there takes the entry above.
repos:
  pypi:
  docker:

# The oci repo that owns bare /v2/<name>, which is what dockerd's
# registry-mirrors sends (OCI spec §4.1, rule 2). When docker is not listed,
# this value counts as unset (defaults first-run spec §2.4).
oci:
  default_repo: docker

# The memory kept for the Packages and Sources indexes a package lookup has
# parsed (apt spec §4.4, §5.2), counted as the bytes of their entries, a
# path and a hash each: about 400 000 entries. The process takes two to three
# times that. An index larger than the whole of it is read up to it only, and
# the files it lists past that point are proxied, not cached.
apt:
  index_cache: 64MiB

# The memory kept for the APKINDEX tables a package lookup has parsed (apk
# spec §4.4, §5.2), counted as the bytes of their entries: Wolfi's index of
# about 112 000 packages costs about 10 MB. The process takes two to three
# times that. An index larger than the whole of it is not a lookup source at
# all: every file it lists is proxied, not cached, with a warning event,
# until index_cache is raised past it or the index shrinks.
apk:
  index_cache: 64MiB
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/init_cmd_test.go cmd/kissmirror/testdata/init.golden cmd/kissmirror/testdata/presets.golden internal/config/apk.go internal/config/apk_test.go internal/config/apt_test.go internal/config/catalogue_test.go internal/config/config.go internal/config/defaults.yaml internal/config/oci_test.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/show.go internal/config/starter_test.go
git commit -m "feat(config): format apk, three presets and catalogue entries (alpine, wolfi, chainguard), apk.index_cache, file_hosts on apk upstreams, show writes apk"
```

---

### Task 3: Format apk: the index reader and the verifier

The pure parts of the format, with no engine in sight. `parseIndex` reads an `APKINDEX.tar.gz` (a signature member with one or more `.SIGN.*` entries, or none, then the tar holding `DESCRIPTION` and `APKINDEX`) into a table from file name `<P>-<V>.apk` to size and `Q1` SHA-1, bounded by the `apk.index_cache` budget and a text bound; a stanza without `S` or with another checksum form is left out and counted (apk spec §4.3). `newVerifier(size, q1)` is the `cache.Verifier` of §4.5: it counts the bytes, inflates only the head (optional signature members, at most 8, then the control member, 1 MiB each) to find where the control member ends and read `datahash`, compares the control member's SHA-1 with `Q1`, and hashes every byte after it raw against `datahash`. Test helpers in `build_test.go` build real packages and indexes in both forms (Alpine signed, Wolfi unsigned); the fuzz tests run the reader and the verifier on arbitrary bytes.

**Files:**
- Create: `internal/format/apk/index.go`
- Create: `internal/format/apk/verify.go`
- Test: `internal/format/apk/build_test.go`
- Test: `internal/format/apk/index_test.go`
- Test: `internal/format/apk/verify_test.go`
- Test: `internal/format/apk/fuzz_test.go`

**Interfaces:**
- Consumes: `cache.Verifier` (Task 1).
- Produces (unexported, used by Task 5): `type entry struct{…}`, `type table map[string]entry`, `entryCost`; `parseIndex(rd io.Reader, cost, budget int64) (table, int64, int, error)`, `indexTextBound(budget)`, `errNoAPKINDEX`, `errIndexTextBound`; `newVerifier(size int64, sum [20]byte) *verifier`, `verifierName = "apk"`, `parseQ1(c string) ([20]byte, bool)`, `maxSignatures`, `maxMemberInflated`, `maxHead`. Fuzz targets `FuzzAPKIndex`, `FuzzAPKVerify`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apk/build_test.go`:

```go
package apk

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// ---- apk files, built in Go ----
//
// The format never verifies a signature (apk spec §2), so the signature
// members below hold a fake one: what is under test is the framing and the
// checksums, which a real signature would not change. The layouts are the
// ones checked on the live upstreams on 2026-09-25: an Alpine package is a
// signature member, a control member and a data member; a Wolfi package has
// no signature member; an index is a signature member and a member with
// DESCRIPTION and APKINDEX.

// tarFile is one entry of a test tar.
type tarFile struct{ name, body string }

// tarStream writes entries as abuild does: a tar with no end-of-archive
// blocks, so that members concatenate into one tar stream.
func tarStream(t testing.TB, files ...tarFile) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Flush(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gz compresses one gzip member.
func gz(t testing.TB, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// pkg describes a test package.
type pkg struct {
	name, version, arch string
	body                string // the data member's one file
	// unsigned leaves the signature member out, as Wolfi publishes.
	unsigned bool
	// noDatahash writes a .PKGINFO without datahash (apk-tools before 2.4).
	noDatahash bool
	// datahash overrides the datahash written in .PKGINFO.
	datahash string
	// control adds entries to the control member.
	control []tarFile
}

func (p pkg) file() string { return p.name + "-" + p.version + ".apk" }

// built is a package file and the parts an index entry is made of.
type built struct {
	bytes   []byte
	control []byte // the control member's compressed bytes
	data    []byte // the data member's compressed bytes
}

// q1 is the index's checksum of the package: Q1 and the base64 of the SHA-1
// of its control member.
func (b built) q1() string {
	s := sha1.Sum(b.control)
	return "Q1" + base64.StdEncoding.EncodeToString(s[:])
}

func (b built) sum() [20]byte { return sha1.Sum(b.control) }

func (p pkg) build(t testing.TB) built {
	t.Helper()
	data := gz(t, tarStream(t, tarFile{"usr/share/" + p.name + "/README", p.body}))
	ds := sha256.Sum256(data)
	dh := hex.EncodeToString(ds[:])
	if p.datahash != "" {
		dh = p.datahash
	}
	info := fmt.Sprintf("# Generated by abuild\npkgname = %s\npkgver = %s\narch = %s\nsize = %d\n", p.name, p.version, p.arch, len(p.body))
	if !p.noDatahash {
		info += "datahash = " + dh + "\n"
	}
	control := gz(t, tarStream(t, append([]tarFile{{".PKGINFO", info}}, p.control...)...))
	var out []byte
	if !p.unsigned {
		out = append(out, gz(t, tarStream(t, tarFile{".SIGN.RSA.km-test.rsa.pub", "not a real signature"}))...)
	}
	out = append(out, control...)
	out = append(out, data...)
	return built{bytes: out, control: control, data: data}
}

// stanza writes the index entry of a package.
func (p pkg) stanza(t testing.TB) string {
	b := p.build(t)
	return fmt.Sprintf("C:%s\nP:%s\nV:%s\nA:%s\nS:%d\nI:%d\nT:the %s test package\nD:so:libc.musl-%s.so.1\n\n",
		b.q1(), p.name, p.version, p.arch, len(b.bytes), 4096, p.name, p.arch)
}

// indexOpts shape a test index.
type indexOpts struct {
	// sig is the signature entry's algorithm: "RSA" (Alpine), "RSA256"
	// (Wolfi), or "" for an unsigned index of one member.
	sig string
	// extra is text appended to the APKINDEX, raw.
	extra string
	crlf  bool
}

// apkindex builds an APKINDEX.tar.gz listing the packages.
func apkindex(t testing.TB, o indexOpts, pkgs ...pkg) []byte {
	t.Helper()
	var text strings.Builder
	for _, p := range pkgs {
		text.WriteString(p.stanza(t))
	}
	text.WriteString(o.extra)
	s := text.String()
	if o.crlf {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return indexOf(t, o.sig, s)
}

// indexOf wraps an APKINDEX text as an index file.
func indexOf(t testing.TB, sig, text string) []byte {
	t.Helper()
	var out []byte
	if sig != "" {
		out = gz(t, tarStream(t, tarFile{".SIGN." + sig + ".km-test.rsa.pub", "not a real signature"}))
	}
	return append(out, gz(t, tarStream(t, tarFile{"DESCRIPTION", "km-test"}, tarFile{"APKINDEX", text}))...)
}

// gnuSparse is an old-GNU sparse header block, no sparse entries, for name,
// logical size realsize, physical size 0. Go's archive/tar synthesizes the
// zeros of a sparse entry's holes, so a small physical member can inflate to
// a huge logical size.
func gnuSparse(name string, realsize int64) []byte {
	b := make([]byte, 1024) // header + end blocks not needed
	blk := b[:512]
	copy(blk[0:], name)
	copy(blk[100:], "0000644\x00")
	copy(blk[108:], "0000000\x00")
	copy(blk[116:], "0000000\x00")
	copy(blk[124:], "00000000000\x00")
	copy(blk[136:], "00000000000\x00")
	blk[156] = 'S'
	copy(blk[257:], "ustar  \x00")
	copy(blk[483:], fmt.Sprintf("%011o\x00", realsize))
	for i := 148; i < 156; i++ {
		blk[i] = ' '
	}
	sum := 0
	for _, c := range blk {
		sum += int(c)
	}
	copy(blk[148:], fmt.Sprintf("%06o\x00 ", sum))
	return b[:512]
}
```

Create `internal/format/apk/index_test.go`:

```go
package apk

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	busy  = pkg{name: "km-busy", version: "1.37.0-r20", arch: "x86_64", body: "KM-APK-OK busy"}
	tools = pkg{name: "py3-km-tools", version: "2.0_rc1-r3", arch: "x86_64", body: "KM-APK-OK tools"}
)

func parse(t *testing.T, b []byte) (table, int) {
	t.Helper()
	tb, _, unusable, err := parseIndex(bytes.NewReader(b), 0, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	return tb, unusable
}

func TestIndexReader(t *testing.T) {
	for _, c := range []struct {
		name string
		o    indexOpts
	}{
		{"signed RSA, as Alpine", indexOpts{sig: "RSA"}},
		{"signed RSA256, as Wolfi", indexOpts{sig: "RSA256"}},
		{"unsigned, one member", indexOpts{}},
		{"CRLF", indexOpts{sig: "RSA", crlf: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tb, unusable := parse(t, apkindex(t, c.o, hello, busy, tools))
			if unusable != 0 || len(tb) != 3 {
				t.Fatalf("%d entries, %d unusable: %v", len(tb), unusable, tb)
			}
			for _, p := range []pkg{hello, busy, tools} {
				b := p.build(t)
				e, ok := tb[p.file()]
				if !ok {
					t.Fatalf("%s is not listed: %v", p.file(), slices.Sorted(maps.Keys(tb)))
				}
				if e.name != p.name || e.arch != p.arch || e.size != int64(len(b.bytes)) || e.sum != b.sum() {
					t.Errorf("%s: %+v", p.file(), e)
				}
			}
		})
	}
}

// A stanza without S, or with a C other than a Q1, is kept out of the
// table and counted (apk spec §4.3): its file is then proxied (§4.4 step 5).
// Fields the reader does not keep, and lines it does not know, change
// nothing.
func TestIndexReaderUnusableStanzas(t *testing.T) {
	extra := "C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:no-size\nV:1-r0\nA:x86_64\n\n" +
		"C:d41d8cd98f00b204e9800998ecf8427e\nP:md5-form\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q2AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:another-q\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:bad-size\nV:1-r0\nA:x86_64\nS:ten\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:no-arch\nV:1-r0\nS:10\nx:an unknown field\nnot a field at all\n\n\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:last\nV:2-r0\nA:noarch\nS:11\nD:" + strings.Repeat("so:libx.so.1 ", 2000)
	tb, unusable := parse(t, apkindex(t, indexOpts{sig: "RSA", extra: extra}, hello))
	if unusable != 5 {
		t.Errorf("%d unusable stanzas, want 5", unusable)
	}
	for _, name := range []string{"km-hello-1.0-r0.apk", "no-arch-1-r0.apk", "last-2-r0.apk"} {
		if _, ok := tb[name]; !ok {
			t.Errorf("%s is not listed", name)
		}
	}
	if len(tb) != 3 {
		t.Errorf("%d entries: %v", len(tb), tb)
	}
	if e := tb["last-2-r0.apk"]; e.size != 11 || e.arch != "noarch" {
		t.Errorf("the stanza after a long line: %+v", e)
	}
}

func TestIndexReaderRefuses(t *testing.T) {
	good := apkindex(t, indexOpts{sig: "RSA"}, hello)
	for _, c := range []struct {
		name string
		b    []byte
		want error
	}{
		{"not gzip", []byte("C:Q1...\n"), nil},
		{"no APKINDEX", gz(t, tarStream(t, tarFile{"DESCRIPTION", "x"})), errNoAPKINDEX},
		{"a signature alone", gz(t, tarStream(t, tarFile{".SIGN.RSA.k.rsa.pub", "x"})), errNoAPKINDEX},
		{"cut in the middle", good[:len(good)-30], nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, _, err := parseIndex(bytes.NewReader(c.b), 0, 64<<20)
			if err == nil {
				t.Fatal("read")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
		})
	}
}

// An index that inflates past 16 times the budget, 1 MiB at least, is not a
// lookup source (apk spec §4.3): a small index of garbage cannot be made to
// inflate without end.
func TestIndexReaderBound(t *testing.T) {
	filler := strings.Repeat("x:padding that compresses well\n", (2<<20)/31)
	big := indexOf(t, "RSA", hello.stanza(t)+filler)
	if len(big) > 1<<16 {
		t.Fatalf("the test index is %d bytes compressed", len(big))
	}
	if _, _, _, err := parseIndex(bytes.NewReader(big), 0, 1024); !errors.Is(err, errIndexTextBound) {
		t.Errorf("past the bound: %v", err)
	}
	if _, _, _, err := parseIndex(bytes.NewReader(big), 0, 1<<20); err != nil {
		t.Errorf("within the bound: %v", err)
	}
	if indexTextBound(64<<20) != 1<<30 || indexTextBound(1) != 1<<20 || indexTextBound(1<<62) <= 0 {
		t.Errorf("bounds %d %d %d", indexTextBound(64<<20), indexTextBound(1), indexTextBound(1<<62))
	}
}

// Entries stop being added once the table costs more than the budget: the
// table is then used by the lookup that read it and not kept.
func TestIndexReaderBudget(t *testing.T) {
	var many []pkg
	for _, v := range []string{"1-r0", "2-r0", "3-r0", "4-r0", "5-r0", "6-r0"} {
		many = append(many, pkg{name: "km-many", version: v, arch: "x86_64", body: v})
	}
	b := apkindex(t, indexOpts{sig: "RSA"}, many...)
	all, cost, _, err := parseIndex(bytes.NewReader(b), 0, 1<<20)
	if err != nil || len(all) != 6 {
		t.Fatalf("%d entries, %v", len(all), err)
	}
	per := cost / 6
	some, over, _, err := parseIndex(bytes.NewReader(b), 0, 2*per)
	if err != nil {
		t.Fatal(err)
	}
	if len(some) != 3 || over <= 2*per {
		t.Errorf("a budget of two entries: %d entries, cost %d of %d", len(some), over, 2*per)
	}
}

// A GNU sparse APKINDEX with a huge realsize would read for years without bound
// if parseStanzas did not limit what it reads from the tar entry. The fix makes
// it quickly return errIndexTextBound (apk spec §4.3).
func TestIndexReaderRefusesSparseAPKINDEX(t *testing.T) {
	// Sparse APKINDEX with 64 GiB realsize, compressed to ~520 bytes.
	idx := gz(t, gnuSparse("APKINDEX", 1<<36))

	done := make(chan error, 1)
	go func() {
		_, _, _, err := parseIndex(bytes.NewReader(idx), 0, 1<<16)
		done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a sparse APKINDEX")
		}
		if !errors.Is(err, errIndexTextBound) {
			t.Errorf("got %v, want errIndexTextBound", err)
		}
	case <-ctx.Done():
		t.Errorf("parseIndex still running after 5s on a sparse APKINDEX")
	}
}
```

Create `internal/format/apk/verify_test.go`:

```go
package apk

import (
	"bytes"
	"crypto/sha1"
	"runtime"
	"strings"
	"testing"
)

var hello = pkg{name: "km-hello", version: "1.0-r0", arch: "x86_64", body: "KM-APK-OK hello"}

// check feeds a file to the verifier of an index entry in chunks of n bytes,
// and returns the first error, of a Write or of Verify.
func check(b []byte, size int64, sum [20]byte, n int) error {
	v := newVerifier(size, sum)
	for len(b) > 0 {
		c := min(n, len(b))
		if _, err := v.Write(b[:c]); err != nil {
			return err
		}
		b = b[c:]
	}
	return v.Verify()
}

func TestVerifierAcceptsAGoodPackage(t *testing.T) {
	for _, p := range []pkg{hello, {name: "wolfi-thing", version: "2-r1", arch: "aarch64", body: "unsigned", unsigned: true}} {
		b := p.build(t)
		// Every chunk size from 1 to past the file's end: the members'
		// boundaries fall anywhere in a write.
		for n := 1; n <= len(b.bytes)+1; n++ {
			if err := check(b.bytes, int64(len(b.bytes)), b.sum(), n); err != nil {
				t.Fatalf("%s in chunks of %d: %v", p.file(), n, err)
			}
		}
	}
	if v := newVerifier(1, [20]byte{}); v.Name() != "apk" {
		t.Errorf("name %q", v.Name())
	}
}

func TestVerifierRefuses(t *testing.T) {
	good := hello.build(t)
	size := int64(len(good.bytes))
	flip := func(b []byte, i int) []byte {
		b = bytes.Clone(b)
		b[i] ^= 0x01
		return b
	}
	withoutSig := hello
	withoutSig.unsigned = true
	signedOnly := bytes.Clone(good.bytes[:len(good.bytes)-len(good.data)])
	fourth := append(bytes.Clone(good.bytes), gz(t, []byte("a fourth member"))...)
	badHash := hello
	badHash.datahash = strings.Repeat("0", 64)
	notHex := hello
	notHex.datahash = "not a hash"
	// A control member past the inflation bound: a large script, which
	// compresses well, so the file itself stays small.
	big := hello
	big.control = []tarFile{{".post-install", strings.Repeat("#", maxMemberInflated)}}
	for _, c := range []struct {
		name string
		file []byte
		size int64
		sum  [20]byte
		want string
	}{
		{"a wrong size, shorter", good.bytes, size + 1, good.sum(), "the index gives"},
		{"a wrong size, longer", good.bytes, size - 1, good.sum(), "longer than"},
		{"a bad Q1", good.bytes, size, sha1.Sum([]byte("other")), "Q1"},
		{"a bad datahash", badHash.build(t).bytes, int64(len(badHash.build(t).bytes)), badHash.build(t).sum(), "datahash"},
		{"a datahash that does not read", notHex.build(t).bytes, int64(len(notHex.build(t).bytes)), notHex.build(t).sum(), "not a sha256"},
		{"a truncated file", good.bytes[:len(good.bytes)-10], size - 10, good.sum(), "datahash"},
		{"truncated in the control member", good.bytes[:len(good.bytes)-len(good.data)-5], size - int64(len(good.data)) - 5, good.sum(), "ends before its control member"},
		{"two members, no data", signedOnly, int64(len(signedOnly)), good.sum(), "no data member"},
		{"four members", fourth, int64(len(fourth)), good.sum(), "datahash"},
		{"a data byte flipped", flip(good.bytes, len(good.bytes)-20), size, good.sum(), "datahash"},
		{"a control byte flipped", flip(good.bytes, len(good.bytes)-len(good.data)-20), size, good.sum(), ""},
		{"not gzip at all", []byte(strings.Repeat("x", 100)), 100, good.sum(), "not gzip"},
		{"data that is not gzip", append(bytes.Clone(good.bytes[:len(good.bytes)-len(good.data)]), "plain"...), size - int64(len(good.data)) + 5, good.sum(), "not a gzip member"},
		{"a control member past the inflation bound", big.build(t).bytes, int64(len(big.build(t).bytes)), big.build(t).sum(), "inflates past"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, n := range []int{1, 7, 512, 1 << 20} {
				err := check(c.file, c.size, c.sum, n)
				if err == nil {
					t.Fatalf("chunks of %d: accepted", n)
				}
				if !strings.Contains(err.Error(), c.want) {
					t.Fatalf("chunks of %d: %v, want %q", n, err, c.want)
				}
			}
		})
	}
	// The control member of a Wolfi package, unsigned, is the first one:
	// the same package signed has another file and the same Q1.
	u := withoutSig.build(t)
	if u.q1() != good.q1() {
		t.Errorf("an unsigned package's Q1 %s, signed %s", u.q1(), good.q1())
	}
}

// A package may carry a signature member per key, up to maxSignatures of
// them; past that the file is refused, rather than its head inflated again
// at every look (apk spec §4.5).
func TestVerifierSignatureMembers(t *testing.T) {
	good := hello.build(t)
	sig := gz(t, tarStream(t, tarFile{".SIGN.RSA.km-other.rsa.pub", "another key"}))
	with := func(n int) []byte {
		// good already carries one.
		return append(bytes.Repeat(sig, n-1), good.bytes...)
	}
	for _, n := range []int{2, maxSignatures} {
		b := with(n)
		if err := check(b, int64(len(b)), good.sum(), 512); err != nil {
			t.Errorf("%d signature members: %v", n, err)
		}
	}
	empty := gz(t, tarStream(t, tarFile{".SIGN.RSA.x", ""}))
	for _, b := range [][]byte{with(maxSignatures + 1), append(bytes.Repeat(empty, 5000), good.bytes...)} {
		for _, n := range []int{7, 1 << 20} {
			err := check(b, int64(len(b)), good.sum(), n)
			if err == nil || !strings.Contains(err.Error(), "signature members") {
				t.Errorf("%d bytes in chunks of %d: %v", len(b), n, err)
			}
		}
	}
}

// A package older than apk-tools 2.4 has no datahash: it is checked on its
// size and Q1 only (apk spec §4.5), so a changed data member passes, and a
// changed size or control member does not.
func TestVerifierWithoutDatahash(t *testing.T) {
	old := hello
	old.noDatahash = true
	b := old.build(t)
	if err := check(b.bytes, int64(len(b.bytes)), b.sum(), 3); err != nil {
		t.Fatal(err)
	}
	// A data byte flipped, past the member's gzip magic: the size and the
	// control member are the same.
	other := bytes.Clone(b.bytes)
	other[len(other)-10] ^= 0x01
	if err := check(other, int64(len(b.bytes)), b.sum(), 3); err != nil {
		t.Errorf("a package with no datahash is checked on more than its size and Q1: %v", err)
	}
	if err := check(b.bytes, int64(len(b.bytes))+1, b.sum(), 3); err == nil {
		t.Error("a wrong size passes")
	}
	// Nor is anything after the data member looked at: a fourth member
	// passes, since no datahash covers it.
	fourth := append(bytes.Clone(b.bytes), gz(t, []byte("a fourth member"))...)
	if err := check(fourth, int64(len(fourth)), b.sum(), 3); err != nil {
		t.Errorf("a fourth member after a package with no datahash: %v", err)
	}
}

// Once a Write failed, every later call fails the same way: the fill stops
// at the first error, and a Verify called anyway must not pass.
func TestVerifierFailureSticks(t *testing.T) {
	b := hello.build(t)
	v := newVerifier(int64(len(b.bytes)), sha1.Sum([]byte("other")))
	var first error
	for i := 0; i < len(b.bytes) && first == nil; i += 100 {
		_, first = v.Write(b.bytes[i:min(i+100, len(b.bytes))])
	}
	if first == nil {
		t.Fatal("a bad Q1 was written whole")
	}
	if _, err := v.Write([]byte("x")); err != first {
		t.Errorf("a later write: %v", err)
	}
	if err := v.Verify(); err != first {
		t.Errorf("Verify: %v", err)
	}
}

// The verifier holds the signature and control members only: once they
// have ended, it keeps nothing of the data it hashes.
func TestVerifierKeepsNoData(t *testing.T) {
	p := hello
	p.body = strings.Repeat("incompressible? no, but large ", 1<<14)
	b := p.build(t)
	v := newVerifier(int64(len(b.bytes)), b.sum())
	for i := 0; i < len(b.bytes); i += 1000 {
		if _, err := v.Write(b.bytes[i:min(i+1000, len(b.bytes))]); err != nil {
			t.Fatal(err)
		}
		if v.found && v.head != nil {
			t.Fatal("the verifier holds bytes after the control member")
		}
	}
	if !v.found {
		t.Fatal("the control member was never found")
	}
	if err := v.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestParseQ1(t *testing.T) {
	good := hello.build(t)
	if sum, ok := parseQ1(good.q1()); !ok || sum != good.sum() {
		t.Errorf("%s: %x, %v", good.q1(), sum, ok)
	}
	for _, c := range []string{"", "Q1", "Q2" + good.q1()[2:], good.q1()[:29], good.q1() + "=", "Q1!!!!!!!!!!!!!!!!!!!!!!!!!!!!", "Q1" + strings.Repeat("A", 28), "d41d8cd98f00b204e9800998ecf8427e"} {
		if _, ok := parseQ1(c); ok {
			t.Errorf("%q reads as a Q1", c)
		}
	}
}

// A GNU sparse PKGINFO with a huge realsize would allocate without bound if
// datahashOf did not limit its read. The fix prevents the allocation (apk spec §4.5).
func TestVerifierRefusesSparseControl(t *testing.T) {
	// Control member with a sparse PKGINFO of 2 GiB realsize, compressed to just
	// over 500 bytes.
	control := gz(t, gnuSparse(".PKGINFO", 1<<31))
	data := gz(t, []byte("x"))
	file := append(bytes.Clone(control), data...)

	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	before := m.TotalAlloc

	err := check(file, int64(len(file)), [20]byte{}, 512)

	runtime.ReadMemStats(&m)
	after := m.TotalAlloc
	alloced := int64(after - before)

	if err == nil {
		t.Fatal("accepted a sparse PKGINFO")
	}
	if !strings.Contains(err.Error(), "sha256") && !strings.Contains(err.Error(), "inflates") && !strings.Contains(err.Error(), "too large") {
		t.Errorf("unexpected error: %v", err)
	}
	if alloced > 64<<20 {
		t.Errorf("allocated %d MiB, wanted < 64 MiB", alloced>>20)
	}
}
```

Create `internal/format/apk/fuzz_test.go`:

```go
package apk

import (
	"bytes"
	"crypto/sha1"
	"testing"
)

// FuzzAPKIndex feeds the index reader any bytes, and any APKINDEX text
// wrapped as an index: it never panics, never exceeds its bound, and every
// entry it keeps has a name, a size and a checksum (apk spec §4.3).
func FuzzAPKIndex(f *testing.F) {
	f.Add(apkindex(f, indexOpts{sig: "RSA"}, hello, busy), false)
	f.Add(apkindex(f, indexOpts{sig: "RSA256", crlf: true}, tools), false)
	f.Add([]byte("C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:x\nV:1-r0\nS:1\n\n"), true)
	f.Add([]byte("P:\nV:\nS:-1\nC:Q1\n\r\n\n"), true)
	f.Add([]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}, false)
	f.Add(gz(f, gnuSparse("APKINDEX", 1<<36)), false)
	f.Fuzz(func(t *testing.T, b []byte, asText bool) {
		if asText {
			b = indexOf(t, "RSA", string(b))
		}
		tb, cost, _, err := parseIndex(bytes.NewReader(b), 0, 1<<16)
		if err != nil {
			return
		}
		if cost < 0 {
			t.Fatalf("cost %d", cost)
		}
		for file, e := range tb {
			if e.name == "" || e.size < 0 || file != e.name+file[len(e.name):] {
				t.Fatalf("%q: %+v", file, e)
			}
		}
	})
}

// FuzzAPKVerify feeds the verifier any bytes in any chunk size: it never
// panics, and it accepts a file only when its size and its control member
// are what the entry says. The seeds are packages as Alpine and Wolfi
// publish them.
func FuzzAPKVerify(f *testing.F) {
	for _, p := range []pkg{hello, {name: "w", version: "1-r0", arch: "x86_64", body: "wolfi", unsigned: true}, {name: "o", version: "1-r0", body: "old", noDatahash: true}} {
		b := p.build(f)
		f.Add(b.bytes, b.bytes, uint8(1))
		f.Add(b.bytes, b.bytes, uint8(200))
		f.Add(b.bytes[:len(b.bytes)/2], b.bytes, uint8(7))
	}
	f.Fuzz(func(t *testing.T, file, listed []byte, chunk uint8) {
		// The entry is that of listed, read the way the index would give
		// it: its size, and the SHA-1 of its control member when it has
		// one.
		size := int64(len(listed))
		var sum [20]byte
		if h, err := splitHead(listed); err == nil {
			sum = sha1.Sum(listed[h.control:h.end])
		}
		err := check(file, size, sum, int(chunk)+1)
		if err != nil {
			return
		}
		if int64(len(file)) != size {
			t.Fatalf("accepted %d bytes for an entry of %d", len(file), size)
		}
		h, herr := splitHead(file)
		if herr != nil || sha1.Sum(file[h.control:h.end]) != sum || h.end == len(file) {
			t.Fatalf("accepted a file whose control member is not the entry's: %v", herr)
		}
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apk/`
Expected: build failure: `undefined: table`, `undefined: parseIndex`, `undefined: newVerifier`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/apk/index.go`:

```go
package apk

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
)

// entry is what a table keeps of one package an index lists (apk spec
// §4.3): what the verifier checks the file against, and the package's name
// and architecture, which PackageName and the firewall step read (§6).
type entry struct {
	name, arch string
	size       int64
	sum        [20]byte // the SHA-1 of the control member (Q1)
}

// table maps the file name of each package an index lists, <P>-<V>.apk, to
// its entry.
type table map[string]entry

// entryCost is what an entry costs the LRU besides its strings: its size
// and its checksum.
const entryCost = 8 + 20

// errNoAPKINDEX is an index file with no APKINDEX in any of its members.
var errNoAPKINDEX = errors.New("apk: no APKINDEX in the index file")

// errIndexTextBound is an index that inflates past its bound (§4.3).
var errIndexTextBound = errors.New("apk: the index inflates past its bound")

// parseIndex reads an APKINDEX.tar.gz into a table, starting from cost and
// within budget (apk spec §4.3).
//
// The file is a concatenation of gzip members: a signature, then the tar of
// DESCRIPTION and APKINDEX. The members are read one at a time, each as its
// own tar, until the one that holds APKINDEX, so that an unsigned index
// (one member) reads too, and a signature tar ending with or without its
// end-of-archive blocks makes no difference.
//
// Inflation is bounded at indexTextBound(budget) bytes over every member: an
// index past it is not a lookup source (errIndexTextBound), whatever it
// lists before. Entries are added while the table costs no more than
// budget; once an entry causes the cost to exceed the budget, it is still
// added, and no further one is. The table is then larger than the whole
// LRU, so lookups.put does not keep it: it remembers the index as oversize
// instead, and every package it lists, not only the ones past that point,
// is proxied as unlisted from the next miss on, since a remembered oversize
// index answers straight from that memory, without parsing it again
// (lookups.load), rather than a huge or hostile index being held whole in
// memory or re-inflated on every miss.
//
// unusable counts the stanzas kept out of the table: no S, a C that is not
// a Q1, no P or no V.
func parseIndex(rd io.Reader, cost, budget int64) (t table, total int64, unusable int, err error) {
	br := bufio.NewReader(rd)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("apk: the index is not gzip: %w", err)
	}
	text := &boundedText{left: indexTextBound(budget)}
	for {
		zr.Multistream(false)
		text.r = zr
		tr := tar.NewReader(text)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, errIndexTextBound) {
				return nil, 0, 0, err
			}
			if err != nil {
				// The member's tar has ended, with or without its
				// end-of-archive blocks, or is not a tar: the next member
				// may hold APKINDEX.
				break
			}
			if hdr.Name == "APKINDEX" {
				// Reject sparse entries with fabricated sizes past the bound
				// (apk spec §4.3). Go's archive/tar synthesizes their zeros
				// without consuming the gzip stream, so boundedText's count
				// says nothing about what reads see.
				if hdr.Size > text.left {
					return nil, 0, 0, errIndexTextBound
				}
				return parseStanzas(io.LimitReader(tr, text.left), cost, budget)
			}
		}
		// Drain what is left of the member, so that the next one starts
		// where it ends.
		if _, err := io.Copy(io.Discard, text); err != nil {
			if errors.Is(err, errIndexTextBound) {
				return nil, 0, 0, err
			}
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
		switch err := zr.Reset(br); {
		case errors.Is(err, io.EOF):
			return nil, 0, 0, errNoAPKINDEX
		case err != nil:
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
	}
}

// stanza is the fields of one package the reader keeps.
type stanza struct {
	p, v, a, c string
	s          int64
	hasS       bool
}

// maxLine is how much of a line the reader looks at. The fields it keeps are
// short; a longer line (a D: of many dependencies) is read past, not held.
const maxLine = 4 << 10

// parseStanzas reads the APKINDEX text: stanzas separated by a blank line,
// one <letter>:<value> per line, CRLF or LF.
func parseStanzas(r io.Reader, cost, budget int64) (table, int64, int, error) {
	t := table{}
	unusable := 0
	full := false
	archs := map[string]string{} // one string per architecture, not one per entry
	var s stanza
	add := func() {
		defer func() { s = stanza{} }()
		if s == (stanza{}) || full {
			return
		}
		sum, ok := parseQ1(s.c)
		if !ok || !s.hasS || s.p == "" || s.v == "" {
			unusable++
			return
		}
		name := s.p + "-" + s.v + ".apk"
		if _, dup := t[name]; !dup {
			cost += int64(len(name)+len(s.p)+len(s.a)) + entryCost
		}
		a, ok := archs[s.a]
		if !ok {
			a = s.a
			archs[a] = a
		}
		t[name] = entry{name: s.p, arch: a, size: s.s, sum: sum}
		full = cost > budget
	}
	br := bufio.NewReaderSize(r, maxLine)
	for {
		line, err := readLine(br)
		if len(line) == 0 && err == nil {
			add()
			continue
		}
		if len(line) >= 2 && line[1] == ':' {
			val := string(line[2:])
			switch line[0] {
			case 'P':
				s.p = val
			case 'V':
				s.v = val
			case 'A':
				s.a = val
			case 'C':
				s.c = val
			case 'S':
				n, perr := strconv.ParseInt(val, 10, 64)
				s.s, s.hasS = n, perr == nil && n >= 0
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			add()
			return t, max(cost, 0), unusable, nil
		case errors.Is(err, errIndexTextBound):
			return nil, 0, 0, err
		case err != nil:
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
	}
}

// readLine returns the next line without its end, CR included, and at most
// maxLine bytes of it. At the end of the text it returns what is left, with
// io.EOF.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// A long line: its start is kept, the rest read past.
		line = bytes.Clone(line)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, err
}

// indexTextBound is how much an index inflates to for a table of budget
// bytes (apk spec §4.3): 16 times it, 1 GiB at the default apk.index_cache,
// and at least 1 MiB. Wolfi's APKINDEX, the largest of the presets,
// inflates to about 40 MB for a table of about 10 MB.
func indexTextBound(budget int64) int64 {
	if budget > math.MaxInt64/16 {
		return math.MaxInt64
	}
	return max(16*budget, 1<<20)
}

// boundedText reads inflated bytes up to left, over every member. Once they
// are read, a byte past them fails with errIndexTextBound; a text that ends
// exactly at the bound ends as it would unbounded.
type boundedText struct {
	r    io.Reader
	left int64
}

func (b *boundedText) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := io.ReadFull(b.r, one[:]); n == 0 {
			return 0, err
		}
		return 0, errIndexTextBound
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}
```

Create `internal/format/apk/verify.go`:

```go
package apk

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
)

// maxMemberInflated bounds the inflation of a signature or control member
// (apk spec §4.5): a control part is a few KB, and a member that inflates
// past this is not one.
const maxMemberInflated = 1 << 20

// maxHead bounds the bytes held while the signature and control members are
// looked for: two members inflated to maxMemberInflated each, with room for
// gzip's headers and stored blocks. A file whose control member has not
// ended by then fails.
const maxHead = 4 << 20

// firstTry is how many bytes the verifier waits for before it first looks
// for the end of the control member, and the least it waits for more after
// a look found it cut: an Alpine package's signature and control members
// take about 2 KB, a Wolfi package's control member one to eight.
const firstTry = 4 << 10

// maxSignatures bounds the signature members before the control member:
// abuild-sign prepends one per key, and a package signed by more keys than
// this is not one. Without the bound, a head of thousands of empty members
// would be inflated again at every look.
const maxSignatures = 8

// verifierName is what the sidecar records as verified (apk spec §4.5).
const verifierName = "apk"

// errMore is what splitHead returns while the bytes it was given end inside
// the signature or the control member: the next look needs more of them.
var errMore = errors.New("apk: the control member has not ended yet")

// verifier checks one package file against the entry of the index that
// listed it (apk spec §4.5, §6), fed the bytes in order by the fill.
//
// An apk v2 package file is a concatenation of gzip members: a signature
// member, the control member (.PKGINFO and the scripts), and the data
// member. The index's Q1 is the SHA-1 of the control member's compressed
// bytes, and .PKGINFO's datahash the sha256 of the data member's compressed
// bytes. Wolfi publishes its packages unsigned, with no signature member
// (checked on packages.wolfi.dev on 2026-09-25): the signature member is
// optional, and is told from the control member by its tar's .SIGN. entry.
//
// The verifier holds the bytes until the control member has ended: the
// signature and control members (a few KB), and then keeps nothing: every
// byte after them goes to a sha256 without being inflated. It looks for the
// control member's end each time what it holds has doubled, so that a fill
// that writes a byte at a time costs a linear amount of inflation, not a
// quadratic one.
//
// The data member's end is never looked for: with a datahash, its sha256
// covers every byte after the control member, so a fourth member or
// trailing bytes fail it. A package with no datahash (before apk-tools 2.4)
// is checked on its size and Q1 alone, trailing bytes included.
type verifier struct {
	size int64    // S, the file's size in bytes
	sum  [20]byte // Q1, the SHA-1 of the control member

	n    int64  // bytes written
	head []byte // the bytes held until the control member has ended; nil after
	next int    // how much head must hold before the next look
	err  error  // the first failure: every later call returns it

	found    bool      // the control member has ended, and data counts the rest
	datahash []byte    // from .PKGINFO; nil when it has none
	data     hash.Hash // the sha256 of every byte after the control member
	dataN    int64     // how many
	magic    []byte    // the first two of them, which must open a gzip member
}

// newVerifier returns the verifier of one index entry.
func newVerifier(size int64, sum [20]byte) *verifier {
	return &verifier{size: size, sum: sum, next: firstTry}
}

// Name is what the sidecar's Verified records.
func (v *verifier) Name() string { return verifierName }

// Write takes the next bytes of the file. It fails as soon as the file is
// known bad (longer than the index says, a control member that does not
// inflate or does not match Q1), and the fill stops there, as it does for a
// failed Verify.
func (v *verifier) Write(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	v.n += int64(len(p))
	if v.n > v.size {
		v.err = fmt.Errorf("apk: the file is longer than the %d bytes the index gives", v.size)
		return 0, v.err
	}
	if v.found {
		v.feed(p)
		return len(p), nil
	}
	v.head = append(v.head, p...)
	if len(v.head) >= v.next || len(v.head) >= maxHead || v.n == v.size {
		if err := v.look(); err != nil && !errors.Is(err, errMore) {
			v.err = err
			return 0, err
		}
	}
	return len(p), nil
}

// look looks for the end of the control member in what is held. Once found,
// the control member is checked against Q1 and the bytes after it go to the
// data hash.
func (v *verifier) look() error {
	h, err := splitHead(v.head)
	switch {
	case errors.Is(err, errMore) && len(v.head) >= maxHead:
		return fmt.Errorf("apk: no control member ends in the first %d bytes", maxHead)
	case errors.Is(err, errMore):
		v.next = len(v.head) + max(len(v.head), firstTry)
		return err
	case err != nil:
		return err
	}
	if sha1.Sum(v.head[h.control:h.end]) != v.sum {
		return errors.New("apk: the control member does not match the index's checksum (Q1)")
	}
	v.found, v.datahash, v.data = true, h.datahash, sha256.New()
	rest := v.head[h.end:]
	v.head = nil
	v.feed(rest)
	return nil
}

// feed hashes bytes of the data member.
func (v *verifier) feed(p []byte) {
	if len(v.magic) < 2 {
		v.magic = append(v.magic, p[:min(len(p), 2-len(v.magic))]...)
	}
	v.data.Write(p)
	v.dataN += int64(len(p))
}

// Verify is called once the fill has written the last byte.
func (v *verifier) Verify() error {
	if v.err != nil {
		return v.err
	}
	if !v.found {
		if err := v.look(); err != nil {
			if errors.Is(err, errMore) {
				err = errors.New("apk: the file ends before its control member does")
			}
			v.err = err
			return err
		}
	}
	switch {
	case v.n != v.size:
		v.err = fmt.Errorf("apk: the file is %d bytes, the index gives %d", v.n, v.size)
	case v.dataN == 0:
		v.err = errors.New("apk: the file has no data member after its control member")
	case !bytes.Equal(v.magic, []byte{0x1f, 0x8b}):
		v.err = errors.New("apk: what follows the control member is not a gzip member")
	case v.datahash != nil && !bytes.Equal(v.data.Sum(nil), v.datahash):
		v.err = errors.New("apk: the data member does not match the datahash of .PKGINFO")
	}
	return v.err
}

// head is where the members before the data are in a file's first bytes:
// the control member is b[control:end], and the data member starts at end.
type head struct {
	control, end int
	datahash     []byte // nil when .PKGINFO has none
}

// splitHead finds the signature members, if any, and the control member at
// the start of b. It returns errMore when b ends inside one of them. One
// gzip reader inflates them all, reset for each.
func splitHead(b []byte) (head, error) {
	off := 0
	var zr gzip.Reader
	for sigs := 0; ; sigs++ {
		end, content, err := member(&zr, b, off)
		if err != nil {
			return head{}, err
		}
		if isSignature(content) {
			if sigs == maxSignatures {
				return head{}, fmt.Errorf("apk: the file has more than %d signature members", maxSignatures)
			}
			off = end
			continue
		}
		dh, err := datahashOf(content)
		if err != nil {
			return head{}, err
		}
		return head{control: off, end: end, datahash: dh}, nil
	}
}

// member inflates the gzip member that starts at b[off:] through zr, reset
// for it, bounded to maxMemberInflated, and returns the offset of its end
// and its content. A member that b cuts gives errMore; one that is not gzip,
// or that inflates past the bound, an error.
func member(zr *gzip.Reader, b []byte, off int) (int, []byte, error) {
	if off >= len(b) {
		return 0, nil, errMore
	}
	// A reader with ReadByte: gzip and flate then read exactly the member's
	// bytes and not one past them, so that where the reader stops is where
	// the member ends.
	r := &byteReader{b: b, off: off}
	if err := zr.Reset(r); err != nil {
		return 0, nil, cut(err, "apk: a member of the file is not gzip")
	}
	zr.Multistream(false)
	var out bytes.Buffer
	n, err := io.Copy(&out, io.LimitReader(zr, maxMemberInflated+1))
	switch {
	case err != nil:
		return 0, nil, cut(err, "apk: a member of the file does not inflate")
	case n > maxMemberInflated:
		return 0, nil, fmt.Errorf("apk: a signature or control member inflates past %d bytes", maxMemberInflated)
	}
	// io.Copy stopped at the LimitReader's end or at the member's: read on
	// once so that gzip checks the trailer and stops after it.
	if _, err := zr.Read(make([]byte, 1)); err != io.EOF {
		return 0, nil, cut(err, "apk: a member of the file does not end where its trailer says")
	}
	return r.off, out.Bytes(), nil
}

// cut tells bytes that end too soon from bytes that are wrong: the first is
// errMore, the second the error of msg.
func cut(err error, msg string) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return errMore
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// isSignature reports whether a member's tar is a signature: its first
// entry is .SIGN.<algorithm>.<key>, as abuild-sign writes it.
func isSignature(content []byte) bool {
	hdr, err := tar.NewReader(bytes.NewReader(content)).Next()
	return err == nil && strings.HasPrefix(hdr.Name, ".SIGN.")
}

// datahashOf reads the datahash of the .PKGINFO in a control member's tar:
// nil when it has none (a package older than apk-tools 2.4). A control part
// with no .PKGINFO, or a tar that stops before one, has none either: Q1 is
// what vouches for the control member, and one with no datahash vouches for
// no data. A datahash that is not 64 hex digits fails.
//
// Go's archive/tar synthesizes the zeros of sparse entries' holes, so a
// .PKGINFO with a fabricated huge realsize would inflate without bound: the
// read is limited to maxMemberInflated, and an entry whose hdr.Size exceeds
// that or the inflated member is refused (apk spec §4.5).
func datahashOf(content []byte) ([]byte, error) {
	tr := tar.NewReader(bytes.NewReader(content))
	for {
		hdr, err := tr.Next()
		if err != nil {
			return nil, nil
		}
		if hdr.Name != ".PKGINFO" {
			continue
		}
		// Refuse entries with fabricated sizes past the bound.
		if hdr.Size > int64(len(content)) || hdr.Size > maxMemberInflated {
			return nil, fmt.Errorf("apk: the .PKGINFO entry in the control member is too large")
		}
		info, err := io.ReadAll(io.LimitReader(tr, maxMemberInflated+1))
		if err != nil {
			return nil, nil
		}
		if int64(len(info)) > maxMemberInflated {
			return nil, fmt.Errorf("apk: the .PKGINFO of the control member inflates past %d bytes", maxMemberInflated)
		}
		for _, line := range strings.Split(string(info), "\n") {
			k, val, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(k) != "datahash" {
				continue
			}
			dh, err := hex.DecodeString(strings.TrimSpace(val))
			if err != nil || len(dh) != sha256.Size {
				return nil, fmt.Errorf("apk: the datahash of .PKGINFO is not a sha256: %q", strings.TrimSpace(val))
			}
			return dh, nil
		}
		return nil, nil
	}
}

// byteReader reads a slice from an offset, a byte at a time when asked.
type byteReader struct {
	b   []byte
	off int
}

func (r *byteReader) Read(p []byte) (int, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.off:])
	r.off += n
	return n, nil
}

func (r *byteReader) ReadByte() (byte, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	r.off++
	return r.b[r.off-1], nil
}

// parseQ1 reads an index's C field: "Q1" and the base64 of a SHA-1 (apk
// spec §4.3). Any other form gives false.
func parseQ1(c string) ([20]byte, bool) {
	var sum [20]byte
	b64, ok := strings.CutPrefix(c, "Q1")
	if !ok || len(b64) != 28 {
		return sum, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(b) != len(sum) {
		return sum, false
	}
	copy(sum[:], b)
	return sum, true
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apk/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/apk/build_test.go internal/format/apk/fuzz_test.go internal/format/apk/index.go internal/format/apk/index_test.go internal/format/apk/verify.go internal/format/apk/verify_test.go
git commit -m "feat(apk): the APKINDEX reader and the streaming package verifier (size, Q1 of the control member, datahash; the signature member optional) (apk spec §4.3, §4.5, §12)"
```

---

### Task 4: Format apk: the guides

Five environments, rendered for the instance and for the repo they are asked for (apk spec §7 as amended in §12): `alpine` (`repositories.alpine`: a `sed` that rewrites the image's own lines, `dl-cdn.alpinelinux.org/alpine` and `cdn.alpinelinux.org` alike, whatever the branch; `apk.check`), `dockerfile` (`dockerfile.alpine`: `ARG APK_MIRROR`, one `RUN` that rewrites, installs with `--no-cache` and restores the original file), `wolfi` (`repositories.wolfi`, for images naming `packages.wolfi.dev/os`), `chainguard` (`repositories.chainguard`, `dockerfile.chainguard`, for wolfi-base, which names `apk.cgr.dev/chainguard`) and `private` (a company repository as a repo of its own). Keys are fetched with `wget` or `curl`, whichever the image has; the pitfalls give the Dockerfile `ADD` for images with neither. A snippet for a repo that is not listed names the line to add under `repos:` and rewrites nothing.

**Files:**
- Create: `internal/format/apk/guides.go`
- Create: `internal/format/apk/guides/alpine.tmpl`
- Create: `internal/format/apk/guides/chainguard.tmpl`
- Create: `internal/format/apk/guides/common.tmpl`
- Create: `internal/format/apk/guides/dockerfile.tmpl`
- Create: `internal/format/apk/guides/private.tmpl`
- Create: `internal/format/apk/guides/wolfi.tmpl`
- Test: `internal/format/apk/guides_test.go`

**Interfaces:**
- Consumes: `internal/guides` (`Template`, `Guide`, `Data`, `Lookup`), `config.Repo` and its upstreams' presets, the preset names of Task 2.
- Produces: `func Templates() []guides.Template` (envs `alpine`, `dockerfile`, `wolfi`, `chainguard`, `private`; snippet ids `repositories.alpine`, `apk.check`, `dockerfile.alpine`, `repositories.wolfi`, `repositories.chainguard`, `dockerfile.chainguard`, `repositories.private`), used by `Format.Guides` in Task 5 and by the matrix in Task 6.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apk/guides_test.go`:

```go
package apk

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of apk spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"alpine":     {"repositories.alpine", "apk.check"},
	"dockerfile": {"dockerfile.alpine"},
	"wolfi":      {"repositories.wolfi"},
	"chainguard": {"repositories.chainguard", "dockerfile.chainguard"},
	"private":    {"repositories.private"},
}

func apkRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatAPK, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: the
// three distributions' and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		apkRepo("alpine", alpinePreset, "https://dl-cdn.alpinelinux.org/alpine/"),
		apkRepo("wolfi", wolfiPreset, "https://packages.wolfi.dev/os/"),
		apkRepo("acme-apk", "", "https://apk.corp/"),
		apkRepo("chainguard", chainguardPreset, "https://apk.cgr.dev/chainguard/"),
	}
}

// renderAll renders every guide into env -> snippet id -> body.
func renderAll(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// guideFor is the template of one environment.
func guideFor(env string) guides.Template {
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			return tpl
		}
	}
	panic("no guide " + env)
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatAPK, tpl)
	}
	if envs := reg.Envs(config.FormatAPK); strings.Join(envs, ",") != "alpine,dockerfile,wolfi,chainguard,private" {
		t.Fatalf("environments: %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Format != config.FormatAPK || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: format %q, purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Format, g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || (s.Lang != "bash" && s.Lang != "dockerfile") {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if !strings.Contains(s.Body, host) {
						t.Errorf("%s/%s/%s does not name the instance:\n%s", repo.Name, tpl.Env(), s.ID, s.Body)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>"} {
						if strings.Contains(s.Body+g.Check+g.Purpose+strings.Join(g.Pitfalls, ""), bad) {
							t.Errorf("%s/%s/%s: the text is escaped or incomplete (%q)", repo.Name, tpl.Env(), s.ID, bad)
						}
					}
					ids = append(ids, s.ID)
				}
				if want := wantGuideSnippets[tpl.Env()]; strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s: snippets %v, want %v", repo.Name, tpl.Env(), ids, want)
				}
			}
		}
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	if _, err := guideFor("alpine").Render(guides.Data{Host: "http://m"}); err == nil {
		t.Error("a guide rendered with no repo")
	}
}

// sedExprRE finds the expression of a rendered sed command: 's#…#…#' in a
// command, "s#…#…#" in a Dockerfile.
var sedExprRE = regexp.MustCompile(`sed [^'"]*(?:'s#([^#]*)#([^#]*)#'|"s#([^#]*)#([^#]*)#")`)

// applySed applies the sed -E expressions of a snippet to a file, line by
// line and first match per line, as busybox sed does. The expressions use
// nothing that POSIX extended expressions and Go's syntax spell
// differently but the back-references, and, in a Dockerfile, the shell's
// quoting, with $APK_MIRROR set to mirror.
func applySed(t *testing.T, snippet, file, mirror string) string {
	t.Helper()
	ms := sedExprRE.FindAllStringSubmatch(snippet, -1)
	if len(ms) == 0 {
		return file
	}
	var out []string
	for _, line := range strings.Split(file, "\n") {
		for _, m := range ms {
			from, to := m[1], m[2]
			if m[3] != "" {
				from = strings.ReplaceAll(m[3], `\$`, "$")
				to = strings.ReplaceAll(m[4], "${APK_MIRROR}", mirror)
			}
			re, err := regexp.Compile(from)
			if err != nil {
				t.Fatalf("%q: %v", from, err)
			}
			to = regexp.MustCompile(`\\(\d)`).ReplaceAllString(to, "$${$1}")
			if loc := re.FindStringIndex(line); loc != nil {
				line = line[:loc[0]] + re.ReplaceAllString(line[loc[0]:loc[1]], to) + line[loc[1]:]
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// The rewrites turn the repositories file each image ships into the mirror's
// URLs, and leave any other line alone (apk spec §7): Alpine's, whatever
// the branch and whether it names dl-cdn.alpinelinux.org or, as alpine:edge
// does, cdn.alpinelinux.org; Wolfi's packages.wolfi.dev; and Chainguard's
// apk.cgr.dev/chainguard, which wolfi-base names and the Wolfi rewrite
// leaves alone.
func TestSedRewritesTheRepositoriesFile(t *testing.T) {
	const m = "http://mirror.example:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	alpine := "https://dl-cdn.alpinelinux.org/alpine/v3.22/main\nhttps://dl-cdn.alpinelinux.org/alpine/v3.22/community\n" +
		"http://dl-cdn.alpinelinux.org/alpine/edge/testing\n@corp https://apk.corp/v3.22/acme\nhttps://dl-cdn.alpinelinux.org/alpine-extra/x\n" +
		"https://cdn.alpinelinux.org/edge/main\nhttps://cdn.alpinelinux.org/alpine/edge/community\n"
	alpineWant := m + "/alpine/v3.22/main\n" + m + "/alpine/v3.22/community\n" + m + "/alpine/edge/testing\n@corp https://apk.corp/v3.22/acme\nhttps://dl-cdn.alpinelinux.org/alpine-extra/x\n" +
		m + "/alpine/edge/main\n" + m + "/alpine/edge/community\n"
	wolfi := "https://apk.cgr.dev/chainguard\nhttps://packages.wolfi.dev/os\n@x https://packages.wolfi.dev/os/ \nhttps://packages.wolfi.dev/osx\n"
	wolfiWant := "https://apk.cgr.dev/chainguard\n" + m + "/wolfi\n@x " + m + "/wolfi \nhttps://packages.wolfi.dev/osx\n"
	cgWant := m + "/chainguard\nhttps://packages.wolfi.dev/os\n@x https://packages.wolfi.dev/os/ \nhttps://packages.wolfi.dev/osx\n"
	cg := "https://apk.cgr.dev/chainguard/\nhttps://apk.cgr.dev/chainguard-private\n"
	cgWant2 := m + "/chainguard\nhttps://apk.cgr.dev/chainguard-private\n"
	for _, c := range []struct{ env, id, file, want string }{
		{"alpine", "repositories.alpine", alpine, alpineWant},
		{"dockerfile", "dockerfile.alpine", alpine, alpineWant},
		{"wolfi", "repositories.wolfi", wolfi, wolfiWant},
		{"chainguard", "repositories.chainguard", wolfi, cgWant},
		{"chainguard", "dockerfile.chainguard", wolfi, cgWant},
		{"chainguard", "repositories.chainguard", cg, cgWant2},
	} {
		body := snips[c.env][c.id]
		if got := applySed(t, body, c.file, m); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.id, got, c.want)
		}
		if !strings.Contains(body, "/etc/apk/repositories") {
			t.Errorf("%s does not edit /etc/apk/repositories:\n%s", c.id, body)
		}
	}
	// The spec's rewrite, word for word: the Dockerfile's sed turns
	// https://dl-cdn.alpinelinux.org/alpine into ${APK_MIRROR}/alpine.
	if got := applySed(t, snips["dockerfile"]["dockerfile.alpine"], "https://dl-cdn.alpinelinux.org/alpine", m); got != m+"/alpine" {
		t.Errorf("the bare URL: %s", got)
	}
}

// The Dockerfile snippets take the mirror as a build argument that defaults
// to it, run the sed, the install and the restore in one RUN, and put the
// original repositories file back (apk spec §7).
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))
	for _, c := range []struct{ env, id, from string }{
		{"dockerfile", "dockerfile.alpine", "FROM alpine:"},
		{"chainguard", "dockerfile.chainguard", "FROM cgr.dev/chainguard/wolfi-base"},
	} {
		id, from, body := c.id, c.from, snips[c.env][c.id]
		for _, w := range []string{from, "ARG APK_MIRROR=http://m:8080", `[ -z "$APK_MIRROR" ] || sed -i.kissmirror.bak -E`,
			"apk add --no-cache $PACKAGES", "mv /etc/apk/repositories.kissmirror.bak /etc/apk/repositories"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if n := strings.Count(body, "RUN "); n != 1 {
			t.Errorf("%s: %d RUN steps", id, n)
		}
	}
}

// listing is the Lookup of a configuration that lists the named apk repos.
func listing(names ...string) func(string) *config.Repo {
	return func(name string) *config.Repo {
		if slices.Contains(names, name) {
			return apkRepo(name, "", "http://x/")
		}
		return nil
	}
}

// A distribution's repo exists only when listed (defaults spec §8): a guide
// rewrites a repositories file to it only then, and otherwise carries a
// comment naming the repo to list, and runs no sed at all rather than one
// with nothing to rewrite. The prose promises the mirror only for what is
// listed.
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		name   string
		repo   *config.Repo
		listed []string
		// unlisted are the distributions whose snippets must carry the
		// note and no sed.
		unlisted []string
	}{
		{"alpine alone", guideRepos()[0], []string{"alpine"}, []string{"wolfi", "chainguard"}},
		{"wolfi alone", guideRepos()[1], []string{"wolfi"}, []string{"alpine", "chainguard"}},
		{"chainguard alone", guideRepos()[3], []string{"chainguard"}, []string{"alpine", "wolfi"}},
		{"a company's alone", guideRepos()[2], []string{"acme-apk"}, []string{"alpine", "wolfi", "chainguard"}},
		{"all", guideRepos()[2], []string{"acme-apk", "alpine", "wolfi", "chainguard"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := guides.DataForHost(m, c.repo, "")
			d.Lookup = listing(c.listed...)
			snips := renderAll(t, d)
			for distro, ids := range map[string][][2]string{
				"alpine":     {{"alpine", "repositories.alpine"}, {"dockerfile", "dockerfile.alpine"}},
				"wolfi":      {{"wolfi", "repositories.wolfi"}},
				"chainguard": {{"chainguard", "repositories.chainguard"}, {"chainguard", "dockerfile.chainguard"}},
			} {
				missing := slices.Contains(c.unlisted, distro)
				for _, id := range ids {
					body := snips[id[0]][id[1]]
					note := "# " + strings.ToUpper(distro[:1]) + distro[1:]
					hasNote := strings.Contains(body, note) && strings.Contains(body, "add "+distro+": under repos:")
					if hasNote != missing || strings.Contains(body, "sed -i") == missing {
						t.Errorf("%s: note %v, sed %v, want the note %v:\n%s", id[1], hasNote, strings.Contains(body, "sed -i"), missing, body)
					}
					if missing && strings.Contains(body, m+"/"+distro) {
						t.Errorf("%s names %s, which is not listed:\n%s", id[1], distro, body)
					}
				}
				for _, env := range []string{distro} {
					g, err := guideFor(env).Render(d)
					if err != nil {
						t.Fatal(err)
					}
					prose := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
					through := regexp.MustCompile(`(through |` + regexp.QuoteMeta(m) + `/)` + distro + `([^-\w]|$)`)
					if missing && through.MatchString(prose) {
						t.Errorf("the %s guide sends traffic through %s, which is not listed:\n%s", env, distro, prose)
					}
				}
			}
		})
	}
}

// A configuration that lists every distribution renders the guides exactly
// as one rendered without a configuration.
func TestGuidesWithEveryRepoListed(t *testing.T) {
	for _, repo := range guideRepos() {
		d := guides.DataForHost("http://m:8080", repo, "")
		without := renderAll(t, d)
		d.Lookup = listing("alpine", "wolfi", "chainguard", "acme-apk")
		for env, snips := range renderAll(t, d) {
			for id, body := range snips {
				if body != without[env][id] {
					t.Errorf("%s/%s for %s differs:\n%s\nwant\n%s", env, id, repo.Name, body, without[env][id])
				}
			}
		}
	}
}

// A repo of a distribution's preset under another name is the one its
// guides rewrite to; the other distribution keeps the catalogue's name.
func TestDistributionRepoNames(t *testing.T) {
	d := guides.DataForHost("http://m:8080", apkRepo("mirror-alpine", alpinePreset, "https://dl-cdn.alpinelinux.org/alpine/"), "")
	snips := renderAll(t, d)
	if !strings.Contains(snips["alpine"]["repositories.alpine"], "http://m:8080/mirror-alpine") ||
		!strings.Contains(snips["dockerfile"]["dockerfile.alpine"], "${APK_MIRROR}/mirror-alpine") ||
		!strings.Contains(snips["wolfi"]["repositories.wolfi"], "http://m:8080/wolfi") {
		t.Errorf("names:\n%s\n%s\n%s", snips["alpine"]["repositories.alpine"], snips["dockerfile"]["dockerfile.alpine"], snips["wolfi"]["repositories.wolfi"])
	}
}

// The company repository's guide names the repo it is rendered for when
// that is not a distribution's, and asks for the name otherwise, rather
// than make one up (apk spec §5.3).
func TestPrivateGuide(t *testing.T) {
	for _, c := range []struct {
		repo *config.Repo
		want string
	}{
		{guideRepos()[2], `REPO="${REPO:-acme-apk}"`},
		{guideRepos()[0], `REPO="${REPO:?set REPO to the name`},
	} {
		body := renderAll(t, guides.DataForHost("http://m:8080", c.repo, ""))["private"]["repositories.private"]
		// REPO_PATH may be empty: melange writes <arch>/ at the root.
		if !strings.Contains(body, c.want) || !strings.Contains(body, "/etc/apk/keys/") || !strings.Contains(body, ">> /etc/apk/repositories") ||
			!strings.Contains(body, `REPO_PATH="${REPO_PATH-}"`) || !strings.Contains(body, `LINE="http://m:8080/$REPO${REPO_PATH:+/$REPO_PATH}"`) {
			t.Errorf("%s:\n%s", c.repo.Name, body)
		}
	}
}

// Every guide's pitfalls say what §7 lists: apk add --no-cache still
// fetches the index through the mirror; an index fetched elsewhere gets the
// packages proxied; http works; the mirror's URL stays in a layer unless
// the restore runs.
func TestPitfallsCoverSpec7(t *testing.T) {
	for _, host := range []string{"http://m:8080", "https://m"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, guideRepos()[0], ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, w := range []string{"`apk add --no-cache` still fetches the index through the mirror", "proxied, not cached", "http", "into that image layer"} {
				if !strings.Contains(p, w) {
					t.Errorf("%s (%s): the pitfalls lack %q:\n%s", tpl.Env(), host, w, p)
				}
			}
		}
	}
}

// wolfi-base carries Chainguard's keys and no wget or curl, so the
// chainguard guide fetches no key; the Wolfi guide still fetches Wolfi's,
// through the mirror, for an image that lacks it (apk spec §7), and the
// company repository's guide fetches its key: both with wget or curl,
// whichever the image has, and their pitfalls say how a Dockerfile fetches
// it on an image with neither.
func TestKeyFetch(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[2], ""))
	for _, c := range []struct{ env, id, fetch, add string }{
		{"wolfi", "repositories.wolfi", "[ -s /etc/apk/keys/wolfi-signing.rsa.pub ] || fetch /etc/apk/keys/wolfi-signing.rsa.pub http://m:8080/wolfi/wolfi-signing.rsa.pub", "`ADD http://m:8080/wolfi/wolfi-signing.rsa.pub /etc/apk/keys/`"},
		{"private", "repositories.private", `fetch "/etc/apk/keys/$(basename "$KEY")" "http://m:8080/$REPO/$KEY"`, "`ADD http://m:8080/acme-apk/<key> /etc/apk/keys/`"},
	} {
		body := snips[c.env][c.id]
		if !strings.Contains(body, c.fetch) || strings.Count(body, "\nfetch() {") != 1 || strings.Contains(body, "wget -q -O /etc") {
			t.Errorf("%s does not fetch the key with wget or curl:\n%s", c.id, body)
		}
		g, err := guideFor(c.env).Render(guides.DataForHost("http://m:8080", guideRepos()[2], ""))
		if err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(g.Pitfalls, "\n"); !strings.Contains(p, c.add) || !strings.Contains(p, "wget or curl") {
			t.Errorf("%s: the pitfalls do not say how to fetch the key with neither:\n%s", c.env, p)
		}
	}
	for _, id := range []string{"repositories.chainguard", "dockerfile.chainguard"} {
		if body := snips["chainguard"][id]; strings.Contains(body, "wget") || strings.Contains(body, "curl -") || strings.Contains(body, "/etc/apk/keys/") {
			t.Errorf("%s fetches a key:\n%s", id, body)
		}
	}
}

// The guides' fetch runs under sh with wget alone, as Alpine's busybox has
// it, with curl alone, and fails with neither, as on wolfi-base, rather
// than leave an empty key behind.
func TestFetchWithWgetOrCurl(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))["wolfi"]["repositories.wolfi"]
	var fn string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "fetch() {") {
			fn = l
		}
	}
	if fn == "" {
		t.Fatalf("no fetch function:\n%s", body)
	}
	// Fake tools that write what they were asked for.
	fakes := map[string]string{
		"wget": "#!/bin/sh\n[ \"$1 $2\" = \"-q -O\" ] || exit 2\necho \"wget $4\" > \"$3\"\n",
		"curl": "#!/bin/sh\n[ \"$1 $2\" = \"-fsS -o\" ] || exit 2\necho \"curl $4\" > \"$3\"\n",
	}
	for _, c := range []struct {
		tools []string
		want  string
	}{{[]string{"wget"}, "wget http://m/k"}, {[]string{"curl"}, "curl http://m/k"}, {[]string{"wget", "curl"}, "wget http://m/k"}, {nil, ""}} {
		bin, out := t.TempDir(), filepath.Join(t.TempDir(), "key")
		for _, tool := range c.tools {
			if err := os.WriteFile(filepath.Join(bin, tool), []byte(fakes[tool]), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(sh, "-ec", fn+"\nfetch "+out+" http://m/k")
		cmd.Env = []string{"PATH=" + bin}
		msg, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(out)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("with no tool: fetch passed (%s)", msg)
		case c.want != "" && (err != nil || strings.TrimSpace(string(got)) != c.want):
			t.Errorf("with %v: %v, %q (%s)", c.tools, err, got, msg)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apk/`
Expected: build failure: `undefined: alpinePreset`, `undefined: Templates`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/apk/guides.go`:

```go
package apk

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation. They are text templates, as the other formats'
// are: what they render is a command or a file a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (apk spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of apk spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "alpine", title: "Alpine Linux", snippets: []snippetSpec{
		{id: "repositories.alpine", title: "Point /etc/apk/repositories at the mirror", lang: "bash"},
		{id: "apk.check", title: "Check that every repository goes through the mirror", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.alpine", title: "An Alpine image", lang: "dockerfile"},
	}},
	{env: "wolfi", title: "Wolfi", snippets: []snippetSpec{
		{id: "repositories.wolfi", title: "Point a Wolfi system at the mirror", lang: "bash"},
	}},
	{env: "chainguard", title: "Chainguard (wolfi-base)", snippets: []snippetSpec{
		{id: "repositories.chainguard", title: "Point wolfi-base at the mirror", lang: "bash"},
		{id: "dockerfile.chainguard", title: "A wolfi-base image", lang: "dockerfile"},
	}},
	{env: "private", title: "A company apk repository", snippets: []snippetSpec{
		{id: "repositories.private", title: "Add the repository and its key", lang: "bash"},
	}},
}

// Templates are the apk guides of §7, one per environment.
func Templates() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// commonFile holds the blocks every environment's template may use: the
// pitfalls §7 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("apk: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("apk: guide %s: %v", s.env, err))
		}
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
	out := guides.Guide{Format: config.FormatAPK, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("apk: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("apk: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("apk: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// The presets of the distributions (§5.1), whose URLs the guides rewrite
// in /etc/apk/repositories.
const (
	alpinePreset     = "dl-cdn.alpinelinux.org"
	wolfiPreset      = "packages.wolfi.dev"
	chainguardPreset = "apk.cgr.dev"
)

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo
	Insecure bool   // plain http

	// Alpine, Wolfi and Chainguard are the repos a distribution's
	// repositories file is rewritten to: the catalogue's names, or the
	// guide's own repo's when it is on the distribution's preset. The Has
	// fields say whether the configuration lists them: a repo exists only
	// when listed (defaults spec §8), and a guide rewrites nothing to a repo
	// that would answer 404; the Note fields are then the comment a snippet
	// carries instead, saying which repo to list.
	Alpine, Wolfi, Chainguard             string
	AlpineHas, WolfiHas, ChainguardHas    bool
	AlpineNote, WolfiNote, ChainguardNote string
	AlpineURL, WolfiURL, ChainguardURL    string // Host/Alpine, Host/Wolfi, Host/Chainguard

	// The Sed fields are the sed expressions that rewrite the
	// distribution's URL to the mirror in /etc/apk/repositories, for a
	// command run as it is; the SedBuild fields are the same with the
	// mirror's host taken from $APK_MIRROR, for a Dockerfile.
	AlpineSed, WolfiSed, ChainguardSed                string
	AlpineSedBuild, WolfiSedBuild, ChainguardSedBuild string

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is not a distribution's, "" otherwise, and the
	// snippet then asks for its name (§5.3).
	Private string
}

// The notes a snippet carries for a distribution's repo that is not listed.
const (
	alpineNote     = "Alpine's repositories stay on dl-cdn.alpinelinux.org: add %s: under repos: to mirror them."
	wolfiNote      = "Wolfi's repository stays on packages.wolfi.dev: add %s: under repos: to mirror it."
	chainguardNote = "Chainguard's repository stays on apk.cgr.dev: add %s: under repos: to mirror it."
)

// distroRepo is the repo of a distribution: the guide's own repo when it is
// on the distribution's preset, the catalogue's name otherwise.
func distroRepo(repo *config.Repo, def, preset string) string {
	if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Preset == preset }) {
		return repo.Name
	}
	return def
}

// listed reports whether the configuration has the apk repo name. Without a
// configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatAPK
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("apk: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure,
		Alpine:     distroRepo(d.Repo, "alpine", alpinePreset),
		Wolfi:      distroRepo(d.Repo, "wolfi", wolfiPreset),
		Chainguard: distroRepo(d.Repo, "chainguard", chainguardPreset),
	}
	v.AlpineURL, v.WolfiURL, v.ChainguardURL = host+"/"+v.Alpine, host+"/"+v.Wolfi, host+"/"+v.Chainguard
	v.AlpineHas, v.WolfiHas, v.ChainguardHas = listed(d, v.Alpine), listed(d, v.Wolfi), listed(d, v.Chainguard)
	if v.AlpineHas {
		v.AlpineSed = alpineRewrite.sed("'", host+"/"+v.Alpine)
		v.AlpineSedBuild = alpineRewrite.sed(`"`, "${APK_MIRROR}/"+v.Alpine)
	} else {
		v.AlpineNote = fmt.Sprintf(alpineNote, v.Alpine)
	}
	if v.WolfiHas {
		v.WolfiSed = wolfiRewrite.sed("'", host+"/"+v.Wolfi)
		v.WolfiSedBuild = wolfiRewrite.sed(`"`, "${APK_MIRROR}/"+v.Wolfi)
	} else {
		v.WolfiNote = fmt.Sprintf(wolfiNote, v.Wolfi)
	}
	if v.ChainguardHas {
		v.ChainguardSed = chainguardRewrite.sed("'", host+"/"+v.Chainguard)
		v.ChainguardSedBuild = chainguardRewrite.sed(`"`, "${APK_MIRROR}/"+v.Chainguard)
	} else {
		v.ChainguardNote = fmt.Sprintf(chainguardNote, v.Chainguard)
	}
	if d.Repo.Name != v.Alpine && d.Repo.Name != v.Wolfi && d.Repo.Name != v.Chainguard {
		v.Private = d.Repo.Name
	}
	return v, nil
}

// rewrite is a distribution's URL in /etc/apk/repositories: from is an
// extended regular expression (sed -E, busybox's included) matching the
// URL up to what follows it, which it captures as group n so the
// replacement can put it back: only the whole URL may match, not
// …/alpine-something. Alpine's URL is followed by the branch; Wolfi's and
// Chainguard's are a whole repository, whose trailing slash is dropped,
// since apk would add its own and the mirror refuses an empty path segment.
type rewrite struct {
	from string
	n    int
}

var (
	// Alpine's CDN, and cdn.alpinelinux.org, which alpine:edge names
	// (edge/main, with no /alpine; checked on 2026-09-26) and which serves
	// the same tree with and without /alpine.
	alpineRewrite = rewrite{`https?://(dl-cdn\.alpinelinux\.org/alpine|cdn\.alpinelinux\.org(/alpine)?)(/|$)`, 3}
	// Wolfi's repository only: wolfi-base names apk.cgr.dev/chainguard,
	// Chainguard's repository with keys of its own, which the chainguard
	// guide rewrites to the chainguard repo (apk spec §5.1).
	wolfiRewrite      = rewrite{`https?://packages\.wolfi\.dev/os/?([[:space:]]|$)`, 1}
	chainguardRewrite = rewrite{`https?://apk\.cgr\.dev/chainguard/?([[:space:]]|$)`, 1}
)

// sed writes the expression in single quotes for a command (the mirror
// spelled out) or in double quotes for a Dockerfile (the mirror a variable,
// and the "$" of the expression escaped from the shell).
func (r rewrite) sed(quote, to string) string {
	from := r.from
	if quote == `"` {
		from = strings.ReplaceAll(from, "$", `\$`)
	}
	return fmt.Sprintf(`%ss#%s#%s\%d#%s`, quote, from, to, r.n, quote)
}
```

Create `internal/format/apk/guides/alpine.tmpl`:

```gotemplate
{{define "purpose"}}
{{- if .AlpineHas}}
Point an Alpine system at this instance: every branch and section of dl-cdn.alpinelinux.org through {{.Alpine}}. Only the host and the path change, so the branch, the sections and the keys stay what the system had.
{{- else}}
Point an Alpine system at this instance once {{.Alpine}} is listed under `repos:`: until then its repositories stay on dl-cdn.alpinelinux.org.
{{- end}}
{{end}}

{{define "snippet:repositories.alpine"}}
# As root, on Alpine Linux: the image lists main and community of its
# branch (v3.x, or edge) on dl-cdn.alpinelinux.org (cdn.alpinelinux.org on
# edge), and the sed points each line at the mirror, whatever the branch.
{{- if .AlpineNote}}
# {{.AlpineNote}}
{{- end}}
{{- if .AlpineSed}}
sed -i -E {{.AlpineSed}} /etc/apk/repositories
{{- end}}
apk update
{{end}}

{{define "snippet:apk.check"}}
apk update
# The repositories that name the mirror.
# grep exits 1 when none does: under sh -e that stops the script, and that
# is the check failing.
grep -F '{{.Host}}/' /etc/apk/repositories
# Those left on Alpine's CDN, if any.
grep -F 'cdn.alpinelinux.org' /etc/apk/repositories || echo "every Alpine repository goes through {{.Host}}"
{{end}}

{{define "check"}}
{{- if .AlpineHas}}
`apk update` names {{.AlpineURL}}/<branch>/main and community in its lines, and `wget -qS -O /dev/null {{.AlpineURL}}/v3.24/main/x86_64/APKINDEX.tar.gz` shows an `X-KissMirror-Cache` header. Install a package on two machines: the dashboard at {{.Host}}/ counts a miss for the first and a hit for the second in the {{.Alpine}} row.
{{- else}}
Until {{.Alpine}} is listed under `repos:`, `apk update` fetches Alpine's indexes from dl-cdn.alpinelinux.org, and `grep -F '{{.Host}}/' /etc/apk/repositories` prints nothing.
{{- end}}
{{end}}

{{define "pitfalls"}}
{{if .AlpineHas}}The sed rewrites dl-cdn.alpinelinux.org and cdn.alpinelinux.org (which alpine:edge names) only: a system set up with another Alpine mirror names that mirror's URL instead, which you replace with {{.AlpineURL}}/ by hand.{{end}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apk/guides/chainguard.tmpl`:

```gotemplate
{{define "purpose"}}
{{- if .ChainguardHas}}
Point wolfi-base, or any image that names apk.cgr.dev/chainguard, at this instance: Chainguard's public repository, every architecture, through {{.Chainguard}}. The image carries Chainguard's keys, so only the repositories line changes.
{{- else}}
Point wolfi-base at this instance once {{.Chainguard}} is listed under `repos:`: until then its repository stays on apk.cgr.dev.
{{- end}}
{{end}}

{{define "snippet:repositories.chainguard"}}
# As root, on cgr.dev/chainguard/wolfi-base or an image built from it: its
# /etc/apk/repositories names https://apk.cgr.dev/chainguard, and it carries
# the keys that sign that repository's index.
{{- if .ChainguardNote}}
# {{.ChainguardNote}}
{{- end}}
{{- if .ChainguardSed}}
sed -i -E {{.ChainguardSed}} /etc/apk/repositories
{{- end}}
apk update
{{end}}

{{define "snippet:dockerfile.chainguard"}}
# Builds through KissMirror by default; from apk.cgr.dev with:
#   docker build --build-arg APK_MIRROR= .
FROM cgr.dev/chainguard/wolfi-base
ARG APK_MIRROR={{.Host}}
ARG PACKAGES="ca-certificates curl"
# The sed points the image's repository at the mirror. The last line is
# optional: it puts the original file back, so that the image does not
# carry the mirror's URL.
{{- if .ChainguardNote}}
# {{.ChainguardNote}}
{{- end}}
RUN set -e; \
{{- if .ChainguardSedBuild}}
    [ -z "$APK_MIRROR" ] || sed -i.kissmirror.bak -E {{.ChainguardSedBuild}} /etc/apk/repositories; \
{{- end}}
    apk add --no-cache $PACKAGES; \
    [ ! -f /etc/apk/repositories.kissmirror.bak ] || mv /etc/apk/repositories.kissmirror.bak /etc/apk/repositories
{{end}}

{{define "check"}}
{{- if .ChainguardHas}}
`apk update` names {{.ChainguardURL}}, and the dashboard at {{.Host}}/ counts the downloads in the {{.Chainguard}} row. Build the Dockerfile twice with `docker build --no-cache .`: the second build is all hits.
{{- else}}
Until {{.Chainguard}} is listed under `repos:`, `apk update` fetches Chainguard's index from apk.cgr.dev, and `grep -F '{{.Host}}/' /etc/apk/repositories` prints nothing.
{{- end}}
{{end}}

{{define "pitfalls"}}
wolfi-base names https://apk.cgr.dev/chainguard, not packages.wolfi.dev: the wolfi guide's sed leaves such an image on the internet, and this one is the guide for it. The sed rewrites apk.cgr.dev/chainguard only.
apk.cgr.dev answers every package download with a redirect to Cloudflare R2: the mirror follows it, so an egress firewall in front of the mirror must allow the R2 host as well, which `kissmirror presets` prints. The clients reach the mirror only.
The image carries no wget or curl and needs none: its keys are already in /etc/apk/keys.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apk/guides/common.tmpl`:

```gotemplate
{{/*
Blocks shared by every environment: the pitfalls of apk spec §7, one line
each, since a pitfall is one line of the guide.
*/}}

{{define "pitfall:http"}}
{{- if .Insecure}}This instance is addressed over plain http, which apk takes: it verifies the signed index and every package's checksum itself, so http loses nothing apk relies on.
{{- else}}This instance is addressed over https, which Alpine and Wolfi images can reach with the certificates they ship; with a private certificate authority, add its certificate to the image first. Plain http works as well: apk verifies the signed index and every package's checksum itself.
{{- end}}
{{- end}}

{{define "fetch"}}
# fetch FILE URL: with wget or curl, whichever the image has.
fetch() { if command -v wget >/dev/null; then wget -q -O "$1" "$2"; else curl -fsS -o "$1" "$2"; fi; }
{{- end}}

{{define "pitfalls:common"}}
`apk add --no-cache` still fetches the index through the mirror, and that is what makes the packages cached: a package file is stored when the mirror served the index that lists it.
An image whose index was fetched elsewhere, or before the mirror last started, gets its packages proxied, not cached, until `apk update` or the next `apk add --no-cache` runs through the mirror.
{{template "pitfall:http" .}}
A repositories file rewritten in a `RUN` step carries the mirror's URL into that image layer unless the same `RUN` puts the original back, as the Dockerfile guides' last line does.
{{end}}
```

Create `internal/format/apk/guides/dockerfile.tmpl`:

```gotemplate
{{define "purpose"}}
Install an Alpine image's packages through this instance while it builds, and ship an image that does not name the mirror.
{{end}}

{{define "snippet:dockerfile.alpine"}}
# Builds through KissMirror by default; from Alpine's own CDN with:
#   docker build --build-arg APK_MIRROR= .
FROM alpine:3.24
ARG APK_MIRROR={{.Host}}
ARG PACKAGES="ca-certificates curl"
# The sed points the image's repositories at the mirror. The last line is
# optional: it puts the original file back, so that the image does not
# carry the mirror's URL.
{{- if .AlpineNote}}
# {{.AlpineNote}}
{{- end}}
RUN set -e; \
{{- if .AlpineSedBuild}}
    [ -z "$APK_MIRROR" ] || sed -i.kissmirror.bak -E {{.AlpineSedBuild}} /etc/apk/repositories; \
{{- end}}
    apk add --no-cache $PACKAGES; \
    [ ! -f /etc/apk/repositories.kissmirror.bak ] || mv /etc/apk/repositories.kissmirror.bak /etc/apk/repositories
{{end}}

{{define "check"}}
Build twice with `docker build --no-cache .`: the dashboard at {{.Host}}/ counts misses for the first build and hits for the second. `docker run --rm <image> grep -F {{.Host}} /etc/apk/repositories` prints nothing when the last line ran.
{{end}}

{{define "pitfalls"}}
The mirror is a build argument whose default is the mirror: a CI job builds through it with no flag, and `--build-arg APK_MIRROR=` builds from Alpine's own CDN where the mirror cannot be reached.
The sed, the install and the restore are one `RUN`: split across several, the rewritten repositories file stays in a layer of the image even when a later step puts it back.
{{if .AlpineHas}}The rewrite sends Alpine to {{.Alpine}}: with a repo named otherwise on this instance, change the name in the sed.{{end}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apk/guides/private.tmpl`:

```gotemplate
{{define "purpose"}}
Use a company apk repository through {{if .Private}}{{.Private}}{{else}}a repo of its own on this instance{{end}}: signed indexes cannot be merged, so the repository is its own repo and its own line in `/etc/apk/repositories`, after the distribution's.
{{end}}

{{define "snippet:repositories.private"}}
# As root. The repository is a repo of its own under repos:, and gets a
# line of its own after the distribution's. REPO_PATH is where its index is
# below the repo (v3.24/acme for v3.24/acme/<arch>/APKINDEX.tar.gz), empty
# when <arch>/ is at the repo's root, as melange writes it; KEY is its
# public key's path below the repo, which apk needs in /etc/apk/keys.
{{- if .Private}}
REPO="${REPO:-{{.Private}}}"
{{- else}}
REPO="${REPO:?set REPO to the name of the company repository's repo under repos:}"
{{- end}}
REPO_PATH="${REPO_PATH-}"
KEY="${KEY:?set KEY to the path of the repository's public key below the repo, such as keys/acme.rsa.pub}"
LINE="{{.Host}}/$REPO${REPO_PATH:+/$REPO_PATH}"
{{- template "fetch"}}
fetch "/etc/apk/keys/$(basename "$KEY")" "{{.Host}}/$REPO/$KEY"
grep -qxF "$LINE" /etc/apk/repositories || echo "$LINE" >> /etc/apk/repositories
apk update
{{end}}

{{define "check"}}
`apk update` names {{.Host}}/{{if .Private}}{{.Private}}{{else}}<repo>{{end}}/<path> and counts its packages, and the dashboard at {{.Host}}/ counts the downloads in the {{if .Private}}{{.Private}}{{else}}repo's{{end}} row.
{{end}}

{{define "pitfalls"}}
A repository kept beside the distribution's in one repo is a pin on its path (`names: [v3.24/acme/*]` on the company upstream): each index is still its own, and its packages follow the upstream whose index listed them.
The key is fetched with wget or curl, whichever the image has; Wolfi and Chainguard images, wolfi-base among them, have neither. In a Dockerfile, `ADD` fetches it instead, as the first step after `FROM`: `ADD {{.Host}}/{{if .Private}}{{.Private}}{{else}}<repo>{{end}}/<key> /etc/apk/keys/`.
The key is fetched once; a repository that rotates its key needs the new one in /etc/apk/keys before its next index is signed with it.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apk/guides/wolfi.tmpl`:

```gotemplate
{{define "purpose"}}
{{- if .WolfiHas}}
Point a Wolfi system at this instance: packages.wolfi.dev/os, every architecture, through {{.Wolfi}}, and its signing key at {{.WolfiURL}}/wolfi-signing.rsa.pub. For wolfi-base, which names Chainguard's repository instead, see the chainguard guide.
{{- else}}
Point a Wolfi system at this instance once {{.Wolfi}} is listed under `repos:`: until then its repository stays on packages.wolfi.dev.
{{- end}}
{{end}}

{{define "snippet:repositories.wolfi"}}
# As root, on a Wolfi image whose /etc/apk/repositories names
# https://packages.wolfi.dev/os (one built with apko or melange, say).
{{- if .WolfiNote}}
# {{.WolfiNote}}
{{- else}}
# The key, through the mirror, for an image that does not carry it.
{{- template "fetch"}}
[ -s /etc/apk/keys/wolfi-signing.rsa.pub ] || fetch /etc/apk/keys/wolfi-signing.rsa.pub {{.WolfiURL}}/wolfi-signing.rsa.pub
{{- end}}
{{- if .WolfiSed}}
sed -i -E {{.WolfiSed}} /etc/apk/repositories
{{- end}}
apk update
{{end}}

{{define "check"}}
{{- if .WolfiHas}}
`apk update` names {{.WolfiURL}}, and the dashboard at {{.Host}}/ counts the downloads in the {{.Wolfi}} row.
{{- else}}
Until {{.Wolfi}} is listed under `repos:`, `apk update` fetches Wolfi's index from packages.wolfi.dev, and `grep -F '{{.Host}}/' /etc/apk/repositories` prints nothing.
{{- end}}
{{end}}

{{define "pitfalls"}}
The sed rewrites packages.wolfi.dev/os only. The wolfi-base image names https://apk.cgr.dev/chainguard, Chainguard's own repository, which this sed leaves alone: for wolfi-base, follow the chainguard guide.
Wolfi publishes one repository for every architecture{{if .WolfiHas}}, at the root of {{.WolfiURL}}{{end}}: apk adds the architecture itself, so the line names no branch and no section.
{{if .WolfiHas}}The key is fetched with wget or curl, whichever the image has, and only when the image lacks it; an apko- or melange-built image may have neither. In a Dockerfile, `ADD {{.WolfiURL}}/wolfi-signing.rsa.pub /etc/apk/keys/` fetches it instead, as the first step after `FROM`.
{{end}}Wolfi's packages are not signed one by one: apk checks each against the signed index, which is why the key matters and why the index must come through the mirror for the packages to be cached.
{{template "pitfalls:common" .}}
{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apk/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/apk/guides internal/format/apk/guides.go internal/format/apk/guides_test.go
git commit -m "feat(apk): guides for Alpine, Dockerfiles, Wolfi, Chainguard and a company repository (apk spec §7, §12)"
```

---

### Task 5: Format apk: the classes, the generations, the lookup and the handler; registration

The format itself. `classify` sorts a path into listing, index, package or other (apk spec §4.1, §12). Indexes are served with `ServeRevalidated` through a writer that caps `Cache-Control: max-age` at the ttl and keeps `ReadFrom` for sendfile; the directory is marked in the registry before the serve and the generation noted after it. A package hit is served from the store with no index read; a miss looks the file name up in the tables of the directory's noted generations, newest first, per upstream in order, and fills it with `ServeFile` and a `ResolveVerifier` built from the matching entry; an index whose fill is still committing is waited for with `Settle`; a directory is dropped only when the store no longer holds its index; a file no table lists goes through `ServePassthrough` with one event. Other paths are revalidated like raw files; the deny list matches the package name and the file name; the engine's pin check gets `P` or, for a path-pinned upstream, the path. `PackageName` returns `P` for the index. The format is registered in the binary.

**Files:**
- Create: `internal/format/apk/apk.go`
- Create: `internal/format/apk/handler.go`
- Create: `internal/format/apk/lookup.go`
- Create: `internal/format/apk/package.go`
- Create: `internal/format/apk/events.go`
- Replace: `cmd/kissmirror/formats.go`
- Test: `internal/format/apk/harness_test.go`
- Test: `internal/format/apk/handler_test.go`
- Test: `internal/format/apk/index_serve_test.go`
- Test: `internal/format/apk/lookup_test.go`
- Test: `internal/format/apk/package_test.go`
- Test: `internal/format/apk/sendfile_test.go`
- Test: `cmd/kissmirror/apk_cmd_test.go`
- Test: `cmd/kissmirror/serve_apk_test.go`

**Interfaces:**
- Consumes: Task 1 (`ResolveVerifier`, `Settle`), Task 2 (`FormatAPK`, `Deps.Config`, `APK.IndexCache`, `DefaultAPKIndexCache`), Task 3 (`parseIndex`, `table`, `newVerifier`), Task 4 (`Templates`); the engine's `ServeRevalidated`, `ServeFile`, `ServePassthrough`, `OpenFile`, `Held`, `Candidates`, `Record`, `Fail`; `metrics.Events`.
- Produces: `type Format`; `func New(d format.Deps) *Format`; `Name() string` = `"apk"`; `Handler(repo *config.Repo) http.Handler`; `PackageName(key string) string`; `Guides() []guides.Template`; `newFormats` returns an `"apk"` entry.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apk/harness_test.go`:

```go
package apk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ and counts the requests
// of each path, the way dl-cdn.alpinelinux.org or packages.wolfi.dev does:
// an ETag, conditional requests, and, for Wolfi, Cache-Control: no-store.
type fakeUpstream struct {
	*httptest.Server
	mu      sync.Mutex
	files   map[string]string // path below the base → body
	hits    map[string]int    // full request path → count
	down    bool              // every request fails with 500
	noStore bool              // answers carry Cache-Control: no-store, as Wolfi's
	// stalls holds a GET of a path after the first half of its body, until
	// the channel is closed.
	stalls map[string]chan struct{}
	// holds keeps any request for a path, before it is answered, until the
	// channel is closed.
	holds map[string]chan struct{}
	base  string // "/alpine/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		body, ok := u.files[strings.TrimPrefix(r.URL.Path, u.base)]
		down, noStore := u.down, u.noStore
		stall := u.stalls[strings.TrimPrefix(r.URL.Path, u.base)]
		hold := u.holds[strings.TrimPrefix(r.URL.Path, u.base)]
		u.mu.Unlock()
		if hold != nil {
			<-hold
			u.mu.Lock()
			body, ok = u.files[strings.TrimPrefix(r.URL.Path, u.base)]
			u.mu.Unlock()
		}
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header()["Content-Type"] = nil
		if stall != nil && r.Method == http.MethodGet {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			io.WriteString(w, body[:len(body)/2])
			w.(http.Flusher).Flush()
			<-stall
			io.WriteString(w, body[len(body)/2:])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) put(p, body string) {
	u.mu.Lock()
	u.files[p] = body
	u.mu.Unlock()
}

// stall makes the GETs of a path stop after the first half of the body
// until the returned func is called.
func (u *fakeUpstream) stall(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.stalls == nil {
		u.stalls = map[string]chan struct{}{}
	}
	u.stalls[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// hold keeps the requests of a path, before they are answered, until the
// returned func is called: they are then answered with what the upstream
// holds at that moment.
func (u *fakeUpstream) hold(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.holds == nil {
		u.holds = map[string]chan struct{}{}
	}
	u.holds[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

func (u *fakeUpstream) setDown(down bool) {
	u.mu.Lock()
	u.down = down
	u.mu.Unlock()
}

// hitsOf counts the requests for a path below the base.
func (u *fakeUpstream) hitsOf(p string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[u.base+p]
}

// ---- A repository, as an upstream publishes it ----

// repoDir is one directory of a repository: its packages and the index
// that lists them.
type repoDir struct {
	dir  string // "v3.24/main/x86_64", "x86_64"
	sig  string // the index's signature: "RSA", "RSA256", ""
	pkgs []pkg
	// unlisted are published without an entry in the index.
	unlisted []pkg
}

// publish puts a directory on an upstream: every package file and the
// index. A package file already there is kept, as an upstream keeps the
// files of the generation before.
func (u *fakeUpstream) publish(t *testing.T, d repoDir) string {
	t.Helper()
	for _, p := range append(slices.Clone(d.pkgs), d.unlisted...) {
		u.put(d.dir+"/"+p.file(), string(p.build(t).bytes))
	}
	idx := string(apkindex(t, indexOpts{sig: d.sig}, d.pkgs...))
	u.put(indexPath(d.dir), idx)
	return idx
}

// ---- The rig ----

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

// hookStore is the rig's store as the engine sees it, with a hook run after
// an Open that found nothing, for a context that carries hookKey: a test
// runs something between a lookup's look at the store and what follows it.
// The objects of the keys in failing fail to read past their first bytes,
// as a disk that returns EIO.
type hookStore struct {
	store.Store
	mu      sync.Mutex
	onMiss  func(store.ID)
	failing map[string]bool
}

// errEIO is the read failure of a failing object.
var errEIO = errors.New("input/output error")

// failingObject reads its first n bytes, then fails.
type failingObject struct {
	store.Object
	n int
}

func (o *failingObject) Read(p []byte) (int, error) {
	if o.n <= 0 {
		return 0, errEIO
	}
	if len(p) > o.n {
		p = p[:o.n]
	}
	n, err := o.Object.Read(p)
	o.n -= n
	return n, err
}

// fail makes the objects of a key fail to read past their first bytes, or
// read whole again.
func (s *hookStore) fail(key string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing == nil {
		s.failing = map[string]bool{}
	}
	s.failing[key] = fail
}

type hookKey struct{}

func (s *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := s.Store.Open(ctx, id)
	s.mu.Lock()
	failing := s.failing[id.Key]
	s.mu.Unlock()
	if err == nil && failing {
		obj = &failingObject{Object: obj, n: 64}
	}
	if errors.Is(err, store.ErrNotFound) && ctx.Value(hookKey{}) != nil {
		s.mu.Lock()
		hook := s.onMiss
		s.onMiss = nil
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
	}
	return obj, m, err
}

// nopIndex is the engine's index: the format never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error      { return nil }
func (nopIndex) Delete(_, _, _ string) error { return nil }

type answer struct {
	path string
	out  cache.Outcome
}

// rigOptions shape a rig.
type rigOptions struct {
	upstreams  []string // names, in order; default one, "up"
	names      map[string][]string
	ttl        time.Duration
	indexCache config.Size
	deny       []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /alpine the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	hooks   *hookStore
	repo    *config.Repo
	cfg     *config.Config
	fmt     *Format
	ups     map[string]*fakeUpstream
	reg     *metrics.Registry
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	mu      sync.Mutex
	answers []answer
}

func newRig(t *testing.T, o rigOptions) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if o.upstreams == nil {
		o.upstreams = []string{"up"}
	}
	if o.ttl == 0 {
		o.ttl = 5 * time.Minute
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "alpine", Format: config.FormatAPK, Deny: o.deny},
		hooks: &hookStore{Store: st},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t, "/"+name+"/")
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl}, Names: o.names[name],
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, APK: config.APK{IndexCache: o.indexCache}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.hooks, Index: nopIndex{}, Registry: g.reg,
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, out cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, out: out})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.restart()
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

// restart builds a new format over the same engine and store: what a
// restart of the process leaves, an empty registry and an empty LRU.
func (g *rig) restart() {
	if g.front != nil {
		g.front.Close()
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Config: g.cfg})
	g.front = httptest.NewServer(http.StripPrefix("/alpine", g.fmt.Handler(g.repo)))
}

// up is the upstream of that name; "up" by default.
func (g *rig) up(name ...string) *fakeUpstream {
	if len(name) == 0 {
		return g.ups["up"]
	}
	return g.ups[name[0]]
}

func (g *rig) do(method, p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+"/alpine/"+p, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	return resp, string(b)
}

// get asks for a path below the repo and waits for the engine to settle, so
// that the next request never joins a fill that is finishing.
func (g *rig) get(p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.do(http.MethodGet, p, header...)
	g.settle()
	return resp, body
}

// want asks for a path and checks the status, the body and the cache header.
func (g *rig) want(p string, status int, body string, res cache.Result) *http.Response {
	g.t.Helper()
	resp, got := g.get(p)
	if resp.StatusCode != status {
		g.t.Fatalf("GET %s: status %d, want %d (%q)", p, resp.StatusCode, status, got)
	}
	if body != "" && got != body {
		g.t.Fatalf("GET %s: body %.60q, want %.60q", p, got, body)
	}
	if res != "" {
		if h := resp.Header.Get(cache.CacheHeader); h != string(res) {
			g.t.Fatalf("GET %s: %s %q, want %q", p, cache.CacheHeader, h, res)
		}
	}
	return resp
}

// refused asks for a path whose fill must fail its verifier, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the verifier passed), so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/alpine/" + p)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err != nil || resp.StatusCode == http.StatusBadGateway
}

func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the downloads in progress to end", func() bool {
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

func (g *rig) id(upstream, key string) store.ID {
	return store.ID{Repo: "alpine", Upstream: upstream, Key: key}
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, g.id(upstream, key))
	return err == nil
}

func (g *rig) meta(upstream, key string) *store.Meta {
	g.t.Helper()
	m, err := g.st.Stat(ctx, g.id(upstream, key))
	if err != nil {
		g.t.Fatalf("%s:%s: %v", upstream, key, err)
	}
	return m
}

// keys lists the keys the store holds, sorted.
func (g *rig) keys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Upstream+":"+m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// recorded returns the outcomes recorded for a path below the repo.
func (g *rig) recorded(p string) []cache.Outcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []cache.Outcome
	for _, a := range g.answers {
		if a.path == "/"+p {
			out = append(out, a.out)
		}
	}
	return out
}

// eventsWith returns the messages of the events that contain s.
func (g *rig) eventsWith(s string) []string {
	var out []string
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, s) {
			out = append(out, ev.Message)
		}
	}
	return out
}

// metric returns the exposition lines that start with name.
func (g *rig) metric(name string) []string {
	g.t.Helper()
	var text strings.Builder
	if err := g.reg.WriteText(&text); err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(text.String(), "\n") {
		if strings.HasPrefix(l, name) {
			out = append(out, l)
		}
	}
	return out
}

// eventually waits for a condition another goroutine brings about.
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

// ---- The repository most tests use ----

const mainDir = "v3.24/main/x86_64"

var (
	helloR0 = pkg{name: "km-hello", version: "1.0-r0", arch: "x86_64", body: "KM-APK-OK g1"}
	helloR1 = pkg{name: "km-hello", version: "1.0-r1", arch: "x86_64", body: "KM-APK-OK g2"}
	dataPkg = pkg{name: "km-data", version: "2.1-r0", arch: "x86_64", body: "KM data"}
)

// g1 is the first generation of the main directory; g2 the one after a
// push, which adds -r1 of km-hello and drops its -r0 (apk spec §8.1).
func g1() repoDir { return repoDir{dir: mainDir, sig: "RSA", pkgs: []pkg{helloR0, dataPkg}} }
func g2() repoDir { return repoDir{dir: mainDir, sig: "RSA", pkgs: []pkg{helloR1, dataPkg}} }

// update does what apk update does against the rig: the index of the
// directory, served and noted.
func (g *rig) update(d repoDir) {
	g.t.Helper()
	g.want(indexPath(d.dir), http.StatusOK, "", "")
}

// file is the path of a package of a directory.
func file(d repoDir, p pkg) string { return d.dir + "/" + p.file() }

// generations returns the generations of a directory's index noted for an
// upstream, newest first, as a package lookup of the directory sees them:
// the lookup notes the stored copy, which a fill may have committed after
// its client was answered.
func (g *rig) generations(upstream, dir string) []string {
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(dir+"/km-none-0-r0.apk"))
	return g.fmt.gens.of(genKey{repo: g.repo.Name, upstream: upstream, dir: dir})
}
```

Create `internal/format/apk/handler_test.go`:

```go
package apk

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The classes of apk spec §4.1 over both layouts: Alpine's
// <branch>/<section>/<arch>/ and Wolfi's <arch>/.
func TestClassify(t *testing.T) {
	for _, c := range []struct {
		path      string
		class     class
		dir, name string
	}{
		{"", classListing, "", ""},
		{"v3.24/", classListing, "", ""},
		{"v3.24/main/x86_64/", classListing, "", ""},
		{"x86_64/", classListing, "", ""},
		{"v3.24/main/x86_64/APKINDEX.tar.gz", classIndex, "v3.24/main/x86_64", "APKINDEX.tar.gz"},
		{"edge/testing/aarch64/APKINDEX.tar.gz", classIndex, "edge/testing/aarch64", "APKINDEX.tar.gz"},
		{"x86_64/APKINDEX.tar.gz", classIndex, "x86_64", "APKINDEX.tar.gz"},
		{"APKINDEX.tar.gz", classIndex, "", "APKINDEX.tar.gz"},
		{"v3.24/main/x86_64/busybox-1.37.0-r20.apk", classPackage, "v3.24/main/x86_64", "busybox-1.37.0-r20.apk"},
		{"x86_64/wolfi-baselayout-20230201-r18.apk", classPackage, "x86_64", "wolfi-baselayout-20230201-r18.apk"},
		{"wolfi-signing.rsa.pub", classOther, "", "wolfi-signing.rsa.pub"},
		{"v3.24/releases/x86_64/alpine-minirootfs-3.24.0-x86_64.tar.gz", classOther, "v3.24/releases/x86_64", "alpine-minirootfs-3.24.0-x86_64.tar.gz"},
		{"v3.24/releases/x86_64/latest-releases.yaml", classOther, "v3.24/releases/x86_64", "latest-releases.yaml"},
		{"MIRRORS.txt", classOther, "", "MIRRORS.txt"},
		// A directory asked without its slash is a listing too, so that no
		// object is stored at a key that must be a directory.
		{"last-updated", classListing, "", "last-updated"},
		{"v3.24", classListing, "", "v3.24"},
		{"edge", classListing, "", "edge"},
		{"v3.24/main", classListing, "v3.24", "main"},
		{"v3.24/main/x86_64", classListing, "v3.24/main", "x86_64"},
		{"x86_64", classListing, "", "x86_64"},
		{"v3.24/releases/x86_64/netboot-3.24.0", classListing, "v3.24/releases/x86_64", "netboot-3.24.0"},
		{"v3.24/releases/x86_64/netboot-3.24.0/modloop-lts", classListing, "v3.24/releases/x86_64/netboot-3.24.0", "modloop-lts"},
		{"v3.24/releases/x86_64/alpine-standard-3.24.0-x86_64.iso.sha256", classOther, "v3.24/releases/x86_64", "alpine-standard-3.24.0-x86_64.iso.sha256"},
		{"trailing.", classOther, "", "trailing."},
		{"v3.24/main/x86_64/APKINDEX.tar.gz.sig", classOther, "v3.24/main/x86_64", "APKINDEX.tar.gz.sig"},
	} {
		l := classify(c.path)
		if l.class != c.class || l.dir != c.dir || l.name != c.name || l.path != c.path {
			t.Errorf("%q: %v %q %q, want %v %q %q", c.path, l.class, l.dir, l.name, c.class, c.dir, c.name)
		}
	}
}

// A path that cannot be a key answers 400 before any upstream is asked
// (apk spec §4); a write answers 405 with the methods that are served.
func TestRefusedRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"v3.24//main/x86_64/APKINDEX.tar.gz", "v3.24/main/./x86_64/x.apk", "a/%2E%2E/b.apk", "v3.24/main/x86_64/a%00.apk", "x//"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, body := g.do(m, file(g1(), helloR0))
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
			t.Errorf("%s: %d, Allow %q, %q", m, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
	if n := len(g.up().hits); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// A listing is proxied and never stored; a file beside the repositories
// (a signing key, a release file) is a revalidated object, as raw's are
// (§4.6).
func TestListingsAndOtherFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.put("", "<html>index of /</html>")
	u.put("v3.24/main/x86_64/", "<html>index of x86_64</html>")
	u.put("wolfi-signing.rsa.pub", "-----BEGIN PUBLIC KEY-----\n")
	u.put("v3.24/releases/x86_64/latest-releases.yaml", "---\n- flavor: alpine-minirootfs\n")

	for _, p := range []string{"", "v3.24/main/x86_64/"} {
		for range 2 {
			g.want(p, http.StatusOK, "", cache.Passthrough)
		}
	}
	g.want("wolfi-signing.rsa.pub", http.StatusOK, "-----BEGIN PUBLIC KEY-----\n", cache.Miss)
	g.want("wolfi-signing.rsa.pub", http.StatusOK, "-----BEGIN PUBLIC KEY-----\n", cache.Hit)
	g.want("v3.24/releases/x86_64/latest-releases.yaml", http.StatusOK, "", cache.Miss)
	if want := []string{"up:v3.24/releases/x86_64/latest-releases.yaml", "up:wolfi-signing.rsa.pub"}; strings.Join(g.keys(), ",") != strings.Join(want, ",") {
		t.Errorf("stored %v, want %v", g.keys(), want)
	}
	if m := g.meta("up", "wolfi-signing.rsa.pub"); m.Kind != store.KindRaw {
		t.Errorf("the key is stored as %s", m.Kind)
	}
	g.want("MIRRORS.txt", http.StatusNotFound, "", cache.NotFound)
}

// A branch, a section or an architecture asked without its slash is
// proxied and never stored: dl-cdn.alpinelinux.org answers it with the
// listing, and a stored copy would sit at the key that must be the
// directory of every index and package below it (§4.1).
func TestDirectoryWithoutSlash(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	for _, p := range []string{"v3.24", "v3.24/main", mainDir} {
		u.put(p, "<html>index of "+p+"</html>")
		g.want(p, http.StatusOK, "<html>index of "+p+"</html>", cache.Passthrough)
	}
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Hit)
	for _, k := range g.keys() {
		if k == "up:v3.24" || k == "up:v3.24/main" || k == "up:"+mainDir {
			t.Errorf("a directory is stored: %s", k)
		}
	}
}

// The deny list matches the package name and the file name of a package
// file, and the file name of every other path (apk spec §5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "*.pub", "km-data-2.1-r0.apk"}})
	g.up().publish(t, g1())
	g.up().put("wolfi-signing.rsa.pub", "key")
	g.update(g1())
	for _, p := range []string{file(g1(), helloR0), file(g1(), dataPkg), "wolfi-signing.rsa.pub"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if g.up().hitsOf(file(g1(), helloR0))+g.up().hitsOf("wolfi-signing.rsa.pub") != 0 {
		t.Error("a denied file was fetched")
	}
	d := newRig(t, rigOptions{deny: []string{"APKINDEX.tar.gz"}})
	d.up().publish(t, g1())
	if resp, _ := d.get(indexPath(mainDir)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a denied index: %d", resp.StatusCode)
	}
}
```

Create `internal/format/apk/index_serve_test.go`:

```go
package apk

import (
	"net/http"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// An index is a revalidated object (apk spec §4.2): fresh for the ttl,
// revalidated with the upstream's validators when stale, with a max-age of
// the ttl; and each generation served is noted for the lookups.
func TestIndexRevalidation(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	idx1 := u.publish(t, g1())
	p := indexPath(mainDir)

	resp := g.want(p, http.StatusOK, idx1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	if m := g.meta("up", p); m.Kind != store.KindPage || m.SHA256 != sum(idx1) {
		t.Errorf("stored as %s, %s", m.Kind, m.SHA256)
	}
	g.want(p, http.StatusOK, idx1, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times within the ttl", n)
	}

	// Stale, unchanged: a 304 from the upstream, the copy kept.
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, idx1, cache.Hit)
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the upstream was asked %d times, want a revalidation", n)
	}

	// A lookup reads the generation served: its table is held.
	if got := g.generations("up", mainDir); len(got) != 1 || got[0] != sum(idx1) {
		t.Errorf("generations %v", got)
	}
	// Stale, changed: the new generation is served, and both are
	// candidates: the older one through its table.
	idx2 := u.publish(t, g2())
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, idx2, cache.Miss)
	if got := g.generations("up", mainDir); len(got) != 2 || got[0] != sum(idx2) || got[1] != sum(idx1) {
		t.Errorf("generations %v", got)
	}

	// A client's own copy: a 304, which notes the generation too.
	g.restart()
	resp, _ = g.get(p, "If-None-Match", `"`+sum(idx2)+`"`)
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != "max-age=300" {
		t.Errorf("a conditional request: %d, %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if got := g.generations("up", mainDir); len(got) != 1 || got[0] != sum(idx2) {
		t.Errorf("generations after a 304: %v", got)
	}
}

// Wolfi answers Cache-Control: no-store; the ttl rules all the same (apk
// spec §4.2): the index is stored and served from the store.
func TestIndexNoStoreIgnored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.noStore = true
	d := repoDir{dir: "x86_64", sig: "RSA256", pkgs: []pkg{{name: "wolfi-baselayout", version: "20230201-r18", arch: "x86_64", body: "w", unsigned: true}}}
	idx := u.publish(t, d)
	g.want("x86_64/APKINDEX.tar.gz", http.StatusOK, idx, cache.Miss)
	resp := g.want("x86_64/APKINDEX.tar.gz", http.StatusOK, idx, cache.Hit)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if u.hitsOf("x86_64/APKINDEX.tar.gz") != 1 || !g.held("up", "x86_64/APKINDEX.tar.gz") {
		t.Error("the index was not kept")
	}
}

// While the upstream is down, the held index is served stale, and so are
// the package files the store holds (apk spec §4.2, §4.4).
func TestUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	idx := u.publish(t, g1())
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	g.want(indexPath(mainDir), http.StatusOK, idx, cache.Stale)
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Hit)

	// Nothing held: a 502, which carries no max-age for a cache in front.
	resp, _ := g.get("v3.24/community/x86_64/APKINDEX.tar.gz")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("an index never held, upstream down: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	u.setDown(false)
	resp, _ = g.get("v3.24/community/x86_64/APKINDEX.tar.gz")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("an index the upstream does not have: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

// The max-age of an index is the shortest ttl of the upstreams that may
// answer for it, capped at an hour.
func TestIndexMaxAge(t *testing.T) {
	for _, c := range []struct {
		ttl  time.Duration
		want string
	}{{time.Minute, "max-age=60"}, {24 * time.Hour, "max-age=3600"}} {
		g := newRig(t, rigOptions{ttl: c.ttl})
		g.up().publish(t, g1())
		if cc := g.want(indexPath(mainDir), http.StatusOK, "", cache.Miss).Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("ttl %v: %q, want %q", c.ttl, cc, c.want)
		}
	}
}
```

Create `internal/format/apk/lookup_test.go`:

```go
package apk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A package file listed in the index served is fetched once, verified
// through that index (apk spec §4.4, §4.5), stored under its path with the
// verifier's name, and served from the store after.
func TestPackageVerifiedAndStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	p, body := file(g1(), helloR0), string(helloR0.build(t).bytes)

	g.want(p, http.StatusOK, body, cache.Miss)
	g.want(p, http.StatusOK, body, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	m := g.meta("up", p)
	if m.Verified != "apk" || m.Name != "km-hello" || m.Size != int64(len(body)) || m.ContentType != "application/octet-stream" {
		t.Errorf("sidecar: verified %q, name %q, size %d, type %q", m.Verified, m.Name, m.Size, m.ContentType)
	}
	// HEAD of a hit, and a range, as for every file the store holds.
	resp, got := g.do(http.MethodHead, p)
	if resp.StatusCode != http.StatusOK || got != "" || resp.ContentLength != int64(len(body)) {
		t.Errorf("HEAD: %d, %d bytes", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.do(http.MethodGet, p, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || got != body[:2] {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
}

// The fill of an index commits after its last byte went to the client, and
// apk asks for the packages as soon as it has read the index: a package
// asked for while the index it is listed in is still being stored waits for
// that store and is verified through it, rather than proxied, and the
// directory keeps its generation (apk spec §4.4). The e2e tamper check met
// it with a store that syncs to disk, which takes milliseconds.
func TestPackageWhileItsIndexIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	id := g.id("up", indexPath(mainDir))
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	// The index's handler marked the directory served before the serve: the
	// client may hold the whole index before the handler returns.

	p, body := file(g1(), helloR0), string(helloR0.build(t).bytes)
	pkgDone := make(chan *http.Response, 1)
	go func() {
		resp, _ := g.get(p)
		pkgDone <- resp
	}()
	select {
	case resp := <-pkgDone:
		t.Fatalf("the package was answered (%s) before its index was stored", resp.Header.Get(cache.CacheHeader))
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
	if resp := <-pkgDone; resp.StatusCode != http.StatusOK || resp.Header.Get(cache.CacheHeader) != string(cache.Miss) {
		t.Fatalf("the package: %d %s, want a verified miss", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	g.settle()
	if !g.held("up", p) || !g.held("up", id.Key) {
		t.Fatal("the package or its index is not stored")
	}
	g.want(p, http.StatusOK, body, cache.Hit)
	if n := len(g.generations("up", mainDir)); n != 1 {
		t.Errorf("%d generations noted, want 1", n)
	}
}

// A package request that leaves while it waits for its index's fill (apk
// timed out, the user pressed ^C) is not a missing index: the directory
// keeps its mark, and the next package is verified through the index once
// stored (apk spec §4.4 step 2).
func TestPackageLeavesWhileItsIndexIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	k := genKey{repo: "alpine", upstream: "up", dir: mainDir}
	h := &repoHandler{f: g.fmt, repo: g.repo}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan bool, 1)
	go func() {
		_, ok := h.lookup(cctx, classify(file(g1(), helloR0)))
		done <- ok
	}()
	time.Sleep(50 * time.Millisecond) // the lookup waits in Settle
	cancel()
	if <-done {
		t.Fatal("a lookup that left found a match")
	}
	if !g.fmt.gens.known(k) {
		t.Fatal("a lookup that left dropped the directory")
	}
	release()
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
}

// The index's fill may commit and end between a lookup's look at the store
// and its Settle, which then has nothing to wait for: the lookup looks at
// the store again, finds the copy, and the package is verified through it
// (apk spec §4.4).
func TestIndexCommittedBeforeSettle(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	id := g.id("up", indexPath(mainDir))
	g.hooks.mu.Lock()
	g.hooks.onMiss = func(missed store.ID) {
		if missed != id {
			t.Errorf("the lookup missed %v first", missed)
		}
		release()
		eventually(t, "the index's fill to end", func() bool {
			return g.eng.Status().Repos[0].DownloadsInFlight == 0
		})
	}
	g.hooks.mu.Unlock()
	h := &repoHandler{f: g.fmt, repo: g.repo}
	m, ok := h.lookup(context.WithValue(ctx, hookKey{}, true), classify(file(g1(), helloR0)))
	if !ok || m.e.name != "km-hello" {
		t.Fatalf("the lookup found no match: %+v", m)
	}
	if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) {
		t.Error("the directory was dropped")
	}
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
}

// A package file altered upstream fails the verifier: 502, nothing stored,
// the mismatch counted and recorded as for every format (apk spec §4.4 step
// 4, acceptance 2), and the good copy, once fetched, keeps serving.
func TestPackageMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	good := helloR0.build(t).bytes
	tampered := bytes.Clone(good)
	tampered[len(tampered)-20] ^= 0x01 // a data byte flipped, the size kept
	p := file(g1(), helloR0)
	u.put(p, string(tampered))

	if !g.refused(p) {
		t.Fatal("a tampered package was served whole")
	}
	if g.held("up", p) {
		t.Error("a tampered package was stored")
	}
	// The client's transport may send a GET again when the first attempt
	// was refused before any answer: each attempt is a fill of its own.
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="alpine",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
	if ev := g.eventsWith("hash mismatch on " + p); len(ev) == 0 || !strings.Contains(ev[0], "datahash") {
		t.Errorf("events: %v", ev)
	}
	u.put(p, string(good))
	g.want(p, http.StatusOK, string(good), cache.Miss)
	u.put(p, string(tampered))
	g.want(p, http.StatusOK, string(good), cache.Hit)
}

// The generations served are candidates newest first (apk spec §4.4 step
// 1): an entry of the newest one is the one used, and a file only an older
// generation lists is still found through its table, which a lookup read
// while that generation was the stored one: an older generation is a
// source only while its table is in the LRU (TestGenerationGoneUnread).
func TestGenerations(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()

	// g1 lists km-data with a wrong checksum; g2 lists it right. Newest
	// first means the fetch is verified against g2's entry.
	bad := dataPkg
	bad.body = "not the published bytes"
	d1 := g1()
	u.publish(t, d1)
	u.put(indexPath(mainDir), string(apkindex(t, indexOpts{sig: "RSA"}, helloR0, bad)))
	g.update(d1)
	// A package lookup of the day, for a file g1 does not list, reads g1's
	// table into the LRU.
	g.generations("up", mainDir)

	g.clock.advance(6 * time.Minute)
	u.publish(t, g2()) // adds -r1, drops -r0 from the index; the -r0 file stays
	g.update(g2())

	g.want(file(g2(), dataPkg), http.StatusOK, string(dataPkg.build(t).bytes), cache.Miss)
	g.want(file(g2(), helloR1), http.StatusOK, string(helloR1.build(t).bytes), cache.Miss)
	// km-hello -r0 is in g1 only: a client that ran apk update before the
	// push still installs it, cached.
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
	if !g.held("up", file(g1(), helloR0)) {
		t.Error("a package of the older generation was not stored")
	}
	if got := g.generations("up", mainDir); len(got) != 2 {
		t.Errorf("generations %v", got)
	}
}

// A generation replaced in the store before any lookup read it cannot be
// read any more (apk spec §4.4): the format keeps the tables it read, not
// the older indexes' bytes, and does not parse each generation as it is
// served. It is forgotten, and a file only it lists is proxied, uncached.
func TestGenerationGoneUnread(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	g.clock.advance(6 * time.Minute)
	u.publish(t, g2())
	g.update(g2())
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Passthrough)
	if g.held("up", file(g1(), helloR0)) {
		t.Error("stored without an index to verify it through")
	}
	if got := g.generations("up", mainDir); len(got) != 1 {
		t.Errorf("generations %v", got)
	}
}

// The upstream of the index that lists a file is the one it is fetched
// from (apk spec §4.4 step 3), over the upstreams in order: an index the
// first upstream does not have is served by the next, and so are the files
// it lists.
func TestUpstreamOfTheListingIndex(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	arm := g1()
	arm.dir = "v3.24/main/aarch64"
	a.publish(t, arm)
	b.publish(t, g1())
	g.update(g1()) // a answers 404, b serves it
	g.update(arm)  // a serves it
	// The mark made before the serve is taken back for the upstream that did
	// not serve the index.
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "a", dir: mainDir}) || !g.fmt.gens.known(genKey{repo: "alpine", upstream: "b", dir: mainDir}) {
		t.Error("the directory is marked under the wrong upstream")
	}
	h := &repoHandler{f: g.fmt, repo: g.repo}
	for _, c := range []struct {
		d  repoDir
		up *fakeUpstream
		n  string
	}{{g1(), b, "b"}, {arm, a, "a"}} {
		p := file(c.d, helloR0)
		m, ok := h.lookup(ctx, classify(p))
		if !ok || m.up.Name != c.n || m.url != c.up.URL+c.up.base+p {
			t.Fatalf("%s: %v, %+v", p, ok, m)
		}
		g.want(p, http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
		if !g.held(c.n, p) {
			t.Errorf("%s is not stored under %s: %v", p, c.n, g.keys())
		}
	}
	if a.hitsOf(file(g1(), helloR0)) != 0 || b.hitsOf(file(arm, helloR0)) != 0 {
		t.Error("an upstream was asked for a file its index does not list")
	}
}

// A mark made before an index's serve is taken back when another upstream
// served it, even when a lookup meanwhile noted a generation under the mark
// (apk spec §4.2): a copy the store kept for the first upstream from before
// a restart is not a lookup source for an index the second one served.
func TestMarkTakenBackAfterALookup(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	old := a.publish(t, g1())
	g.update(g1())
	g.restart()
	a.remove(indexPath(mainDir)) // a answers 404 now, b serves the index
	b.publish(t, g2())
	g.clock.advance(10 * time.Minute)
	release := a.hold(indexPath(mainDir))
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		done <- resp.StatusCode
	}()
	eventually(t, "the revalidation of a's copy", func() bool { return a.hitsOf(indexPath(mainDir)) == 2 })
	// A package lookup inside the serve finds both upstreams marked, and
	// notes the copy the store still holds for a.
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(file(g1(), helloR0)))
	if !slices.Contains(g.fmt.gens.of(genKey{repo: "alpine", upstream: "a", dir: mainDir}), sum(old)) {
		t.Fatal("the lookup did not note a's stored copy")
	}
	release()
	code := <-done
	if out := g.recorded(indexPath(mainDir)); code != http.StatusOK || out[len(out)-1].Upstream != "b" {
		t.Fatalf("the index: %d %v", code, out)
	}
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "a", dir: mainDir}) {
		t.Error("a is still a lookup source of an index b served")
	}
	if got := g.fmt.gens.inDir(mainDir); slices.Contains(got, sum(old)) {
		t.Errorf("the directory's generations hold a's stale copy: %v", got)
	}
}

// A mark made before an index's serve never evicts a directory the
// registry knows (apk spec §4.2): with the registry full, requests for
// indexes that do not exist (each answered 404) leave every directory
// known, and an index actually served is noted after its serve, as before.
func TestMarkNeverEvicts(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	for i := range maxDirs {
		g.fmt.gens.note(genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/community/x86_64", i)}, fmt.Sprint(i))
	}
	for i := range 10 {
		g.want(indexPath(fmt.Sprintf("made-up/%d", i)), http.StatusNotFound, "", "")
	}
	for i := range maxDirs {
		if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/community/x86_64", i)}) {
			t.Fatalf("v3.%d/community/x86_64 was forgotten for an index that does not exist", i)
		}
	}
	g.update(g1())
	if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) || len(g.fmt.gens.dirs) != maxDirs {
		t.Errorf("an index served with the registry full: known %v, %d entries",
			g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}), len(g.fmt.gens.dirs))
	}
}

// A file no index the mirror served lists is proxied from the first
// upstream, not stored, with one event per repo per start naming the first
// such file seen (apk spec §4.4 step 5): a client whose index did not come
// through the mirror, or one from before a start.
func TestUnlistedProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	extra := pkg{name: "km-extra", version: "1-r0", arch: "x86_64", body: "extra"}
	d := g1()
	d.unlisted = []pkg{extra}
	u.publish(t, d)
	p := file(d, helloR0)

	// Before any apk update through the mirror: the first unlisted file, so
	// it is the one the event names.
	g.want(p, http.StatusOK, string(helloR0.build(t).bytes), cache.Passthrough)
	g.update(d)
	// Not in the index.
	for range 2 {
		g.want(file(d, extra), http.StatusOK, string(extra.build(t).bytes), cache.Passthrough)
	}
	if g.held("up", file(d, extra)) {
		t.Error("an unlisted file was stored")
	}
	if ev := g.eventsWith(p + " is listed in no index"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	// After a restart, the registry is empty until the next apk update:
	// a miss is proxied, a hit served as ever.
	g.want(p, http.StatusOK, "", cache.Miss)
	g.restart()
	g.want(p, http.StatusOK, "", cache.Hit)
	g.want(file(d, dataPkg), http.StatusOK, "", cache.Passthrough)
	g.update(d)
	g.want(file(d, dataPkg), http.StatusOK, "", cache.Miss)
}

// Two unlisted files of the same repo raise one event, naming the first
// path seen (apk spec §4.4 step 5, apt's handler.go matches this shape):
// the events ring holds 50 (internal/metrics/events.go), and a client that
// asks for many unlisted paths in a row (an image with a baked index, or
// made-up names) must not flush the operator's history of it, hash
// mismatch warnings included.
func TestUnlistedEventOncePerRepo(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	first := pkg{name: "km-extra", version: "1-r0", arch: "x86_64", body: "extra"}
	second := pkg{name: "km-extra2", version: "1-r0", arch: "x86_64", body: "extra2"}
	d := g1()
	d.unlisted = []pkg{first, second}
	u.publish(t, d)
	g.update(d)

	g.want(file(d, first), http.StatusOK, string(first.build(t).bytes), cache.Passthrough)
	g.want(file(d, second), http.StatusOK, string(second.build(t).bytes), cache.Passthrough)

	ev := g.eventsWith("is listed in no index")
	if len(ev) != 1 {
		t.Fatalf("events: %v", ev)
	}
	if !strings.Contains(ev[0], file(d, first)) {
		t.Errorf("event does not name the first path seen: %q", ev[0])
	}
}

// An entry with no usable checksum is kept out of the table (apk spec
// §4.3): its file is proxied, with one event per repo and index generation.
func TestUnusableEntryProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	legacy := pkg{name: "km-legacy", version: "0.1-r0", arch: "x86_64", body: "legacy"}
	u.put(mainDir+"/"+legacy.file(), string(legacy.build(t).bytes))
	extra := fmt.Sprintf("C:d41d8cd98f00b204e9800998ecf8427e\nP:km-legacy\nV:0.1-r0\nA:x86_64\nS:%d\n\n", len(legacy.build(t).bytes))
	u.put(indexPath(mainDir), string(apkindex(t, indexOpts{sig: "RSA", extra: extra}, helloR0, dataPkg)))
	g.update(g1())
	for range 2 {
		g.want(mainDir+"/"+legacy.file(), http.StatusOK, string(legacy.build(t).bytes), cache.Passthrough)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	if ev := g.eventsWith("lists 1 packages with no size or no Q1"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// An index the store no longer holds (evicted by cleanup, purged) is
// dropped as a candidate (apk spec §4.4 step 2): the files it listed are
// proxied until a client runs apk update again.
func TestIndexEvictedDropped(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	g.want(file(g1(), dataPkg), http.StatusOK, "", cache.Miss) // the table is in the LRU
	if err := g.eng.Delete(ctx, g.id("up", indexPath(mainDir))); err != nil {
		t.Fatal(err)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Passthrough)
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) {
		t.Error("the index is still a candidate")
	}
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
}

// The LRU is bounded by apk.index_cache (apk spec §4.4 step 2): past it,
// the table used longest ago goes, and a table larger than the whole bound
// is used and not kept.
func TestLookupLRU(t *testing.T) {
	one := int64(0)
	{
		_, cost, _, err := parseIndex(bytes.NewReader(apkindex(t, indexOpts{sig: "RSA"}, helloR0, dataPkg)), 64, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		one = cost
	}
	g := newRig(t, rigOptions{indexCache: config.Size(one + one/2)})
	u := g.up()
	d1, d2 := g1(), g1()
	d2.dir = "v3.24/main/aarch64"
	for i := range d2.pkgs {
		d2.pkgs[i].arch, d2.pkgs[i].body = "aarch64", d2.pkgs[i].body+" arm"
	}
	s1, s2 := sum(u.publish(t, d1)), sum(u.publish(t, d2))
	g.update(d1)
	g.update(d2)
	g.want(file(d1, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(s1); !ok {
		t.Fatal("the first table is not held")
	}
	g.want(file(d2, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(s1); ok {
		t.Error("the table used longest ago is still held past the bound")
	}
	if _, ok := g.fmt.lookups.peek(s2); !ok {
		t.Error("the newest table is not held")
	}
	// Evicted from the LRU, a table is read again from the store.
	g.want(file(d1, dataPkg), http.StatusOK, "", cache.Miss)

	small := newRig(t, rigOptions{indexCache: config.Size(one / 2)})
	s := sum(small.up().publish(t, d1))
	small.update(d1)
	small.want(file(d1, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := small.fmt.lookups.peek(s); ok {
		t.Error("a table larger than the whole LRU is kept")
	}
}

// An index that does not parse is remembered by its sha256 (apk spec §4.3):
// each package miss of its directory is proxied without inflating it again.
// A failure that is not the bytes' (a store that could not read the copy)
// is not remembered.
func TestUnreadableIndexRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	// A signed index with no APKINDEX member.
	idx := string(gz(t, tarStream(t, tarFile{".SIGN.RSA.km-test.rsa.pub", "sig"}))) + string(gz(t, tarStream(t, tarFile{"DESCRIPTION", "km-test"})))
	u.put(indexPath(mainDir), idx)
	g.update(g1())
	var loads int
	h := &repoHandler{f: g.fmt, repo: g.repo}
	for range 3 {
		_, err := g.fmt.lookups.load(ctx, sum(idx), func() (table, int64, error) {
			loads++
			return h.readIndex(ctx, g.repo.Upstreams[0], mainDir, sum(idx))
		})
		if !errors.Is(err, errNoAPKINDEX) {
			t.Fatalf("load: %v", err)
		}
	}
	if loads != 1 {
		t.Errorf("an unreadable index was parsed %d times", loads)
	}
	for range 2 {
		g.want(file(g1(), helloR0), http.StatusOK, "", cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for package lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}

	loads = 0
	for range 2 {
		g.fmt.lookups.load(ctx, "other", func() (table, int64, error) {
			loads++
			return nil, 0, errors.New("the store failed")
		})
	}
	if loads != 2 {
		t.Errorf("a failure of the store was remembered: %d loads", loads)
	}
	for i := range maxUnreadable + 1 {
		g.fmt.lookups.load(ctx, fmt.Sprint(i), func() (table, int64, error) { return nil, 0, unreadable{errNoAPKINDEX} })
	}
	if n := len(g.fmt.lookups.unreadable); n == 0 || n > maxUnreadable {
		t.Errorf("%d unreadable indexes remembered", n)
	}
}

// A store that fails to read an index's copy partway is not an index whose
// bytes do not parse (apk spec §4.3): the failure is not remembered, and a
// later lookup reads the copy again, and finds its packages.
func TestStoreReadFailureNotRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	idx := g.up().publish(t, g1())
	g.update(g1())
	g.hooks.fail(indexPath(mainDir), true)
	var loads int
	h := &repoHandler{f: g.fmt, repo: g.repo}
	load := func() (table, error) {
		return g.fmt.lookups.load(ctx, sum(idx), func() (table, int64, error) {
			loads++
			return h.readIndex(ctx, g.repo.Upstreams[0], mainDir, sum(idx))
		})
	}
	for range 2 {
		_, err := load()
		if !errors.Is(err, errEIO) || errors.As(err, new(unreadable)) {
			t.Fatalf("load: %v, want the store's failure", err)
		}
	}
	if loads != 2 || len(g.fmt.lookups.unreadable) != 0 {
		t.Fatalf("a failure of the store was remembered: %d loads, %d unreadable", loads, len(g.fmt.lookups.unreadable))
	}
	g.hooks.fail(indexPath(mainDir), false)
	if t1, err := load(); err != nil || len(t1) != len(g1().pkgs) {
		t.Fatalf("the copy read again: %d entries, %v", len(t1), err)
	}
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
}

// An apk repo with several upstreams follows raw's rule for its index (apk
// spec §5.3): an upstream whose names match the path is asked alone; a
// package file follows the upstream whose index listed it, and is listed
// in the store under its path, which the engine's pin check matches.
func TestPinnedUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"company", "up"}, names: map[string][]string{"company": {"v3.24/acme/*"}}})
	acme := repoDir{dir: "v3.24/acme/x86_64", sig: "RSA", pkgs: []pkg{{name: "acme-tool", version: "3-r0", arch: "x86_64", body: "acme"}}}
	g.up("company").publish(t, acme)
	g.up("up").publish(t, g1())
	g.update(acme)
	g.update(g1())
	if g.up("up").hitsOf(indexPath(acme.dir)) != 0 || g.up("company").hitsOf(indexPath(mainDir)) != 0 {
		t.Error("an index was asked of the wrong upstream")
	}
	p := file(acme, acme.pkgs[0])
	g.want(p, http.StatusOK, string(acme.pkgs[0].build(t).bytes), cache.Miss)
	g.want(p, http.StatusOK, "", cache.Hit)
	if m := g.meta("company", p); m.Verified != "apk" || m.Name != p {
		t.Errorf("sidecar: verified %q, name %q", m.Verified, m.Name)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	if m := g.meta("up", file(g1(), helloR0)); m.Name != "km-hello" {
		t.Errorf("an open upstream's package: name %q", m.Name)
	}
}

// A lookup never re-creates a registry entry that serveIndex took back: the
// lookup checks known, opens the store, and notes the generation, but if
// unmark runs between the check and the note (the serve came from another
// upstream), the note must not re-create the entry as confirmed.
func TestNoteAfterUnmarkDoesNotResurrect(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "alpine", upstream: "a", dir: "d"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	l, ok := g.entry(a)
	if !ok {
		t.Fatal("entry after mark")
	}
	g.unmark(a)
	// lookup's conditional note: the entry was unmarked, so it should not be re-created
	if g.noteIf(a, l, "stale") {
		t.Error("note re-created an unmarked entry")
	}
	if g.known(a) {
		t.Error("the entry is still known after a failed noteIf")
	}
	if got := g.of(a); len(got) != 0 {
		t.Errorf("generations still exist: %v", got)
	}
	// mark should work again after the unmark
	if !g.mark(a) {
		t.Error("mark failed after unmark+failed note")
	}
}

// A lookup's conditional drop leaves a new entry that noteServed created: the
// lookup took an older identity before the store was accessed, so a drop with
// that identity does nothing when the entry has been re-created.
func TestDropAfterNoteServedLeavesNewEntry(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "alpine", upstream: "a", dir: "d"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	oldL, ok := g.entry(a)
	if !ok {
		t.Fatal("entry after mark")
	}
	g.unmark(a)      // remove the entry (marks becomes 0)
	g.served(a)      // re-create the entry and confirm it
	g.note(a, "new") // add a generation to the re-created entry
	// lookup's conditional drop with the old identity: the entry was re-created,
	// so g.dirs[a] != oldL, and dropIf should not drop it
	g.dropIf(a, oldL)
	if !g.known(a) {
		t.Error("the entry was dropped despite being re-created")
	}
	if got := g.of(a); len(got) == 0 {
		t.Error("generations were lost")
	}
}

// An index larger than apk.index_cache is remembered as oversize, so a later
// lookup is not a miss that re-inflates it.
func TestOversizeIndexRemembered(t *testing.T) {
	c := newLookups(100)
	sum := "large"
	ctx := context.Background()
	// Load an index larger than the cache: it should be remembered as oversize
	_, err := c.load(ctx, sum, func() (table, int64, error) {
		return nil, 1000, nil // size > max
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := c.oversize[sum]; err == nil {
		t.Error("oversize index was not remembered")
	}
	// Load again: should hit the oversize map without calling fn
	calls := 0
	_, err = c.load(ctx, sum, func() (table, int64, error) {
		calls++
		return nil, 1000, nil
	})
	if calls != 0 {
		t.Errorf("fn was called %d times for oversize index", calls)
	}
	if !errors.As(err, new(unreadable)) {
		t.Errorf("expected unreadable error, got %v", err)
	}
}

// A load waiter that leaves via context cancellation stops waiting: its
// context error is returned, and the shared load continues for other waiters.
func TestLoadWaiterLeavesWithContext(t *testing.T) {
	c := newLookups(1 << 20)
	sum := "slow"
	startSignal := make(chan struct{})
	doneSignal := make(chan struct{})
	// Start a load that will block the waiter
	go func() {
		c.load(context.Background(), sum, func() (table, int64, error) {
			close(startSignal)
			<-doneSignal
			return table{"k": entry{name: "pkg"}}, 100, nil
		})
	}()
	<-startSignal
	// Try to load with a cancelled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.load(ctx, sum, func() (table, int64, error) {
		t.Fatal("fn should not be called for a waiter")
		return nil, 0, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
	// The shared load finishes
	close(doneSignal)
	// Another waiter gets the result
	bgCtx := context.Background()
	t1, err := c.load(bgCtx, sum, func() (table, int64, error) {
		t.Fatal("fn should not be called")
		return nil, 0, nil
	})
	if err != nil || len(t1) == 0 {
		t.Errorf("shared load failed: %v, %v", err, t1)
	}
}
```

Create `internal/format/apk/package_test.go`:

```go
package apk

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// PackageName cuts a file name before -<version>-r<n>.apk (apk spec §6);
// an apk version has no "-", so the name keeps every "-" before it.
func TestCutName(t *testing.T) {
	for file, want := range map[string]string{
		"busybox-1.37.0-r20.apk":            "busybox",
		"py3-km-tools-2.0_rc1-r3.apk":       "py3-km-tools",
		"wolfi-baselayout-20230201-r18.apk": "wolfi-baselayout",
		"font-noto-cjk-2.004-r0.apk":        "font-noto-cjk",
		"lua5.4-lzlib-0.4.3-r2.apk":         "lua5.4-lzlib",
		"x-1-r0.apk":                        "x",
		"busybox-1.37.0.apk":                "",
		"busybox-r1.apk":                    "",
		"-1.0-r0.apk":                       "",
		"busybox-1.37.0-r.apk":              "",
		"busybox-1.37.0-rc.apk":             "",
		"APKINDEX.tar.gz":                   "",
	} {
		if got := cutName(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// For a key a held table lists, PackageName is the table's P; for any
// other package key, the cut; for a key that is not a package file,
// nothing.
func TestPackageName(t *testing.T) {
	g := newRig(t, rigOptions{})
	// An entry whose name the cut gets wrong: a V with a "-" in it, which
	// apk versions do not have, but an index may say.
	odd := pkg{name: "km-odd", version: "2-0-r0", arch: "x86_64", body: "odd"}
	d := g1()
	d.pkgs = append(d.pkgs, odd)
	g.up().publish(t, d)
	if got := g.fmt.PackageName(file(d, odd)); got != "km-odd-2" {
		t.Fatalf("before any table: %q", got)
	}
	g.update(d)
	g.want(file(d, helloR0), http.StatusOK, "", "") // reads the table
	for key, want := range map[string]string{
		file(d, odd):                          "km-odd",
		file(d, helloR0):                      "km-hello",
		"v3.24/main/x86_64/km-new-1-r0.apk":   "km-new",
		"v3.23/main/x86_64/km-odd-2-0-r0.apk": "km-odd-2",
		indexPath(mainDir):                    "",
		"wolfi-signing.rsa.pub":               "",
		"v3.24/main/x86_64/":                  "",
	} {
		if got := g.fmt.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	// A format built without anything is still a format.
	if got := New(format.Deps{}).PackageName(file(d, helloR0)); got != "km-hello" {
		t.Errorf("a bare format: %q", got)
	}
}

// The registry's entries by directory follow every change of the registry:
// a note, a drop, a mark taken back, an eviction past maxDirs.
func TestRegistryByDir(t *testing.T) {
	g := newRegistry()
	key := func(i int, up string) genKey {
		return genKey{repo: "alpine", upstream: up, dir: fmt.Sprintf("d%d", i)}
	}
	for i := range maxDirs {
		g.note(key(i, "a"), fmt.Sprint(i))
	}
	g.note(key(0, "b"), "b0") // past maxDirs: the oldest, d0 of a, goes
	g.drop(key(1, "a"))
	g.mark(key(2, "b"))
	g.unmark(key(2, "b"))
	g.mark(key(3, "b"))
	for i := range maxDirs {
		var want []string
		for k, l := range g.dirs {
			if k.dir == fmt.Sprintf("d%d", i) {
				want = append(want, l.sums...)
			}
		}
		if got := g.inDir(fmt.Sprintf("d%d", i)); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("d%d: %v, want %v", i, got, want)
		}
	}
	n := 0
	for _, m := range g.byDir {
		n += len(m)
	}
	if n != len(g.dirs) || len(g.dirs) != maxDirs || g.byDir["d1"] != nil {
		t.Errorf("%d entries by directory, %d in all", n, len(g.dirs))
	}
}

// Two index requests for a directory not known yet each mark it, and the
// mark stays until both are taken back (apk spec §4.2): one whose serve
// failed does not unmark it under the other, whose serve from the same
// upstream is still streaming.
func TestConcurrentMarks(t *testing.T) {
	g := newRegistry()
	k := genKey{repo: "alpine", upstream: "up", dir: "d"}
	if !g.mark(k) || !g.mark(k) {
		t.Fatal("a second mark of an unconfirmed entry was not made")
	}
	g.unmark(k) // the first serve failed
	if !g.known(k) {
		t.Fatal("a failed serve took back the mark of one still streaming")
	}
	g.unmark(k)
	if g.known(k) {
		t.Fatal("both marks taken back, the entry stays")
	}
	g.mark(k)
	g.mark(k)
	g.served(k) // one serve came from that upstream
	g.unmark(k)
	if !g.known(k) || g.mark(k) {
		t.Error("a confirmed entry was taken back, or marked again")
	}
}

// packageName runs on every package request, hits included: with the
// registry full, it must not scan every directory (apk spec §6).
func BenchmarkPackageName(b *testing.B) {
	f := &Format{gens: newRegistry(), lookups: newLookups(1 << 20)}
	for i := range maxDirs {
		k := genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/main/x86_64", i)}
		f.gens.note(k, fmt.Sprint(i))
	}
	l := classify("v3.7/main/x86_64/busybox-1.37.0-r20.apk")
	b.ResetTimer()
	for range b.N {
		if f.packageName(l) != "busybox" {
			b.Fatal("name")
		}
	}
}
```

Create `internal/format/apk/sendfile_test.go`:

```go
package apk

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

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

// Hits keep sendfile (apk spec §9, acceptance 5; the step-1 test extended to
// an .apk): a package file, served as the engine serves every file, and an
// index, served through indexWriter, whose ReadFrom hands the store's file
// on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	pkgPath := file(g1(), helloR0)
	g.want(pkgPath, http.StatusOK, "", cache.Miss)
	for _, p := range []string{pkgPath, indexPath(mainDir)} {
		spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		g.fmt.Handler(g.repo).ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/"+p, nil))
		if spy.Code != http.StatusOK || spy.Header().Get(cache.CacheHeader) != string(cache.Hit) {
			t.Fatalf("%s: %d %s", p, spy.Code, spy.Header().Get(cache.CacheHeader))
		}
		src := spy.source
		if lr, ok := src.(*io.LimitedReader); ok {
			src = lr.R
		}
		if _, ok := src.(*os.File); !ok {
			t.Errorf("%s: the response writer was given a %T, not the file: sendfile is lost", p, spy.source)
		}
	}
}
```

Create `cmd/kissmirror/apk_cmd_test.go`:

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// `init --formats apk` selects the three apk catalogue entries, with no code of
// their own (apk spec §5.1), and the file loads as serve would load it.
func TestInitFormatsAPK(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "apk")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, w := range []string{"\n  alpine:", "\n  wolfi:", "\n  chainguard:"} {
		if !strings.Contains(out, w) {
			t.Errorf("init --formats apk does not select %q:\n%s", w, out)
		}
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "alpine (builtin), chainguard (builtin), wolfi (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// `presets --format apk` lists the three entries, with their egress hosts:
// apk.cgr.dev's package downloads redirect to Cloudflare R2 (apk spec §5.1).
func TestPresetsFormatAPK(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "apk")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], "apk     alpine") || !strings.HasPrefix(lines[2], "apk     wolfi") ||
		!strings.HasPrefix(lines[3], "apk     chainguard") ||
		!strings.Contains(lines[1], "dl-cdn.alpinelinux.org") || !strings.Contains(lines[2], "packages.wolfi.dev") ||
		!strings.Contains(lines[3], "apk.cgr.dev 9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com") {
		t.Errorf("--format apk:\n%s", out)
	}
}

// `client-config` prints each apk guide for a repo, the format being
// registered with the binary.
func TestClientConfigAPK(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  alpine:\n  wolfi:\n  chainguard:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"alpine":     {"repositories.alpine", "apk.check"},
		"dockerfile": {"dockerfile.alpine"},
		"wolfi":      {"repositories.wolfi"},
		"chainguard": {"repositories.chainguard", "dockerfile.chainguard"},
		"private":    {"repositories.private"},
	} {
		code, out, errs := runCLI("client-config", "alpine", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
}
```

Create `cmd/kissmirror/serve_apk_test.go`:

```go
package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An apk repo is served by the binary (apk spec §4): a key beside its
// packages comes through it as a revalidated object, and the repo is listed
// at /_status with its format, as every other format's repo is (apk spec §9
// acceptance 6; the dashboard has nothing format-specific, so this pins that
// apk is wired into serve like the others).
func TestServeAPK(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/wolfi-signing.rsa.pub": "-----BEGIN PUBLIC KEY-----\n"})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: apk
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/wolfi-signing.rsa.pub"); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(respBody, "-----BEGIN PUBLIC KEY") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"apk"`) {
		t.Errorf("/_status does not list the apk repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apk/ ./cmd/kissmirror/`
Expected: build failure: `undefined: Format`, `undefined: class` (the harness builds the format over a real engine and store).

- [ ] **Step 3: Write the implementation**

Create `internal/format/apk/apk.go`:

```go
// Package apk is the apk repository format (apk spec): a pull-through cache
// of Alpine Linux and Wolfi, and of any repository laid out like them.
// APKINDEX.tar.gz is the anchor: it is revalidated, and each generation the
// mirror serves becomes a table that package files are verified through. An
// index gives no hash of a whole package file, only the SHA-1 of its control
// part, so a package file is checked by a streaming verifier the format
// hands the fill (§4.5, §6), not by a hash.
package apk

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// Format is the apk repository format (format.Format).
type Format struct {
	deps    format.Deps
	now     func() time.Time
	events  *onceEvents
	gens    *registry
	lookups *lookups
}

// New builds the format. The size of the lookup LRU is apk.index_cache
// (§5.2), or its default when the format is built without a configuration
// (client-config).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	size := config.DefaultAPKIndexCache
	if d.Config != nil && d.Config.APK.IndexCache > 0 {
		size = d.Config.APK.IndexCache
	}
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		gens: newRegistry(), lookups: newLookups(int64(size)),
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatAPK }

// PackageName is the package a key belongs to, for the index (§6).
func (f *Format) PackageName(key string) string {
	l := classify(key)
	if l.class != classPackage {
		return ""
	}
	return f.packageName(l)
}

// Guides are the apk integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one apk repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}
```

Create `internal/format/apk/handler.go`:

```go
package apk

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// class is what the format does with a path (apk spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or that names a directory without it (dirName): proxied, never
	// cached.
	classListing class = iota
	// classIndex is <dir>/APKINDEX.tar.gz: a revalidated object, each
	// generation served noted for the package lookups (§4.2).
	classIndex
	// classPackage is <dir>/<file>.apk: an immutable file verified through a
	// held index of the same <dir> (§4.4).
	classPackage
	// classOther is anything else: a signing key, releases/, MIRRORS.txt,
	// last-updated (a revalidated object, as raw per §4.6).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// indexName is the file name of a repository's index.
const indexName = "APKINDEX.tar.gz"

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// dir is everything before the last segment, without the "/" between
	// them, "" for a file at the root: Alpine's v3.24/main/x86_64, Wolfi's
	// x86_64. name is the last segment.
	dir, name string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// index, package, other. Alpine's <branch>/<section>/<arch>/ and Wolfi's
// <arch>/ are sorted by the same rules: the class is the file name's, under
// any prefix.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, as apt's rule has it (apt spec
// §4.1). dl-cdn.alpinelinux.org answers <branch> and <branch>/<section>
// asked without the slash with a redirect to the listing, which stored
// would sit at a key that is the parent of every key below it, and the
// store could then hold none of them: one request for /alpine/v3.24 would
// leave the whole branch proxied and uncached. The rule costs the files
// named without an extension beside the repositories, Alpine's
// last-updated among them, which are proxied and not kept.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	l.name = p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		l.dir, l.name = p[:i], p[i+1:]
	}
	switch {
	case l.name == indexName:
		l.class = classIndex
	case strings.HasSuffix(l.name, ".apk"):
		l.class = classPackage
	case dirName(l.name):
		l.class = classListing
	default:
		l.class = classOther
	}
	return l
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension. That covers the directories of both
// layouts (edge, latest-stable, main, x86_64 and the branches v3.24) and
// the releases' netboot-3.24.0; every file the upstreams keep beside their
// repositories has an extension (.rsa.pub, .yaml, .txt, .tar.gz, .iso,
// .sha256), last-updated aside.
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	ext := name[i+1:]
	return ext != "" && strings.Trim(ext, "0123456789") == ""
}

// indexPath is the path of the index of a directory.
func indexPath(dir string) string {
	if dir == "" {
		return indexName
	}
	return dir + "/" + indexName
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// Content types, used when the upstream sends none.
const (
	gzipType    = "application/gzip"
	octetStream = "application/octet-stream"
)

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Read-only (§2): a write is refused before anything is looked up. A
		// refused method has no result (step-1 spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed: this repository is a read-only mirror", http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	// The key is the decoded path, and every upstream URL is built from it,
	// never from the request's spelling (§4, raw's rule). A path that cannot
	// be a key answers 400 before any upstream is asked; the one trailing
	// slash of a listing is not part of the key, and the repo root is the
	// only empty path.
	p := strings.TrimPrefix(r.URL.Path, "/")
	if key := strings.TrimSuffix(p, "/"); key != "" || p != "" {
		if err := store.ValidateKey(key); err != nil {
			h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
			return
		}
	}
	l := classify(p)
	switch l.class {
	case classListing:
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
	case classIndex:
		h.serveIndex(w, r, l, start)
	case classPackage:
		h.servePackage(w, r, l, start)
	default:
		if cache.Denied(h.repo, l.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
	}
}

// otherRequest describes a revalidated object that is served as it is
// stored: an other-class file, and a listing. Pins match the path, as
// raw's do (§5.3), and so does the engine's deny check; the format checks
// the deny list against the file name before (§5.3: "the file name for
// every other path").
func (h *repoHandler) otherRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
	}
}

// serveIndex answers an APKINDEX.tar.gz (§4.2): a page, revalidated every
// ttl, served stale while the upstream is down, from the store with
// sendfile. Once served, the generation the store holds is noted for the
// package lookups of its directory.
//
// The directory is marked served under each upstream that may answer for it
// before the serve, not after: the engine may write the last bytes of a fill
// straight to the socket, so the client can hold the whole index, and ask
// for its packages, before ServeRevalidated returns. Their lookups then find
// the directory known, and wait for the index's fill to commit (storedIndex).
// A mark this request made is taken back when the serve failed, or came from
// another upstream, unless a serve from that upstream confirmed it meanwhile
// (registry.unmark).
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	q := h.otherRequest(l)
	q.Kind, q.ContentType = store.KindPage, gzipType
	var marked []genKey
	for _, up := range cache.Candidates(h.repo, l.path) {
		if k := (genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}); h.f.gens.mark(k) {
			marked = append(marked, k)
		}
	}
	iw := &indexWriter{ResponseWriter: w, maxAge: h.indexMaxAge(l.path)}
	out := h.f.deps.Engine.ServeRevalidated(iw, r, q)
	served := ""
	switch out.Status {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
		served = out.Upstream
	}
	for _, k := range marked {
		if k.upstream != served {
			h.f.gens.unmark(k)
		}
	}
	if up := h.upstream(served); up != nil {
		h.noteServed(r.Context(), up, l)
	}
}

// noteServed notes an index served for an upstream (§4.2), and the
// generation the store holds now: the sha256 of the stored bytes, read from
// the sidecar without fetching anything. A copy the fill of this very
// request is still committing is waited for by storedIndex (via Settle),
// so noteServed has the committed bytes. An index answered but not stored
// (the store could not take it) leaves the copy before, or none: the lookup
// then finds fewer files and proxies the others.
func (h *repoHandler) noteServed(ctx context.Context, up *config.Upstream, l location) {
	k := genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}
	// Marked before the serve (serveIndex), but a lookup that found no copy
	// meanwhile may have dropped it.
	h.f.gens.served(k)
	obj, m, err := h.storedIndex(ctx, up, l.dir)
	if err != nil {
		return
	}
	obj.Close()
	h.f.gens.note(k, m.SHA256)
}

// maxIndexAge caps the max-age of an index for a forever ttl.
const maxIndexAge = time.Hour

// indexMaxAge is the max-age an index goes out with (§4.2): the shortest
// ttl of the upstreams that may answer for it, capped at an hour. The
// upstream's own cache headers do not shorten it: Wolfi answers no-store,
// and the ttl rules.
func (h *repoHandler) indexMaxAge(p string) time.Duration {
	age := maxIndexAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// indexWriter sets the Cache-Control of an index on an answer that carries
// it (a 200, a 206 or a 304) and on no error: a 502 must not be kept by a
// cache in front of the mirror. It keeps the engine's sendfile path.
type indexWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *indexWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", "max-age="+strconv.FormatInt(int64(w.maxAge/time.Second), 10))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *indexWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *indexWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *indexWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *indexWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the generations of the directory's index the mirror served say which
// upstream lists it, with which size and Q1, and the fill verifies it
// (§4.5); a file none of them lists is proxied from the first upstream, not
// stored (§4.4 step 5).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := h.f.packageName(l)
	if cache.Denied(h.repo, pkg, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, cache.Verifier, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only, since the fill stores
				// under it. A file the current index lists under another
				// upstream then answers 404 this once, and apk's retry finds
				// it through the lookup path.
				if m, ok := h.lookup(ctx, l); ok && m.up == up {
					return m.url, newVerifier(m.e.size, m.e.sum), nil
				}
				return "", nil, cache.ErrNotFound
			})
			return
		}
	}
	if m, ok := h.lookup(r.Context(), l); ok {
		// The index's P is the package's name, which the cut of the file
		// name gave before (§6): a name it differs from is checked too.
		if m.e.name != pkg && cache.Denied(h.repo, m.e.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		h.serveFile(w, r, l, m.e.name, m.up, func(context.Context) (string, cache.Verifier, error) {
			return m.url, newVerifier(m.e.size, m.e.sum), nil
		})
		return
	}
	// No match (§4.4 step 5): a client whose index did not come through the
	// mirror, an index gone from the store, a start since the last apk
	// update, or an entry with no usable checksum. apk verifies the file
	// against its own index. One event per repo per start, naming the first
	// such file: a stream of unlisted paths (an image with a baked index, or
	// made-up names) must not flush the events ring, which is 50 entries
	// (internal/metrics/events.go), of everything else an operator wants to
	// see, hash mismatch warnings included.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no index the mirror served: proxied, not cached; so is every other such file of this repo, each in the request log (run apk update through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package, q.ContentType = store.KindFile, pkg, octetStream
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, cache.Verifier, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: h.pinName(up, pkg, l.path),
		ContentType: octetStream, ResolveVerifier: resolve,
	})
}

// pinName is the name the engine's pin check matches for a package file of
// an upstream (cache.Candidate). A package file follows the upstream whose
// index listed it (§5.3), and that index was asked for by its path, which
// the names of a pinned upstream match (v3.24/acme/*): the package's P is
// what the check is given when the upstream is a candidate for it, as every
// upstream without names is, and the file's path otherwise, which the same
// names match. The name is also what the store's sidecar records, so a
// package of a path-pinned upstream is listed under its path.
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if cache.Candidate(h.repo, up.Name, pkg) != nil {
		return pkg
	}
	return path
}

// held reports whether the store holds an object under an upstream, without
// reading an index, fetching anything or recording an access stamp: the
// serve that follows records the hit's one stamp.
func (h *repoHandler) held(ctx context.Context, up *config.Upstream, key string) bool {
	return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: key})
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

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}
```

Create `internal/format/apk/lookup.go`:

```go
package apk

import (
	"container/list"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// genKey names the index of one directory as one upstream of one repo
// serves it: dir is the path before APKINDEX.tar.gz, "" or a path without
// its trailing "/".
type genKey struct{ repo, upstream, dir string }

// maxGenerations is how many generations of one index a repo keeps as
// candidates (apk spec §4.2): the ones served since start, newest first.
const maxGenerations = 8

// maxDirs bounds the registry. Alpine's layout is a directory per branch,
// section and architecture, a few hundred a busy instance serves; past this
// many the directory noted longest ago is forgotten, and its next package
// miss is proxied until a client runs apk update again.
const maxDirs = 4096

// registry is the generations of each index the format served (apk spec
// §4.2), by the sha256 of its stored bytes. It is empty after a start until
// the clients run apk update again; until then a package-file miss is
// proxied uncached (§4.4 step 5), and a hit is served as ever.
type registry struct {
	mu   sync.Mutex
	seq  uint64
	dirs map[genKey]*genList
	// byDir holds the same entries by directory, for inDir, which every
	// package request asks.
	byDir map[string]map[genKey]*genList
}

type genList struct {
	sums []string // newest first
	seq  uint64   // when it was noted last, to find the oldest past maxDirs
	// marks counts the index requests whose mark (serveIndex) holds an
	// entry that no serve from its upstream confirmed yet: the last mark
	// taken back removes it, whatever a lookup noted meanwhile. 0 is an
	// entry confirmed, or noted without a mark.
	marks int
}

func newRegistry() *registry {
	return &registry{dirs: map[genKey]*genList{}, byDir: map[string]map[genKey]*genList{}}
}

// served records that an index was served, whatever its bytes: the
// directory's lookups then read the generation the store holds (lookup).
// It confirms a mark.
func (g *registry) served(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.list(k).marks = 0
}

// mark is called before the serve (serveIndex): it reports whether this
// request marked the index, not confirmed until now, so that the caller can
// take the mark back. Concurrent requests for an index not confirmed yet
// each mark it: a serve that failed does not take the entry from under one
// still streaming.
//
// A mark never evicts a directory the registry knows: any request for an
// index marks, whether the index exists or not, so evicting for one would
// let requests for made-up paths empty a full registry. A full registry
// marks nothing; the index is noted after its serve (noteServed), which
// evicts as a serve always did.
func (g *registry) mark(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		if l.marks == 0 {
			return false
		}
		l.marks++
		return true
	}
	if len(g.dirs) >= maxDirs {
		return false
	}
	g.list(k).marks = 1
	return true
}

// unmark takes back a mark whose serve did not come from that upstream: the
// index is forgotten with its last mark, unless a serve from that upstream
// confirmed it meanwhile. A generation a lookup noted under the mark does
// not keep it: that is a copy the store held from before, which the client
// was not served.
func (g *registry) unmark(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil && l.marks > 0 {
		if l.marks--; l.marks == 0 {
			g.remove(k)
		}
	}
}

// known reports whether an index was served since start.
func (g *registry) known(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dirs[k] != nil
}

// entry returns the registry entry for a key, or nil if not known. It captures
// the identity for use with noteIf and dropIf, which prevent re-creation races
// with serveIndex's unmark.
func (g *registry) entry(k genKey) (*genList, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		return l, true
	}
	return nil, false
}

// list returns the entry of an index, made and marked as used now. Past
// maxDirs the entry used longest ago is forgotten. g.mu is held.
func (g *registry) list(k genKey) *genList {
	g.seq++
	l := g.dirs[k]
	if l == nil {
		l = &genList{}
		g.dirs[k] = l
		if g.byDir[k.dir] == nil {
			g.byDir[k.dir] = map[genKey]*genList{}
		}
		g.byDir[k.dir][k] = l
		if len(g.dirs) > maxDirs {
			var oldest genKey
			var at uint64
			for dk, dl := range g.dirs {
				if dk != k && (at == 0 || dl.seq < at) {
					oldest, at = dk, dl.seq
				}
			}
			g.remove(oldest)
		}
	}
	l.seq = g.seq
	return l
}

// remove forgets an entry. g.mu is held.
func (g *registry) remove(k genKey) {
	delete(g.dirs, k)
	if m := g.byDir[k.dir]; m != nil {
		delete(m, k)
		if len(m) == 0 {
			delete(g.byDir, k.dir)
		}
	}
}

// note records a generation of an index the mirror served: it becomes the
// newest of its directory, and one past maxGenerations is forgotten.
func (g *registry) note(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.list(k)
	for i, s := range l.sums {
		if s == sum {
			copy(l.sums[1:i+1], l.sums[:i])
			l.sums[0] = sum
			return
		}
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
}

// noteIf records a generation only if the entry is still the same identity a
// lookup captured: prevents re-creation after serveIndex's unmark. Returns
// whether the note was recorded.
func (g *registry) noteIf(k genKey, l *genList, sum string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dirs[k] != l {
		return false
	}
	for i, s := range l.sums {
		if s == sum {
			copy(l.sums[1:i+1], l.sums[:i])
			l.sums[0] = sum
			return true
		}
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
	return true
}

// of returns the generations of an index, newest first.
func (g *registry) of(k genKey) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		return append([]string(nil), l.sums...)
	}
	return nil
}

// drop forgets an index: the store no longer holds it (§4.4 step 2).
func (g *registry) drop(k genKey) {
	g.mu.Lock()
	g.remove(k)
	g.mu.Unlock()
}

// dropIf forgets an index only if the entry is still the same identity a
// lookup captured: prevents dropping an entry noteServed re-created.
func (g *registry) dropIf(k genKey, l *genList) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dirs[k] == l {
		g.remove(k)
	}
}

// forget drops one generation of an index: the store holds other bytes now,
// and the table of these was never read.
func (g *registry) forget(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		for i, s := range l.sums {
			if s == sum {
				l.sums = append(l.sums[:i:i], l.sums[i+1:]...)
				return
			}
		}
	}
}

// inDir returns the generations of every index of a directory, whichever
// repo and upstream served it: what PackageName looks a key up in.
func (g *registry) inDir(dir string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, l := range g.byDir[dir] {
		out = append(out, l.sums...)
	}
	return out
}

// lookups is the LRU of apk spec §4.4 step 2: the tables of the indexes
// read, keyed by the sha256 of the index's bytes, so that an entry never
// goes stale (a new generation is a new key). It is bounded by
// apk.index_cache, counted as the bytes of the file names, names,
// architectures, sizes and checksums it holds: the process takes two to
// three times that, for the maps' own overhead. Loads of one index by
// concurrent requests are shared: a large index is parsed once.
//
// An index whose bytes do not parse is remembered too, by the same key, so
// that each package miss of its directory does not inflate it again only to
// fail the same way: at most maxUnreadable of them, forgotten all at once
// past that. An index larger than the cache is also remembered, so a later
// miss does not re-inflate it.
type lookups struct {
	mu         sync.Mutex
	max        int64
	used       int64
	order      *list.List // front is the most recently used; values are *lookupEntry
	items      map[string]*list.Element
	loading    map[string]*loadCall
	unreadable map[string]error
	oversize   map[string]error
}

// maxUnreadable bounds the indexes remembered as unreadable: a few per
// directory the registry holds.
const maxUnreadable = 1024

// unreadable is an index whose bytes do not parse (apk spec §4.3): the same
// bytes fail the same way, so the failure is kept by their sha256.
type unreadable struct{ err error }

func (u unreadable) Error() string { return u.err.Error() }
func (u unreadable) Unwrap() error { return u.err }

// errOversize is an index larger than apk.index_cache: the lookup that
// parsed it answers from that table once, but the table itself is kept
// nowhere, in the LRU or otherwise, so every package of that index is
// proxied as unlisted from the next miss on. It is remembered alongside
// unreadable, by the index's sha256, so a miss after the first does not
// re-inflate it only to find the same result.
var errOversize = unreadable{errors.New("apk: the index is larger than apk.index_cache and cannot be kept in memory")}

type lookupEntry struct {
	sum  string
	t    table
	cost int64
}

type loadCall struct {
	done chan struct{}
	t    table
	err  error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{}, unreadable: map[string]error{}, oversize: map[string]error{}}
}

// get returns the table of an index, if it is held.
func (c *lookups) get(sum string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[sum]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).t, true
}

// peek is get without making the table the most recently used: what
// PackageName asks, which must not keep a table in memory by itself.
func (c *lookups) peek(sum string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[sum]; ok {
		return el.Value.(*lookupEntry).t, true
	}
	return nil, false
}

// load returns the table of an index, from the LRU or from fn, which runs
// once for every caller that asks while it runs. An index fn found
// unreadable or oversize gives that error again without running fn. A waiter
// that leaves via context cancellation returns the context error.
func (c *lookups) load(ctx context.Context, sum string, fn func() (table, int64, error)) (table, error) {
	c.mu.Lock()
	if el, ok := c.items[sum]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).t, nil
	}
	if err := c.unreadable[sum]; err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.oversize[sum]; err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if call := c.loading[sum]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.t, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[sum] = call
	c.mu.Unlock()

	t, cost, err := fn()
	call.t, call.err = t, err

	c.mu.Lock()
	delete(c.loading, sum)
	if err == nil {
		c.put(sum, t, cost)
	}
	if errors.As(err, new(unreadable)) {
		if len(c.unreadable) >= maxUnreadable {
			clear(c.unreadable)
		}
		c.unreadable[sum] = err
	}
	c.mu.Unlock()
	close(call.done)
	return t, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used once, by the requests that
// loaded it, and not kept: it is remembered as oversize instead, so every
// later miss of that index is proxied too, not parsed again. c.mu is held.
func (c *lookups) put(sum string, t table, cost int64) {
	if cost > c.max {
		// Remember this index as oversize so later lookups do not re-inflate it.
		if len(c.oversize) >= maxUnreadable {
			clear(c.oversize)
		}
		c.oversize[sum] = errOversize
		return
	}
	c.items[sum] = c.order.PushFront(&lookupEntry{sum: sum, t: t, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.sum)
		c.used -= e.cost
	}
}

// match is where a package file is found (§4.4 step 3): the upstream whose
// index listed it, the URL to fetch, and the entry to verify it against.
type match struct {
	up  *config.Upstream
	url string
	e   entry
}

// errGone is a generation whose bytes the store no longer holds: the index
// was revalidated to newer bytes since, and the table of these was never
// read, or has left the LRU. An older generation is a lookup source only
// while its table is held (§4.4): parsing each generation as it is served
// would cost a parse per index change. It is not a failure, and raises no
// event.
var errGone = errors.New("apk: that generation of the index is no longer held")

// lookup is steps 1 to 3 of §4.4: over the repo's upstreams in order, the
// generations served of the index of the file's directory, newest first;
// the first table that lists the file's name gives the match.
//
// The newest generation is the one the store holds: only a serve writes an
// index to the store, so for an index served since start the stored copy
// is the last one served. It is noted here, and not only when served,
// because a fill commits after its client was answered: a lookup that
// follows the apk update at once must find the bytes that update got.
//
// An upstream whose index the store no longer holds (cleanup evicted it,
// or an operator purged it) is dropped as a candidate: the generations
// noted for it are forgotten, and its clients run apk update again, which
// notes the index anew. Only a missing copy drops it: a client that left
// while its lookup waited, or a store that failed to open the copy, skips
// the upstream for this request and keeps what was noted.
func (h *repoHandler) lookup(ctx context.Context, l location) (match, bool) {
	for _, up := range h.repo.Upstreams {
		k := genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}
		genl, ok := h.f.gens.entry(k)
		if !ok {
			continue
		}
		obj, m, err := h.storedIndex(ctx, up, l.dir)
		if errors.Is(err, cache.ErrNotFound) {
			h.f.gens.dropIf(k, genl)
			continue
		}
		if err != nil {
			continue
		}
		obj.Close()
		if !h.f.gens.noteIf(k, genl, m.SHA256) {
			continue
		}
		for _, sum := range h.f.gens.of(k) {
			t, err := h.table(ctx, up, l.dir, sum)
			if errors.Is(err, errGone) {
				h.f.gens.forget(k, sum)
				continue
			}
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					h.f.events.add("index\x00"+h.repo.Name+"\x00"+sum, "warn", h.repo.Name, up.Name,
						"the index %s (sha256 %.12s) could not be read for package lookups (%v): the files it lists are proxied, not cached",
						indexPath(l.dir), sum, err)
				}
				continue
			}
			if e, ok := t[l.name]; ok {
				return match{up: up, url: up.URL + escapePath(l.path), e: e}, true
			}
		}
	}
	return match{}, false
}

// table returns the table of one generation of an index: from the LRU, else
// parsed from the store's copy when it is still that generation (§4.4 step
// 2). A lookup never fetches an index: the store's copy is what the last
// client was served.
func (h *repoHandler) table(ctx context.Context, up *config.Upstream, dir, sum string) (table, error) {
	if t, ok := h.f.lookups.get(sum); ok {
		return t, nil
	}
	// The load is shared by every request that needs this index: one that
	// leaves must not fail the others.
	ctxNoCancel := context.WithoutCancel(ctx)
	return h.f.lookups.load(ctx, sum, func() (table, int64, error) {
		return h.readIndex(ctxNoCancel, up, dir, sum)
	})
}

// readIndex parses the store's copy of an index, if it holds that
// generation. The copy is opened through the engine, whose Resolve here
// refuses to fetch: a copy that went is a candidate dropped, not a download.
func (h *repoHandler) readIndex(ctx context.Context, up *config.Upstream, dir, sum string) (table, int64, error) {
	obj, m, err := h.storedIndex(ctx, up, dir)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		return nil, 0, errGone
	case err != nil:
		return nil, 0, err
	}
	defer obj.Close()
	if m.SHA256 != sum {
		return nil, 0, errGone
	}
	p := indexPath(dir)
	rd := &readFailure{r: obj}
	t, cost, unusable, err := parseIndex(rd, int64(len(sum)), h.f.lookups.max)
	switch {
	case err != nil && rd.err != nil:
		// The store failed to read the copy: the bytes may parse next time.
		return nil, 0, err
	case err != nil:
		return nil, 0, unreadable{err}
	}
	if unusable > 0 {
		h.f.events.add("unusable\x00"+h.repo.Name+"\x00"+sum, "info", h.repo.Name, up.Name,
			"the index %s (sha256 %.12s) lists %d packages with no size or no Q1 checksum: their files are proxied, not cached",
			p, sum, unusable)
	}
	return t, cost, nil
}

// storedIndex opens the copy of a directory's index the store holds for an
// upstream, through the engine, whose Resolve here refuses to fetch: a
// lookup never downloads an index, and a copy that went is
// cache.ErrNotFound.
//
// The fill of an index commits after its last byte went to the client, and
// apk asks for the packages right after reading it: a copy not in the store
// while a download of it is in progress is waited for (cache.Settle), and
// looked for again, so that those packages are verified through it and not
// proxied. It is looked for again whether Settle waited or not: a fill that
// committed between the first look and Settle is no longer in progress, and
// its copy is in the store. A caller that leaves while it waits gets its
// context's error, which is not a missing copy.
func (h *repoHandler) storedIndex(ctx context.Context, up *config.Upstream, dir string) (store.Object, *store.Meta, error) {
	p := indexPath(dir)
	q := cache.FileRequest{
		// Package is the path: the pin check matches it, as it matched the
		// path when the index was served (§5.3).
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindPage, Package: p,
		Resolve: func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if errors.Is(err, cache.ErrNotFound) {
		if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
			return nil, nil, err
		}
		return h.f.deps.Engine.OpenFile(ctx, q)
	}
	return obj, m, err
}

// readFailure is a reader that remembers its first error other than io.EOF:
// what tells a store that failed from bytes that do not parse.
type readFailure struct {
	r   io.Reader
	err error
}

func (r *readFailure) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}
```

Create `internal/format/apk/package.go`:

```go
package apk

import "strings"

// packageName is the package a package file belongs to (apk spec §6): the
// P of the entry that lists it in a table held for its directory, whichever
// repo and upstream served that index, or, for a file no held table lists,
// its name cut before -<version>-r<n>.apk. An apk version has no "-", so
// the cut is at the last "-" before the release: py3-km-tools-2.0_rc1-r3.apk
// is py3-km-tools. A name that does not end in -r<n>.apk gives "".
//
// A table is only peeked at: naming a key must not keep an index's table
// in memory.
func (f *Format) packageName(l location) string {
	for _, sum := range f.gens.inDir(l.dir) {
		if t, ok := f.lookups.peek(sum); ok {
			if e, ok := t[l.name]; ok {
				return e.name
			}
		}
	}
	return cutName(l.name)
}

// cutName is the name of a package file cut before -<version>-r<n>.apk.
func cutName(file string) string {
	base, ok := strings.CutSuffix(file, ".apk")
	if !ok {
		return ""
	}
	i := strings.LastIndex(base, "-r")
	if i < 0 || i+2 == len(base) || strings.Trim(base[i+2:], "0123456789") != "" {
		return ""
	}
	base = base[:i]
	j := strings.LastIndexByte(base, '-')
	if j <= 0 || j+1 == len(base) {
		return ""
	}
	return base[:j]
}
```

Create `internal/format/apk/events.go`:

```go
package apk

import (
	"fmt"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. Their keys
// name a repo and a path or an index generation, which clients multiply:
// past this many the memory is cleared rather than allowed to grow, and the
// next ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per what its key says
// (apk spec §4.3, §4.4): "once per repo and index generation", "once per
// repo and path per start". An event is a line for an operator, not a line
// per request.
type onceEvents struct {
	to   *metrics.Events // nil: nothing is raised
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to *metrics.Events, now func() time.Time) *onceEvents {
	return &onceEvents{to: to, now: now, seen: map[string]bool{}}
}

// add raises the event unless one with the same key was raised already,
// and reports whether it did.
func (o *onceEvents) add(key, level, repo, upstream, format string, args ...any) bool {
	if o.to == nil {
		return false
	}
	o.mu.Lock()
	if o.seen[key] {
		o.mu.Unlock()
		return false
	}
	if len(o.seen) >= maxSeenEvents {
		clear(o.seen)
	}
	o.seen[key] = true
	o.mu.Unlock()
	o.to.Add(metrics.Event{
		Time: o.now(), Level: level, Repo: repo, Upstream: upstream,
		Message: fmt.Sprintf(format, args...),
	})
	return true
}
```

Replace `cmd/kissmirror/formats.go`:

```go
package main

import (
	"runtime"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/apk"
	"github.com/jonhicks/kissmirror/internal/format/apt"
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
		apt.New(deps),
		apk.New(deps),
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

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apk/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/apk_cmd_test.go cmd/kissmirror/formats.go cmd/kissmirror/serve_apk_test.go internal/format/apk/apk.go internal/format/apk/events.go internal/format/apk/handler.go internal/format/apk/handler_test.go internal/format/apk/harness_test.go internal/format/apk/index_serve_test.go internal/format/apk/lookup.go internal/format/apk/lookup_test.go internal/format/apk/package.go internal/format/apk/package_test.go internal/format/apk/sendfile_test.go
git commit -m "feat(apk): the format: indexes revalidated and noted per directory, packages verified through a served index and stored, unlisted packages proxied, directories never stored; registered in the binary (apk spec §4, §6, §12)"
```

---

### Task 6: Fixture repositories, matrix rows, live case

The signed fixture repositories (`gen.sh` and its committed output: km-hello in two releases and km-data, for `x86_64` and `aarch64`, in the Alpine form, signed RSA, and the Wolfi form, unsigned under an RSA256-signed index; two generations; an empty index for the other sections; tampered copies; the test key) and the `APK` fixture server that serves them under the Alpine, Wolfi, Chainguard (package downloads answered `303` to a storage path named by `Q1`, as R2 does) and private layouts, with per-family counters and the generation and tamper switches. The harness gives each apk row a repo of its own on its family; the rows run the guides' snippets verbatim against Alpine 3.21 to 3.24 (apk-tools 2 and 3), arm64, Wolfi, Chainguard, both Dockerfiles, a push, a company repository and edge; the tamper check needs no container. The live case runs `apk add jq` through `alpine` (3.24 and edge), `wolfi` and `chainguard` against the real upstreams. The Makefile fuzzes the two apk targets.

**Files:**
- Create: `test/e2e/fixture/apk/gen.sh`
- Create: `test/e2e/fixture/apk.go`
- Create: `test/e2e/apk_test.go`
- Replace: `test/e2e/e2e_test.go`
- Replace: `test/e2e/instance_test.go`
- Replace: `test/e2e/matrix.yaml`
- Replace: `test/e2e/matrix_test.go`
- Replace: `test/e2e/oci_test.go`
- Replace: `test/e2e/rows_test.go`
- Create: `test/live/apk_test.go`
- Replace: `Makefile`
- Create: `test/e2e/fixture/apk/empty/`, `g1/`, `g2/`, `packages/`, `tampered/`, `kissmirror-test.rsa.pub` (the signed repositories, unpacked from the block in the implementation step)
- Test: `test/e2e/fixture/apk_test.go`

**Interfaces:**
- Consumes: the whole format (Tasks 1–5); the `fixture` package conventions (families, counters, `Start*` helpers); the `matrix.yaml` row schema.
- Produces: `fixture.APK`, `NewAPK`, `StartAPK`, `APKOptions`, `UpstreamURL(family, preset)`, `SetGeneration`, `TamperPackages`, `APKExpect` (assertion keys `apk_packages_min`, `apk_packages_last`, `apk_package_repeats_max`, `apk_indexes_min`, `apk_indexes_last`), `APKQ1`, `APKStoragePath`; row keys `apk_preset`, `apk_ttl`, `apk_generation`; `TestLiveAPK`; `FUZZ_TARGETS` += `FuzzAPKIndex`, `FuzzAPKVerify`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/apk_test.go`:

```go
package fixture_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apk fixture is what every apk row believes: an index that names bytes
// the fixture does not serve would read as a mirror failure. These tests hold
// the whole chain with the standard library alone, under every layout and in
// both generations: the index's signature by the committed key, each entry's
// size and Q1 against the package file served, each Alpine-form package's
// own signature over its control part (the Wolfi form's packages are not
// signed, as Wolfi's are not: apk spec §4.5), and .PKGINFO's datahash over
// its data part. apk itself is the manual check of gen.sh and every row.

// apkLayout is one repository directory the fixture serves: the preset whose
// root it is under, the path below the root up to the architecture, the
// signature type of its indexes, and whether its packages are signed.
type apkLayout struct {
	preset, sub, sigType string
	signed               bool
}

var apkLayouts = []apkLayout{
	{"dl-cdn.alpinelinux.org", "v3.24/main/", "RSA", true},
	{"dl-cdn.alpinelinux.org", "v3.21/main/", "RSA", true},
	{"dl-cdn.alpinelinux.org", "edge/main/", "RSA", true},
	{"packages.wolfi.dev", "", "RSA256", false},
	{"apk.cgr.dev", "", "RSA256", false},
	{fixture.APKPrivate, "", "RSA256", false},
}

// apkFetch GETs a package file as the mirror's upstream client would: a
// 303 of the Chainguard layout is followed, once, to the storage object it
// names, query and all.
func apkFetch(t *testing.T, h http.Handler, p string) []byte {
	t.Helper()
	rec := aptGet(t, h, http.MethodGet, p)
	if rec.Code == http.StatusSeeOther {
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return mustGet(t, h, loc.RequestURI())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", p, rec.Code)
	}
	return rec.Body.Bytes()
}

func (l apkLayout) dir(a *fixture.APK, family, arch string) string {
	return a.UpstreamURL(family, l.preset) + l.sub + arch + "/"
}

// apkMembers splits a file made of concatenated gzip members into the
// members' compressed bytes. A bytes.Reader is an io.ByteReader, so the gzip
// reader never reads past the member it is on.
func apkMembers(t *testing.T, b []byte) [][]byte {
	t.Helper()
	r := bytes.NewReader(b)
	var out [][]byte
	for r.Len() > 0 {
		start := len(b) - r.Len()
		zr, err := gzip.NewReader(r)
		if err != nil {
			t.Fatalf("member %d: %v", len(out)+1, err)
		}
		zr.Multistream(false)
		if _, err := io.Copy(io.Discard, zr); err != nil {
			t.Fatalf("member %d: %v", len(out)+1, err)
		}
		out = append(out, b[start:len(b)-r.Len()])
	}
	return out
}

// apkTar reads a member's tar entries. The parts of an apk file are cut
// tars, with no end-of-archive blocks, which archive/tar reads as the end.
func apkTar(t *testing.T, member []byte) map[string][]byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(member))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = body
	}
}

var apkPublicKey = func() *rsa.PublicKey {
	block, _ := pem.Decode(fixture.APKKey())
	if block == nil {
		panic("APKKey is not PEM")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		panic(err)
	}
	return k.(*rsa.PublicKey)
}()

// apkCheckSignature checks the signature member of an index or a package:
// one entry, .SIGN.<type>.<APKKeyName>, an RSA PKCS#1 v1.5 signature over
// signed, SHA-1 for RSA and SHA-256 for RSA256.
func apkCheckSignature(t *testing.T, what string, member, signed []byte, sigType string) {
	t.Helper()
	entries := apkTar(t, member)
	name := ".SIGN." + sigType + "." + fixture.APKKeyName
	sig, ok := entries[name]
	if len(entries) != 1 || !ok {
		t.Fatalf("%s: the signature member holds %v, want %s alone", what, slices.Sorted(mapKeys(entries)), name)
	}
	var err error
	switch sigType {
	case "RSA":
		sum := sha1.Sum(signed)
		err = rsa.VerifyPKCS1v15(apkPublicKey, crypto.SHA1, sum[:], sig)
	case "RSA256":
		sum := sha256.Sum256(signed)
		err = rsa.VerifyPKCS1v15(apkPublicKey, crypto.SHA256, sum[:], sig)
	}
	if err != nil {
		t.Errorf("%s: %s does not verify with the committed key: %v", what, name, err)
	}
}

func mapKeys(m map[string][]byte) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// apkIndex reads a served APKINDEX.tar.gz: it checks the signature and
// returns the stanzas, one map of the single-letter fields each.
func apkIndex(t *testing.T, body []byte, sigType string) (desc string, stanzas []map[string]string) {
	t.Helper()
	members := apkMembers(t, body)
	if len(members) != 2 {
		t.Fatalf("the index has %d gzip members, want 2 (the signature, then the index)", len(members))
	}
	apkCheckSignature(t, "the index", members[0], members[1], sigType)
	entries := apkTar(t, members[1])
	text, ok := entries["APKINDEX"]
	if !ok {
		t.Fatalf("the index member holds %v, no APKINDEX", slices.Sorted(mapKeys(entries)))
	}
	for _, para := range strings.Split(strings.TrimSpace(string(text)), "\n\n") {
		if para == "" {
			continue
		}
		s := map[string]string{}
		for _, line := range strings.Split(para, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok || len(k) != 1 {
				t.Fatalf("an APKINDEX line is not <letter>:<value>: %q", line)
			}
			s[k] = v
		}
		stanzas = append(stanzas, s)
	}
	return string(entries["DESCRIPTION"]), stanzas
}

// apkPackage checks a package file against its index entry and itself, and
// returns its data part's files. A signed package is three gzip members
// (signature, control, data), an unsigned one two (control, data).
func apkPackage(t *testing.T, name string, body []byte, entry map[string]string, signed bool) (pkginfo map[string]string, data map[string][]byte) {
	t.Helper()
	if n, _ := strconv.Atoi(entry["S"]); n != len(body) {
		t.Errorf("%s: %d bytes, the index says S:%s", name, len(body), entry["S"])
	}
	members := apkMembers(t, body)
	if signed {
		if len(members) != 3 {
			t.Fatalf("%s has %d gzip members, want 3 (signature, control, data)", name, len(members))
		}
		apkCheckSignature(t, name, members[0], members[1], "RSA")
		members = members[1:]
	} else if len(members) != 2 || strings.HasPrefix(firstEntry(t, members[0]), ".SIGN.") {
		t.Fatalf("%s has %d gzip members, the first holding %q, want 2 (control, data) and no signature", name, len(members), firstEntry(t, members[0]))
	}
	q1 := sha1.Sum(members[0])
	if want := "Q1" + base64.StdEncoding.EncodeToString(q1[:]); entry["C"] != want || fixture.APKQ1(body) != want {
		t.Errorf("%s: the control part's SHA-1 is %s, the index says C:%s, APKQ1 %s", name, want, entry["C"], fixture.APKQ1(body))
	}
	pkginfo = map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(apkTar(t, members[0])[".PKGINFO"]))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " = "); ok && !strings.HasPrefix(k, "#") {
			pkginfo[k] = v
		}
	}
	if pkginfo["pkgname"] != entry["P"] || pkginfo["pkgver"] != entry["V"] {
		t.Errorf("%s: .PKGINFO names %s %s, the index %s %s", name, pkginfo["pkgname"], pkginfo["pkgver"], entry["P"], entry["V"])
	}
	sum := sha256.Sum256(members[1])
	if got := hex.EncodeToString(sum[:]); pkginfo["datahash"] != got {
		t.Errorf("%s: the data part's sha256 is %s, .PKGINFO says datahash = %s", name, got, pkginfo["datahash"])
	}
	return pkginfo, apkTar(t, members[1])
}

// firstEntry is the name of the first tar entry of a gzip member.
func firstEntry(t *testing.T, member []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(member))
	if err != nil {
		t.Fatal(err)
	}
	h, err := tar.NewReader(zr).Next()
	if err != nil {
		t.Fatal(err)
	}
	return h.Name
}

func TestAPKRepositoryChain(t *testing.T) {
	for _, gen := range []string{fixture.APKGen1, fixture.APKGen2} {
		a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
		if err := a.SetGeneration("fam", gen); err != nil {
			t.Fatal(err)
		}
		h := a.Handler()
		for _, l := range apkLayouts {
			for _, arch := range fixture.APKArches {
				t.Run(gen+"/"+l.preset+"/"+l.sub+arch, func(t *testing.T) {
					dir := l.dir(a, "fam", arch)
					desc, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), l.sigType)
					if !strings.Contains(desc, gen) {
						t.Errorf("the index's DESCRIPTION %q does not name %s", desc, gen)
					}
					var files []string
					for _, s := range stanzas {
						file := s["P"] + "-" + s["V"] + ".apk"
						files = append(files, file)
						if s["A"] != arch {
							t.Errorf("%s is listed as A:%s in the %s index", file, s["A"], arch)
						}
						pkginfo, data := apkPackage(t, file, apkFetch(t, h, dir+file), s, l.signed)
						switch s["P"] {
						case fixture.APKPackage:
							script := string(data["usr/bin/km-hello"])
							if want := "KM-APK-OK " + gen + " " + arch + " data="; !strings.Contains(script, want) {
								t.Errorf("km-hello prints %q, want %q", script, want)
							}
							if s["D"] != fixture.APKDataPackage || pkginfo["depend"] != fixture.APKDataPackage {
								t.Errorf("km-hello depends on D:%q, depend = %q", s["D"], pkginfo["depend"])
							}
						case fixture.APKDataPackage:
							if got := string(data["usr/share/km-data/version"]); got != fixture.APKDataRelease+"\n" {
								t.Errorf("km-data holds version %q", got)
							}
						}
					}
					slices.Sort(files)
					if want := fixture.APKFiles(gen); !slices.Equal(files, want) {
						t.Errorf("the index lists %v, want %v", files, want)
					}
				})
			}
		}
	}
}

func TestAPKPushDropsTheOldRelease(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		dir := l.dir(a, "fam", "x86_64")
		r0, r1 := dir+"km-hello-1.0-r0.apk", dir+"km-hello-1.0-r1.apk"
		if err := a.SetGeneration("fam", fixture.APKGen1); err != nil {
			t.Fatal(err)
		}
		g1Index := mustGet(t, h, dir+"APKINDEX.tar.gz")
		apkFetch(t, h, r0)
		if rec := aptGet(t, h, http.MethodGet, r1); rec.Code != http.StatusNotFound {
			t.Errorf("g1 serves %s: %d", r1, rec.Code)
		}
		if err := a.SetGeneration("fam", fixture.APKGen2); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(mustGet(t, h, dir+"APKINDEX.tar.gz"), g1Index) {
			t.Errorf("%s: the index did not change across the push", dir)
		}
		apkFetch(t, h, r1)
		if rec := aptGet(t, h, http.MethodGet, r0); rec.Code != http.StatusNotFound {
			t.Errorf("g2 still serves %s: %d, want 404 as a push leaves it", r0, rec.Code)
		}
		apkFetch(t, h, dir+"km-data-1.0-r0.apk")
	}
}

func TestAPKEmptySections(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, section := range []string{"community", "testing"} {
		for _, arch := range fixture.APKArches {
			dir := a.UpstreamURL("fam", "dl-cdn.alpinelinux.org") + "v3.22/" + section + "/" + arch + "/"
			if _, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), "RSA"); len(stanzas) != 0 {
				t.Errorf("%s lists %d packages, want none", dir, len(stanzas))
			}
			if rec := aptGet(t, h, http.MethodGet, dir+"km-hello-1.0-r0.apk"); rec.Code != http.StatusNotFound {
				t.Errorf("%s serves a package: %d", dir, rec.Code)
			}
		}
	}
}

func TestAPKTamperPackages(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam", "other"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		dir := l.dir(a, "fam", "x86_64")
		pkg := dir + "km-hello-1.0-r0.apk"
		arm := l.dir(a, "fam", "aarch64") + "km-hello-1.0-r0.apk"
		index := mustGet(t, h, dir+"APKINDEX.tar.gz")
		good, goodARM := apkFetch(t, h, pkg), apkFetch(t, h, arm)

		a.TamperPackages("fam", true)
		bad := apkFetch(t, h, pkg)
		if len(bad) != len(good) || bytes.Equal(bad, good) {
			t.Fatalf("%s: the tampered copy is not the same size with other bytes", pkg)
		}
		if !bytes.Equal(mustGet(t, h, dir+"APKINDEX.tar.gz"), index) {
			t.Error("tampering altered an index")
		}
		if !bytes.Equal(apkFetch(t, h, arm), goodARM) {
			t.Error("tampering altered aarch64's package, which has no tampered copy")
		}
		if !bytes.Equal(apkFetch(t, h, "/other/"+strings.TrimPrefix(pkg, "/fam/")), good) {
			t.Error("tampering one family altered another")
		}
		// What only a verifier of the data part catches (apk spec §4.5):
		// the size and the control part are the index's, the datahash is
		// not. The flipped byte is inside the data part's deflate stream,
		// which then no longer inflates: the parts are cut where the good
		// copy's end.
		goodM := apkMembers(t, good)
		control := goodM[len(goodM)-2]
		head := len(good) - len(goodM[len(goodM)-1])
		if !bytes.Equal(bad[:head], good[:head]) {
			t.Fatal("the tampered copy's signature or control part differs from the good one's")
		}
		info := map[string]string{}
		for _, line := range strings.Split(string(apkTar(t, control)[".PKGINFO"]), "\n") {
			if k, v, ok := strings.Cut(line, " = "); ok {
				info[k] = v
			}
		}
		sum := sha256.Sum256(bad[head:])
		if hex.EncodeToString(sum[:]) == info["datahash"] {
			t.Error("the tampered copy still matches its datahash")
		}

		a.TamperPackages("fam", false)
		if !bytes.Equal(apkFetch(t, h, pkg), good) {
			t.Error("the package file did not come back whole")
		}
	}
}

func TestAPKFamiliesAreSeparate(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	if err := a.SetGeneration("two", fixture.APKGen2); err != nil {
		t.Fatal(err)
	}
	if a.Generation("one") != fixture.APKGen1 || a.Generation("two") != fixture.APKGen2 {
		t.Fatalf("generations = %s, %s", a.Generation("one"), a.Generation("two"))
	}
	one := mustGet(t, h, "/one/os/x86_64/APKINDEX.tar.gz")
	two := mustGet(t, h, "/two/os/x86_64/APKINDEX.tar.gz")
	if bytes.Equal(one, two) {
		t.Error("moving one family moved the other")
	}
	if err := a.SetGeneration("three", fixture.APKGen2); err == nil {
		t.Error("SetGeneration accepted an unknown family")
	}
	if err := a.SetGeneration("one", "g3"); err == nil {
		t.Error("SetGeneration accepted an unknown generation")
	}
	for _, p := range []string{
		"/three/os/x86_64/APKINDEX.tar.gz",           // an unknown family
		"/one/os/riscv64/APKINDEX.tar.gz",            // an architecture the fixture has not
		"/one/alpine/v3/main/x86_64/APKINDEX.tar.gz", // not a branch
		"/one/alpine/v3.24/extra/x86_64/APKINDEX.tar.gz",
		"/one/alpine/v3.24/main/x86_64/",            // a listing
		"/one/alpine/v3.24/main/x86_64",             // a directory
		"/one/alpine/x86_64/APKINDEX.tar.gz",        // the Wolfi layout under Alpine's root
		"/one/os/v3.24/main/x86_64/APKINDEX.tar.gz", // the Alpine layout under Wolfi's root
		"/one/os/x86_64/km-hello-9.9-r0.apk",
		"/one/os/x86_64/README",
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestAPKRevalidationAndMethods(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		p := l.dir(a, "fam", "x86_64") + "APKINDEX.tar.gz"
		if err := a.SetGeneration("fam", fixture.APKGen1); err != nil {
			t.Fatal(err)
		}
		first := aptGet(t, h, http.MethodGet, p)
		etag, lm := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
		if etag == "" || lm == "" {
			t.Fatalf("%s has no validators: %v", p, first.Header())
		}
		if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
			t.Errorf("%s: If-None-Match = %d, want 304", p, rec.Code)
		}
		if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
			t.Errorf("%s: If-Modified-Since = %d, want 304", p, rec.Code)
		}
		// Wolfi's no-store, which the mirror's ttl overrides (spec §4.2).
		noStore := first.Header().Get("Cache-Control") == "no-store"
		if want := l.preset == "packages.wolfi.dev" || l.preset == fixture.APKPrivate; noStore != want {
			t.Errorf("%s: Cache-Control %q, want no-store %v", p, first.Header().Get("Cache-Control"), want)
		}
		if err := a.SetGeneration("fam", fixture.APKGen2); err != nil {
			t.Fatal(err)
		}
		for _, hdr := range [][]string{{"If-None-Match", etag}, {"If-Modified-Since", lm}} {
			if rec := aptGet(t, h, http.MethodGet, p, hdr...); rec.Code != http.StatusOK || bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s: %s after the push = %d, want 200 and g2's index", p, hdr[0], rec.Code)
			}
		}
	}
	p := "/fam/os/x86_64/APKINDEX.tar.gz"
	if rec := aptGet(t, h, http.MethodPost, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	pkg := "/fam/os/aarch64/km-data-1.0-r0.apk"
	if rec := aptGet(t, h, http.MethodHead, pkg); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("HEAD %s = %d, %q", pkg, rec.Code, rec.Header().Get("Content-Type"))
	}
	c := a.Snapshot()
	if c[fixture.HeadKey(pkg)] != 1 || c[pkg] != 0 {
		t.Errorf("a HEAD is counted as %v", c.Paths())
	}
}

func TestAPKKeys(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	if !bytes.HasPrefix(fixture.APKKey(), []byte("-----BEGIN PUBLIC KEY-----")) {
		t.Fatalf("APKKey is not a PEM public key: %q", fixture.APKKey())
	}
	if n := apkPublicKey.N.BitLen(); n < 2048 {
		t.Errorf("the key is %d bits", n)
	}
	for _, p := range []string{
		"/fam/os/wolfi-signing.rsa.pub",
		"/fam/alpine/" + fixture.APKKeyName,
		"/fam/private/acme@example.com-1234abcd.rsa.pub",
	} {
		if got := mustGet(t, h, p); !bytes.Equal(got, fixture.APKKey()) {
			t.Errorf("%s does not serve the test key", p)
		}
	}
}

func TestAPKClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/alpine/v3.24/main/x86_64/APKINDEX.tar.gz":          fixture.APKClassIndex,
		"/f/os/aarch64/APKINDEX.tar.gz":                        fixture.APKClassIndex,
		"/f/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk":      fixture.APKClassPackage,
		"/f/os/x86_64/km-data-1.0-r0.apk":                      fixture.APKClassPackage,
		"/f/os/wolfi-signing.rsa.pub":                          fixture.APKClassOther,
		"/f/alpine/v3.24/main/x86_64/":                         fixture.APKClassOther,
		"/f/alpine/v3.24/releases/x86_64/latest-releases.yaml": fixture.APKClassOther,
	} {
		if got := fixture.APKClass(p); got != want {
			t.Errorf("APKClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestAPKCountsAndExpect(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	for _, fam := range []string{"one", "two"} {
		mustGet(t, h, "/"+fam+"/alpine/v3.24/main/x86_64/APKINDEX.tar.gz")
	}
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk")
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-data-1.0-r0.apk")
	mid := a.Snapshot()
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/APKINDEX.tar.gz")
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk")
	aptGet(t, h, http.MethodGet, "/one/alpine/v3.24/main/x86_64/km-hello-9.9-r0.apk") // a 404 is still asked
	total := a.Snapshot()
	runs := []fixture.Counts{mid, total.Since(mid)}

	if n := total.APKPackages("one"); n != 4 {
		t.Errorf("APKPackages(one) = %d, want 4 (%v)", n, total.Paths())
	}
	if n := total.APKPackages("two"); n != 0 {
		t.Errorf("APKPackages(two) = %d, want 0", n)
	}
	if n := total.APKIndexes("one"); n != 2 {
		t.Errorf("APKIndexes(one) = %d, want 2", n)
	}
	if n := total.APKPackageRepeats("one"); n != 2 {
		t.Errorf("APKPackageRepeats(one) = %d, want 2", n)
	}

	zero, one := 0, 1
	pass := fixture.APKExpect{PackagesFirstMin: 2, IndexesMin: 1, IndexesLast: &one}
	if errs := pass.Check("one", runs[0], runs[1], total); len(errs) != 0 {
		t.Errorf("a satisfied expectation failed: %v", errs)
	}
	fail := fixture.APKExpect{PackagesFirstMin: 3, PackagesLast: &zero, PackageRepeatsMax: &one, IndexesMin: 3, IndexesLast: &zero}
	if errs := fail.Check("one", runs[0], runs[1], total); len(errs) != 5 {
		t.Errorf("an unsatisfied expectation reported %d failures, want 5: %v", len(errs), errs)
	}
}

func TestAPKPresetURLs(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	if got, want := fixture.APKPresets(), []string{"apk.cgr.dev", "dl-cdn.alpinelinux.org", "packages.wolfi.dev", fixture.APKPrivate}; !slices.Equal(got, want) {
		t.Errorf("APKPresets = %v, want the three of spec §5.1 and %s", got, want)
	}
	for _, p := range fixture.APKPresets() {
		if u := a.UpstreamURL("fam", p); !strings.HasPrefix(u, "/fam/") || !strings.HasSuffix(u, "/") {
			t.Errorf("UpstreamURL(fam, %s) = %q", p, u)
		}
	}
	if got := fixture.APKOutput(fixture.APKGen2, "aarch64"); got != "KM-APK-OK g2 aarch64 data=1.0-r0" {
		t.Errorf("APKOutput = %q", got)
	}
	if got := fixture.APKFiles(fixture.APKGen2); !slices.Equal(got, []string{"km-data-1.0-r0.apk", "km-hello-1.0-r1.apk"}) {
		t.Errorf("APKFiles(g2) = %v", got)
	}
}

// The Chainguard layout answers a package download as apk.cgr.dev does: 303
// to the bucket's object named by the package's Q1, "=" escaped, with a
// pre-signed query; a HEAD too. The object is the Wolfi form's file,
// tampered with the family.
func TestAPKChainguardRedirects(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	dir := a.UpstreamURL("fam", "apk.cgr.dev") + "x86_64/"
	_, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), "RSA256")
	for _, s := range stanzas {
		p := dir + s["P"] + "-" + s["V"] + ".apk"
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			rec := aptGet(t, h, m, p)
			loc := rec.Header().Get("Location")
			want := a.APKStoragePath("fam", s["C"])
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, want+"?X-Amz-") || !strings.HasSuffix(want, "%3D") {
				t.Fatalf("%s %s = %d, Location %q, want 303 to %s?…", m, p, rec.Code, loc, want)
			}
		}
		if got := fixture.APKQ1(apkFetch(t, h, p)); got != s["C"] {
			t.Errorf("%s: the object's Q1 is %s, the index says %s", p, got, s["C"])
		}
	}
	good := apkFetch(t, h, dir+"km-hello-1.0-r0.apk")
	a.TamperPackages("fam", true)
	if bad := apkFetch(t, h, dir+"km-hello-1.0-r0.apk"); len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Error("the bucket does not serve the tampered copy")
	}
	if rec := aptGet(t, h, http.MethodGet, "/fam/r2/chainguard-apk-prod/Q1nothing"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown object = %d", rec.Code)
	}
	if n := a.Snapshot().APKPackages("fam"); n != 6 {
		t.Errorf("APKPackages counts %d package GETs, want the 6 redirected ones", n)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: build failure: `undefined: fixture.APKPrivate` and the other `fixture.APK…` names.

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/apk/gen.sh`:

```bash
#!/usr/bin/env bash
# Regenerates the signed apk repositories of the offline client matrix (apk
# spec §8.1). It is run by hand, and its output is committed next to it, so
# that the test suite needs no crypto library and no network: `bash gen.sh`
# here, then `git add -A .`.
#
# Everything is built in a pinned Alpine container with Alpine's own tools.
# The packages are made the way abuild's create_apks makes them (GNU tar in
# POSIX format, abuild-tar --hash for the data part and --cut for the
# control part, gzip -n -9, the datahash of the data part appended to
# .PKGINFO, abuild-sign on the control part, then the two concatenated);
# the Wolfi form's packages are left unsigned, as melange leaves Wolfi's
# and Chainguard's: two gzip members, control then data (apk spec §4.5);
# APKBUILD's own machinery is left out, since it builds for the machine's
# architecture only and these packages are two shell scripts and a data
# file. The indexes are `apk index` (apk-tools 2, which writes the v2 index
# both upstreams publish) signed by abuild-sign: RSA (SHA-1) for the Alpine
# form, RSA256 for the Wolfi form. The output is deterministic where the
# tools allow it (SOURCE_DATE_EPOCH, gzip -n); the signing key is not: each
# run makes a new one, which is harmless since the key, the signatures and
# the repositories are committed together, and only the public half is.
#
# What it writes, beside this script:
#
#   kissmirror-test.rsa.pub        the public key, the name apk looks for in
#                                  /etc/apk/keys/ (every signature names it)
#   packages/<form>/<arch>/*.apk   every package file of both generations,
#                                  arch x86_64 and aarch64: form alpine
#                                  signed, form wolfi unsigned
#   g1/, g2/                       the indexes of the two generations:
#     alpine/<arch>/APKINDEX.tar.gz  the Alpine form, .SIGN.RSA.
#     wolfi/<arch>/APKINDEX.tar.gz   the Wolfi form, .SIGN.RSA256.
#   empty/APKINDEX.tar.gz          an index with no package, the Alpine
#                                  form: what a section with nothing for the
#                                  matrix (community) serves
#   tampered/<form>/x86_64/km-hello-1.0-r0.apk
#                                  that package with one byte of its data
#                                  part flipped: same size, same control
#                                  part (so the index's Q1 still matches), a
#                                  datahash that no longer does
#
# The packages: km-hello (arch-specific) prints
# "KM-APK-OK <generation> <arch> data=<km-data's version>" and depends on
# km-data (noarch), which holds its own version. g1 is km-hello 1.0-r0 and
# km-data 1.0-r0; g2 adds km-hello 1.0-r1 and drops 1.0-r0, as a push to an
# Alpine or Wolfi repository does, with km-data unchanged.
set -euo pipefail

# alpine:3.22, the manifest-list digest taken on 2026-09-25 with
#   docker buildx imagetools inspect alpine:3.22 --format '{{.Manifest.Digest}}'
# It is the digest of the matrix's Alpine 3.22 rows, and its apk-tools 2 is
# what writes a v2 index: apk-tools 3 (Alpine 3.23 and later) writes v3.
IMAGE="alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8"

# The two generations' dates: g2 is a day after g1.
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" sh -c 'apk add -q bash >/dev/null && exec bash /fixture/gen.sh --inside'
fi

# ---------------------------------------------------------------- in the container

apk add -q abuild tar openssl >/dev/null
export LC_ALL=C TZ=UTC

WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT"

KEYNAME=kissmirror-test.rsa.pub
PRIV="$WORK/kissmirror-test.rsa"
openssl genrsa -out "$PRIV" 2048 2>/dev/null
openssl rsa -in "$PRIV" -pubout -out "$OUT/$KEYNAME" 2>/dev/null
# apk index reads the packages' signatures: it trusts the key like apk add
# would.
cp "$OUT/$KEYNAME" /etc/apk/keys/

ARCHES="x86_64 aarch64"

# abuild-tar exits 1 at the end of its input whatever it wrote, and abuild's
# pipelines ignore it (they run without pipefail): so do these, and the
# parts are read back with tar below instead.

# tarball: abuild's apk_tar, the files named on stdin, NUL-separated.
tarball() {
  tar --format=posix \
    --pax-option=exthdr.name=%d/PaxHeaders/%f,atime:=0,ctime:=0 \
    --mtime="@$SOURCE_DATE_EPOCH" --owner=0 --group=0 --numeric-owner \
    --no-recursion --null -f - -c -T -
}

# package <form> <name> <version> <arch> <gen> <out dir>: one .apk, as
# abuild's create_apks makes it; the wolfi form is not signed.
package() {
  local form=$1 name=$2 ver=$3 arch=$4 gen=$5 out=$6 dir root size
  dir="$WORK/build/$form/$name-$ver-$arch"
  root="$dir/root"
  rm -rf "$dir"
  mkdir -p "$root"
  if [ "$name" = km-hello ]; then
    mkdir -p "$root/usr/bin"
    cat >"$root/usr/bin/km-hello" <<EOF
#!/bin/sh
echo "KM-APK-OK $gen $arch data=\$(cat /usr/share/km-data/version)"
EOF
    chmod 755 "$root/usr/bin/km-hello"
  else
    mkdir -p "$root/usr/share/km-data"
    echo "$ver" >"$root/usr/share/km-data/version"
  fi
  find "$root" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
  size=$(find "$root" -type f -exec cat {} + | wc -c)

  (set +o pipefail && cd "$root" && find usr -print0 | sort -z | tarball | abuild-tar --hash | gzip -n -9 >"$dir/data.tar.gz")
  tar -tzf "$dir/data.tar.gz" >/dev/null
  {
    echo "# Generated by KissMirror's test/e2e/fixture/apk/gen.sh"
    echo "pkgname = $name"
    echo "pkgver = $ver"
    if [ "$name" = km-hello ]; then
      echo "pkgdesc = KissMirror apk fixture: prints KM-APK-OK and the repository generation it came from"
    else
      echo "pkgdesc = KissMirror apk fixture: the data km-hello reads"
    fi
    echo "url = https://github.com/jonhicks/kissmirror"
    echo "builddate = $SOURCE_DATE_EPOCH"
    echo "packager = KissMirror test repository <nobody@invalid>"
    echo "size = $size"
    echo "arch = $arch"
    echo "origin = $name"
    echo "license = MIT"
    [ "$name" = km-hello ] && echo "depend = km-data"
    echo "datahash = $(sha256sum "$dir/data.tar.gz" | cut -d' ' -f1)"
  } >"$dir/.PKGINFO"
  touch -h -d "@$SOURCE_DATE_EPOCH" "$dir/.PKGINFO"
  (set +o pipefail && cd "$dir" && printf '.PKGINFO\0' | tarball | abuild-tar --cut | gzip -n -9 >control.tar.gz)
  tar -tzf "$dir/control.tar.gz" .PKGINFO >/dev/null
  [ "$form" = wolfi ] || abuild-sign -q -k "$PRIV" -p "$KEYNAME" "$dir/control.tar.gz"
  mkdir -p "$out"
  cat "$dir/control.tar.gz" "$dir/data.tar.gz" >"$out/$name-$ver.apk"
  # Where the data part starts, for the tampered copy.
  stat -c %s "$dir/control.tar.gz" >"$dir/data.offset"
}

# index <out file> <arch> <sigtype> <description> <package files...>:
# APKINDEX.tar.gz, signed. A noarch package is listed under the directory's
# architecture (--rewrite-arch, as abuild's own index step does): apk looks
# for a package file under <repository>/<A>/, so an entry that kept A:noarch
# would send it to a noarch/ directory no repository has.
index() {
  local out=$1 arch=$2 sigtype=$3 desc=$4
  shift 4
  mkdir -p "$(dirname "$out")"
  apk index -q --allow-untrusted --rewrite-arch "$arch" -o "$out" -d "$desc" "$@"
  abuild-sign -q -k "$PRIV" -p "$KEYNAME" -t "$sigtype" "$out"
}

# The packages, both generations and both forms: km-data 1.0-r0 is built
# once per form, for g1's date, and g2 keeps it.
FORMS="alpine wolfi"
for form in $FORMS; do
  export SOURCE_DATE_EPOCH=$G1_EPOCH
  for arch in $ARCHES; do
    package "$form" km-hello 1.0-r0 "$arch" g1 "$OUT/packages/$form/$arch"
  done
  package "$form" km-data 1.0-r0 noarch g1 "$WORK/noarch/$form"
  export SOURCE_DATE_EPOCH=$G2_EPOCH
  for arch in $ARCHES; do
    package "$form" km-hello 1.0-r1 "$arch" g2 "$OUT/packages/$form/$arch"
    # A noarch package sits in every architecture's directory, as Alpine's do.
    cp "$WORK/noarch/$form/km-data-1.0-r0.apk" "$OUT/packages/$form/$arch/"
  done
done

# The indexes: g1 lists 1.0-r0 of km-hello, g2 1.0-r1 alone.
for gen in g1 g2; do
  case $gen in
    g1) export SOURCE_DATE_EPOCH=$G1_EPOCH rel=1.0-r0 ;;
    g2) export SOURCE_DATE_EPOCH=$G2_EPOCH rel=1.0-r1 ;;
  esac
  for arch in $ARCHES; do
    files=("$OUT/packages/alpine/$arch/km-hello-$rel.apk" "$OUT/packages/alpine/$arch/km-data-1.0-r0.apk")
    index "$OUT/$gen/alpine/$arch/APKINDEX.tar.gz" "$arch" RSA "KissMirror apk fixture $gen (Alpine form)" "${files[@]}"
    files=("$OUT/packages/wolfi/$arch/km-hello-$rel.apk" "$OUT/packages/wolfi/$arch/km-data-1.0-r0.apk")
    index "$OUT/$gen/wolfi/$arch/APKINDEX.tar.gz" "$arch" RSA256 "KissMirror apk fixture $gen (Wolfi form)" "${files[@]}"
  done
done
export SOURCE_DATE_EPOCH=$G1_EPOCH
index "$OUT/empty/APKINDEX.tar.gz" x86_64 RSA "KissMirror apk fixture: no package"

# The tampered copies: one byte in the middle of the data part flipped.
for form in $FORMS; do
  mkdir -p "$OUT/tampered/$form/x86_64"
  bad="$OUT/tampered/$form/x86_64/km-hello-1.0-r0.apk"
  cp "$OUT/packages/$form/x86_64/km-hello-1.0-r0.apk" "$bad"
  start=$(cat "$WORK/build/$form/km-hello-1.0-r0-x86_64/data.offset")
  len=$(stat -c %s "$WORK/build/$form/km-hello-1.0-r0-x86_64/data.tar.gz")
  off=$((start + len / 2))
  byte=$(od -An -tu1 -j "$off" -N1 "$bad" | tr -d ' ')
  printf "$(printf '\\%03o' $((byte ^ 255)))" | dd of="$bad" bs=1 seek="$off" conv=notrunc 2>/dev/null
done

find "$OUT" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/tampered /fixture/"$KEYNAME"
cp -a "$OUT/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/tampered /fixture/"$KEYNAME"
echo "gen.sh: wrote $(find "$OUT" -type f | wc -l) files, $(du -sk "$OUT" | cut -f1) KiB"
```

Create `test/e2e/fixture/apk.go`:

```go
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"embed"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// APK is the fixture of the apk rows (apk spec §8.1): the signed
// repositories committed under apk/, which gen.sh regenerates, served under
// the layouts of the two apk presets (spec §5.1), once per row family. It
// never reaches the network, and it counts every request so that a row can
// assert what a client made KissMirror ask for.
//
// A request path is /<family>/<rest>. The family comes first so that the rows
// that go through the same preset still count separately: each apk repo of the
// harness points its preset at <URL>/<family>/<root>, which UpstreamURL
// spells. <rest> is one of the layouts below, the preset's root first and the
// path under it after, exactly as the real host has it:
//
//	alpine/<branch>/<section>/<arch>/   Alpine: dl-cdn.alpinelinux.org/alpine/,
//	                                     any branch (v3.24, edge); section
//	                                     main holds the packages, community
//	                                     and testing an index with none
//	os/<arch>/                           Wolfi: packages.wolfi.dev/os/
//	chainguard/<arch>/                   Chainguard: apk.cgr.dev/chainguard/
//	private/<arch>/                      a company repository (spec §5.3),
//	                                     the flat layout melange writes
//
// Each directory holds APKINDEX.tar.gz and the package files its generation's
// index lists; <arch> is x86_64 or aarch64. The Alpine layout's indexes are
// signed RSA (SHA-1), and its packages are signed too; the other layouts'
// indexes are signed RSA256 and their packages are not signed at all, as
// melange leaves Wolfi's (spec §4.5). Every index is signed with the key
// APKKey, which every root also serves as <root>/<name>.rsa.pub
// (os/wolfi-signing.rsa.pub is where a Wolfi image fetches its key). The
// Wolfi and private layouts answer an index with Cache-Control: no-store, as
// packages.wolfi.dev does (spec §4.2).
//
// The Chainguard layout answers a package GET or HEAD as apk.cgr.dev does
// (checked on 2026-09-26): 303 to a pre-signed URL of a storage bucket named
// by the package's Q1 checksum, which the fixture serves under
// /<family>/r2/chainguard-apk-prod/<Q1> (APKStoragePath), so that the
// mirror's fill follows a redirect to verify and store the file.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt fixture's are.
type APK struct {
	opts APKOptions

	mu     sync.Mutex
	gen    map[string]string // family -> APKGen1 or APKGen2
	tamper map[string]bool   // family -> tampered package files served
	counts map[string]int

	srv *httptest.Server
}

// APKOptions configures an apk fixture.
type APKOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at APKGen1.
	Families []string
}

// The repositories' generations and packages as gen.sh writes them.
const (
	// APKGen1 is the repository before a push: km-hello 1.0-r0 and km-data
	// 1.0-r0.
	APKGen1 = "g1"
	// APKGen2 is the repository after a push: km-hello 1.0-r1 replaces
	// 1.0-r0, whose file is gone, as an Alpine or Wolfi push leaves it;
	// km-data is unchanged.
	APKGen2 = "g2"

	// APKPackage is the arch-specific package a row installs. Its command, of
	// the same name, prints APKOutput(gen, arch); it depends on km-data,
	// which gen.sh builds noarch and each index lists under its own
	// architecture.
	APKPackage     = "km-hello"
	APKDataPackage = "km-data"

	// APKKeyName is the name every signature of the fixture carries: where
	// a row puts APKKey under /etc/apk/keys/.
	APKKeyName = "kissmirror-test.rsa.pub"

	// APKPrivate is the pseudo-preset of a company repository, which has no
	// preset: its URL is the fixture's private/ root.
	APKPrivate = "private"
)

// APKArches are the architectures of every layout, as apk names them.
var APKArches = []string{"x86_64", "aarch64"}

// APKRelease is the version of km-hello in a generation.
func APKRelease(gen string) string {
	if gen == APKGen2 {
		return "1.0-r1"
	}
	return "1.0-r0"
}

// APKDataRelease is the version of km-data, the same in both generations.
const APKDataRelease = "1.0-r0"

// APKFiles are the package file names a generation's index lists, the same
// in every layout and architecture.
func APKFiles(gen string) []string {
	return []string{
		APKDataPackage + "-" + APKDataRelease + ".apk",
		APKPackage + "-" + APKRelease(gen) + ".apk",
	}
}

// APKOutput is what km-hello prints: what a row's stdout assertion looks
// for.
func APKOutput(gen, arch string) string {
	return "KM-APK-OK " + gen + " " + arch + " data=" + APKDataRelease
}

// apkDates are the generations' Last-Modified: g2 is a day after g1, as
// gen.sh's SOURCE_DATE_EPOCH.
var apkDates = map[string]time.Time{
	APKGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	APKGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed apk/g1 apk/g2 apk/empty apk/packages apk/tampered apk/kissmirror-test.rsa.pub
var apkFS embed.FS

// APKKey is the repositories' public key, PEM: what /etc/apk/keys/APKKeyName
// holds.
func APKKey() []byte { return mustReadAPK("apk/" + APKKeyName) }

func mustReadAPK(name string) []byte {
	b, err := apkFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// apkPresetRoots is where each apk preset's URL points, relative to a
// family: what the real host's URL has after the host.
var apkPresetRoots = map[string]string{
	"dl-cdn.alpinelinux.org": "alpine/",
	"packages.wolfi.dev":     "os/",
	"apk.cgr.dev":            "chainguard/",
	APKPrivate:               "private/",
}

// APKPresets are the apk presets the fixture stands in for, sorted, with
// APKPrivate.
func APKPresets() []string { return slices.Sorted(maps.Keys(apkPresetRoots)) }

// UpstreamURL is what an apk repo of the harness sets as its upstream's url
// for one family: the fixture's base, the family, then the path the real
// preset URL has. The client-side path under the repo is then the real one:
// <mirror>/alpine/v3.24/main, <mirror>/wolfi.
func (a *APK) UpstreamURL(family, preset string) string {
	root, ok := apkPresetRoots[preset]
	if !ok {
		panic("fixture: no apk preset " + preset)
	}
	return a.URL() + "/" + family + "/" + root
}

// The trees a directory reads: the Alpine form, the Wolfi form, or the index
// with no package. A tree names the directories of both the indexes and the
// package files of its form.
const (
	apkTreeAlpine = "alpine"
	apkTreeWolfi  = "wolfi"
	apkTreeEmpty  = "empty"
)

// apkRoots are the first segments of the layouts, each a preset's root.
var apkRoots = []string{"alpine", "os", "chainguard", "private"}

// apkStorage is the first segments of the storage bucket the Chainguard
// layout redirects its package files to, below the family.
const apkStorage = "r2/chainguard-apk-prod/"

var (
	apkBranchRE = regexp.MustCompile(`^(v[0-9]+\.[0-9]+|edge|latest-stable)$`)
	apkKeyRE    = regexp.MustCompile(`^[A-Za-z0-9@._-]+\.rsa\.pub$`)
)

// apkSplit splits the path under a family into its root, the tree it reads,
// the architecture and the file name, or reports a key file.
func apkSplit(rest string) (root, tree, arch, file string, key, ok bool) {
	segs := strings.Split(rest, "/")
	root = segs[0]
	if len(segs) == 2 && slices.Contains(apkRoots, segs[0]) && apkKeyRE.MatchString(segs[1]) {
		return root, "", "", "", true, true
	}
	switch {
	case len(segs) == 5 && segs[0] == "alpine" && apkBranchRE.MatchString(segs[1]):
		switch segs[2] {
		case "main":
			tree = apkTreeAlpine
		case "community", "testing":
			tree = apkTreeEmpty
		default:
			return "", "", "", "", false, false
		}
		arch, file = segs[3], segs[4]
	case len(segs) == 3 && (segs[0] == "os" || segs[0] == "chainguard" || segs[0] == "private"):
		tree, arch, file = apkTreeWolfi, segs[1], segs[2]
	default:
		return "", "", "", "", false, false
	}
	if !slices.Contains(APKArches, arch) || file == "" {
		return "", "", "", "", false, false
	}
	return root, tree, arch, file, false, true
}

// APKQ1 is the checksum an index gives a package file, Q1 and the base64 of
// the SHA-1 of its control member (spec §4.5): the first gzip member of an
// unsigned package, the second of a signed one; the data member is not
// read, so a tampered copy has its good copy's. "" when the bytes are not
// a package.
func APKQ1(pkg []byte) string {
	r := bytes.NewReader(pkg)
	var members [][]byte
	for r.Len() > 0 && len(members) < 2 {
		start := len(pkg) - r.Len()
		zr, err := gzip.NewReader(r)
		if err != nil {
			return ""
		}
		zr.Multistream(false)
		first, err := tar.NewReader(zr).Next()
		if err != nil && len(members) == 0 {
			return ""
		}
		if _, err := io.Copy(io.Discard, zr); err != nil {
			return ""
		}
		m := pkg[start : len(pkg)-r.Len()]
		if len(members) == 0 && !strings.HasPrefix(first.Name, ".SIGN.") {
			members = append(members, nil) // no signature member
		}
		members = append(members, m)
	}
	if len(members) < 2 {
		return ""
	}
	sum := sha1.Sum(members[1])
	return "Q1" + base64.StdEncoding.EncodeToString(sum[:])
}

// APKStoragePath is where the Chainguard layout of a family redirects a
// package file whose Q1 checksum is q1: the bucket's object, named by the
// checksum, as apk.cgr.dev's redirect names it (its "=" escaped).
func (a *APK) APKStoragePath(family, q1 string) string {
	return "/" + family + "/" + apkStorage + strings.ReplaceAll(url.PathEscape(q1), "=", "%3D")
}

// NewAPK builds an apk fixture without starting a listener.
func NewAPK(o APKOptions) *APK {
	a := &APK{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		a.gen[f] = APKGen1
	}
	return a
}

// StartAPK runs an apk fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartAPK(t testing.TB, o APKOptions) *APK {
	t.Helper()
	a := NewAPK(o)
	a.srv = httptest.NewServer(a.Handler())
	t.Cleanup(a.Stop)
	return a
}

// URL is the fixture's base URL.
func (a *APK) URL() string {
	if a.srv == nil {
		return ""
	}
	return a.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (a *APK) Stop() {
	if a.srv != nil {
		a.srv.Close()
		a.srv = nil
	}
}

// SetGeneration moves a family's repositories to another generation, every
// layout at once: a push (the apk-push row of spec §8.2).
func (a *APK) SetGeneration(family, gen string) error {
	if gen != APKGen1 && gen != APKGen2 {
		return fmt.Errorf("fixture: no apk generation %q", gen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.gen[family]; !ok {
		return fmt.Errorf("fixture: no apk family %q", family)
	}
	a.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (a *APK) Generation(family string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen[family]
}

// TamperPackages makes a family serve the committed tampered copy in place of
// the package file it replaces (x86_64's km-hello 1.0-r0, one data byte
// flipped, the size kept), or the good one again: a file altered upstream
// behind its index (acceptance criterion 2), which the mirror must refuse.
func (a *APK) TamperPackages(family string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (a *APK) Snapshot() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Counts(maps.Clone(a.counts))
}

// Handler is the fixture as an http.Handler.
func (a *APK) Handler() http.Handler { return http.HandlerFunc(a.serve) }

func (a *APK) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	family, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	a.mu.Lock()
	gen, known := a.gen[family]
	tamper := a.tamper[family]
	if known {
		if r.Method == http.MethodHead {
			a.counts[HeadKey(r.URL.Path)]++
		} else {
			a.counts[r.URL.Path]++
		}
	}
	a.mu.Unlock()
	if !known {
		http.NotFound(w, r)
		return
	}
	if q1, isObject := strings.CutPrefix(rest, apkStorage); isObject {
		a.serveStorage(w, r, gen, tamper, q1)
		return
	}
	root, tree, arch, file, key, ok := apkSplit(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if key {
		w.Header().Set("Content-Type", "application/x-pem-file")
		http.ServeContent(w, r, "", apkDates[APKGen1], bytes.NewReader(APKKey()))
		return
	}
	var name string
	switch {
	case file == "APKINDEX.tar.gz" && tree == apkTreeEmpty:
		name = "apk/empty/APKINDEX.tar.gz"
	case file == "APKINDEX.tar.gz":
		name = "apk/" + gen + "/" + tree + "/" + arch + "/APKINDEX.tar.gz"
	case tree != apkTreeEmpty && slices.Contains(APKFiles(gen), file):
		name = apkPackageFile(tree, arch, file, tamper)
		if root == "chainguard" {
			// Chainguard's answer to a package download: the object in
			// the bucket, named by its checksum, through a pre-signed URL
			// whose query the mirror must keep.
			body, err := apkFS.ReadFile(name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, a.APKStoragePath(family, APKQ1(body))+"?X-Amz-Expires=3600&X-Amz-Signature=fixture", http.StatusSeeOther)
			return
		}
	default:
		// A file of the other generation, or of none: gone, as it is from
		// the real repository after a push.
		http.NotFound(w, r)
		return
	}
	body, err := apkFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if file == "APKINDEX.tar.gz" {
		w.Header().Set("Content-Type", "application/gzip")
		if root == "os" || root == "private" {
			w.Header().Set("Cache-Control", "no-store")
		}
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// The ETag and Last-Modified make a revalidation of an index a 304 until
	// the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", apkDates[gen], bytes.NewReader(body))
}

// apkPackageFile is the embedded file of a package of a tree: its form's
// copy, or the tampered one where there is one and the family is tampered.
func apkPackageFile(tree, arch, file string, tamper bool) string {
	if tamper {
		if _, err := apkFS.Open("apk/tampered/" + tree + "/" + arch + "/" + file); err == nil {
			return "apk/tampered/" + tree + "/" + arch + "/" + file
		}
	}
	return "apk/packages/" + tree + "/" + arch + "/" + file
}

// serveStorage answers a request for an object of the Chainguard layout's
// bucket: the Wolfi-form package file of the family's generation whose Q1
// checksum names it, tampered like the others when the family is. The
// signature of the pre-signed URL is not checked.
func (a *APK) serveStorage(w http.ResponseWriter, r *http.Request, gen string, tamper bool, q1 string) {
	for _, arch := range APKArches {
		for _, file := range APKFiles(gen) {
			good, err := apkFS.ReadFile(apkPackageFile(apkTreeWolfi, arch, file, false))
			if err != nil || APKQ1(good) != q1 {
				continue
			}
			body, err := apkFS.ReadFile(apkPackageFile(apkTreeWolfi, arch, file, tamper))
			if err != nil {
				break
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", apkDates[gen], bytes.NewReader(body))
			return
		}
	}
	http.NotFound(w, r)
}

// The classes of apk spec §4.1, as the fixture counts them.
const (
	APKClassIndex   = "index"   // APKINDEX.tar.gz
	APKClassPackage = "package" // *.apk
	APKClassOther   = "other"   // keys and the rest
)

// APKClass sorts a path — a request path, a key or a path under a root — into
// the class of apk spec §4.1 it belongs to. A listing (a path ending in /)
// is "other" here: the fixture has none.
func APKClass(p string) string {
	switch base := path.Base(p); {
	case strings.HasSuffix(p, "/"):
		return APKClassOther
	case base == "APKINDEX.tar.gz":
		return APKClassIndex
	case strings.HasSuffix(base, ".apk"):
		return APKClassPackage
	}
	return APKClassOther
}

// apkFamilyClass totals a family's paths of one class; HEADs are left out,
// since only a GET transfers a file.
func (c Counts) apkFamilyClass(family, class string) int {
	prefix := "/" + family + "/"
	return c.Matching(func(p string) bool { return strings.HasPrefix(p, prefix) && APKClass(p) == class })
}

// APKPackages is how many package files a family was asked for.
func (c Counts) APKPackages(family string) int { return c.apkFamilyClass(family, APKClassPackage) }

// APKIndexes is how many APKINDEX.tar.gz requests a family answered,
// revalidations included.
func (c Counts) APKIndexes(family string) int { return c.apkFamilyClass(family, APKClassIndex) }

// APKPackageRepeats is the most times one package file of a family was asked
// for: 1 is "every package file fetched from the upstream once".
func (c Counts) APKPackageRepeats(family string) int {
	prefix := "/" + family + "/"
	most := 0
	for p, n := range c {
		if strings.HasPrefix(p, prefix) && APKClass(p) == APKClassPackage && n > most {
			most = n
		}
	}
	return most
}

// APKExpect is what an apk row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi and apt ones.
type APKExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"apk_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"apk_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"apk_package_repeats_max"`
	// IndexesMin is the least number of index requests the row made the
	// fixture answer: apk update went through the mirror.
	IndexesMin int `yaml:"apk_indexes_min"`
	// IndexesLast is how many the last run may make it answer. Zero is an
	// index served from the cache within its ttl, even where the upstream
	// says no-store (spec §4.2).
	IndexesLast *int `yaml:"apk_indexes_last"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e APKExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.APKPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.APKPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.APKPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.Paths()))
		}
	}
	if n := total.APKIndexes(family); n < e.IndexesMin {
		out = append(out, fmt.Sprintf("the fixture answered %d index requests, want at least %d (%v)",
			n, e.IndexesMin, total.Paths()))
	}
	if e.IndexesLast != nil {
		if n := last.APKIndexes(family); n != *e.IndexesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture answer %d index requests, want %d (%v)",
				n, *e.IndexesLast, last.Paths()))
		}
	}
	return out
}
```

Create `test/e2e/apk_test.go`:

```go
//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apk rows of apk spec §8.2. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `apk_preset:` names and
// that preset's URL pointed at the row's family on the apk fixture: the
// guides are rendered for the real host (dl-cdn.alpinelinux.org,
// packages.wolfi.dev), so the rewrite of a guide is under test, and a row
// counts only what its own client made the fixture serve. Two rows take the
// catalogue's names, alpine and wolfi, so that the guides a user of the
// catalogue reads are among those run.
//
// A row writes /etc/apk/repositories naming the real host, with the
// fixture's key in /etc/apk/keys/ where the harness puts it (apkKeyFile),
// then runs the guide's snippets verbatim.

// apkKeyFile is where the prelude of an apk row puts the fixture's public
// key: the name every signature of the fixture carries.
const apkKeyFile = "/etc/apk/keys/" + fixture.APKKeyName

// apkDefaultTTL keeps an apk row's indexes fresh for the length of a row,
// like the other formats' pages: only the push row revalidates.
const apkDefaultTTL = "10m"

// apkTamperFamily is the family and the repo of assertAPKTamper, which no
// row owns.
const apkTamperFamily = "apk-tamper"

func (r *Row) normaliseAPK() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.APKPresets(), r.APKPreset) {
		return fmt.Errorf("apk_preset %q is not one of %v", r.APKPreset, fixture.APKPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	if r.Repo == apkTamperFamily || r.Family == apkTamperFamily {
		return fmt.Errorf("%s is the tamper check's own repo and family", apkTamperFamily)
	}
	if r.APKTTL == "" {
		r.APKTTL = apkDefaultTTL
	}
	if _, err := time.ParseDuration(r.APKTTL); err != nil {
		return fmt.Errorf("apk_ttl: %w", err)
	}
	switch r.APKGeneration {
	case "", fixture.APKGen1, fixture.APKGen2:
	default:
		return fmt.Errorf("apk_generation %q is not %s or %s", r.APKGeneration, fixture.APKGen1, fixture.APKGen2)
	}
	if r.APKGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("apk_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// apkRows are the apk rows of the matrix, and apkFamilies their families
// with the tamper check's.
func apkRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "apk" {
			out = append(out, r)
		}
	}
	return out
}

func apkFamilies(rows []*Row) []string {
	out := []string{apkTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// apkConfig is the repos: entries of the apk rows, appended to the
// instance's configuration: one repo per row, each with its preset pointed at
// the row's family on the fixture, and the tamper check's. A company
// repository (fixture.APKPrivate) has no preset: its upstream is named, as
// spec §5.3 writes it.
func (in *instance) apkConfig() string {
	var b strings.Builder
	upstream := func(repo, family, preset, ttl string) {
		fmt.Fprintf(&b, "  %s:\n    format: apk\n    upstreams:\n", repo)
		if preset == fixture.APKPrivate {
			fmt.Fprintf(&b, "      - name: company\n")
		} else {
			fmt.Fprintf(&b, "      - preset: %s\n", preset)
		}
		fmt.Fprintf(&b, "        url: %q\n        ttl: %s\n", in.apk.UpstreamURL(family, preset), ttl)
	}
	for _, r := range in.apkRows {
		upstream(r.Repo, r.Family, r.APKPreset, r.APKTTL)
	}
	upstream(apkTamperFamily, apkTamperFamily, "dl-cdn.alpinelinux.org", apkDefaultTTL)
	return b.String()
}

// apkPush is the push of the apk-push row: the family moves to the row's
// generation, every layout at once. The row's repo has a ttl of 0s, so the
// next apk update revalidates the index and sees it.
func (in *instance) apkPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.apk.SetGeneration(r.Family, r.APKGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the apk fixture moved %s to %s: a push", r.Family, r.APKGeneration)
}

// apkPrelude puts the fixture's key where apk looks for it.
func apkPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", apkKeyFile[:strings.LastIndexByte(apkKeyFile, '/')])
	heredoc(b, apkKeyFile, string(fixture.APKKey()))
}

// assertAPK checks what an apk row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertAPK(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.APKExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// assertAPKTamper is acceptance criterion 2: a package file altered on the
// upstream behind the index the mirror served is refused and not stored,
// however often it is asked for: with a 502 when the verifier failed before
// the answer started, and otherwise with a transfer broken before its last
// byte, which the engine withholds until the verifier passed (apk spec §6),
// so that no client takes the altered file for a whole one; the good file, once the upstream
// has it again, is stored, and keeps being served from the store while the
// upstream is altered once more. It needs no container: the requests are
// the harness's own, on the tamper check's repo.
func assertAPKTamper(t *testing.T, in *instance) {
	t.Run(apkTamperFamily, func(t *testing.T) {
		dir := "/v3.24/main/x86_64/"
		pkg := dir + "km-hello-1.0-r0.apk"
		mirror := "http://" + in.addr + "/" + apkTamperFamily
		upstream := "/" + apkTamperFamily + "/alpine" + pkg
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := http.Get(mirror + p)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.apk.TamperPackages(apkTamperFamily, false)

		// The index first, as apk asks for it: the mirror then holds the
		// table the package file is verified against (spec §4.4).
		if code, _ := get(dir + "APKINDEX.tar.gz"); code != http.StatusOK {
			t.Fatalf("the index answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before := in.apk.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(pkg); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered file answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered file, want 2: a refused fill stores nothing", n)
		}

		in.apk.TamperPackages(apkTamperFamily, false)
		code, good := get(pkg)
		if code != http.StatusOK {
			t.Fatalf("the good file answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before = in.apk.Snapshot()
		if code, again := get(pkg); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + apkTamperFamily + `"`}, Value: 2,
		}}}})
	})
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
// the pull-request subset (`make e2e-quick`), KISSMIRROR_E2E_TIER=edge the
// rows of distributions' development releases alone (`make e2e-edge`),
// which the other tiers skip: they are nightly and never blocking.
// KISSMIRROR_E2E_EDGE=1 adds the edge column of npm spec §9.2 (a client's
// nightly build), which is skipped otherwise.
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/apk"
	"github.com/jonhicks/kissmirror/internal/format/apt"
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
		"apt": {Name: "debian", Format: "apt", Upstreams: []*config.Upstream{
			{Name: "deb.debian.org", Preset: "deb.debian.org", URL: "https://deb.debian.org/debian/"},
		}},
		"apk": {Name: "alpine", Format: "apk", Upstreams: []*config.Upstream{
			{Name: "dl-cdn.alpinelinux.org", Preset: "dl-cdn.alpinelinux.org", URL: "https://dl-cdn.alpinelinux.org/alpine/"},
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
	for _, tpl := range apt.Templates() {
		reg.Add("apt", tpl)
	}
	for _, tpl := range apk.Templates() {
		reg.Add("apk", tpl)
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
	tier := os.Getenv("KISSMIRROR_E2E_TIER")
	quick, edge := tier == "quick", tier == "edge"
	// The edge column runs where it is asked for, the nightly job, and
	// never blocks anything else (npm spec §9.2). It is not the edge tier,
	// the development releases of apt spec §9.2, which has its own switch.
	edgeColumn := os.Getenv("KISSMIRROR_E2E_EDGE") == "1"
	in := start(t, m)

	// Rows that take a fixture down run last and on their own; everything
	// else runs at the same time, which is what makes the matrix bearable.
	var last []*Row
	t.Run("rows", func(t *testing.T) {
		for _, r := range m.Rows {
			if quick && r.Tier != "quick" || edge && r.Tier != "edge" {
				continue
			}
			if r.Tier == "edge" && !edge {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is a development release: its row runs with KISSMIRROR_E2E_TIER=edge, nightly and never blocking", r.TagRef())
				})
				continue
			}
			if r.Edge && !edgeColumn {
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
	assertAPKTamper(t, in)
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
		if i == 1 && r.APTGeneration != "" {
			in.aptPush(t, r)
		}
		if i == 1 && r.APKGeneration != "" {
			in.apkPush(t, r)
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
	case "apt":
		assertAPT(t, r, first, last, total)
	case "apk":
		assertAPK(t, r, first, last, total)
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
// survive into the image that ships. A row with runs: 2 builds twice with
// --no-cache, the second build's downloads asserted apart (apt spec §10,
// criterion 4).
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
	for name, body := range r.Build.OwnArgs {
		if _, ok := args[name]; ok {
			t.Fatalf("row %s passes --build-arg %s in both args and own_args", r.ID, name)
		}
		args[name] = render(t, r.ID+".own_arg."+name, body, v)
	}
	files := map[string]string{}
	for name, body := range r.Build.Context {
		files[name] = render(t, r.ID+".context."+name, body, v)
	}
	dir := t.TempDir()
	body := insertAfterFrom(t, dockerfile.Body, render(t, r.ID+".after_from", r.Build.AfterFrom, v))
	writeContext(t, dir, body, files)

	image := "kissmirror-e2e-" + r.ID + ":test"
	t.Cleanup(func() { docker(t, r.ID, "", "image", "rm", "-f", image) })

	u := in.countsFor(r)
	start := u.Snapshot()
	var clientsBefore fixture.Counts
	if r.Format == "npm" {
		clientsBefore = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		tag := fmt.Sprintf("%s#%d", r.ID, i+1)
		before := u.Snapshot()
		out, code := docker(t, tag, "", buildCommand(r, args, dir, image)...)
		if r.Build.RunAfter != "" && code == 0 {
			after, rc := docker(t, tag+"#run", "",
				"run", "--rm", "--entrypoint", "/bin/sh", image, "-c", render(t, r.ID+".run_after", r.Build.RunAfter, v))
			out += after
			if rc != 0 {
				code = rc
			}
		}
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
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientsBefore))
		return
	case "apt":
		assertAPT(t, r, first, last, total)
		return
	case "apk":
		assertAPK(t, r, first, last, total)
		return
	}
	assertFixture(t, r, v, first, last, total)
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

	// apt is the signed archive of the apt rows, one family per row, and
	// aptRows the rows it serves, each with a repo of its own.
	apt     *fixture.APT
	aptRows []*Row

	// apk is the signed repositories of the apk rows, one family per row,
	// and apkRows the rows it serves, each with a repo of its own.
	apk     *fixture.APK
	apkRows []*Row

	cfg    *config.Config
	reg    *guides.Registry
	repo   map[string]*config.Repo // by format name, for pypi and raw
	byName map[string]*config.Repo // by repo name, for the oci and apt repos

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
		case r.Format != "pypi": // raw is served by the public fixture, apt below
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

	in.aptRows = aptRows(m)
	in.apt = fixture.StartAPT(t, fixture.APTOptions{Families: aptFamilies(in.aptRows)})
	in.apkRows = apkRows(m)
	in.apk = fixture.StartAPK(t, fixture.APKOptions{Families: apkFamilies(in.apkRows)})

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
		if r.Format != "oci" && r.Format != "apt" {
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
// one raw repo. The file's repos: is the whole list of repos, and each built-in
// name here has its upstreams replaced, so nothing here can reach the real
// pypi.org.
//
// The oci repos of OCI spec §5.1 keep their names and presets, with the
// presets' URLs pointed at the fixture registries: the guides are then
// rendered for docker.io and ghcr.io, as users read them, and a client that
// fell back to the real registry would find none of the fixture's images.
// The docker repo has a listener of its own and the pypi repo an alias, which
// are the two Nexus shapes of §4.4. The npm repo of npm spec §9.2 follows.
//
// Each apt row adds a repo of its own (apt_test.go), with its preset pointed
// at the row's family on the apt fixture.
//
// Each apk row does the same on the apk fixture (apk_test.go).
func (in *instance) configFile(data string) string {
	return fmt.Sprintf(`# Generated by test/e2e. Nothing here reaches the internet.
listen: "0.0.0.0:0"
# Port 0, like the public listener: the default 8081 would collide with
# whatever is already running on the machine, and with a second suite.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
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
		in.registries["1"].URL(), in.registries["2"].URL(), registryUser, registryEnv) + in.npmRepoConfig() + in.aptConfig() +
		in.apkConfig()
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

  # ---------------------------------------------------------------- apt (apt spec §9.3)
  #
  # The apt rows install from the signed archive of test/e2e/fixture/apt/
  # (gen.sh): km-hello, arch-specific, which prints "KM-APT-OK <gen> <arch>
  # data=<gen>" and depends on km-data (Architecture: all), and the source
  # package km-hello. Each row has a repo of its own, `repo:` (the row's id
  # by default), whose `apt_preset:` URL points at the row's family on the
  # apt fixture. The guides are therefore rendered for the real host, and a
  # row writes a sources file naming it (http://deb.debian.org/debian,
  # http://archive.ubuntu.com/ubuntu/, ...) with the suite kmtest and
  # Signed-By the fixture's key, which the harness puts at .APTKeyFile; then
  # it runs the guide's snippets verbatim, so the rewrite itself is under
  # test. A third-party guide takes its suite from /etc/os-release, so those
  # rows switch it to kmtest after the snippet. Every row runs twice, in two
  # containers (a build row builds twice with --no-cache): the second must
  # fetch no package file from the fixture.
  #
  # Template values of the apt rows, besides .Host, .HostPort and .Work:
  #   .APTKey .APTKeyFile .Mirror
  # The digests were taken on 2026-09-25, the same way as above; Debian 13's
  # is the one gen.sh runs in. No row needs the network: nothing but the
  # fixture's archive is in any sources file.

  - id: apt-debian12
    title: "Debian 12 — apt 2.6, debian.sources (deb822) rewritten by the guide's sed"
    image: debian
    tag: "12"
    digest: sha256:f37a335e82bca302e955fa39f9dfe28f1be618f016f8a2b56318e5a5111afc26
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-debian13
    title: "Debian 13 — apt 3.0, debian.sources (deb822)"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2204
    title: "Ubuntu 22.04 — apt 2.4, the one-line sources.list rewritten by the guide's sed"
    image: ubuntu
    tag: "22.04"
    digest: sha256:b8b6ee6aa931ecd9d0d952abc34dc0e5f7c6a30c6bb71b079fe399fde0329c02
    tier: quick
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [sources.list.ubuntu, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list <<'KM_SOURCES'
      deb [signed-by={{.APTKeyFile}}] http://archive.ubuntu.com/ubuntu/ kmtest main
      KM_SOURCES
    script: |
      sh -e snippets/sources.list.ubuntu
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2404
    title: "Ubuntu 24.04 — apt 2.8, ubuntu.sources (deb822)"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2604
    title: "Ubuntu 26.04 — apt 3.2, ubuntu.sources (deb822)"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: quick
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-source
    title: "apt-get source on Debian 13 — Sources and a .dsc through the one-line form's deb-src"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [sources.list.debian]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list.d/debian.sources
      cat > /etc/apt/sources.list <<'KM_SOURCES'
      deb [signed-by={{.APTKeyFile}}] http://deb.debian.org/debian kmtest main
      deb-src [signed-by={{.APTKeyFile}}] http://deb.debian.org/debian kmtest main
      KM_SOURCES
    script: |
      sh -e snippets/sources.list.debian
      # A directory the _apt user may write to, so that the download is
      # sandboxed as it is on a real machine. dpkg-dev is not in the image:
      # the files are downloaded and checked, not unpacked.
      mkdir -p {{.Work}}/src && chmod 777 {{.Work}}/src && cd {{.Work}}/src
      apt-get source --download-only km-hello
      ls km-hello_1.0.dsc km-hello_1.0.tar.xz && echo KM-SOURCE-OK
    assert:
      stdout_contains: ["KM-SOURCE-OK"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ports
    title: "Ubuntu 24.04 on arm64 through the ports repo — ports.ubuntu.com rewritten by the same sed"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    arch: arm64
    format: apt
    apt_preset: ports.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://ports.ubuntu.com/ubuntu-ports/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1 arm64", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-dockerfile-debian
    title: "docker build with the Dockerfile guide on Debian 13, twice with --no-cache: nothing of the mirror in the image"
    kind: build
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: dockerfile
    snippets: [dockerfile.debian]
    runs: 2
    bases:
      - ref: debian:13 # 2026-09-25
        digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    build:
      dockerfile: dockerfile.debian
      own_args:
        PACKAGES: km-hello
      context:
        km-test.asc: "{{.APTKey}}"
        debian.sources: |
          Types: deb
          URIs: http://deb.debian.org/debian
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY debian.sources /etc/apt/sources.list.d/debian.sources
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apt /var/lib/apt/lists; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
        ls /etc/apt/sources.list.d/ | grep -q kissmirror && echo KM-BACKUP-LEFT || echo KM-RESTORED
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-NO-LEAK", "KM-RESTORED"]
      stdout_absent: ["KM-LEAKED", "KM-BACKUP-LEFT", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-dockerfile-ubuntu
    title: "docker build with the Dockerfile guide on Ubuntu 24.04, twice with --no-cache (acceptance criterion 4)"
    kind: build
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    format: apt
    apt_preset: archive.ubuntu.com
    guide: dockerfile
    snippets: [dockerfile.ubuntu]
    runs: 2
    bases:
      - ref: ubuntu:24.04 # 2026-09-25
        digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    build:
      dockerfile: dockerfile.ubuntu
      own_args:
        PACKAGES: km-hello
      context:
        km-test.asc: "{{.APTKey}}"
        ubuntu.sources: |
          Types: deb
          URIs: http://archive.ubuntu.com/ubuntu/
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY ubuntu.sources /etc/apt/sources.list.d/ubuntu.sources
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apt /var/lib/apt/lists; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
        ls /etc/apt/ /etc/apt/sources.list.d/ | grep -q kissmirror && echo KM-BACKUP-LEFT || echo KM-RESTORED
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-NO-LEAK", "KM-RESTORED"]
      stdout_absent: ["KM-LEAKED", "KM-BACKUP-LEFT", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # The fixture switches to g2 between the row's two containers, so each
  # apt-get update sees one generation from its InRelease to its last
  # package. The window this row cannot reach — a push between a client's
  # InRelease and its index requests — is TestAClientGetsTheIndexItsInReleaseNamed
  # and TestByHashNamesOfThePreviousGeneration in internal/format/apt.
  - id: apt-push
    title: "an archive push between two updates (repo ttl 0s): no Hash Sum mismatch, and the second install gets the new generation"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    apt_ttl: 0s
    apt_generation: g2
    guide: debian
    snippets: [debian.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK"]
      last_stdout_contains: ["KM-APT-OK g2", "data=g2"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        # g2's own package files: 1.1 of km-hello and km-data, each fetched
        # once.
        apt_packages_last: 2
        apt_package_repeats_max: 1
        apt_indexes_min: 2

  # The five third-party repositories. Their guides fetch the key with curl,
  # so these rows run on buildpack-deps' curl images, the official images
  # plus curl and ca-certificates. The distribution's own sources are
  # removed: nothing in these containers reaches the internet.

  - id: apt-docker-ce
    title: "Docker's repository on Debian 13 — the key through the mirror, packages under dists/<suite>/pool/"
    image: buildpack-deps
    tag: trixie-curl
    digest: sha256:1fc77c1cf7efed94e9a8311321dd7c3c4e7294d1d2ddabb4f63b8ffbebb79ccf
    format: apt
    apt_preset: download.docker.com
    guide: docker-ce
    snippets: [docker-ce.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/docker-ce.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/docker.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-microsoft
    title: "Microsoft's repository on Ubuntu 24.04 — <mirror>/microsoft/ubuntu/24.04/prod"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: packages.microsoft.com
    guide: microsoft
    snippets: [microsoft.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/microsoft.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/microsoft-prod.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/ubuntu/24.04/prod kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-postgresql
    title: "PostgreSQL's repository (PGDG) on Debian 12 — suite <codename>-pgdg"
    image: buildpack-deps
    tag: bookworm-curl
    digest: sha256:5135e67ffae6dc97b3d17d6d5b2b64bff157327afb8c8c3a19d0bbb44ee1899d
    format: apt
    apt_preset: apt.postgresql.org
    guide: postgresql
    snippets: [postgresql.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/postgresql.sources
      grep -q '^Suites: bookworm-pgdg$' /etc/apt/sources.list.d/pgdg.sources && echo KM-PGDG-SUITE
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/pgdg.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-PGDG-SUITE"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-nodesource
    title: "NodeSource on Ubuntu 24.04 — node_22.x, suite nodistro, as the guide writes it"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: deb.nodesource.com
    guide: nodesource
    snippets: [nodesource.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/nodesource.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/node_22.x nodistro"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ppa
    title: "a Launchpad PPA on Ubuntu 24.04 — <mirror>/ppa/<owner>/<name>/ubuntu, the key already in place"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: ppa.launchpadcontent.net
    guide: ppa
    snippets: [ppa.sources]
    runs: 2
    # The guide's one step outside the mirror is the key from
    # keyserver.ubuntu.com: the row puts the fixture's key where the guide
    # keeps a key it already has, so that the snippet runs offline.
    env: [DEBIAN_FRONTEND=noninteractive, PPA=kmtest/hello, FINGERPRINT=the-row-places-the-key]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
      cp {{.APTKeyFile}} /etc/apt/keyrings/ppa-kmtest-hello.asc
    script: |
      sh -e snippets/ppa.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/ppa-kmtest-hello.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/kmtest/hello/ubuntu kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # The development releases: nightly, never blocking (`tier: edge`, which
  # only KISSMIRROR_E2E_TIER=edge runs). Their tags move; the digests are
  # bumped with the others.

  - id: apt-debian-testing
    title: "Debian testing — the next apt, debian.sources"
    image: debian
    tag: testing
    digest: sha256:16faa8d1cd99fcb2d30eebe90454e26b20499055fa7094e9b55d32d1a7666f08
    tier: edge
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu-devel
    title: "Ubuntu's development release — the next apt, ubuntu.sources"
    image: ubuntu
    tag: devel
    digest: sha256:ee126c2fa0249079a7e24ae3a3d29b04783ef93ab33c868751c9a1289d3fffff
    tier: edge
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # ---------------------------------------------------------------- apk (apk spec §8.2)
  #
  # The apk rows install from the signed repositories of
  # test/e2e/fixture/apk/ (gen.sh): km-hello, arch-specific, which prints
  # "KM-APK-OK <gen> <arch> data=1.0-r0" and depends on km-data. Each row has
  # a repo of its own, `repo:` (the row's id by default; the catalogue's
  # names alpine, wolfi and chainguard for one row each), whose
  # `apk_preset:` URL points at the row's family on the apk fixture. The
  # guides are therefore rendered for the real host, and a row writes
  # /etc/apk/repositories naming it (https://dl-cdn.alpinelinux.org/alpine/
  # <branch>/main and community, https://packages.wolfi.dev/os,
  # https://apk.cgr.dev/chainguard), with the fixture's key in
  # /etc/apk/keys/ (.APKKeyFile, which the harness writes); then it runs the
  # guide's snippets verbatim, so the rewrite itself is under test. Every row
  # runs twice, in two containers (a build row builds twice with
  # --no-cache): the second must fetch no package file from the fixture.
  # cdn.alpinelinux.org (dl-cdn's too) in the output is a line the rewrite
  # left on the real host.
  #
  # Template values of the apk rows, besides .Host, .HostPort and .Work:
  #   .APKKey .APKKeyFile .Mirror
  # The digests were taken on 2026-09-25, the same way as above; Alpine
  # 3.22's is the one gen.sh runs in. No row needs the network: nothing but
  # the fixture's repositories is in any repositories file.

  - id: apk-alpine321
    title: "Alpine 3.21 — apk-tools 2.14, the repositories file rewritten by the guide"
    image: alpine
    tag: "3.21"
    digest: sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.21/main
      https://dl-cdn.alpinelinux.org/alpine/v3.21/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.21/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine322
    title: "Alpine 3.22 — apk-tools 2.14, the last apk-tools 2 release"
    image: alpine
    tag: "3.22"
    digest: sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
    tier: quick
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.22/main
      https://dl-cdn.alpinelinux.org/alpine/v3.22/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.22/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine323
    title: "Alpine 3.23 — apk-tools 3.0, fetching the same v2 index"
    image: alpine
    tag: "3.23"
    digest: sha256:85fe1e81d6758c208f3e1eed4338a1997e19d4be002d4dd32d3100c9a8c010a0
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.23/main
      https://dl-cdn.alpinelinux.org/alpine/v3.23/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.23/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine324
    title: "Alpine 3.24 — apk-tools 3.0, through the catalogue's alpine repo"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: quick
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    repo: alpine
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.24/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-arm64
    title: "Alpine 3.24 on arm64 — the aarch64 directories, through the same rewrite"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    arch: arm64
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1 aarch64", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The fixture answers Wolfi's indexes with Cache-Control: no-store, as
  # packages.wolfi.dev does: the second container's apk update must still
  # be answered from the cache, the repo's ttl ruling (apk spec §4.2). The
  # image is wolfi-base with the repositories file of a Wolfi image built
  # with apko or melange, which names packages.wolfi.dev/os; the packages
  # are unsigned, as Wolfi's are (apk spec §4.5).
  - id: apk-wolfi
    title: "Wolfi (packages.wolfi.dev/os on wolfi-base) — the RSA256 index, unsigned packages, through the catalogue's wolfi repo"
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: packages.wolfi.dev
    repo: wolfi
    guide: wolfi
    snippets: [repositories.wolfi]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://packages.wolfi.dev/os
      KM_REPOS
    script: |
      sh -e snippets/repositories.wolfi
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["packages.wolfi.dev", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1
        apk_indexes_last: 0

  # wolfi-base as it ships: /etc/apk/repositories names
  # https://apk.cgr.dev/chainguard, whose fixture layout answers every
  # package download with a 303 to a storage bucket, as apk.cgr.dev does to
  # Cloudflare R2: the mirror follows it, verifies and stores the file.
  - id: apk-chainguard
    title: "Chainguard (wolfi-base) — apk.cgr.dev's redirected package downloads, through the catalogue's chainguard repo"
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: apk.cgr.dev
    repo: chainguard
    guide: chainguard
    snippets: [repositories.chainguard]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://apk.cgr.dev/chainguard
      KM_REPOS
    script: |
      sh -e snippets/repositories.chainguard
      apk update
      apk add km-hello
      km-hello
      cat /etc/apk/repositories
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["apk.cgr.dev", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1
        apk_indexes_last: 0

  - id: apk-dockerfile
    title: "docker build with the Dockerfile guide on Alpine 3.24, twice with --no-cache (acceptance criterion 4): nothing of the mirror in the image"
    kind: build
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: dockerfile
    snippets: [dockerfile.alpine]
    runs: 2
    bases:
      - ref: alpine:3.24 # 2026-09-25
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.alpine
      own_args:
        PACKAGES: km-hello
      context:
        kissmirror-test.rsa.pub: "{{.APKKey}}"
        repositories: |
          https://dl-cdn.alpinelinux.org/alpine/v3.24/main
          https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      after_from: |
        COPY kissmirror-test.rsa.pub {{.APKKeyFile}}
        COPY repositories /etc/apk/repositories
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apk /lib/apk /var/cache/apk; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-dockerfile-chainguard
    title: "docker build with the chainguard guide's Dockerfile on wolfi-base, twice with --no-cache"
    kind: build
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: apk.cgr.dev
    guide: chainguard
    snippets: [dockerfile.chainguard]
    runs: 2
    bases:
      - ref: cgr.dev/chainguard/wolfi-base # 2026-09-25
        digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    build:
      dockerfile: dockerfile.chainguard
      own_args:
        PACKAGES: km-hello
      context:
        kissmirror-test.rsa.pub: "{{.APKKey}}"
        repositories: |
          https://apk.cgr.dev/chainguard
      after_from: |
        COPY kissmirror-test.rsa.pub {{.APKKeyFile}}
        COPY repositories /etc/apk/repositories
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apk /lib/apk /var/cache/apk; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The fixture moves to g2 after the first container: km-hello 1.0-r1
  # replaces 1.0-r0, whose file the fixture no longer serves. The second
  # container installs 1.0-r1 through a revalidated index (ttl 0s), the
  # third installs it again from the store, and every container fetches
  # 1.0-r0 from the mirror, which only its store can answer after the push.
  - id: apk-push
    title: "a push between two updates (repo ttl 0s): the new release installed and stored, the old one still served"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    apk_ttl: 0s
    apk_generation: g2
    guide: alpine
    snippets: [repositories.alpine]
    runs: 3
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      wget -q -O /tmp/old.apk "{{.Mirror}}/v3.24/main/$(apk --print-arch)/km-hello-1.0-r0.apk" && echo KM-OLD-SERVED
    assert:
      stdout_contains: ["KM-APK-OK", "KM-OLD-SERVED"]
      last_stdout_contains: ["KM-APK-OK g2", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        # The third container's install: 1.0-r1 was stored by the second.
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 2

  # A company repository as its own repo (apk spec §5.3): no preset, the
  # upstream the fixture's private/ root, signed RSA256 by the fixture's key,
  # with unsigned packages as melange writes them, <arch>/ at the repo's
  # root (REPO_PATH empty). The key is fetched through the mirror by the
  # guide. The image's own repositories are emptied, so that the company's
  # is the only one.
  - id: apk-private
    title: "a company apk repository as its own repo on Alpine 3.24 — the guide's added line"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: private
    guide: private
    snippets: [repositories.private]
    runs: 2
    setup: |
      : > /etc/apk/repositories
    script: |
      KEY=kissmirror-test.rsa.pub sh -e snippets/repositories.private
      cat /etc/apk/repositories
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The development release: nightly, never blocking (`tier: edge`). Its tag
  # moves; the digest is bumped with the others. The row writes what the
  # image's own repositories file names, https://cdn.alpinelinux.org/edge/
  # with no /alpine (checked 2026-09-25), which the guide's sed rewrites to
  # the repo as it does dl-cdn.alpinelinux.org/alpine/.
  - id: apk-edge
    title: "Alpine edge — the next apk-tools"
    image: alpine
    tag: edge
    digest: sha256:020dfcbaaf4cc1078bf2d9c7ba31a8466e334061dcd2f248001d68f79e52c000
    tier: edge
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://cdn.alpinelinux.org/edge/main
      https://cdn.alpinelinux.org/edge/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1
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

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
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
	Tier  string `yaml:"tier"` // "quick", "full" or "edge" (development releases: nightly, never blocking)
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
	// anything else. It is never quick, and it is not the tier "edge" of
	// the distributions' development releases (apt spec §9.2).
	Edge bool `yaml:"edge"`
	// Arch, when set, is the only architecture the row runs on ("amd64" or
	// "arm64"): a client published for one architecture only. Elsewhere the
	// harness skips it and says why, rather than the row being deleted.
	Arch string `yaml:"arch"`

	Format   string `yaml:"format"` // "pypi", "raw", "oci", "npm" or "apt"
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
	// For an apt row it is the row's own repo (default the family).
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

	// APTPreset is the preset of an apt row's repo: the harness gives each
	// apt row a repo of its own, Repo, with that preset and its URL pointed
	// at the row's family on the apt fixture, so that the guides name the
	// real host (apt spec §9.3) and the counters stay the row's own.
	APTPreset string `yaml:"apt_preset"`
	// APTTTL is that repo's ttl, 10m by default: fresh for the length of a
	// row. The push row sets 0s, so that the next update sees the push.
	APTTTL string `yaml:"apt_ttl"`
	// APTGeneration moves the row's family on the apt fixture to that
	// generation after the first run: an archive push (apt spec §9.3).
	APTGeneration string `yaml:"apt_generation"`

	// APKPreset, APKTTL and APKGeneration are the apk rows' counterparts
	// (apk spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the apk fixture (fixture.APKPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	APKPreset     string `yaml:"apk_preset"`
	APKTTL        string `yaml:"apk_ttl"`
	APKGeneration string `yaml:"apk_generation"`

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
	// OwnArgs are --build-arg values, templated, that the row passes for its
	// own fixture and the snippet does not publish, so checkBuildArgs leaves
	// them alone: the packages an apt row installs, which only the fixture
	// has.
	OwnArgs map[string]string `yaml:"own_args"`
	// AfterFrom are Dockerfile lines, templated, that the harness inserts
	// after the snippet's first FROM line and nowhere else: what an apt row
	// needs in the image before the snippet's own RUN, its sources file
	// naming the real host and the fixture's key. The snippet is otherwise
	// the Dockerfile as users read it.
	AfterFrom string `yaml:"after_from"`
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

	// The apt rows' keys, counted over the row's family on the apt fixture:
	// apt_packages_min, apt_packages_last, apt_package_repeats_max and
	// apt_indexes_min.
	fixture.APTExpect `yaml:",inline"`

	// The apk rows' keys, counted over the row's family on the apk fixture:
	// apk_packages_min, apk_packages_last, apk_package_repeats_max,
	// apk_indexes_min and apk_indexes_last.
	fixture.APKExpect `yaml:",inline"`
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
	switch r.Tier {
	case "quick", "full", "edge":
	default:
		return fmt.Errorf("tier %q is not quick, full or edge", r.Tier)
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
	if r.Format != "apt" && (r.APTPreset != "" || r.APTTTL != "" || r.APTGeneration != "") {
		return fmt.Errorf("apt_preset, apt_ttl and apt_generation are for apt rows")
	}
	if r.Format == "apt" {
		return r.normaliseAPT()
	}
	if r.Format != "apk" && (r.APKPreset != "" || r.APKTTL != "" || r.APKGeneration != "") {
		return fmt.Errorf("apk_preset, apk_ttl and apk_generation are for apk rows")
	}
	if r.Format == "apk" {
		return r.normaliseAPK()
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
	case "apt":
		return in.apt
	case "apk":
		return in.apk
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

	// The apt rows': the fixture archive's public key, ASCII-armored (a
	// build row puts it in its context), where the prelude of a run row
	// puts it, and the row's repo as a client names it.
	APTKey, APTKeyFile, Mirror string

	// The apk rows': the fixture's public key, PEM (a build row puts it in
	// its context), and where the prelude of a run row puts it; Mirror is
	// the row's repo as for an apt row.
	APKKey, APKKeyFile string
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
	if r.Format == "apt" {
		v.APTKey, v.APTKeyFile, v.Mirror = string(fixture.APTKey()), aptKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "apk" {
		v.APKKey, v.APKKeyFile, v.Mirror = string(fixture.APKKey()), apkKeyFile, host+"/"+r.Repo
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
// format, for an oci row the one it names, for an apt row its own.
func (in *instance) repoFor(t *testing.T, r *Row, snippet string) *config.Repo {
	t.Helper()
	repo := in.repo[r.Format]
	switch r.Format {
	case "oci":
		repo = in.byName[r.snippetRepo(snippet)]
	case "apt":
		repo = in.byName[r.Repo]
	case "apk":
		repo = in.byName[r.Repo]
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
	if r.Format == "apt" {
		aptPrelude(&b)
	}
	if r.Format == "apk" {
		apkPrelude(&b)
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

Create `test/live/apk_test.go`:

```go
//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The apk case of the live suite (apk spec §9): a real apk update, and a real
// package installed, through the alpine repo on Alpine 3.24 and edge,
// through the wolfi repo on wolfi-base pointed at packages.wolfi.dev/os, and
// through the chainguard repo on wolfi-base as it ships, with the images' own
// keys; and no package download redirected to a host its preset does not
// list in file_hosts (§5.1: dl-cdn.alpinelinux.org and packages.wolfi.dev
// redirect nothing, apk.cgr.dev redirects to Cloudflare R2, and this is where
// a host that starts redirecting elsewhere shows).
//
// The repos are catalogue entries that exist only when a configuration lists
// them, so this case runs the binary with a configuration of its own, all
// listed by their bare names, on ports of its own. The images are run as they
// are published, their repositories file untouched but for the wolfi case,
// which writes the file of a Wolfi image built with apko or melange (a
// setup line): the guide's snippet, as the instance serves it at
// /_guides/<repo>/<env>, is what points apk at the mirror, so an image whose
// file names a host the guide does not rewrite fails here, with the repo
// holding nothing.

// apkLiveRepos are the repos of apk spec §5.1, each with its preset.
var apkLiveRepos = []struct{ repo, preset string }{
	{"alpine", "dl-cdn.alpinelinux.org"},
	{"wolfi", "packages.wolfi.dev"},
	{"chainguard", "apk.cgr.dev"},
}

// apkLivePackage is what every case installs: small, in Alpine's main and in
// Wolfi, with a dependency of its own, and a command that says it runs.
const apkLivePackage = "jq"

// apkCase is one container: the guide snippet it runs, rendered for its repo,
// the matrix row whose image it runs, and what it runs before the snippet.
type apkCase struct {
	name, row, repo, env, snippet, setup string
}

var apkCases = []apkCase{
	{"alpine-3.24", "apk-alpine324", "alpine", "alpine", "repositories.alpine", ""},
	// alpine:edge names https://cdn.alpinelinux.org/edge/, which the
	// guide's sed rewrites as it does dl-cdn's.
	{"alpine-edge", "apk-edge", "alpine", "alpine", "repositories.alpine", ""},
	{"wolfi", "apk-wolfi", "wolfi", "wolfi", "repositories.wolfi", "echo https://packages.wolfi.dev/os > /etc/apk/repositories\n"},
	{"chainguard", "apk-chainguard", "chainguard", "chainguard", "repositories.chainguard", ""},
}

func TestLiveAPK(t *testing.T) {
	requireDocker(t)
	requireAPKHosts(t)
	cfgPath, cfg := apkConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	for _, c := range apkCases {
		t.Run(c.name, func(t *testing.T) {
			snippet := in.servedSnippet(t, c.repo, c.env, c.snippet)
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			script := "set -e\n" + c.setup +
				"cat > /tmp/km-snippet <<'KM_SNIPPET'\n" + snippet + "\nKM_SNIPPET\n" +
				"sh -e /tmp/km-snippet\n" +
				"apk update\n" +
				"apk add " + apkLivePackage + "\n" +
				apkLivePackage + " --version\n" +
				"echo KM-OK\n"
			out := in.apkRun(t, ref, script)
			t.Logf("%s", tail(out, 15))
			in.assertAPKRepo(t, cfg.Repo(c.repo))
		})
	}
}

// apkConfig writes the configuration of the apk case: the two built-in repos
// listed by their bare names, which is how a user turns them on (defaults
// first-run spec §2.1), so that the catalogue's definitions are what the live
// suite runs against, and nothing else.
func apkConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range apkLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the apk case's configuration: %v", err)
	}
	// The catalogue is what is under test: each repo must still be the one
	// on the preset this suite was written for.
	for _, r := range apkLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatAPK || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in apk repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return path, cfg
}

// snippetRE finds one snippet on a guide page (internal/guides/pages.tmpl):
// its identifier, then the next <pre>'s code, HTML-escaped.
func snippetRE(id string) *regexp.Regexp {
	return regexp.MustCompile(`(?s)<span class="id">` + regexp.QuoteMeta(id) + `</span>.*?<pre id="snippet-[0-9]+"><code>(.*?)</code></pre>`)
}

// servedSnippet is a snippet as the instance serves it on its guide page,
// asked for with the Host a container uses, so that the guide names the
// instance the way the container reaches it.
func (in *instance) servedSnippet(t *testing.T, repo, env, id string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_guides/"+repo+"/"+env, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(in.host, "http://")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/_guides/%s/%s answered %d", repo, env, resp.StatusCode)
	}
	m := snippetRE(id).FindSubmatch(page)
	if m == nil {
		t.Fatalf("/_guides/%s/%s has no snippet %s", repo, env, id)
	}
	return html.UnescapeString(string(m[1]))
}

// apkRun runs one case's script in a fresh container of the image.
func (in *instance) apkRun(t *testing.T, ref, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", ref, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%v:\n%s", err, tail(out.String(), 60))
	}
	for _, bad := range []string{"UNTRUSTED", "BAD signature", "ERROR:"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("apk said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertAPKRepo checks what the mirror holds for a repo after its case: an
// index at least, a package file at least, and for every package file it
// stored, the upstream's own answer to that file, asked with redirects not
// followed. A redirect must go to one of the preset's file_hosts (spec
// §5.1), which `kissmirror presets` prints for the egress firewall: a host
// that starts redirecting, or redirects somewhere new, fails here with its
// name, not in an egress refusal in production.
func (in *instance) assertAPKRepo(t *testing.T, repo *config.Repo) {
	t.Helper()
	if repo == nil {
		t.Fatal("no such repo in the configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := admin.New(in.admin).Objects(ctx, admin.ObjectsQuery{Repo: repo.Name, Walk: true})
	if err != nil {
		t.Fatalf("admin objects of %s: %v", repo.Name, err)
	}
	var indexes, packages, redirected int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/APKINDEX.tar.gz"):
			indexes++
		case strings.HasSuffix(o.Key, ".apk"):
			packages++
			u := repo.Upstreams[0].URL + o.Key
			resp, err := noRedirect.Head(u)
			if err != nil {
				t.Errorf("HEAD %s: %v", u, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				loc, err := url.Parse(resp.Header.Get("Location"))
				if err != nil || !slices.Contains(repo.Upstreams[0].FileHosts, loc.Hostname()) {
					t.Errorf("%s redirects its package downloads (%d to %s), to a host not in the preset's file_hosts %v",
						u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), repo.Upstreams[0].FileHosts)
				} else {
					redirected++
				}
			} else if len(repo.Upstreams[0].FileHosts) > 0 {
				t.Errorf("%s answered %d, not the redirect to %v its preset lists", u, resp.StatusCode, repo.Upstreams[0].FileHosts)
			}
		}
	}
	if indexes == 0 {
		t.Errorf("%s holds no APKINDEX.tar.gz: apk update did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if packages == 0 {
		t.Errorf("%s holds no package file: the case installed nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d indexes, %d package files, %d redirected to its file_hosts", repo.Name, len(res.Objects), indexes, packages, redirected)
}

// redactQuery drops the query of a URL, a pre-signed one's signature among
// it, from what the test prints.
func redactQuery(u string) string {
	base, _, _ := strings.Cut(u, "?")
	return base
}

// requireAPKHosts skips the case when the repositories cannot be reached.
func requireAPKHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/APKINDEX.tar.gz",
		"https://packages.wolfi.dev/os/x86_64/APKINDEX.tar.gz",
		"https://apk.cgr.dev/chainguard/x86_64/APKINDEX.tar.gz",
	} {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", u, err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			skipOrFail(t, fmt.Sprintf("%s answered %d", u, resp.StatusCode))
			return
		}
	}
}
```

Replace `Makefile`:

```makefile
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-edge e2e-live demo e2e-demo crash bench loadgen \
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
	./internal/format/npm:FuzzRewrite ./internal/format/npm:FuzzName ./internal/format/npm:FuzzStripLegacy \
	./internal/format/apt:FuzzParseInRelease ./internal/format/apt:FuzzParseIndex
FUZZ_TARGETS += ./internal/format/apk:FuzzAPKIndex ./internal/format/apk:FuzzAPKVerify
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
# step 2 the dockerd mirror row and the Nexus-shaped pypi alias row, since
# step 4 npm on the newest Node LTS (npm-node24) and the Nexus-shaped npm alias
# row (npm-nexus-alias), and since step 5 the Ubuntu 22.04 and 26.04 apt rows.
# e2e-edge runs the rows of the distributions' development releases alone
# (`tier: edge`): nightly, never blocking, skipped by the other two. The npm
# edge column (`edge: true`, a client's nightly build) is a full-tier row that
# runs only with KISSMIRROR_E2E_EDGE=1. All need docker; without it the suite
# skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for the
# image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

e2e-edge: build
	KISSMIRROR_E2E_TIER=edge $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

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
# SCENARIO=oci benches container images instead of files (bench OCI spec §6):
# seed, a cold pull storm, then warm pulls, on the small profile.
# SCENARIO=npm, pypi or apt benches a package format the same way (bench
# packages spec §7); WORKING_SET=overflow seeds enough copies of the small
# profile to overflow the format's render cache twice over.
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
SCENARIO ?= raw
WORKING_SET ?= fit
bench: build loadgen
	SCENARIO=$(SCENARIO) WORKING_SET=$(WORKING_SET) DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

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

Unpack `test/e2e/fixture/apk/` (24 files, the output of `gen.sh` that the tests were run against; `gen.sh` makes a new signing key on every run, so run the block, not the script):

```bash
base64 -d <<'ARCHIVE' | tar -xzf - -C test/e2e/fixture/apk/
H4sIAAAAAAAC/+2cZVSc+ZrtCQkSCIEECIQEiGBBq6BwC+7u7i6FFB6oJASHQIJ7CBbcgru7u7s7
FJDC6qZ7zpyZSd8759wz3X1OT9fzpWoVH2qx3lV77+f37v9rYmMHcWMSkJeSkBUWUWeEGDgwmrmj
/LoD+D5sINDPr9/nx1cgkBn47+//7XMgEMQCQHkCQPkdxsnx+//8/etR/pxDHoT58yvqzeFhXPHc
A3EZaQkG2rFx7FPI2TA2lvNIdx89Y18vPW0X0xCDBAPjIB2t7AgdjYzhE2xilDexAbdj0FEhUw0N
HcGNAyMDHSMTEy23KGzNTY312z7JN77EkNfU/qh+C4LV3HHL1xerkzK2MqsMXful6bOITgCWKOYn
hSjqFwjvIx7La3Y2dpCxPIC4FwHCSAkoy5D1zJSN8teznfsKsO29iMa4e3Ao1RWZXOe2Ja9RePDI
7GJTjkX6m7RuHdx2I9KoGdD4dOrzgupqUFQo107bQ6bjpXrn4ukEvusUBXuz68ESUrHo9BkN17D1
RjqhTbvRPsbD+RQRhCNiS2QmtsqieqxSDp88mqx66bnyA/Kiai5Dr28MGUfL/S5AmC5QKUq6bKL0
5G672erA6nupvVvio9ldMqMwPWf5PunWQttlIFFJcTVOEXNoKamOi+jjEM1Je/OrygmG7et55rzE
J+5N1AVGQyq8/XTh0e294xH20w7XusPb3HAipnoA3AGQcFhC1L/W7Peqyuz0LM+z49TDzXjSoUhl
MaHeUI9I8j3sPgqKfqBxFArmf75gjvY4zneP7mAews6MPhECUFBZ8PEBOLc2QHgxxA+J40hIYkke
xcegVPr6Uvm23cFCvwNBSW+lDBDBwrojAodTfhu595H8cwN3ScUEe8kXmnrxp0VPtJ4ylHxO+0oz
KvmUSS/lCZCTG8gbaUBwx2iBeGF3c32JRECKG3MdKp8k1olAF81IhUMJgt8qALDMb6OckKU1omCh
IOePNWZAJgNrOwtbEyYDAwcjczbQb+AFf0v/Wf/j/V/0n4UFwIzU/z+v/sfnkHGazCQA9QSLbKqr
NSaZgckFQVGm5DzRXms4QRGvU807IMmJ950PpS7g2Px5DgmX1KffMnBzZBCArHxMiOk38/rVxhCs
9/OqIYq51cV3aAuwL53A9vXlxt1HSXI81KoX1BJUKvZr1veqTqsWP2+9HxfAwo+yvv5YzLTi2Jwi
dUOQnI1H9kpHK35UmfQFw7nB2QWOWB2WRX6Y9KzT55PtN9tDb/p2riXjrBn3Iark/CwuhjLeSjtj
BHdF9uC+zPtq/OweCsaKsSkE+eoRD3oibVl7Cw08+vcsgiJdkunMIly+Ts6u1K7FXlnhRq6uz5HM
Dn10cy1jgmW1ZnSbVq9c6DImWaofLkKyNRpH2/tF3W+joLCD/Y7/q/7vRujINQEIfF1m9ewZT1At
yvNZZGpeNhoL4N26rMrRMnAi16kShM1zD8SYX4oHh5mfziSAbOaS1pcSbMEODvfeZyzCByYfVPgq
VGWx7lvh4AAOA7Y9yNJPPuBtGWIUltyMiiREbwBqThfMebogxDZzsklojL7eUMgAqOE6W1DQY+44
FSsS3l+bWrmQbUaksWz5Ndvuu8dDX3EjguH7a+RKYz0IRo5Fo/u9K607a5ZLsyLts9P0fGPGpYYc
J5tLmCGuceWGBmhVKyso5XdESRnfBdwXHXyHf//x5zAM8y5+XcrH1s8MSFGc5J+VSHt/eJY/EEw9
FkUILifqouqu9hZf3/XQoaCVzHHWzFyNB0HaMBYJNsdF6alvYGuPmxE//8rm7/2KT3f27ACyVkSx
gyMXveUA4nMqgbXqHx9SY+Wv5xPWOdCE0FqjXQnkkMWMuZEL3wO3BNM7peeyhRaG+YCaaHVeF+MF
1Mwliq7zH72yPQsxPxslZ7XKSUlZJHJFTYJfbaPc+d+k/64cbHq/ifz/HfrP/KP+A4BI/f8T678t
A+6W3u4sxCDxg1mjXNnWt9Rzm92cs/aWrcceUyWy1OYFF269qdSw1lfu0JoHuuXisTbzXAja/DDy
8FHcNiqiS7t6SEm9i5nB7Jvnj0WmqPt3det7z3vvcFqk671xa5SUCYr+Aq2aSbRVguuU5DhlzU5B
FdvLhLMOagag8w6le22bdS+nvSXLM2iTx2Koko8kNTkDtyVSFAZDMOdZ2mX6LQMxJmUJoAAdyyQ4
bpuN03CzEP/x6TtL3RJXgJlszIDcC/SS2G4fxllnr4MWJx/1pQR8uWB603l/1np4pctnpWhyvwvW
SD8X2wLpExW8HXPPWu2l9LMMwzpf2HhI+vUj1el6O+BiZWadSK4etXVaNAoKpIST8Uf575VqBhA0
ePTpHb53j5GZApHewI3HV11bg8TrEWXZaBuNZ6RNXn7b7s3ADKTxx5KERouJH81dkM5t78qdvk89
BHE95uRHKwNIsg8esWma+0u8rGk4e1EqJvjFj7Shj6kwVyb3xuO8CPjGrNkZNOJN7nbKiKaFf87j
/NVEDcsbjqhaiSKUUjfGJYmmf9Z/MuHUuetJubFvkOuHx/M9/GX98XAE2um3exKmS67OXlyHBR9t
9w0/OBNq5BH33eSaFzFKIsoDsQG5Fo0xykGipF7jptHBn29TU1in+vuZd83PUzyWptK/IrdOkqZ/
gPXVf5ik19VUWsVxPFEqnKHA+b5KBXt2j/HHcVvbEsJ4643XuKkvFJk8iWUFH7jrNgBEzRnwVq68
9AZgn7bLqhe3ymjekx1sXpkffUpCY/OZZz94BbZp4JP/8pVeBsfboPu91LYdin2sbc3XL8oMIUNn
AKL0gaIP2bcsngRgV3OW0talwUd26frngvgso1SFhJrLDzBjS1Le//Ed4Lv+u4CtTS1+w/j/d+j/
j/yHBcjKgtT/fwX9BzGzDv8/LYD0v7EATGWbnv9fBwCCgEZ/cYAcjodVp73XdW95yyHDwb2ex2vi
D9uyvtbl4DPGWluXMu85CPkfZ1YD04Oa2V5FapafWcNLE+A+jhrOV/3VRqcbqTqpnoGC4Z3KGR/7
A1RLwvf2OBwdFnca2nLSF4vb53TunteKsFo5LCNImR99U3d2b10VY0201dt+3BdG7lid+n55bpMj
umc+ft1at7Dh6HwwaomiEoBY7p7AB1k/qBud3bmSN4+NsmwoOyAsp6BqW2UDV73a9NK4SGbqziPb
/0ar53AYbd0VQJqZOpyeJoOY03UHGEeP67T5WMHYpWsWmYdPIasEyxq8n0/ZazO/ShHISAXdzX0x
yw0+3v3M+15KT6Rg36rXs94lFTFY91J17YMuKgrKrqK51o8eICWHCsR7fTajBxTjfcIwvRtHRaYM
mHyCiVpn61TePeYZAcEehIIFhJ4B44hZB3dcYkGJfT0uMc4e4cPd5qAQRt85uTekwUMykB1RDJOY
W2n43/jS98QxKVMwJi7Qokq/bwAsmtOhR3zViFSYig5uBHDqtfpKWLZYNej+2q3TfKcPtOKlL85q
faFdh1/Icapr45N3DjevWdb2d/idN3uvEaiZr6SXYmsSZnXlLi++pXmoUVDH5areWb+RSJ5yr79b
9VnuS7WExwtRjRsx2AZLwQqgxac48i1CoNV9BMVjayqDKzLtROkHPujPRRRTH/bn6ozUzCbRxTPs
4xrqlJFDIrM4CqYrc1Rts1Mc+fwzxMHrhQnv6HcgqL5AQas3FPTDh1spfpksySYKYNcyZbXUQ43M
Dj00tpB5dg6ISkKjGBZ2Kq2WEHTAYXuoasP7y8eQ6A/YOnQ5vfg9JpQhhZJqn+hbPkeEkeh4SRyb
TLEnzebxWfLl+fr6ghcfNupONv8vWAD+qv+/Xfz/B/I/MxsbMv//qfW/LmM6miyhTpljD81loT0w
ZP8W+JGudmxs78EIzHa2EYcoPemBfeJcWrmnaOP26GlAXLQTXBU+o5qEB1l3mJ0Xmrn3QC5qPxmq
SueypTqMu6a1M6NOMeeyRlWym82ZjnguvTmiYbsGu3NdD37Hq9jsNetGwSex7OAjnzM3xUd4u3Sb
UO8Rbm19lWrH/n4E75oPeLuM/sFqBG845NJuwztGq11zX8pua8ozFzfWU0Rj8jDEK18n+F59t1al
tN9+aIQ3QVDXaF8/zZjnJ0Y4YM7Gxi1T6U63N49CpmMrtgnfVUxM5PEA8Eo8wNLQMMxu2q1d68Ex
gzXYVjtPaRYGEzReeyzgWEqSmkhubDhNff7zDQA8x2u0XwCgnzYAX4/EnwCQIdvkEORWjZ1tYTHu
2ebIoyybsrb8XvGSrIsTU6VbIgTCaOn9vU8pONc9meaGrUPkxBr17yecJCajahGnX1i6aTFEGCx9
yFbLUbAMfSe/xP06UU9fJ0b+Jofmi+PB6v49BA2pBgFvVukQXr5iTLdHyRjqg1t3TS05owFqXNwQ
yesX1N6yA+AyRi+Htky4WXBNJ3/GKDOivvEF+UdzWtHh7skKZ3zWOLXuipQO02a7rcFWIMkBKKcl
5fYgJ7VYxefva8CZk3MvDYljsjvNAl/cwRnRbYxwzAlPjGmqe93pqAxNFS+VkohLaCu2GdMkxtjF
PnTNaEVSM0tis5fOFnuyj6zW6r8dCbrTHNB/aTlqRPz86/B++q6z1kDFtN02DtQx2qSZIYkX1q51
kgvl/6Zz02m6hUSfnEPdIjYelas2EEdqNfemAdm+jUWRog9Ikr9BcEXQTzT7cdobmp5bPaVddStH
Ejt08b1EZ1+0NSgpKedbnj8ZEKr4X5D/mf8V+D/7L/g/kv/8MflPT8MI5r/xn66/X/3jUSa/wOcn
ZgZeCzTqgxDDjzkY1e/tOHl2nWEHTNt+4eSvJNXjgm+V5vu+u855jL8iTYkLzq97nIlwNMUJuvQu
UMsmDv7YLLQWAeVr/TIVTlC2pHOce4WTv5gzFKVMQeC12PGxKrfrkt9x71gplBHQW3sSbgUdWula
f1/CYZI9jj5/vUhewa7Bkx+LGNkXelNOheEGmuCN8WySYhijyKTPeVm8PtXaFseZWCsmPKaJxhOm
RZNJMNB9PnVaJyqa17X0EP+shXwB67ieA9ElHXLaQVT+0L0+J/n4IjoNomR88viqvnXdKOqhjhWf
/U5vAUEAuWhp1v4k6XHZvkZhq4XI2JDcmyt2mC67zP7EjC5ETiKMVbglGZhmtHwPvddhef157S0U
lI3z3tYf5V/rJ/lvv0iQsyc7MWDcdGdZEJol2Jpp1YEcM5RNklSzUfb6enlMu90Qeex/N+JaV1Cc
g5O/AwHpa9tVACTc8q471Fq4315cZtXZXtriACwKsOCeYOtmePrAHqehjUydKO4FipBEVn1V+fZl
6BChyCC+pAQavZz+UzKYpr16nN1CgcMHe3XxSDISVgQ+dALnPLFkElxXxIJ4bwTt4C/b4UJcfJIp
EOdYTd28NJ2pwpbjLs/ZUP7Y29YYYMMgNxBGZfHcMC7FSvK9nZDBilKbMjH3AxIlQW1ctBER/HM4
Tcono7sqN2iwW1+VfvzEEYQFSi8acxOI700fODzfo4mwONY1LcIM/xwbMTpkwwqR8Gi81VkuCqLM
X44bdWnEVEH34t9xY5nnTrobyoTJSd7yKNT6GSu5KxP6tJ8eYYcHWomJGpYe54qkcdVr2wIF9Azg
Bmr357yYpUr6d1Fb96J4lgMtnrLgkQhGRZUodcK0kvp3+YLKxCNvj7gdi51MZGdlwW8koRBVXN79
Q5vAf+j/P5H/A0G/5P9sSP3/8+q/Nl87Hj+1rYOoZ/FyvB8CWrzCgzAf3v/sKcPqpCq77pYC93h2
UV6okmemLzG3TLIUMx8+w+/BLJRVt3VGorMqdqEmagqLhfbrjsyntt1D1NVN0go6INxNdqNwrMLH
V66u6l6m1o+WI2I/fio0d5wfKVctnRtWI9Um7XBpa/AY7/ZeVahGY4hynC6oqdsJbDcVzWFwTJum
h7ZqV89PE36FFTYtpkYTQ73Oa1d2WvI16JTvpBFn+hBJgJhd4HRsevDJiLEjVY/9YtZo4StwN5A8
iHvryEXntEY7cY94fUzzRdDOeQxdrC9LhinTKyeL68zE7WgeeE87wblrvGjMqo/IuuQag/bx8WSf
95BZwT7JJiUKigyPlduP+i9nNQ0g9vMcy3QNffQ8xJjOAW8njIrXNT8cBK3Ki17ksMzlLNOWYJws
T050fuMz9NIC+5EXo6C4ezoGzEOM6HiRPobxbeeEG50dTiqEf+xxKOtIe5rYDFkzb3nSfcGAfRTn
uTddE+o/rQAXM3VK2wiaFBDVR006HPvYxryZSUnsiYoDg0IGk6cLqpuXqcNHUOYY30ZXyOEuwz5H
LLStJvXSaKsUDsX1vQykkAJqeSG4zlQ74Rum1XxqK9dJi7li7MmDEWZuZqTTxDqODr7cJKk35k8m
cUUHE/CXzhQaPL8uyLncv8tGOJDgVyVLW6aFptli5R3FU1oGqpmeFY9XzSkRXp1NzhY3+Rhrq6rW
fTY6QBn6Fk3Rz0Vd9tVadS+4EZMVNbnpGbO3TgT92yMpYUZw29eq1FUd1m4ytFMiBPAJ9GEFmdWd
CRas9CgfVjzRRC7GRAlM+6I5DwsF2ud5Q/X6z7FSjOhUbgwJ3l93Wh+hhX5Ya7Yi5+EdokANuXv+
xUaTgYGhoAl8SotV/kc1ge/6/y/A/0G/5P/sSP3/I/IfPPOsN1n3xGfwvkz5C6S8fXP309cKiiLM
DQLfD7fv4BB+lGJ2VLLBqXjdI0wTbkAQjPcylV5O8Zr9RrHCcX1ASsAL77eN5teZnDFe3yIP6ue1
3l1fA/xLdrV0d08LclkMtprBuDsyIqxk2cr1GheHEr1DZt092WYvsnwpHgXad5D01O/lz5eCZK9F
aI/74qT2yfsBOkBuv14mFT3aQbsprsTkzy64fJcLpfLJOjsQgc3htCtfQRE9RQaEGKK0aELp0wHv
8p7fVts7MoMA3sn1MyBdf2j59IQNPxwWSsTqp00Rbr2b1GLGw53j+oSmjGprGRV+ZPl0sFbGSQSH
KZTdho3lvv9iTbJFtdX0daeNj0irpqOGm675Dj0kalo/d3NkgeliycfF6SKOJVFXICCX/Ga6Ne3S
KPGZjlP40YdZrY7LE6Gy2oYPZ00nOEp8erLFc+BpixnOISkUFCOObtdfxH+5JgDxT/WfQ50ttKEm
VVF8Jo5Y6ZVPrzOriwlV21WHCD8j5t5KPgPG/IT+Ky3iyubHqTennc1GqrB8l/UHXLywrFPyq0kZ
LlJb02Nc05YUdlR2IvCi5TEKj7FzHZpZX6dGMvudepZdi2128exL5EWi10nrU5H3SmLHqC1siDKY
3jeVzGyXbeRPB+6gXzmvn1J7vIqDSuZ4wNttSzsQ4AHDaIoE/5zO2d4vXDjxuxciI8rGtRkchzPw
FyTFFAwiM3aQ3o7bjBbBJMGOpG0jIs9VHXkJCklISkKh99GpHhRy4pbJ0j/ARtM8oBHDf/CopEej
kieaSldGTjAyilz5QTegszsgL8o2JwV7DLtNfHfPgDhrUNPkWBMg+OiNKP8OvBynnu/hWP9tzkct
Vsm5zz3ZD/TQykLm73Rw35xXLUL3I4jSNKXysy0wXlYkgbwxGxyTCkrvSlc4v732DD/uURZzGLpg
ElaMRaSXxPFqGVOSSrHELct9mMKhBSEBwSvs/v0h+eU/OgH6q/7/M/k/EPhL/o+8//tn1n+A+0Ru
b7R8j76yncnJ6hQ5Cy8VL5/XhYQoR/zQiVMKWKfvepSvThj+ZTlSqd/MGOFSz6l2qjVfq50HLq1G
SyLbUH80b8e3h9Cl9qu0imqxdq6CzK21ZPUw3NjPq5mHWp/HdLIuh/QWSbi42drsfC2a+Ha1OnpZ
5S71lBzxvJwk6XJysGzdV3yekXxS7gjOqvR2HWPekyzr0v/k2o0lWkwVPMHWE2p4weSyuZVSHrqs
Kruxlj9ddSI2j2MUD2cpp4duPYMbnbecWba+7b/l1Zdd4LpBMPmh6cOrto6hjebjh+vYIRnHOgfq
LTEuX6TK4qj3uerfD++ukXxQrTZi7mRxJhEl9mXczlkf7+Z89DyOEPCTBazd5q78b24AEMZKlYHC
XxMNuylYrc/4KYHTnH9CQKwSJtce0/A3/hx4hBF87H5hKwlnPjWbpCF3/eb0dxJPE5NRowGS46Ur
ngwpd/Cjv2r7zqpWUry7v4bi7PWmaeLnGwAXk5UyF1ACPRJ88bxIX4CcPqNa2QDqA4aJuOxV7Sbt
Tch0FjwTglE3vk+qc7kSHPIT/+/mz0jrQ4DtOvrFQfeaO1chI3UBd93VuiffPDs7u0PNqLOTekNu
qI3+61OudWMidpCoTt2U0Xjw53v78kRuNd5tl8uh77xD0JTHU6zxg1YV3zxY7Pl0OzSvFwfMRjTU
1tprmza0ltdl+JAyIzZidsiJHdJ0Exw8knOnW8LPSXPUqBFT5dzlkh4wq4IXUnvJ8YRazVNzZvAy
n5iq/3zcW+9OWDn6qV01cwOffZhVrMZNrwGa5iGOk6c9plZamitd4jmwm/TCVBDz9K6Xmv5Nyg3a
OTApxuQWvknrcFrcL2dbZKN6qjIyveyHmPynViJ/YBOwsnB0tLFwcAA7MEBMHCGMDo4GjHZOhr/q
d/wN/QewA1h+1H8QM5L//y7D8NMIiohJyD6RVxGUlhB6IiWi8fOHWDISEoISlgKygmZW9uZWFmKc
LgBBAQURUQEBOSEBBQ6Bn/4uZCb1/b2IAIuJlIC9KhNI3ITNxElOhN3aWEYMyxmsKMnmJuPgbgrm
NHBWE7FgNRKz5WBRBtLJy9uaiTqYOWqoqLq4KSpbs7qDJV2c2AWV5BXZbSRMZeRN6dTlNbA4FMFK
ZswW7AZmYuZszkxMwmBbWQmwkYGclZUEWNxNXl5ZSEEEABIyMbBnVWQRFNC0BEgpGjFrmhqKWovJ
WzlhCVhasaibADmZOB2ZxZytnKXcXEXoNOzVWAU5WA2EHS0UmQWt1QGmJsKmrqyCLnRGSvJiZsIG
9iAzSU4LVnVDeSxViLO9MZO8qpyRDSfE3N1UWkHEmhNorWYrLWWgxOHsaAA0ElOUZWUzAxgZSroq
uYtxsrm6uYiIs0lySIuJKjtjuRnKioo7GTFZiosLgUSdZIysXJVArALsGsoGHJyGBvIGDiA6eUlF
STFlSQkDOgklNkGIsqu9iDudsJSMjaCzIZalgoSwgIKAINbPF0VEVvgX1+l/dP3tDIysDMxMHH+8
C2hlw2BsADFgADICGBwAjAZ2Vr/Z75+ZmeXH/gcrgBV5/vMPyX9/nf43H1SOYHOzxtY8GnMWqjQt
v8W0jJ1nknI9rNensqwDrhH04V5sZ41KaiK/dndR1j0FPdzgj8vjdEzuHel2YbQ+BUu8Ot11f9UJ
VotfgKvJOTuiJcmHzdSPThSLOnZ2L/eQ5Wx7MzCh7Wg7c624SdsflLY88pDm59vScFd2YEbcZQ3i
p44lYqXHcb6jMuNetQl7q5IR3UVth14sM0db7i7VfTPfZ87TysW9TIo09HrD5TKwOnBqnZP3qVuA
WLgSK5PESFIF8BjG5CuO49zNOG6WePnC4wgWfK7HkHfM20xSkdq3Fi1Auow2eZuwr9vWQszL4BJ/
vdiWMroQgTGa9GVpYYjST0bt23z89foACX/Oz+U/zMN+zB/Sn0q37CwAr5dLzyAAjW5J7P4j+ayq
t8+Euz/zL7RT2IdPqJV57+2Oj9cJ0u7m3y98UxJ7+GG9p2dpAscr7KLgCc47/3i/6vhp8Ph8TjRa
54KOS/BDhKggcYG5nMZ8mY6aq6RWH93XgjkULWnmFYXss9uSH2SdfegU15X50kcx5m7rdh4hVqF9
G/PX1G/9d6BHiwi19ttVNzAEqADipAOJIYdzvgvNFsK3DZsaUHCdk8tQ1PdMed5aLSnvrw12Eg4Q
xo2zPA+n73n+TnrANwFNsQ/9c18LuUIE4UD4FKUk/idFTQoq9Qehgtf+hrU+lGoyL3aXKNtSZYYz
SHbVLoerO7c4lzjp8sVaNW2cgRrpwYJoRMEnCSt7iv0OPH3HuZ6TNOyTcPNwXAxYp9tq72KQU6hD
0Zoj6W7BMwrLh7AI/HUpxQt9se0khmp1HMaonLNy/i1BGeYo1GwMVkzirySwSmVfZxiq/5g0TPo+
y1fS7dublRmQjW+Vzz6JjCuy0VAxinfPnW9e4RDffCv1w2WJ6rZsekngazab2YFNkcQyXmG3KGsu
0FjXEIMdmOajHRg6r6BN4cP4jqrsBPEg9mn8rbvziGTjssNMlcXjz7amOkpB9z69Hj13QK9LEh7C
YqMPUdRMnmcJH3nGFXB7I25sfFGtxajpscluCu0DGEH+tTvhggBmV3/bdZuGvVnP2bXfRQO0OCrd
/85lsvF1Lbr5aR2jl8A1d3sHdIU/pgkRBHte1rALJ4eNdyAs1uet3hgRrtednHVD0zueIj4g9LkQ
BUOhAzfZ1/lLlCcQ+yCELu6rd+2LVzY7l+uAncXLUsf7cGj9ZbnF1xme9oLtk262zlMRZ+sq2sn8
qJoniYTpn1+tU0wWS9uYmifljMTqZFFws5Rn9U9+Frr+guCnuGK40FM/9b2Wymm6FjuAvkLgB1rR
v/p3NWqoX8PnvCf1DoUGBTm/y/w3/m9uYm0N/jUCwN/yfxbmH8//sjKDkP7/J/b/hPG+FvHj2vr8
kW+lxghSjJS2x5XoYqfmTukF7ZWw0/S9I6/5GTB92MfmE4211I9a66qrB7VUvDi1Vw5mkmV1jvpS
4ie85SutH3u98Ce+5RlRJ6vsjvWz4ufXZnl+PSRLHZ4t3qdzoqQsSS4CdkISK3Ne+ZS+Yf8841l+
gVPP77xN3ofFwqDlkJ4a5M3UU9LVJKGfGK1hMamUdfGKfIip8yQnSYmnP6aG7StfU7iWS/ekDmPv
as4td6qRVp/aVXfIYI/di+GMyP0yO+sJNpvOotlqbreMNlKzpYAJ03bm5gyTi6ISparQ+Xpl+LaX
FqxpoFmMz1Ra95hLI2OYYanoW89Nvmii5Nj7/B5Hc0l0P9d/bBL1vH/wGeVG2wQA3mqPmvpWSiba
o2AcBaXS6Ix7U6a48Bs3b1a8DrHG3z3dtgI/N5nWys6IXiHlWTbb7n0ktUzB67+shkdKHE/ld752
Oh1dvTGP6gGQ7B9c7ve3b3umGJbb4Sh5U068T/3d+0Fog2kiYE4SxiWAaZmovUDSzkcYagHzVXtL
RAI36+Wnntw/DuVc4xH8ZnOt93h/AIcG0CTgF4efnV7qYRHMts/goK+D9TCtlqeq9yXt2AvSl5TO
weMW8oY3ICEZJuxNPNsveV8f3pE46Fso3G8oS3JVFNFF5e3SSRkVX6XPPqvu93N3UXuewrUi+hJd
1SZ9eO2dr95pmqo414hvXO2gVE3sJF1oX94prQzGZluehGZt2nwpiQn3JORIJdpxtGJyZcaprnPh
PUuSCVrzXIo5NTCBV0/9jo0e17dPkNTqYeosshb66tCiSP63eOtFgN0NlnvPUovYHMK2jmRMJ98W
L55en/Lt6aPNL8Jnqu/Zq4saeIuOqlXY2FOa65pwEhLuHn82fElsKqKE2sixXpPLJXquCOPNMn9v
0agh0F1D06p3Pcl/g+Whvt4PV25CzqoJQIx+kHBFEDttwG1+nCGhiUtWc9uWpoIpLN2eECGg5UcO
zdpZeMx9Z6xv8bgaJJzi842HqYy8d8dgx2YtiHkqGs3qNWawYruVnRehIIloXNp7o/Qtz2dPCZcx
xt56akw+48GqlhWeUekOIQ+UVZ8KpfSmu/eMnNUzlGspYGx+nT+Xf1WPWOijfchlucM1Nf6CSWWt
/7Wa/dtrMYTQIzhuChiCflmDCJ/4hNDiRYQ/LJyCOdTr7mtuQwNXNRDtaaBzxP75fNorUDwsKXO4
3W1+dS6v6yqDnzzU3DzcR1X2YVZp5oiJIslyWlnEXQgt81MW9sLNJn3fy5xLhPsGdAAhfN6NQBS2
oh3NV0zHLx9Gu7VXv2qvDs/UTbzcfFfvy1Xo0x2yFJu3c7A3Nxk4vu/fVG6zuJ0sfSUAe+Db5lDu
ufHs6D9ELHqZ9Au+iAYyNfxW/g/8jf2f5Zf+D0L6/5+3/7XCA/cyrY/uRfW1GTcZOkvsq/1oWLIx
e/c6pP4Myyd5k9bYfuhy4gXz9gXV7dMDzkdjpKNs9RFuXzzd40feoJ55ezhcjfSM2UTwNiPUI1SW
lEHbz9jDK7fQc57JUdTnV7PC9zPS5WSNk2eKyxYgwcPA5NZ4owtit+K6KlkORmM3+/F9vOYdDx1E
fn0vXVIhPKTjmgj/lIze3fHTlh3Uv6+vGszZbXvct1isc3l8sKLEzM041VrmafegImL17Nhsu52Q
Umn5wgFaWWc8UwmbIwlVcjS1Yvyg9xEhubk9lW6Cv83BBzYHL+q6gopEpyvVnxv1JbBZLOY3mL63
MWNw92khVWc8di1Jk4ZzFI0GHvc1/0wA3l5g3PgxAsiAZ57gncTqvRkRkrNq0MtNzbBkknluFc8L
w9WPmRhhU28Qrb468bFJs/awGoV9rLnJEjwYz94RmrDTesiCidYX/mp+dsYLDom+0hrwz8juAy6d
iVsMGueaiswOVIk7tXVl9B0AL3A5vj3RjvhYKw3wNRnA1lYiUDqMMS1wfepK1f19ZeSk8zrhX41g
f5hRcA11rmlk128IQME6o56x2HeZ4tyec3/cgIGKFubheQcDQzgX/2HDipfwNoi4CKWubbj4oUGS
DS3v6yDCqOEQI4uChm51V8PWD6j8QzqLoxb4PHvO8aEXto7jBgYEd5/rY+SccKm7NDXLuU2R5N6M
ylqvLcHmquBkDn2aex0YJuB3OLA+xLgSz5oaFU6ttFOVUP35+pNZ+lKYBCnYtXMJKjpIu0LhW7KG
HWCxI4W2H7ybx+U5sCbQo1krpguVE054vrhCzPLBUOnpNuxT72pij+bbw03Y3imdYqFgwsElb/Y9
GobUg4CbNF+LGco8lQo1VT5GU5rkEdi0EhMqZ5c9qFk5ce7GfhFXzLQdV8qank1LkL7ENL9DLrWc
ZvpjAKi1bQIQoC308PhIcX+9uWDVLssCKHw6iEVxjsoeYIEHVbxPS1Z/d+tlFpeypSJtX/nEW/EA
477KZ1eNwbhG7bF0XY119G/Rxft9F+1P+tReROJ0hDGrkqhAZSki77Y8NW+sy604CL2vTf3sg2p3
yKOu9/NH7Wyv6Raf85ufkzm1PDeq66+fh3bVf42iwUOHg1cv5aheFs/oCiP8pj4jBhEDoteeG48S
b/DvI8S1YNCcdSjzTdV43b2xbR2rKznNxJN6KijnOaL/fJ4vcNB6yCNWNnntCuSymT0DPj8+9PcN
CiOSMBWKNF/ikOBcVH9hom4W8D7cfNEwUaTL4D9FgLVuBPQIHt0BXbYFv2/XWyONXuMeTOQ521qR
o15Sub32rNeGhjnf1dUl2YFyy0X42pJR+yo8q564Bp5SNGNDXuXP81cZa1h1xbiZQCuHjAD/Q///
Sw3k18T//wD/B7GyIvvfSP6P5P9I/o/k/0j+j5x/gv//avj/H+D/IHYQ0v//xP4/47Jf4Kb+uOYz
o/sJXMYNmrrHulcnD7jSTesNobgo8+ZkMOs7ufxI01taXtupdKnzJl0775W3+6wvW7kvQ3agDxy7
hdVMRZ3qVJftjhJf0Xoro0FfVoja2uNqLcovXU8K4kg0Uh2dTkrT33MPMVH0IZaGC4xK2Okax9m5
DqTKC3wKx3PKSR9039/hVanDpDy75LKtrTlz2CHnRujVkjxqrivY5YWDzHJOnpn2czqVZ87Z0rEP
2k92Ve83V2Ps217N8Fw1d0eEnN1ShJB6XUEbi3RmtSj6k9yiMffh0JzP1ZmjVmhBNrX5TzYyIVrW
pysmVLg+J+9FXZN78zijurbCK1bthHfPddYfxCZPsHmDf3r+22c6vYL/+/I/WY+a5Zc0hg59zW6Z
fToEKi6bFNoj9NWIn0LHtvs6rac3IbpVVq4sw9TJfaf59VyNgLsxPImc/2a0vk7S7nT8NFPy3kco
9uOXOVs16JeVhtoD70bSvnQXZxsmhn0cukUajng96mbrHbFi8haPoiZukSTz6WqoxVEg0Vuz4svw
y35M+CwixuDBZajeFWLH1dv2pfcqGcWW7BeVvt2I0rY6pw7vY06CMPKRwYIHDnXBbrhcjkJVwbVr
LJ+sQH3xNzI6W4ZuTsg/fTin/vjsfgKmj14ujfwnsSq6r+rptUK7tsf287Z7mi2lwl4oxgZAWTcj
uS+IF3IPQyLEnp3yqLNk5iSiHi9cLeUf1ah5qVdLx3AiTGGfWjaOgJDEfp1hW5XwCIOOL+8VVAlY
WwWeEj3f749jomgrYiKsGc5gOYIJbGLwvYDzOW15UBiCVlXvPOVmg9HlKRqpFMBWw6UlXzsfHu2d
8kUWviQ+eEXWcgDyfVMtLtBlc/DmiZMI8XZV8acaa44s7ECREjRNLLwK7g5FwyGDptUH7H6mWkBV
f7yNea9JfpTEeRqWH9d/Xquml4/RD+KvCNSmU0hBZ3ucHBW3y2gmarU/ltybfxLQGjofBCmMuvtW
goGvnlKM4D5H8jp4KCTDlv+I8cTt3m5gwshrNNGsZiAHLzPVncU4bIZ0xVG3vlj5d3sSN51FNo/s
6FbY7GXDHYpOb45hSZ2VUtg9F1xJrSpQEKnJPNmH426D4WZtdgJfRK8fTSJSb+MxsakNIiRPBxAb
UPNniKew0r7Xxxf11Djn9YNX/HE3up2oj3NGy4qu1xUTYPUrkqkIRD4iJL15s+KYK5anv0piLdyk
SMvFLPUpuesgUQ9zjtOSDc94H7ZRnhnPqW+/DL/sehbBjNFPu78eD8wMBv1WfbYM50/4fAdeMHs1
a3ARlLsabi01vRwtG3nZGVPnWFW+1ksTVzWEQ0aGrza0Rajwrbjb8yQoi8+fr6lH3ZpdzoaC7K8a
thD4CpUtg1cFmRp+I/8H/tb+D/qF/yOf//dn5v/SB1f1dDra5drsvfab+BqkbetZ2LK02ZWBMzQL
t+sqHGdX6lXfTCZHWx/GMjyEOToE2BjBEZx0WOzKmjA4gVSCl9mUfFVGoNUY1iTOqtQYw945bLg0
gfpUYWU5p3VfbZR5V53SI2On2uKjRwdpt0tvMfnzB+xc23Pa1MXvGVYXCQZv2UaSN5LrrRrLqV8f
eZ0N5zBkujL3kVTK4ro5CUkeJSMem72/qatXQGxJRccDGFb9dt6/UWVQK7+/OzzNwW4/ETlzWQ3q
rXLrfzscThd1umNfbIdw8nSSI97+mmW29B5cFr2BOPpWI2OwwDP9cp9pUPZDypqGyPot5yMvq+zZ
6x6hbbj3uq1Hq+d05Ep/8E+Pf+INf/vqx/1fBjzyff+frG+6jyEbPwEvLCEUsUtRHhzihb2vOaUA
Sux0OGfrePH2KQb4aN1bHarzNuMpmqsJOFoCTQctm+FhJfQPeTo6XqwO6xyBBZ6payQZtSR/CEug
/PrZrVU8ssBJEluV8lvMJQY9HyZROgUTfoThQ9it8VutyjwZnXS6mEmdR3JH/JkwFwS+rCuM3+0E
UbKMU3fjpuwt+W92TSGnXpmJJXt57TdedTzxyx1tL+ToaOExJo0ZOTMn43pO1TDuGsPGG5yqI4W7
YOiTYby8UaW2YEJ/+e/4f9ICn8f2J/xv6jiub0Bwl1cfo+Rn/D/7F/xv1T82eZvBNrjHE7OkvqtY
1s+LM21IdpLdyp0BIxmnaBuyF3g3iCwyUCh/i2MZLWT+oUBJmPdG3/cEkG+kR+tqttOYPYxhQ9by
ZdRj5eQs0p+FImHHyDl3Uk312TYks3eV7mHpreXx5uppjzR9X44FuBvB84EqWFMBwS1axeyElQQg
zbamKqF/TUi+fCBYpRHbXEVFXpfu9uMphpBoivXRMtosWsvD8vodcslzPKsfE4AM+C3gewJIuiJI
nDbgpvFMQbtLVhNbIYLvoie56asAuqF9+Y3OFGO92LtTn5GvHhsnzFwxaZ3prnflpFxCp7YGWnU2
BYN+0t3m5kHu7xkAtBiInR57v/d7Bgj7ngEwnFVsJBEqHU5LCVPuGhX3tuHpcO37Fff5jgSmkweF
eRS31i8vTqIvWfI4qZWfIhJ3EIO3xKPjgzYQ8pYw/nPyqo56XM8cloXL69A0UYRLFUKMRV/ljkO5
Lph7G8rYKoGQ2gOLIRAaiO2Y9+vDjcfWpxXEUzOTKqV0vkGdMaFphPRK9EZRlEWRAWvSXNEZ9hHq
qU0jycHG9LpAoWuVayjv9wxQj6g8271KvjiD+l6W752uFV6pzDmyzQ9dwywGKKBs6eC3e0ZXn4Xi
YqeC9/bysiyOiT7UT0bkuxnGYTdWJz/s3l1LCW25+Vch0w7DRW8YkkRmgH/Q///rUwB+T/4PZGEF
/sL/mYFI//99/R+Jk5E4GYmTkfr/q9e//6b+g0C/6H8Dkc9//N31H9knRvaJkX3in+ZP1Cf+u/Qf
+E/QfyT/+931H1kmRZZJkWXSP1eZ9Af9/y3qn/8I/wExI5//iOQ/SP6D5D9I/vPP0f9fD//8A/kf
xMaMPP//T8r/yD4Zsk+G7JP9Wfpkf4/+A39z/Wf5pf4jz3//7vkfWSdC1omQdaI/V50IYmBjZ+Jg
Yvyvdv6HHdn/+Z31H3n+B3n+B7mvIfe1/7SvTSD3NZQ/i///i/E/EPL+P5L/If0E6SdIP0EOcpCD
nN9k/g8Ddxs5AKAAAA==
ARCHIVE
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live,crash,bench ./test/... && go test -count=1 ./test/e2e/fixture/ && make build && go test -tags e2e -count=1 -run 'TestE2E/rows/apk-|TestE2E/apk-tamper$|TestMatrixRunsEverySnippet' ./test/e2e/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The apk rows and the tamper check pass and the edge row is skipped (about 90 s on a warm machine, the two Dockerfile builds being the longest); `apk-arm64` is skipped on an amd64 host without emulation, as the other arm64 rows are; `make e2e-quick` and `make e2e` pass. `make e2e-edge` runs the edge row. The live case needs the internet: `go test -tags live -run TestLiveAPK ./test/live/` (about 15 s).

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e/apk_test.go test/e2e/e2e_test.go test/e2e/fixture/apk test/e2e/fixture/apk.go test/e2e/fixture/apk_test.go test/e2e/instance_test.go test/e2e/matrix.yaml test/e2e/matrix_test.go test/e2e/oci_test.go test/e2e/rows_test.go test/live/apk_test.go
git commit -m "test(apk): signed fixture repositories in the Alpine, Wolfi and Chainguard forms and their server, the apk matrix rows and the tamper check, the live case over alpine, wolfi and chainguard, the apk fuzz targets"
```

---

## Rulings made while drafting

| Where | Ruling |
|---|---|
| Upstreams | Alpine and Wolfi (user, 2026-09-25); **Chainguard** added as a third entry when the integration found that today's wolfi-base installs from `apk.cgr.dev/chainguard` (user, 2026-09-26): `wolfi` keeps `packages.wolfi.dev/os`, and each guide rewrites exactly what its image names |
| Verification | approach 1 of the brainstorm (user): the engine gains a format-supplied verifier rather than trusting apk to reject a bad cached file |
| `Settle` | a second engine addition found by the integration: an apk lookup must never fetch an index, so it waits for one being stored instead of reading it through `OpenFile` as apt does |
| Review F1 | a lookup forgets a directory only when the store no longer holds its index; a cancelled wait or a store error keeps it |
| Review F4 | a package without `datahash` is checked on size and `Q1` only, trailing bytes included; no inflation of the data member |
| Review F6 | an older generation is a lookup source only while its table is in the LRU; no parse per index change |
| Review F10 | `apk.cgr.dev` ignores conditional requests; the ttl stays 5 minutes and the cost is stated in the spec (§12, §11) |
| Review F11 | a held package that vanishes between the look and the serve answers 404 once when another upstream's index lists it; apk's retry succeeds |
| Re-review N1–N4 | a pre-serve mark never evicts; a mark is pending until a serve confirms it and is removed whole when taken back; concurrent marks are counted; a store read failure is never remembered as an unreadable index (test only) |
| Execution, Task 3 | both tar readers bound what they read from an entry (`hdr.Size` against the text bound and the inflated member, a `LimitReader`): a sparse entry's fabricated zeros count |
| Execution, Task 5 | a lookup notes and drops only the registry entry it saw (`noteIf`, `dropIf`); an index larger than `apk.index_cache` is remembered and its packages proxied; a waiter leaves with its context; `events.go` stays a copy of apt's until a shared `internal/format` helper (follow-up) |
| Execution, Task 6 | the green command also runs `TestE2E/apk-tamper`; `instance_test.go`'s `configFile` return line is changed, not only added to (a Go concatenation cannot gain a term otherwise; apt did the same) |
| Final review | the unlisted-package event is once per repo per start (spec §12), and `TestServeAPK` checks `/_status` lists an apk repo |
| Demo | the demo keeps apk on its "coming next" line: it has no apk workload, and the demo spec drops a format only when it is both served and has a workload |
