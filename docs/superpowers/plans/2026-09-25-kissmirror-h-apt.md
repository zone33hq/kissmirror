# KissMirror Plan H — apt Pull-Through Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 5 of KissMirror: `apt-get update`, `install`, `source` and `build-dep` on Debian and Ubuntu, in CI jobs and Dockerfiles, go through the mirror to the distribution archives and to the Docker, Microsoft, PostgreSQL, NodeSource and Launchpad PPA repositories; a package file is fetched once and served from disk after; a client never sees an index file that disagrees with the `InRelease` it was served, so an archive push never produces "Hash Sum mismatch" behind the mirror.

**Architecture:** A new format, `internal/format/apt`, sorts every path into five classes (release, index, package, other, listing). `InRelease` and `Release` are revalidated pages that the format parses into an in-memory registry of each suite's hash table, keeping the last two generations; every other file under `dists/<suite>/` is served as the immutable, sha256-verified object that table names (`…/by-hash/SHA256/<hex>`), so a plain path and its by-hash name are one stored object. A package file is verified against the sha256 of a `Packages` or `Sources` index the mirror holds, found through a bounded LRU of parsed indexes; a file no held index lists is proxied, never stored. Two read-only engine entry points make this possible: `Engine.OpenFile` (a verified fill whose bytes the format can read) and `Engine.Held` (one stat, no side effect). Configuration gains `format: apt`, ten presets and `apt.index_cache`; guides cover eight environments; a committed, signed fixture archive drives seventeen matrix rows, and a live case installs through all ten repos.

**Tech Stack:** Go 1.26; **no new module dependency**: xz decoding (apt fetches `Packages.xz` first, and the standard library has no xz decoder) is `internal/xz`, a vendored copy of `github.com/xi2/xz` (public domain, a port of XZ Embedded) with a two-line patch; `gopkg.in/yaml.v3` and `modernc.org/sqlite` as before. The fixture archive is built by `gen.sh` with `dpkg-deb`, `dpkg-scanpackages`, `dpkg-scansources`, `apt-ftparchive` and `gpg` in a pinned Debian container; its output is committed.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-apt-design.md`, with its §15 (the amendments made by the drafting and the review, authoritative where the sections above it differ). It extends the step-1 spec (store, engine, upstream client, guides §11.7, matrix §13.1) and the OCI spec (aliases §4.4), and is amended by `2026-09-25-kissmirror-defaults-first-run-design.md` (§7, §8: the ten repos are catalogue entries).

**Base and landing:** drafted against `0a28283`, re-verified against `16c2be3`, executed on the branch `worktree-plan-h-apt`, then rebased onto `7985ec3` (main with Plan G, npm) and verified again task by task against it: the blocks below are the rebased code. By the user's decision of 2026-09-25 it merges before the defaults-first-run step, which adds the ten apt catalogue entries (the footer gives them).

**How this plan was made:** as Plans B to G: the code was written and tested first in a scratch copy, by three drafting agents in parallel (the engine and the configuration; the format; the signed fixture archive), merged, integrated by a fourth against the real apt clients of the matrix and the ten live repos, reviewed whole with a live probe against deb.debian.org, archive.ubuntu.com and download.docker.com, fixed in one wave, re-reviewed on the fixes and fixed once more, verified task by task on a clean checkout (each task's tests fail before its code and pass after; the end state equals the draft), race-run on macOS and on Linux as root and as uid 1000, and only then assembled: every code block below is a tested file, byte for byte, and the fixture archive is one base64 block of the tested files.

**How it was executed:** subagent-driven on the branch `worktree-plan-h-apt` from `16c2be3`: Haiku implementers transcribed each task byte for byte, Sonnet and Opus reviewers gated each task, and an Opus final review probed the binary live against deb.debian.org, archive.ubuntu.com, security.ubuntu.com and packages.microsoft.com. The task reviews found plan defects that the drafting had missed, all in the handling of crafted input and in the lookup's cost; they were fixed on the branch (Task 3 in four rounds, Task 5 in one, then one final wave), and this document was re-assembled from the branch afterwards, so its blocks are the executed code. The footer lists every ruling.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new module dependency**: `go.mod` and `go.sum` stay as they are. xz is decoded by `internal/xz` (Task 3), the upstream `github.com/xi2/xz` at `v0.0.0-20171230120015-48954b6210f8` copied as it is except five files; it is updated by hand, never by `go get`.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/cache` or `internal/format/apt` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests** (fake clocks, `eventually`).
- **The consistency rule** (apt spec §2, §4.3, §15): an index file is always served as the object whose sha256 the suite's release file names, looked up in the registry of the release file the format last served or read (the last two generations for by-hash names); `Engine.Page` only when the registry has nothing for the suite. Never serve an index on a timer.
- **Nothing unverified is stored.** Index files are verified against the release file's sha256; package files against a held `Packages`/`Sources` index; a package no held index lists is proxied with `ServePassthrough`. Signatures are never verified or rewritten by the mirror; clients verify them.
- **Listings are never stored**, with or without the trailing slash: a path ending in `/`, `<root>dists`, `<root>dists/<suite>`, every non-package path under a `pool` segment, and any other-class path whose last segment has no `.` (a repo root) (apt spec §15, §4.1).
- **Read-only.** Any method other than `GET` and `HEAD` answers 405 with `Allow: GET, HEAD`.
- `names` on an apt upstream fails the load; several upstreams in one apt repo are an ordered failover; `file_hosts` is allowed.
- Events are bounded: `unlisted` once per repo per start, `nosha256`/`unparsed` once per repo and suite, an unreadable index once per index, `Valid-Until` once per suite per day.
- Errors are prefixed with the package name (`apt: …`, `cache: …`); configuration errors keep the key-name convention (`apt.index_cache: …`). Comments say why, in full sentences, with spec references (`apt spec §x`); English; no em-dashes.
- Commit after every task with a conventional-commit message.
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. YAML, templates, `go.mod` and `go.sum` follow the same rule. The fixture archive is unpacked from its block, never regenerated.

## Review Focus

- **A bare directory URL** (`/debian/pool/main/z/zsh`, `/docker-ce/debian/dists`) typed into a browser or hit by a crawler must be a pass-through listing, never a stored object: stored, it sits at the parent key of the whole archive and every later fill fails. Pinned by `TestDirectoriesAreListings` and the listing rows of `TestClassify` (Task 5, Task 3).
- **An archive push between a client's `InRelease` and its index requests**, by plain path or by SHA256 or SHA512 by-hash name, and after the mirror's own copy went stale: the client gets the bytes its release file named. Pinned by `TestAClientGetsTheIndexItsInReleaseNamed` and `TestByHashNamesOfThePreviousGeneration` (Task 5); the `apt-push` row covers the push between two containers (Task 7).
- **A client whose lists did not come through the mirror** (an image with baked lists, the first install after a restart, or random names from anyone): its packages are proxied, nothing unverified is stored, no index that no client was served is fetched for the lookup, a repeated unlisted path does no lookup work until a suite changes, and one event per repo says so. Pinned by `TestAnUnlistedFileIsProxiedNotStored` and the final review's lookup tests (Task 5).
- **A huge or hostile index** from a configured host, including over the plain-HTTP Ubuntu upstreams: parsing stops at the `apt.index_cache` budget; a `Sources` stanza keeps at most 256 files; decompressed text is capped at 16 × the budget; an index whose compressed bytes run more than 1 MiB ahead of its text is unreadable; an xz dictionary above 64 MiB is refused before it is allocated, and xz filter state is reused per block. Pinned by `TestAnIndexPastTheBoundIsReadNoFurther`, `TestParseSourcesBoundsTheFilesOfAStanza`, `TestDecompressRefusesAHugeXZDictionary`, `TestDecompressRefusesADesyncedXZChunk`, `TestDecompressAllocatesOneDictionaryPerReader`, `TestDecompressRefusesCompressedBytesThatOutrunTheText`, `TestDecompressReusesFilterStatesPerBlock` and the fuzzers (Tasks 3 and 5).
- **The guides' `sed` on real sources files**: `debian` must not swallow `debian-security`, Ubuntu country mirrors and ports are rewritten, and the restore line gives back the original files. Pinned by the rewrite tables of `guides_test.go` (Task 4) and by every distribution row of the matrix, which runs the snippet verbatim (Task 7).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/cache/open_test.go                              Task 1
internal/cache/open.go                                   Task 1
internal/config/apt_test.go                              Task 2
internal/config/resolve_test.go                          (replaced) Task 2
internal/config/oci_test.go                              (replaced) Task 2
internal/config/config.go                                (replaced) Task 2
internal/config/apt.go                                   Task 2
internal/config/raw.go                                   (replaced) Task 2
internal/config/resolve.go                               (replaced) Task 2
internal/config/show.go                                  (replaced) Task 2
internal/config/defaults.yaml                            (replaced) Task 2
internal/format/format.go                                (replaced) Task 2
internal/format/apt/archive_test.go                      Task 3
internal/format/apt/paths_test.go                        Task 3
internal/format/apt/release_test.go                      Task 3
internal/format/apt/index_test.go                        Task 3
internal/xz/README.md                                    Task 3
internal/xz/dec_stream.go                                Task 3
internal/xz/doc.go                                       Task 3
internal/xz/example_test.go                              Task 3
internal/xz/reader_test.go                               Task 3
internal/format/apt/paths.go                             Task 3
internal/format/apt/release.go                           Task 3
internal/format/apt/index.go                             Task 3
internal/format/apt/guides_test.go                       Task 4
internal/format/apt/guides.go                            Task 4
internal/format/apt/guides/common.tmpl                   Task 4
internal/format/apt/guides/debian.tmpl                   Task 4
internal/format/apt/guides/docker-ce.tmpl                Task 4
internal/format/apt/guides/dockerfile.tmpl               Task 4
internal/format/apt/guides/microsoft.tmpl                Task 4
internal/format/apt/guides/nodesource.tmpl               Task 4
internal/format/apt/guides/postgresql.tmpl               Task 4
internal/format/apt/guides/ppa.tmpl                      Task 4
internal/format/apt/guides/ubuntu.tmpl                   Task 4
internal/format/apt/harness_test.go                      Task 5
internal/format/apt/handler_test.go                      Task 5
internal/format/apt/index_serve_test.go                  Task 5
internal/format/apt/lookup_test.go                       Task 5
internal/format/apt/package_test.go                      Task 5
internal/format/apt/package.go                           Task 5
internal/format/apt/lookup.go                            Task 5
internal/format/apt/handler.go                           Task 5
internal/format/apt/events.go                            Task 5
cmd/kissmirror/serve_apt_test.go                         Task 6
cmd/kissmirror/formats.go                                (replaced) Task 6
cmd/kissmirror/serve_cmd.go                              (replaced) Task 6
test/e2e/fixture/apt_test.go                             Task 7
test/e2e/fixture/oci_test.go                             (replaced) Task 7
test/e2e/fixture/apt/gen.sh                              Task 7
test/e2e/fixture/apt.go                                  Task 7
test/e2e/fixture/oci.go                                  (replaced) Task 7
test/e2e/fixture/oci_image.go                            (replaced) Task 7
test/e2e/apt_test.go                                     Task 7
test/e2e/e2e_test.go                                     (replaced) Task 7
test/e2e/instance_test.go                                (replaced) Task 7
test/e2e/matrix.yaml                                     (replaced) Task 7
test/e2e/matrix_test.go                                  (replaced) Task 7
test/e2e/oci_test.go                                     (replaced) Task 7
test/e2e/rows_test.go                                    (replaced) Task 7
test/live/apt_test.go                                    Task 7
test/live/live_test.go                                   (replaced) Task 7
Makefile                                                 (replaced) Task 7
test/e2e/fixture/apt/{g1,g2,test-key.*}                  Task 7
```

---

### Task 1: Engine: OpenFile and Held

Two read-only entry points into the cache engine, in a new file so that nothing existing changes (apt spec §15, §2). `OpenFile` returns a held immutable file, or runs the same verified fill `ServeFile` runs (joining a fill already in flight, checking the hash, committing) and returns the stored object: the apt format needs to read held `Packages` and `Sources` indexes, and until now a format could only serve a file, never read it. `Held` is one stat with no access stamp, so the format can tell a package hit from a miss without a side effect. `ErrUnavailable` says the engine cannot hold a file now (low disk, an unstorable key, a local failure during the fill); the format then proxies the package file.

**Files:**
- Create: `internal/cache/open.go`
- Test: `internal/cache/open_test.go`

**Interfaces:**
- Consumes: `FileRequest` (its `Resolve`, `Package`, `Key`, `Kind`, `Upstream`, `Repo`), the fill machinery of `file.go`/`fill.go` (`startFill`, `waitDone`, `cannotStore`), `Denied`, `Candidate`, `ErrNotFound`, `ErrDenied`.
- Produces: `var ErrUnavailable = errors.New("cache: cannot hold the file now")`; `func (e *Engine) OpenFile(ctx context.Context, q FileRequest) (store.Object, *store.Meta, error)` (errors: `ErrDenied` before Resolve; Resolve's own error; `ErrUnavailable`-wrapped; `ErrNotFound` on 404/410; any other error for an upstream failure or a hash mismatch; `ctx.Err()` when the caller leaves, the fill carrying on); `func (e *Engine) Held(ctx context.Context, id store.ID) bool`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/open_test.go`:

```go
package cache

import (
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

// indexID is the object the OpenFile tests open: an apt index, which the
// format parses before it answers (apt spec §4.4).
var indexID = store.ID{Repo: "tools", Upstream: "up", Key: "files/pkg/Packages.xz"}

// openRequest is the FileRequest of an apt index held at /files/Packages.xz
// upstream, verified against want, written as Resolve writes it
// ("sha256:<hex>", or "" for no check; npm spec §4.4). resolved counts the
// calls to Resolve.
func openRequest(g *rig, want string, resolved *atomic.Int32) FileRequest {
	up := g.upstream("up")
	return FileRequest{
		Repo: g.repo, Upstream: up, Key: indexID.Key, Kind: store.KindFile, Package: "pkg",
		Resolve: func(context.Context) (string, string, error) {
			resolved.Add(1)
			return up.URL + "files/Packages.xz", want, nil
		},
	}
}

// readAll reads and closes an object that OpenFile returned.
func readAll(t *testing.T, obj store.Object) string {
	t.Helper()
	defer obj.Close()
	b, err := io.ReadAll(obj)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// gate returns a channel an upstream handler waits on and the function that
// opens it. A test that fails before it opens the gate must not leave the
// handler waiting: the upstream's Close would wait for it for ever.
func gate(t *testing.T) (<-chan struct{}, func()) {
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	return release, free
}

// A miss runs the verified fill and returns the stored object; the next call
// is a hit that never resolves.
func TestOpenFileMissThenHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("Package: km-hello\n", 5000)
	g.ups["up"].serve("/files/Packages.xz", body)
	var resolved atomic.Int32

	obj, m, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), &resolved))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body {
		t.Fatalf("the object reads %d bytes, want %d", len(got), len(body))
	}
	if m.SHA256 != sum(body) || m.Verified != "sha256" || m.Size != int64(len(body)) || m.Kind != store.KindFile || m.Name != "pkg" {
		t.Errorf("meta %+v", m)
	}
	if !g.held(indexID) {
		t.Fatal("the fill must be committed")
	}

	obj, _, err = g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), &resolved))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body {
		t.Fatal("the hit reads other bytes")
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if n := resolved.Load(); n != 1 {
		t.Errorf("resolved %d times: a hit must never resolve", n)
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 1 || stamps[0].Hits != 2 {
		t.Errorf("an opened file is a used file, for cleanup: %+v", stamps)
	}
}

// A client of ServeFile and a caller of OpenFile asking at once share one
// download.
func TestOpenFileJoinsAServeFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	half := strings.Repeat("x", 64<<10)
	release, free := gate(t)
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, half)
	})
	served := make(chan string, 1)
	go func() {
		_, body, _ := g.get("/file/up/Packages.xz")
		served <- body
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/Packages.xz") == 1 })

	type opened struct {
		body string
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "", new(atomic.Int32)))
		if err != nil {
			done <- opened{err: err}
			return
		}
		b, err := io.ReadAll(obj)
		obj.Close()
		done <- opened{string(b), err}
	}()
	eventually(t, "OpenFile to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[indexID]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()
	if got := <-done; got.err != nil || got.body != half+half {
		t.Fatalf("OpenFile: %d bytes, %v", len(got.body), got.err)
	}
	if body := <-served; body != half+half {
		t.Fatalf("ServeFile: %d bytes", len(body))
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 1 {
		t.Errorf("%d downloads, want one", n)
	}
}

// Bytes that do not match the hash are an error, and nothing is stored.
func TestOpenFileHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/Packages.xz", "not what InRelease named")
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum("what InRelease named"), new(atomic.Int32)))
	if err == nil {
		obj.Close()
		t.Fatal("a hash mismatch must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "hash mismatch") {
		t.Errorf("err %v: a mismatch is an upstream failure", err)
	}
	if g.held(indexID) {
		t.Error("a mismatch must never enter the store")
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("a mismatch is counted: %v", n)
	}
}

// A hash that does not read, such as a bare hex with no algorithm, fetches
// nothing, as in serveFile: bytes nothing could check are never stored
// (npm spec §4.4).
func TestOpenFileUnreadableHash(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "Package: km-hello\n"
	g.ups["up"].serve("/files/Packages.xz", body)
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, sum(body), new(atomic.Int32)))
	if err == nil {
		obj.Close()
		t.Fatal("a hash that does not read must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable) {
		t.Errorf("err %v: an unreadable hash is a failure", err)
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 0 {
		t.Errorf("%d downloads, want none", n)
	}
	if g.held(indexID) {
		t.Error("nothing may enter the store")
	}
}

// The answers that are not bytes: a 404 or a 410 upstream, a Resolve that
// says not found, the deny list, a pin, an upstream that fails.
func TestOpenFileErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var resolved atomic.Int32

	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 upstream: %v", err)
	}
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	g.settle()
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrNotFound) {
		t.Errorf("410 upstream: %v", err)
	}

	q := openRequest(g, "", &resolved)
	q.Resolve = func(context.Context) (string, string, error) { return "", "", ErrNotFound }
	if _, _, err := g.eng.OpenFile(ctx, q); !errors.Is(err, ErrNotFound) {
		t.Errorf("Resolve said not found: %v", err)
	}

	g.repo.Deny = []string{"Packages.xz"}
	before := resolved.Load()
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("the file name is denied: %v", err)
	}
	g.repo.Deny = []string{"pkg"}
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("the package is denied: %v", err)
	}
	g.repo.Deny = nil
	g.upstream("up").Names = []string{"other-*"}
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("an upstream pinned to other names: %v", err)
	}
	g.upstream("up").Names = nil
	if resolved.Load() != before {
		t.Error("a refused open must not resolve")
	}

	g.ups["up"].setDown(true)
	g.settle()
	_, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved))
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable) {
		t.Errorf("an upstream that fails: %v", err)
	}
	if g.held(indexID) {
		t.Error("nothing is stored")
	}
}

// When the engine cannot keep the file — a nearly full disk, a path found
// impossible to store, a store that fails — the open says so with
// ErrUnavailable, and the format proxies instead.
func TestOpenFileCannotHold(t *testing.T) {
	body := "Package: km-hello\n"
	for name, setup := range map[string]func(g *rig){
		"low disk":       func(g *rig) { g.eng.SetLowDisk(true) },
		"unstorable":     func(g *rig) { g.eng.unstorable.Put("tools", "up", indexID.Key, g.clock.now()) },
		"the disk fills": func(g *rig) { g.eng.store = fullStore{g.eng.store} },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			g.ups["up"].serve("/files/Packages.xz", body)
			setup(g)
			obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), new(atomic.Int32)))
			if !errors.Is(err, ErrUnavailable) {
				if obj != nil {
					obj.Close()
				}
				t.Fatalf("err %v, want ErrUnavailable", err)
			}
			if g.held(indexID) {
				t.Error("nothing is stored")
			}
		})
	}
}

// A caller that leaves stops waiting; the fill goes on for the others.
func TestOpenFileCallerLeaves(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release, free := gate(t)
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first, ")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "second")
	})
	cctx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() {
		_, _, err := g.eng.OpenFile(cctx, openRequest(g, "", new(atomic.Int32)))
		errc <- err
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/Packages.xz") == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	free()
	eventually(t, "the fill to finish without its caller", func() bool { return g.held(indexID) })
}

// Held says whether the store holds a file, and does nothing else: no
// upstream is asked, no access stamp is recorded (the serve that follows
// records the one of a hit), and a file that is not there stays absent.
func TestHeld(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "Package: km-hello\n"
	g.ups["up"].serve("/files/Packages.xz", body)

	if g.eng.Held(ctx, indexID) {
		t.Fatal("nothing is held yet")
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 0 {
		t.Errorf("Held asked the upstream %d times", n)
	}
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), new(atomic.Int32)))
	if err != nil {
		t.Fatal(err)
	}
	obj.Close()
	g.eng.Stamps().Drain()

	if !g.eng.Held(ctx, indexID) {
		t.Fatal("a stored file is held")
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 0 {
		t.Errorf("Held records no access stamp: %+v", stamps)
	}
	other := store.ID{Repo: indexID.Repo, Upstream: "other", Key: indexID.Key}
	if g.eng.Held(ctx, other) {
		t.Error("a file is held under its own upstream only")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: build failure: `g.eng.OpenFile undefined (type *Engine has no field or method OpenFile)`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/open.go`:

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
// Resolve that does not read as "<algo>:<hex>", which fetches nothing.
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
	var rawurl string
	var want expected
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
			if rawurl, hash, err = q.Resolve(ctx); err != nil {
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
			client: c, url: rawurl, want: want,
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache/open.go internal/cache/open_test.go
git commit -m "feat(cache): OpenFile, a verified fill whose bytes a format can read, and Held, a stat with no side effect (apt spec §15)"
```

---

### Task 2: Configuration: format apt, the ten presets, apt.index_cache

`format: apt` is accepted, with a default `ttl` of 5 minutes (apt spec §5.2). The ten presets of §5.1 go into the embedded defaults; the ten built-in repos do **not** (they become catalogue entries at the rebase, see the footer). The top-level `apt:` block has one key, `index_cache`, a size, default `64MiB`, refused when it does not parse or is not positive, with messages that name the key. `names` on an apt upstream fails the load (§15, §5.3); `file_hosts` is allowed on apt upstreams as on pypi ones. `config show` always writes the `apt:` block, like `oci:` and `admin_ui:`, so that a reload of its output never falls back to a later default. `format.Deps` gains `Config`, for the format-wide settings a format reads at start.

**Files:**
- Replace: `internal/config/config.go`
- Create: `internal/config/apt.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Replace: `internal/format/format.go`
- Test: `internal/config/apt_test.go`
- Test: `internal/config/resolve_test.go` (replace)
- Test: `internal/config/oci_test.go` (replace)

**Interfaces:**
- Consumes: `Size` and its parser (`units.go`), `resolveRepo`, `resolveUpstream`, the `showDoc` of `show.go`.
- Produces: `const FormatAPT = "apt"`; `Config.APT APT`; `type APT struct{ IndexCache Size }`; `const DefaultAPTIndexCache = Size(64 << 20)`; `defaultTTL[FormatAPT] = 5m`; the ten presets `deb.debian.org`, `deb.debian.org-security`, `archive.ubuntu.com`, `security.ubuntu.com`, `ports.ubuntu.com`, `download.docker.com`, `packages.microsoft.com`, `apt.postgresql.org`, `deb.nodesource.com`, `ppa.launchpadcontent.net`; `format.Deps.Config *config.Config` (nil in `client-config`).

- [ ] **Step 1: Write the failing tests**

Create `internal/config/apt_test.go`:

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

// The ten apt presets of the apt spec §5.1, each one in an apt repo of the
// user's own, and the default index cache.
func TestAPTPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nbuiltin_repos: false\nrepos:\n")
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
		{"file_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", "file_hosts only applies to pypi, npm and apt repos"},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm" or "apt", not "maven"`},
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
		"data: /d\nbuiltin_repos: false\napt: { index_cache: 3MiB }\n": "apt:\n  index_cache: 3MiB\n",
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
	cfg, err := loadString(t, "data: /d\nbuiltin_repos: false\nrepos: { ubuntu: { format: apt, upstreams: [ { preset: archive.ubuntu.com } ] } }\n", nil)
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
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm" or "apt"`},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm" or "apt"`},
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
		{"file_hosts on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, file_hosts: [cdn] } ] } }\n", "file_hosts only applies to pypi, npm and apt repos"},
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

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./internal/format/`
Expected: build failure: `undefined: FormatAPT` and `cfg.APT undefined`.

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
	FormatAPT  = "apt"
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
	// APT holds the format-wide settings of the apt spec §5.2.
	APT APT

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

Create `internal/config/apt.go`:

```go
package config

import (
	"errors"
	"fmt"
)

// DefaultAPTIndexCache is apt.index_cache when the file does not set it
// (apt spec §5.2).
const DefaultAPTIndexCache = Size(64 << 20)

// APT holds the format-wide settings of the apt spec §5.2.
type APT struct {
	// IndexCache bounds the parsed Packages and Sources lookups kept in
	// memory (apt spec §4.4), counted as the bytes of their entries: the
	// process takes two to three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawAPT is the `apt` block as written. The size is decoded as text and
// parsed in resolveAPT, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawAPT struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveAPT checks the `apt` block (apt spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveAPT(raw rawAPT) (APT, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return APT{}, fmt.Errorf("apt.index_cache: %w", err)
	case size <= 0:
		return APT{}, errors.New("apt.index_cache: must be positive (the memory kept for parsed Packages and Sources indexes, such as 64MiB)")
	}
	return APT{IndexCache: size}, nil
}

// checkAPTNames refuses names on an upstream of an apt repo (apt spec §5.3,
// as amended by Plan H). What pins would match is the suite, and a suite
// pinned to a private upstream would still share its package paths, its
// pool and its keys with the public archive of the same repo; one repo per
// archive says the same thing with nothing to get wrong. Several upstreams
// of one apt repo are an ordered failover.
func checkAPTNames(where, format string, names []string) error {
	if format == FormatAPT && len(names) > 0 {
		return fmt.Errorf("%s.names: apt repos take no names; give a private archive a repo of its own", where)
	}
	return nil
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
	APT            rawAPT               `yaml:"apt"`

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
	// apt revalidates only its release files (InRelease) and the files
	// beside the archive; everything under InRelease is content-addressed
	// (apt spec §5.2).
	FormatAPT: {D: 5 * time.Minute},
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
	if cfg.APT, err = resolveAPT(raw.APT); err != nil {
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
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, rr.Format)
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
	// host too (apt spec §5.2). The egress fence needs the list for all.
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM && format != FormatAPT {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi, npm and apt repos", where)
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
	BuiltinRepos  bool     `yaml:"builtin_repos"`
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
		APT: c.APT,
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

# The memory kept for the Packages and Sources indexes a package lookup has
# parsed (apt spec §4.4, §5.2), counted as the bytes of their entries, a
# path and a hash each: about 400 000 entries. The process takes two to three
# times that. An index larger than the whole of it is read up to it only, and
# the files it lists past that point are proxied, not cached.
apt:
  index_cache: 64MiB
```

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
	// Config is the resolved configuration, for the format-wide settings
	// a format reads at start (apt.index_cache); nil in client-config.
	Config *config.Config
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./internal/format/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/apt.go internal/config/apt_test.go internal/config/config.go internal/config/defaults.yaml internal/config/oci_test.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/show.go internal/format/format.go
git commit -m "feat(config): format apt, its ten presets, apt.index_cache, names refused and file_hosts allowed on apt upstreams, show writes apt; format.Deps.Config"
```

---

### Task 3: Format apt: path classes, the parsers and the vendored xz decoder

The pure parts of the format, with no engine in sight. `classify` sorts a path into release, index, package, other or listing and splits it into root, suite and the path relative to `dists/<suite>/` (apt spec §4.1 as amended in §15: bare directories are listings; a `.tar.*` under a suite is an index unless it is under Docker's `dists/<suite>/pool/`). `parseInRelease` strips the clearsign framing and dash-escaping without verifying anything and reads `SHA256`, `SHA512`, `Acquire-By-Hash`, `Valid-Until`, `Suite` and `Codename`; `parseRelease` is the same without the framing. `parseIndex` streams `Packages` and `Sources` stanzas from xz, gz or plain input into (path, sha256) pairs and stops when its callback says so, which is how the `apt.index_cache` budget bounds a hostile index. `engineHash` is the one place the sha256 is handed to the engine, so Plan G's `"<algo>:<hex>"` contract is a one-line change.

The mirror parses indexes before any client has checked a signature, and three of the presets are plain HTTP, so the parser is bounded against a crafted file (apt spec §15): lines of 64 KiB, at most 256 files per `Sources` stanza, and a compressed-versus-text guard (an index whose compressed bytes run more than 1 MiB ahead of its text is unreadable), for xz and gz alike. xz is decoded by `internal/xz`, a vendored copy of `github.com/xi2/xz` (public domain, a port of XZ Embedded): it refuses a dictionary above the 64 MiB ceiling before allocating it, keeps one dictionary per reader and enforces every chunk's declared size. The vendored copy carries one two-line patch, in `decBlockHeader`, so that the filter states are reused from block to block instead of accumulating for the whole stream. Two other decoders were tried during execution and failed against crafted files (the footer's rulings).

**Files:**
- Replace: `internal/xz/README.md`
- Replace: `internal/xz/dec_stream.go`
- Replace: `internal/xz/doc.go`
- Replace: `internal/xz/example_test.go`
- Replace: `internal/xz/reader_test.go`
- Create: `internal/format/apt/paths.go`
- Create: `internal/format/apt/release.go`
- Create: `internal/format/apt/index.go`
- Test: `internal/format/apt/archive_test.go`
- Test: `internal/format/apt/paths_test.go`
- Test: `internal/format/apt/release_test.go`
- Test: `internal/format/apt/index_test.go`

**Interfaces:**
- Consumes: `store.ValidateKey`; `internal/xz` (`xz.NewReader(r io.Reader, dictMax uint32)`), vendored in this task.
- Produces (unexported, used by Tasks 4 and 5): `classify(p string) location` with `location{path, class, root, suite, rel}` and the classes `classRelease`, `classIndex`, `classPackage`, `classOther`, `classListing`; `isPackageFile`, `isBinaryPackage`, `packageArch`, `byHash(rel) (dir, algo, hex, ok)`, `indexKey(root, suite, dir, hex)`, `dirOf`, `lastSegment`, `escapePath`, `engineHash(hex)`, `contentType(location)`, `compressionType(name)`; `parseInRelease`, `parseRelease` → `*releaseFile{Suite, Codename string; AcquireByHash bool; ValidUntil time.Time; SHA256 map[string]fileHash; SHA512 map[string]string}`; `parseIndex(r, kind, add func(p string, sum [32]byte) bool) error`, `decompress(r, ext)`, `splitCompression(p)`, `readableCompressions`. Test helpers `clearsign` and `compress` in `archive_test.go`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apt/archive_test.go`:

```go
package apt

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"hash/crc64"
	"io"
	"strings"
)

// The helpers that build archive files in memory: the parsers' tests and
// the format's fake upstream both use them.

// clearsign wraps a text the way gpg --clearsign does, with a fake
// signature, dash-escaping the lines that start with "-".
func clearsign(text string, crlf bool) string {
	var b strings.Builder
	b.WriteString(beginSigned + "\nHash: SHA512\n\n")
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(line, "-") {
			b.WriteString("- ")
		}
		b.WriteString(line)
	}
	b.WriteString(beginSignature + "\n\niHUEARYKAB0WIQRmYWtlIHNpZ25hdHVyZSBmb3IgdGVzdHMAAAA=\n=fake\n-----END PGP SIGNATURE-----\n")
	if crlf {
		return strings.ReplaceAll(b.String(), "\n", "\r\n")
	}
	return b.String()
}

func compress(text, ext string) string {
	var b bytes.Buffer
	switch ext {
	case ".gz":
		w := gzip.NewWriter(&b)
		io.WriteString(w, text)
		w.Close()
	case ".xz":
		// One block, the 8 MiB dictionary of Debian's indexes (code 22), a
		// CRC64 like xz's default; an empty text is a stream of no blocks,
		// as xz writes it.
		if text == "" {
			return string(xzFile(xzCheckCRC64))
		}
		return string(xzFile(xzCheckCRC64, storedBlock(text, 22)))
	default:
		return text
	}
	return b.String()
}

// The xz files of the tests are built by hand (the xz file format, 1.2.1),
// so that no xz writer is a dependency of the module and so that a header
// can say what no writer would. An LZMA2 stream of uncompressed chunks is
// valid xz; real compressed chunks come from fixtures made with the xz
// command.

// xzBlock is one block of an xz stream: the dictionary size code its LZMA2
// filter declares, its LZMA2 data with the end marker, and the text that
// data decodes to (for the check and the index). deltas is how many delta
// filters (distance 1, which change nothing in the data they are given
// here) come before the LZMA2 filter, at most three.
type xzBlock struct {
	dictCode byte
	data     []byte
	text     string
	deltas   int
}

// storedBlock holds a text as uncompressed LZMA2 chunks of at most 64 KiB,
// the first of which resets the dictionary.
func storedBlock(text string, dictCode byte) xzBlock {
	var data []byte
	control := byte(1)
	for rest := text; len(rest) > 0; control = 2 {
		n := min(len(rest), 1<<16)
		data = append(data, control, byte((n-1)>>8), byte(n-1))
		data = append(data, rest[:n]...)
		rest = rest[n:]
	}
	return xzBlock{dictCode: dictCode, data: append(data, 0), text: text}
}

// The check IDs of the stream flags.
const (
	xzCheckNone   = 0
	xzCheckCRC32  = 1
	xzCheckCRC64  = 4
	xzCheckSHA256 = 10
)

// xzCheck is a block's check of its text.
func xzCheck(id byte, text string) []byte {
	switch id {
	case xzCheckCRC32:
		return binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte(text)))
	case xzCheckCRC64:
		return binary.LittleEndian.AppendUint64(nil, crc64.Checksum([]byte(text), crc64.MakeTable(crc64.ECMA)))
	case xzCheckSHA256:
		s := sha256.Sum256([]byte(text))
		return s[:]
	}
	return nil
}

// xzFile builds one xz stream of the blocks given, each checked with check.
func xzFile(check byte, blocks ...xzBlock) []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	flags := []byte{0, check}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	index := []byte{0}
	index = binary.AppendUvarint(index, uint64(len(blocks)))
	for _, b := range blocks {
		header := []byte{0, byte(b.deltas)}
		for range b.deltas {
			header = append(header, 0x03, 1, 0)
		}
		header = append(header, 0x21, 1, b.dictCode)
		for (len(header)+4)%4 != 0 {
			header = append(header, 0)
		}
		header[0] = byte((len(header)+4)/4 - 1)
		header = append(header, le32(crc32.ChecksumIEEE(header))...)
		sum := xzCheck(check, b.text)
		index = binary.AppendUvarint(index, uint64(len(header)+len(b.data)+len(sum)))
		index = binary.AppendUvarint(index, uint64(len(b.text)))
		out = append(out, header...)
		out = append(out, pad(append([]byte(nil), b.data...))...)
		out = append(out, sum...)
	}
	index = pad(index)
	index = append(index, le32(crc32.ChecksumIEEE(index))...)
	out = append(out, index...)
	back := append(le32(uint32(len(index)/4-1)), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(back))...)
	out = append(out, back...)
	return append(out, "YZ"...)
}

// xzStream is one stream of one stored block per text, each declaring the
// dictionary size code given; no check.
func xzStream(texts []string, dictCodes []byte) []byte {
	blocks := make([]xzBlock, len(texts))
	for i, text := range texts {
		blocks[i] = storedBlock(text, dictCodes[i])
	}
	return xzFile(xzCheckNone, blocks...)
}

// deltaBlocks is one stream of k empty blocks, each with three delta filters
// before its LZMA2 (the re-review's probe): 26 bytes a block, its index
// entry included, that decode to nothing (upstream xi2/xz kept a delta
// filter's state for each filter of each block for as long as the stream
// lasted; internal/xz reuses them).
func deltaBlocks(k int) []byte {
	blocks := make([]xzBlock, k)
	for i := range blocks {
		blocks[i] = storedBlock("", 0)
		blocks[i].deltas = 3
	}
	return xzFile(xzCheckNone, blocks...)
}
```

Create `internal/format/apt/paths_test.go`:

```go
package apt

import "testing"

// TestClassify runs the classes of §4.1 over every layout of §5.1: the path
// is what follows the repo prefix, as the client of each preset asks for it.
func TestClassify(t *testing.T) {
	h := "0a" + hexA[2:]
	for _, c := range []struct {
		path             string
		class            class
		root, suite, rel string
	}{
		// debian, debian-security, ubuntu, ubuntu-ports, postgresql: an
		// archive root.
		{"dists/bookworm/InRelease", classRelease, "", "bookworm", "InRelease"},
		{"dists/bookworm/Release", classRelease, "", "bookworm", "Release"},
		{"dists/bookworm/Release.gpg", classRelease, "", "bookworm", "Release.gpg"},
		{"dists/bookworm/main/binary-amd64/Packages.xz", classIndex, "", "bookworm", "main/binary-amd64/Packages.xz"},
		{"dists/bookworm/main/binary-amd64/by-hash/SHA256/" + h, classIndex, "", "bookworm", "main/binary-amd64/by-hash/SHA256/" + h},
		{"dists/bookworm/main/binary-amd64/Release", classIndex, "", "bookworm", "main/binary-amd64/Release"},
		{"dists/bookworm/main/i18n/Translation-en.bz2", classIndex, "", "bookworm", "main/i18n/Translation-en.bz2"},
		{"dists/bookworm/main/Contents-amd64.gz", classIndex, "", "bookworm", "main/Contents-amd64.gz"},
		{"dists/bookworm/main/dep11/Components-amd64.yml.gz", classIndex, "", "bookworm", "main/dep11/Components-amd64.yml.gz"},
		{"dists/bookworm/main/binary-amd64/Packages.diff/Index", classIndex, "", "bookworm", "main/binary-amd64/Packages.diff/Index"},
		{"dists/bookworm-security/updates/main/binary-amd64/Packages.xz", classIndex, "", "bookworm-security", "updates/main/binary-amd64/Packages.xz"},
		{"dists/noble-security/InRelease", classRelease, "", "noble-security", "InRelease"},
		{"dists/bookworm-pgdg/main/binary-arm64/Packages.gz", classIndex, "", "bookworm-pgdg", "main/binary-arm64/Packages.gz"},
		{"pool/main/h/hello/hello_2.10-3_amd64.deb", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.dsc", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10.orig.tar.gz", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.debian.tar.xz", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.diff.gz", classPackage, "", "", ""},
		{"pool/main/d/debian-installer/di-utils_1_amd64.udeb", classPackage, "", "", ""},
		{"pool/main/h/hello/hello-dbgsym_2.10_amd64.ddeb", classPackage, "", "", ""},
		{"pool/updates/main/o/openssl/libssl3_3.0.17_amd64.deb", classPackage, "", "", ""},
		{"ls-lR.gz", classOther, "", "", ""},
		{"README.txt", classOther, "", "", ""},
		{"dists/", classListing, "", "", ""},
		{"", classListing, "", "", ""},
		// The directories an operator browses (§4.1, listing): the upstream
		// answers them with a redirect to the "/" form and an HTML page, which
		// must never be stored at a key that is the parent of the suite's.
		{"dists/bookworm", classListing, "", "", ""},
		{"dists", classListing, "", "", ""},
		{"pool", classListing, "", "", ""},
		{"pool/main", classListing, "", "", ""},
		{"pool/main/z/zsh", classListing, "", "", ""},
		{"pool/main/z/zsh/README", classListing, "", "", ""},
		{"ubuntu/dists", classListing, "", "", ""},
		{"ubuntu/dists/noble", classListing, "", "", ""},
		{"ubuntu/24.04/prod/pool", classListing, "", "", ""},
		{"ubuntu/dists/noble/pool", classListing, "ubuntu/", "noble", "pool"},
		{"ubuntu/dists/noble/pool/stable/amd64", classListing, "ubuntu/", "noble", "pool/stable/amd64"},
		// A repo root, or any other path whose last segment has no ".", is a
		// directory too: microsoft's per-version roots, a PPA's, docker-ce's
		// per-distribution ones. A file named without an extension there is
		// taken for one: a README, and docker-ce's gpg key.
		{"debian", classListing, "", "", ""},
		{"debian/12/prod", classListing, "", "", ""},
		{"ubuntu/24.04/prod", classListing, "", "", ""},
		{"deadsnakes/ppa/ubuntu", classListing, "", "", ""},
		{"README", classListing, "", "", ""},
		// A package-looking name under dists/<suite>/ but outside its pool is
		// an index file: AppStream icons, the installer's images.
		{"dists/bookworm/main/dep11/icons-48x48.tar.gz", classIndex, "", "bookworm", "main/dep11/icons-48x48.tar.gz"},
		{"dists/bookworm/main/installer-amd64/current/images/netboot/netboot.tar.gz", classIndex, "", "bookworm",
			"main/installer-amd64/current/images/netboot/netboot.tar.gz"},
		{"dists/trixie/main/installer-amd64/current/images/cdrom/debian-cd_info.tar.gz", classIndex, "", "trixie",
			"main/installer-amd64/current/images/cdrom/debian-cd_info.tar.gz"},
		// A root that happens to hold a "pool" segment is still a root.
		{"pool/ppa/ubuntu/dists/noble/InRelease", classRelease, "pool/ppa/ubuntu/", "noble", "InRelease"},
		{"pool/ppa/ubuntu/pool/main/h/hello/hello_1_amd64.deb", classPackage, "", "", ""},
		// docker-ce: <mirror>/docker-ce/ubuntu, packages under dists/<suite>/pool/.
		{"ubuntu/dists/noble/InRelease", classRelease, "ubuntu/", "noble", "InRelease"},
		{"ubuntu/dists/noble/stable/binary-amd64/Packages", classIndex, "ubuntu/", "noble", "stable/binary-amd64/Packages"},
		{"ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb", classPackage, "ubuntu/", "noble", "pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb"},
		{"ubuntu/gpg", classListing, "", "", ""},
		{"debian/gpg", classListing, "", "", ""},
		// microsoft: a per-version root, and its key.
		{"ubuntu/24.04/prod/dists/noble/InRelease", classRelease, "ubuntu/24.04/prod/", "noble", "InRelease"},
		{"ubuntu/24.04/prod/dists/noble/main/binary-amd64/Packages.bz2", classIndex, "ubuntu/24.04/prod/", "noble", "main/binary-amd64/Packages.bz2"},
		{"ubuntu/24.04/prod/pool/main/p/powershell/powershell_7.4.6-1.deb_amd64.deb", classPackage, "", "", ""},
		{"keys/microsoft.asc", classOther, "", "", ""},
		// postgresql's key.
		{"ACCC4CF8.asc", classOther, "", "", ""},
		// nodesource: the nodistro suite under node_<major>.x, and its key.
		{"node_22.x/dists/nodistro/InRelease", classRelease, "node_22.x/", "nodistro", "InRelease"},
		{"node_22.x/pool/main/n/nodejs/nodejs_22.9.0-1nodesource1_amd64.deb", classPackage, "", "", ""},
		{"gpgkey/nodesource-repo.gpg.key", classOther, "", "", ""},
		// ppa: a per-owner root.
		{"deadsnakes/ppa/ubuntu/dists/noble/InRelease", classRelease, "deadsnakes/ppa/ubuntu/", "noble", "InRelease"},
		{"deadsnakes/ppa/ubuntu/dists/noble/main/source/Sources.xz", classIndex, "deadsnakes/ppa/ubuntu/", "noble", "main/source/Sources.xz"},
		{"deadsnakes/ppa/ubuntu/pool/main/p/python3.13/python3.13_3.13.0-1_amd64.deb", classPackage, "", "", ""},
		{"deadsnakes/ppa/ubuntu/", classListing, "", "", ""},
		// The first dists segment decides.
		{"a/dists/s/dists/t/InRelease", classIndex, "a/", "s", "dists/t/InRelease"},
	} {
		l := classify(c.path)
		if l.class != c.class || l.root != c.root || l.suite != c.suite || l.rel != c.rel {
			t.Errorf("%q: %s root=%q suite=%q rel=%q, want %s root=%q suite=%q rel=%q",
				c.path, l.class, l.root, l.suite, l.rel, c.class, c.root, c.suite, c.rel)
		}
	}
}

func TestIndexKey(t *testing.T) {
	for _, c := range []struct{ root, suite, dir, want string }{
		{"", "bookworm", "main/binary-amd64", "dists/bookworm/main/binary-amd64/by-hash/SHA256/" + hexA},
		{"", "bookworm", "", "dists/bookworm/by-hash/SHA256/" + hexA},
		{"ubuntu/24.04/prod/", "noble", "main/i18n", "ubuntu/24.04/prod/dists/noble/main/i18n/by-hash/SHA256/" + hexA},
	} {
		if got := indexKey(c.root, c.suite, c.dir, hexA); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
	dir, algo, hx, ok := byHash("main/binary-amd64/by-hash/SHA512/xyz")
	if !ok || dir != "main/binary-amd64" || algo != "SHA512" || hx != "xyz" {
		t.Errorf("byHash: %q %q %q %v", dir, algo, hx, ok)
	}
	if _, _, _, ok := byHash("main/binary-amd64/Packages"); ok {
		t.Error("a plain path is not a by-hash name")
	}
}

func TestPackageArch(t *testing.T) {
	for name, want := range map[string]string{
		"hello_2.10-3_amd64.deb":           "amd64",
		"km-data_1.0_all.deb":              "all",
		"di-utils_1_arm64.udeb":            "arm64",
		"containerd.io_1.7.27-1_amd64.deb": "amd64",
		"odd.deb":                          "",
		"a_b.c_d":                          "",
	} {
		if got := packageArch(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestContentType(t *testing.T) {
	for p, want := range map[string]string{
		"dists/s/InRelease":                     textPlainUTF8,
		"dists/s/Release":                       textPlainUTF8,
		"dists/s/Release.gpg":                   "application/pgp-signature",
		"dists/s/main/binary-amd64/Packages.xz": "application/x-xz",
		"dists/s/main/binary-amd64/Packages.gz": "application/gzip",
		"dists/s/main/i18n/Translation-en.bz2":  "application/x-bzip2",
		"dists/s/main/binary-amd64/Packages":    "text/plain",
		"pool/main/h/hello/hello_1_amd64.deb":   debPackage,
		"pool/main/h/hello/hello_1.dsc":         octetStream,
		"keys/microsoft.asc":                    octetStream,
		// A by-hash name says nothing of what it holds: the handler labels it
		// from the release file's table, and this is the fallback (§4.3).
		"dists/s/main/binary-amd64/by-hash/SHA256/" + hexA: octetStream,
	} {
		if got := contentType(classify(p)); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}
```

Create `internal/format/apt/release_test.go`:

```go
package apt

import (
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

var (
	hexA = strings.Repeat("a", 64)
	hexB = strings.Repeat("b", 64)
)

// releaseBody is a Release with the fields the format reads and a few it
// ignores, in the order and case archives write them.
const releaseBody = `Origin: Debian
Label: Debian-Security
Suite: stable-security
Codename: bookworm-security
Date: Thu, 25 Sep 2026 10:00:00 UTC
Valid-Until: Thu, 02 Oct 2026 10:00:00 UTC
Acquire-By-Hash: yes
Architectures: amd64 arm64
Components: updates/main
Description: Debian 12 - Security Updates
MD5Sum:
 0123456789abcdef0123456789abcdef 100 main/binary-amd64/Packages
SHA256:
 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 100 main/binary-amd64/Packages
 bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 40 main/binary-amd64/Packages.xz
 not-a-hash 12 main/i18n/Translation-en
 cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc 7 ../escape
`

func TestParseInReleaseStripsTheClearsignFraming(t *testing.T) {
	rf, err := parseInRelease([]byte(clearsign(releaseBody, false)))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "stable-security" || rf.Codename != "bookworm-security" || !rf.AcquireByHash {
		t.Errorf("fields %+v", rf)
	}
	if want := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC); !rf.ValidUntil.Equal(want) {
		t.Errorf("Valid-Until %v, want %v", rf.ValidUntil, want)
	}
	// The two good lines, not the MD5Sum one, not a line whose hash is not a
	// sha256, not a path that could not be a key.
	want := map[string]fileHash{
		"main/binary-amd64/Packages":    {Hex: hexA, Size: 100},
		"main/binary-amd64/Packages.xz": {Hex: hexB, Size: 40},
	}
	if len(rf.SHA256) != len(want) {
		t.Fatalf("SHA256 %+v", rf.SHA256)
	}
	for p, h := range want {
		if rf.SHA256[p] != h {
			t.Errorf("%s: %+v, want %+v", p, rf.SHA256[p], h)
		}
	}
	if rf.SHA512 != nil {
		t.Errorf("no SHA512 section, got %v", rf.SHA512)
	}
}

func TestParseInReleaseUndoesDashEscaping(t *testing.T) {
	// A field whose value starts a line with "-" is dash-escaped by the
	// signer; left escaped, "- -x" would read as a continuation of nothing.
	body := "Suite: kmtest\nSHA256:\n " + hexA + " 1 main/binary-amd64/Packages\n"
	signed := strings.Replace(clearsign(body, false), "Suite: kmtest", "- Suite: kmtest", 1)
	rf, err := parseInRelease([]byte(signed))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "kmtest" {
		t.Errorf("Suite %q: the escape was not undone", rf.Suite)
	}
	if rf.SHA256["main/binary-amd64/Packages"].Hex != hexA {
		t.Errorf("SHA256 %v", rf.SHA256)
	}
}

func TestParseInReleaseAcceptsCRLF(t *testing.T) {
	rf, err := parseInRelease([]byte(clearsign(releaseBody, true)))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "stable-security" || rf.SHA256["main/binary-amd64/Packages.xz"].Hex != hexB {
		t.Errorf("CRLF: %+v", rf)
	}
}

func TestParseReleaseWithoutSHA256(t *testing.T) {
	body := "Suite: old\nMD5Sum:\n 0123456789abcdef0123456789abcdef 100 main/binary-amd64/Packages\n"
	for name, parse := range map[string]func([]byte) (*releaseFile, error){
		"InRelease": func(b []byte) (*releaseFile, error) { return parseInRelease([]byte(clearsign(string(b), false))) },
		"Release":   parseRelease,
	} {
		rf, err := parse([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rf.SHA256 != nil || rf.Suite != "old" {
			t.Errorf("%s: %+v: a missing SHA256 section is nil", name, rf)
		}
	}
	// A section that is there but holds no line that parses is no section.
	rf, err := parseRelease([]byte("Suite: x\nSHA256:\n nonsense\n"))
	if err != nil || rf.SHA256 != nil {
		t.Errorf("%+v, %v", rf, err)
	}
}

func TestParseReleaseFields(t *testing.T) {
	for _, c := range []struct {
		name, body string
		check      func(*releaseFile) bool
	}{
		{"case-insensitive names", "suite: a\nACQUIRE-BY-HASH: Yes\n", func(rf *releaseFile) bool { return rf.Suite == "a" && rf.AcquireByHash }},
		{"by-hash no", "Suite: a\nAcquire-By-Hash: no\n", func(rf *releaseFile) bool { return !rf.AcquireByHash }},
		{"one-digit day", "Valid-Until: Sat, 4 Oct 2026 08:32:17 UTC\n", func(rf *releaseFile) bool {
			return rf.ValidUntil.Equal(time.Date(2026, 10, 4, 8, 32, 17, 0, time.UTC))
		}},
		{"numeric zone", "Valid-Until: Sat, 04 Oct 2026 10:32:17 +0200\n", func(rf *releaseFile) bool {
			return rf.ValidUntil.Equal(time.Date(2026, 10, 4, 8, 32, 17, 0, time.UTC))
		}},
		{"unreadable date", "Valid-Until: soon\n", func(rf *releaseFile) bool { return rf.ValidUntil.IsZero() }},
		{"comments and leading blank lines", "\n\n# a comment\nSuite: a\n", func(rf *releaseFile) bool { return rf.Suite == "a" }},
		{"first paragraph only", "Suite: a\n\nSuite: b\n", func(rf *releaseFile) bool { return rf.Suite == "a" }},
		{"SHA512", "SHA512:\n " + strings.Repeat("c", 128) + " 3 main/binary-amd64/Packages\n", func(rf *releaseFile) bool {
			return rf.SHA512[strings.Repeat("c", 128)] == "main/binary-amd64/Packages"
		}},
		{"tab continuation", "SHA256:\n\t" + hexA + " 3 main/source/Sources\n", func(rf *releaseFile) bool {
			return rf.SHA256["main/source/Sources"].Hex == hexA
		}},
	} {
		rf, err := parseRelease([]byte(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !c.check(rf) {
			t.Errorf("%s: %+v", c.name, rf)
		}
	}
}

func TestParseReleaseRefusesWhatIsNotARelease(t *testing.T) {
	for _, body := range []string{"", "\n\n", " continuation first\n", "no colon here\n"} {
		if rf, err := parseRelease([]byte(body)); err == nil {
			t.Errorf("%q parsed: %+v", body, rf)
		}
	}
	for _, body := range []string{
		"Suite: unsigned\n",                                                         // a Release served as InRelease
		beginSigned + "\nHash: SHA512\n\nSuite: a\n",                                // no signature block
		beginSigned + "\nHash: SHA512\n",                                            // no signed text
		beginSigned + "\nnot a header\n\nSuite: a\n" + beginSignature + "\n",        // a malformed armor header
		"garbage\n" + beginSigned + "\nHash: SHA512\n\nSuite: a\n" + beginSignature, // text before the framing
	} {
		if rf, err := parseInRelease([]byte(body)); err == nil {
			t.Errorf("%q parsed: %+v", body, rf)
		}
	}
}

// FuzzParseInRelease: whatever the bytes, the parser returns without
// panicking, and what it returns holds only what the format may use: valid
// hashes, and paths that could be keys.
func FuzzParseInRelease(f *testing.F) {
	f.Add([]byte(clearsign(releaseBody, false)))
	f.Add([]byte(clearsign(releaseBody, true)))
	f.Add([]byte(clearsign("Suite: a\nSHA512:\n "+strings.Repeat("c", 128)+" 3 a/b\n", false)))
	f.Add([]byte(beginSigned + "\n\n- - x\n" + beginSignature))
	f.Add([]byte(releaseBody))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, parse := range []func([]byte) (*releaseFile, error){parseInRelease, parseRelease} {
			rf, err := parse(b)
			if err != nil {
				if rf != nil {
					t.Fatal("an error with a result")
				}
				continue
			}
			for p, h := range rf.SHA256 {
				if !isSHA256Hex(h.Hex) || h.Size < 0 || store.ValidateKey(p) != nil {
					t.Fatalf("SHA256 entry %q %+v", p, h)
				}
			}
			for hx, p := range rf.SHA512 {
				if !isSHA512Hex(hx) || store.ValidateKey(p) != nil {
					t.Fatalf("SHA512 entry %q %q", hx, p)
				}
			}
			if rf.SHA256 != nil && len(rf.SHA256) == 0 {
				t.Fatal("an empty SHA256 table must be nil")
			}
		}
	})
}
```

Create `internal/format/apt/index_test.go`:

```go
package apt

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jonhicks/kissmirror/internal/store"
)

// parsed runs parseIndex over a text and returns what it listed, hashes in
// hex.
func parsed(t *testing.T, text, ext string, kind indexKind) map[string]string {
	t.Helper()
	rd, err := decompress(strings.NewReader(compress(text, ext)), ext)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	err = parseIndex(rd, kind, func(p string, s [32]byte) bool { out[p] = hex.EncodeToString(s[:]); return true })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const packagesText = `Package: km-hello
Version: 1.0
Architecture: amd64
Description: the hello package
 Filename: pool/main/not/a/field.deb
 .
 SHA256: 0000000000000000000000000000000000000000000000000000000000000000
Filename: pool/main/k/km-hello/km-hello_1.0_amd64.deb
Size: 18
SHA256: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

Package: km-data
filename: ./pool/main/k/km-data/km-data_1.0_all.deb
sha256: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb

Package: no-hash
Filename: pool/main/n/no-hash/no-hash_1_all.deb

Package: bad-path
Filename: pool/../../etc/passwd.deb
SHA256: cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc

Package: docker
Filename: dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb
SHA256: dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd`

func TestParsePackagesIndex(t *testing.T) {
	want := map[string]string{
		"pool/main/k/km-hello/km-hello_1.0_amd64.deb":               hexA,
		"pool/main/k/km-data/km-data_1.0_all.deb":                   hexB,
		"dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb": strings.Repeat("d", 64),
	}
	for _, ext := range []string{"", ".gz", ".xz"} {
		got := parsed(t, packagesText, ext, packagesIndex)
		if len(got) != len(want) {
			t.Fatalf("%q: %v", ext, got)
		}
		for p, h := range want {
			if got[p] != h {
				t.Errorf("%q: %s = %s, want %s", ext, p, got[p], h)
			}
		}
	}
	// CRLF line ends read the same.
	if got := parsed(t, strings.ReplaceAll(packagesText, "\n", "\r\n"), "", packagesIndex); len(got) != len(want) {
		t.Errorf("CRLF: %v", got)
	}
}

const sourcesText = `Package: km-hello
Binary: km-hello
Directory: pool/main/k/km-hello
Files:
 0123456789abcdef0123456789abcdef 10 km-hello_1.0.dsc
Checksums-Sha256:
 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 10 km-hello_1.0.dsc
 bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 20 km-hello_1.0.orig.tar.xz
 cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc 30 ../escape.tar.xz
 short 1 km-hello_1.0.diff.gz
Checksums-Sha1:
 0123456789abcdef0123456789abcdef01234567 10 km-hello_1.0.dsc

Package: flat
Directory: .
Checksums-Sha256:
 dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd 5 flat_1.dsc
`

func TestParseSourcesIndex(t *testing.T) {
	want := map[string]string{
		"pool/main/k/km-hello/km-hello_1.0.dsc":         hexA,
		"pool/main/k/km-hello/km-hello_1.0.orig.tar.xz": hexB,
		"flat_1.dsc": strings.Repeat("d", 64),
	}
	for _, ext := range []string{"", ".gz", ".xz"} {
		got := parsed(t, sourcesText, ext, sourcesIndex)
		if len(got) != len(want) {
			t.Fatalf("%q: %v", ext, got)
		}
		for p, h := range want {
			if got[p] != h {
				t.Errorf("%q: %s = %s, want %s", ext, p, got[p], h)
			}
		}
	}
}

func TestParseIndexSkipsLongLines(t *testing.T) {
	text := "Package: long\nDepends: " + strings.Repeat("x, ", maxLine) + "\nFilename: pool/l/long_1_all.deb\nSHA256: " + hexA + "\n"
	got := parsed(t, text, "", packagesIndex)
	if got["pool/l/long_1_all.deb"] != hexA {
		t.Errorf("%v", got)
	}
}

func TestDecompressRefusesWhatItCannotRead(t *testing.T) {
	for _, ext := range []string{".bz2", ".zst", ".lzma"} {
		if _, err := decompress(strings.NewReader("x"), ext); err == nil {
			t.Errorf("%s: no error", ext)
		}
	}
	if _, err := decompress(strings.NewReader("not xz"), ".xz"); err == nil || !strings.HasPrefix(err.Error(), "apt: ") {
		t.Errorf("bad xz: %v", err)
	}
	// A header the decoder refuses is the package's error, as xz's is.
	if _, err := decompress(strings.NewReader("not gzip at all"), ".gz"); err == nil || !strings.HasPrefix(err.Error(), "apt: ") {
		t.Errorf("bad gzip header: %v", err)
	}
	rd, err := decompress(strings.NewReader("not gzip at all"), ".gz")
	if err == nil {
		err = parseIndex(rd, packagesIndex, func(string, [32]byte) bool { return true })
	}
	if err == nil {
		t.Error("bad gzip: no error")
	}
}

func TestSplitCompression(t *testing.T) {
	for in, want := range map[string][2]string{
		"main/binary-amd64/Packages.xz":  {"main/binary-amd64/Packages", ".xz"},
		"main/source/Sources.gz":         {"main/source/Sources", ".gz"},
		"main/binary-amd64/Packages":     {"main/binary-amd64/Packages", ""},
		"main/binary-amd64/Packages.zst": {"main/binary-amd64/Packages", ".zst"},
	} {
		if b, e := splitCompression(in); b != want[0] || e != want[1] {
			t.Errorf("%s: %q %q", in, b, e)
		}
	}
}

// allocated returns the bytes the process allocates while fn runs: garbage
// included, so a buffer that grows and is dropped counts too.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// repeated reads a line n times without holding more than it.
type repeated struct {
	line string
	n    int
	off  int
}

// rest is how many bytes are left to read.
func (r *repeated) rest() int { return r.n*len(r.line) - r.off }

func (r *repeated) Read(p []byte) (int, error) {
	k := 0
	for k < len(p) && r.n > 0 {
		c := copy(p[k:], r.line[r.off:])
		k += c
		if r.off += c; r.off == len(r.line) {
			r.off = 0
			r.n--
		}
	}
	if k == 0 {
		return 0, io.EOF
	}
	return k, nil
}

// A Sources stanza lists its files one continuation line each: a stanza of a
// million lines (what a small Sources.xz decompresses to) costs the parser a
// bounded number of files, not a million strings held until the blank line.
func TestParseSourcesBoundsTheFilesOfAStanza(t *testing.T) {
	const lines = 1_000_000
	var got map[string]string
	n := allocated(func() {
		r := io.MultiReader(
			strings.NewReader("Package: km-many\nDirectory: pool/main/k/km-many\nChecksums-Sha256:\n"),
			&repeated{line: " " + hexA + " 10 km-many_1.dsc\n", n: lines},
			strings.NewReader("\n"))
		got = map[string]string{}
		err := parseIndex(r, sourcesIndex, func(p string, s [32]byte) bool { got[p] = hex.EncodeToString(s[:]); return true })
		if err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 1 || got["pool/main/k/km-many/km-many_1.dsc"] != hexA {
		t.Errorf("listed %v", got)
	}
	if n > 16<<20 {
		t.Errorf("a stanza of %d lines allocated %d MiB", lines, n>>20)
	}

	// Past maxStanzaFiles the lines of a stanza are ignored; a name longer
	// than a key segment is never a file.
	var b strings.Builder
	b.WriteString("Directory: pool/d\nChecksums-Sha256:\n")
	fmt.Fprintf(&b, " %s 1 %s\n", hexB, strings.Repeat("n", store.MaxSegment+1))
	for i := range maxStanzaFiles + 10 {
		fmt.Fprintf(&b, " %s 1 f%d\n", hexA, i)
	}
	got = parsed(t, b.String(), "", sourcesIndex)
	if len(got) != maxStanzaFiles || got["pool/d/f0"] != hexA || got[fmt.Sprintf("pool/d/f%d", maxStanzaFiles-1)] != hexA {
		t.Errorf("listed %d files", len(got))
	}
}

// readXZ decompresses an index the way the lookup does.
func readXZ(b []byte) (string, error) {
	rd, err := decompress(bytes.NewReader(b), ".xz")
	if err != nil {
		return "", err
	}
	out, err := io.ReadAll(rd)
	return string(out), err
}

// lzma2Hello is "hello " 50 times as raw LZMA2 from the xz command, one
// compressed chunk and the end marker:
//
//	printf 'hello %.0s' $(seq 50) | xz --format=raw --lzma2=dict=4KiB -c | xxd -p
const lzma2Hello = "e0012b000e5d00341949ee8de95fc1f0b21594000000"

// xzHello is the same text as a whole xz file from the xz command: three
// blocks of compressed chunks, each checked with SHA256:
//
//	printf 'hello %.0s' $(seq 50) | xz -c --check=sha256 --block-size=100 --lzma2=dict=4KiB | xxd -p
const xzHello = "fd377a585a00000ae1fb0ca102c0146421010000f374a306e00063000c5d00341949ee8de959a6c72f000000d8edc0c9aced054e60670a78ab2afde937fd66e3076ef78fbb41027cc08eadf002c0146421010000f374a306e00063000c5d0037880906942300413f53000000d3bd6bcd573e444f2be12ad6e02ee0fa4c56948fba3fa6557f3280b099ab766d02c0146421010000f374a306e00063000c5d003661b840683335eebb000000002de174d0ec90a260ba95618eee48d7616d4e50758e96459bc99fa12d1379f370000340644064406490cf4c59b6e9df1c02000000000a595a"

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Every xz file the archives publish reads back: one block or many, stored
// or compressed chunks, each check, streams concatenated with padding,
// dictionaries up to the ceiling.
func TestDecompressReadsXZ(t *testing.T) {
	text := strings.Repeat(packagesText+"\n\n", 400) // past one 64 KiB chunk
	blocks := func(size int, code byte) []xzBlock {
		var bs []xzBlock
		for rest := text; len(rest) > 0; {
			n := min(len(rest), size)
			bs = append(bs, storedBlock(rest[:n], code))
			rest = rest[n:]
		}
		return bs
	}
	hello := strings.Repeat("hello ", 50)
	cases := map[string]struct {
		b    []byte
		text string
	}{
		"xz command":  {unhex(xzHello), hello},
		"compressed":  {xzFile(xzCheckCRC32, xzBlock{dictCode: 0, data: unhex(lzma2Hello), text: hello}), hello},
		"64 MiB dict": {xzFile(xzCheckCRC64, storedBlock(text, 28)), text},
		"empty":       {xzFile(xzCheckCRC64), ""},
	}
	for name, check := range map[string]byte{"no check": xzCheckNone, "crc32": xzCheckCRC32, "crc64": xzCheckCRC64, "sha256": xzCheckSHA256} {
		cases[name] = struct {
			b    []byte
			text string
		}{xzFile(check, blocks(len(text), 22)...), text}
		cases[name+", blocks"] = struct {
			b    []byte
			text string
		}{xzFile(check, blocks(3000, 22)...), text}
	}
	for name, c := range cases {
		if got, err := readXZ(c.b); err != nil || got != c.text {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		// The same stream twice, with stream padding between them.
		two := append(append(append([]byte(nil), c.b...), 0, 0, 0, 0), c.b...)
		if got, err := readXZ(two); err != nil || got != c.text+c.text {
			t.Errorf("%s, two streams: %d bytes, %v", name, len(got), err)
		}
	}
	if got, err := readXZ(xzStream([]string{"a", "b", "c"}, []byte{0, 12, 28})); err != nil || got != "abc" {
		t.Errorf("hand-built: %q, %v", got, err)
	}
}

// The dictionary an xz block asks for is allocated whole before a byte is
// decoded: a stream of a few hundred bytes may ask for 4 GiB. Past maxXZDict
// (code 28, 64 MiB; code 29 is 96 MiB) the stream is refused before the
// block is decoded, in the first block or any later one.
func TestDecompressRefusesAHugeXZDictionary(t *testing.T) {
	good := xzStream([]string{"ok"}, []byte{0})
	for name, b := range map[string][]byte{
		"first block":  xzStream([]string{"x"}, []byte{36}), // 1 GiB
		"later block":  xzStream([]string{"x", "y"}, []byte{0, 36}),
		"later stream": append(append([]byte(nil), good...), xzStream([]string{"x"}, []byte{40})...), // 4 GiB - 1
		"past ceiling": xzStream([]string{"x"}, []byte{29}),
		"not a size":   xzStream([]string{"x"}, []byte{41}),
	} {
		var err error
		if n := allocated(func() { _, err = readXZ(b) }); n > 32<<20 {
			t.Errorf("%s: allocated %d MiB", name, n>>20)
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// desyncedXZ is a stream whose one LZMA2 chunk declares more compressed
// bytes than its data takes: a decoder that stops at the uncompressed size
// without checking the compressed size was consumed reads the rest of the
// declared bytes as the end of the block's data, block padding and a second
// block, whose header asks for a 1 GiB dictionary; a reader of the framing
// alone skips them all as the chunk's payload (the re-review's proof of
// concept against the framing guard of round 1).
func desyncedXZ() []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	l2 := unhex(lzma2Hello)
	packed := int(l2[3])<<8 | int(l2[4]) + 1
	body := l2[6 : 6+packed]
	flags := []byte{0, 0}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	blockHeader := func(code byte) []byte {
		h := []byte{2, 0, 0x21, 1, code, 0, 0, 0}
		return append(h, le32(crc32.ChecksumIEEE(h))...)
	}
	out = append(out, blockHeader(0)...)
	// What the chunk's declared size hides: the end marker, block padding,
	// a block asking for 1 GiB and its data.
	hidden := []byte{0}
	for (6+packed+len(hidden))%4 != 0 {
		hidden = append(hidden, 0)
	}
	hidden = append(hidden, blockHeader(36)...)
	hidden = append(hidden, 1, 0, 0, 'x', 0, 0, 0, 0)
	chunk := append([]byte(nil), l2[:6]...)
	p := packed + len(hidden) - 1
	chunk[3], chunk[4] = byte(p>>8), byte(p)
	out = append(out, chunk...)
	out = append(out, body...)
	out = append(out, hidden...)
	// Past the declared bytes: the end marker, padding, an empty index and
	// a footer's worth of zeros.
	out = append(out, 0)
	for n := 6 + packed + len(hidden) + 1; n%4 != 0; n++ {
		out = append(out, 0)
	}
	out = append(out, 0, 0)
	return append(out, make([]byte, 2+4+12)...)
}

// A chunk that declares more compressed bytes than it takes is refused,
// and nothing it hides is decoded: no dictionary past the first.
func TestDecompressRefusesADesyncedXZChunk(t *testing.T) {
	var err error
	if n := allocated(func() { _, err = readXZ(desyncedXZ()) }); n > 32<<20 {
		t.Errorf("allocated %d MiB", n>>20)
	}
	if err == nil {
		t.Error("no error")
	}
}

// A reader allocates one dictionary, not one per block: 200 one-byte blocks
// that each declare 64 MiB, a stream of a few KiB, read in one allocation
// of the dictionary at most (the re-review's second proof of concept: a
// dictionary per block allocated 12 808 MiB).
func TestDecompressAllocatesOneDictionaryPerReader(t *testing.T) {
	const k = 200
	texts := make([]string, k)
	codes := make([]byte, k)
	for i := range texts {
		texts[i], codes[i] = "x", 28
	}
	b := xzStream(texts, codes)
	var got string
	var err error
	if n := allocated(func() { got, err = readXZ(b) }); n > maxXZDict+32<<20 {
		t.Errorf("%d bytes of xz allocated %d MiB", len(b), n>>20)
	}
	if err != nil || got != strings.Repeat("x", k) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// Compressed bytes that decode to nothing are refused once they outrun the
// text by maxIndexOverhead: xz blocks of delta filters around an empty LZMA2
// (the re-review's probe: 100 000 blocks, 2.4 MB, held 91 MB and decoded to
// no text without an error, when upstream xi2/xz kept every block's filter
// states), and gzip members of no text, which cost only time.
func TestDecompressRefusesCompressedBytesThatOutrunTheText(t *testing.T) {
	emptyGz := compress("", ".gz")
	for name, c := range map[string]struct {
		b   []byte
		ext string
	}{
		"xz delta blocks":    {deltaBlocks(400_000), ".xz"},
		"gzip empty members": {[]byte(strings.Repeat(emptyGz, 400_000)), ".gz"},
	} {
		var err error
		n := allocated(func() {
			var rd io.Reader
			if rd, err = decompress(bytes.NewReader(c.b), c.ext); err == nil {
				_, err = io.Copy(io.Discard, rd)
			}
		})
		if n > 64<<20 {
			t.Errorf("%s: %d bytes allocated %d MiB", name, len(c.b), n>>20)
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Delta blocks within the overhead, then a text: read as xz reads them.
	b := append(deltaBlocks(1000), compress(packagesText, ".xz")...)
	if got, err := readXZ(b); err != nil || got != packagesText {
		t.Errorf("a few delta blocks: %d bytes, %v", len(got), err)
	}
}

// lzma2A200 is "a" 200 times as raw LZMA2 from the xz command, one
// compressed chunk and the end marker:
//
//	printf 'a%.0s' $(seq 200) | xz --format=raw -c | xxd -p
const lzma2A200 = "e000c700065d0030ef6600000000"

// A reader holds one filter state per filter of a block, reused from block
// to block, not one per filter of every block read: 50 000 blocks of three
// delta filters, each carrying 200 bytes of text (so the overhead guard
// never trips), held 42 MiB and allocated 55 MiB until the reader was
// dropped when every block's delta states were kept (upstream xi2/xz; the
// re-review's third probe: 170 MiB live for 200 000 blocks); now about
// 40 KiB held and 9 MiB allocated, the closures of each block's chain.
func TestDecompressReusesFilterStatesPerBlock(t *testing.T) {
	const k = 50_000
	text := strings.Repeat("a", 200)
	blocks := make([]xzBlock, k)
	for i := range blocks {
		blocks[i] = xzBlock{dictCode: 0, data: unhex(lzma2A200), text: text, deltas: 3}
	}
	b := xzFile(xzCheckNone, blocks...)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rd, err := decompress(bytes.NewReader(b), ".xz")
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, rd)
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(rd)
	if err != nil || n != int64(k*len(text)) {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if held := int64(after.HeapAlloc) - int64(before.HeapAlloc); held > 4<<20 {
		t.Errorf("%d bytes of xz in %d blocks held %d MiB", len(b), k, held>>20)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 24<<20 {
		t.Errorf("%d bytes of xz in %d blocks allocated %d MiB", len(b), k, alloc>>20)
	}
}

// FuzzDecompressXZ: whatever the bytes, decompressing them returns without
// panicking, and allocates no more than a dictionary at the ceiling and what
// maxIndexOverhead lets through. Each input's text is read up to 1 MiB.
func FuzzDecompressXZ(f *testing.F) {
	f.Add(unhex(xzHello))
	f.Add(xzFile(xzCheckCRC32, xzBlock{dictCode: 0, data: unhex(lzma2Hello), text: strings.Repeat("hello ", 50)}))
	f.Add(xzFile(xzCheckSHA256, storedBlock("a", 0), storedBlock("bc", 1)))
	f.Add([]byte(compress(packagesText, ".xz")))
	f.Add(desyncedXZ())
	f.Add(xzStream([]string{"x"}, []byte{40}))
	f.Add(deltaBlocks(100))
	f.Fuzz(func(t *testing.T, b []byte) {
		n := allocated(func() {
			rd, err := decompress(bytes.NewReader(b), ".xz")
			if err != nil {
				return
			}
			io.Copy(io.Discard, io.LimitReader(rd, 1<<20))
		})
		if n > maxXZDict+64<<20 {
			t.Fatalf("%d bytes of xz allocated %d MiB", len(b), n>>20)
		}
	})
}

// A parse whose add says stop reads no further: the lookup's budget
// (apt.index_cache) bounds what a huge index costs, not only what is kept.
func TestParseIndexStopsWhenAskedTo(t *testing.T) {
	for _, c := range []struct {
		text string
		kind indexKind
	}{{packagesText, packagesIndex}, {sourcesText, sourcesIndex}} {
		r := io.MultiReader(strings.NewReader(c.text+"\n\n"), iotest.ErrReader(errors.New("read past the stop")))
		calls := 0
		err := parseIndex(r, c.kind, func(string, [32]byte) bool { calls++; return false })
		if err != nil || calls != 1 {
			t.Errorf("kind %d: %d calls, %v", c.kind, calls, err)
		}
	}
}

// FuzzParseIndex: whatever the text, the parser returns without panicking,
// and every file it lists has a path that can be a key.
func FuzzParseIndex(f *testing.F) {
	f.Add(packagesText, false)
	f.Add(sourcesText, true)
	f.Add("Filename:\nSHA256:\n", false)
	f.Add("Directory: ..\nChecksums-Sha256:\n "+hexA+" 1 x\n", true)
	f.Add("\n\n \n\t\n:\n", true)
	f.Fuzz(func(t *testing.T, text string, sources bool) {
		kind := packagesIndex
		if sources {
			kind = sourcesIndex
		}
		err := parseIndex(strings.NewReader(text), kind, func(p string, _ [32]byte) bool {
			if store.ValidateKey(p) != nil || strings.HasPrefix(p, "./") {
				t.Fatalf("listed %q", p)
			}
			return true
		})
		if err != nil {
			t.Fatalf("a string reader cannot fail: %v", err)
		}
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apt/`
Expected: build failure: `undefined: indexKind`, `undefined: decompress`.

- [ ] **Step 3: Write the implementation**

Vendor the decoder: copy the upstream module into `internal/xz` (public domain; every file but the five below stays byte-identical to upstream):

```bash
d=$(cd "$(mktemp -d)" && go mod init tmp >/dev/null 2>&1 && go mod download -json github.com/xi2/xz@v0.0.0-20171230120015-48954b6210f8 | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
mkdir -p internal/xz && cp -R "$d"/. internal/xz/ && chmod -R u+w,go-w internal/xz && find internal/xz -type f -exec chmod 644 {} +
```

Then replace the five files that carry the patch, the gofmt heading marks, the import paths and the vendoring note:

Replace `internal/xz/README.md`:

````
# Vendored: github.com/xi2/xz

This directory is github.com/xi2/xz at commit 48954b6210f8 (module version
v0.0.0-20171230120015-48954b6210f8, its last commit, 2017-12-30), copied from
the Go module cache into KissMirror as package internal/xz so that the apt
format can read xz indexes with one patch and no external dependency. Its
licence is unchanged: public domain (see LICENSE, kept verbatim, and AUTHORS).

Differences from upstream, all of them:

1. The patch, dec_stream.go, decBlockHeader: before the filter chain is
   built, `s.bcjsUsed` and `s.deltasUsed` are set to 0, so a Block reuses
   the BCJ and delta filter states of the previous Block (each is fully
   reset by xzDecBCJReset / xzDecDeltaReset before use) instead of
   allocating new ones that the decoder kept until the Stream ended. Upstream,
   a Stream of many small Blocks with delta or BCJ filters made the reader
   hold about 850 bytes per Block (three delta filters) for as long as it
   lived; with the patch it holds one set of filter states.

   ```diff
   @@ -620,6 +620,13 @@
    		props uint32
    	}{id: idLZMA2, props: props}
    	/*
   +	 * KissMirror patch: the previous Block's filters are done with, so
   +	 * this Block reuses their states (each is reset below) instead of
   +	 * allocating and keeping new ones until the Stream ends.
   +	 */
   +	s.bcjsUsed = 0
   +	s.deltasUsed = 0
   +	/*
    	 * Process the filter list and create s.chain, going from last
    	 * filter (LZMA2) to first filter
   ```

2. gofmt: doc.go's section headings ("Usage", "Implementation", "Speed",
   "Thanks", "Bug reports") gain the "# " that current gofmt gives doc
   comment headings. No other file changed under gofmt.

3. The tests (example_test.go, reader_test.go) import
   github.com/jonhicks/kissmirror/internal/xz instead of github.com/xi2/xz.
   They and testdata/ are kept as upstream has them: they run offline in
   about two seconds.

4. This section was added above the upstream README, which follows
   unchanged.

---

# Xz

Package xz implements XZ decompression natively in Go.

Documentation at <https://godoc.org/github.com/xi2/xz>.

Download and install with `go get github.com/xi2/xz`.

If you need compression as well as decompression, you might want to
look at <https://github.com/ulikunitz/xz>.
````

Replace `internal/xz/dec_stream.go`:

```go
/*
 * .xz Stream decoder
 *
 * Author: Lasse Collin <lasse.collin@tukaani.org>
 *
 * Translation to Go: Michael Cross <https://github.com/xi2>
 *
 * This file has been put into the public domain.
 * You can do whatever you want with this file.
 */

package xz

import (
	"bytes"
	"crypto/sha256"
	"hash"
	"hash/crc32"
	"hash/crc64"
)

/* from linux/lib/xz/xz_stream.h **************************************/

/*
 * See the .xz file format specification at
 * http://tukaani.org/xz/xz-file-format.txt
 * to understand the container format.
 */
const (
	streamHeaderSize = 12
	headerMagic      = "\xfd7zXZ\x00"
	footerMagic      = "YZ"
)

/*
 * Variable-length integer can hold a 63-bit unsigned integer or a special
 * value indicating that the value is unknown.
 */
type vliType uint64

const (
	vliUnknown vliType = ^vliType(0)
	/* Maximum encoded size of a VLI */
	vliBytesMax = 8 * 8 / 7 // (Sizeof(vliType) * 8 / 7)
)

/* from linux/lib/xz/xz_dec_stream.c **********************************/

/* Hash used to validate the Index field */
type xzDecHash struct {
	unpadded     vliType
	uncompressed vliType
	sha256       hash.Hash
}

// type of xzDec.sequence
type xzDecSeq int

const (
	seqStreamHeader xzDecSeq = iota
	seqBlockStart
	seqBlockHeader
	seqBlockUncompress
	seqBlockPadding
	seqBlockCheck
	seqIndex
	seqIndexPadding
	seqIndexCRC32
	seqStreamFooter
)

// type of xzDec.index.sequence
type xzDecIndexSeq int

const (
	seqIndexCount xzDecIndexSeq = iota
	seqIndexUnpadded
	seqIndexUncompressed
)

/**
 * xzDec - Opaque type to hold the XZ decoder state
 */
type xzDec struct {
	/* Position in decMain */
	sequence xzDecSeq
	/* Position in variable-length integers and Check fields */
	pos int
	/* Variable-length integer decoded by decVLI */
	vli vliType
	/* Saved inPos and outPos */
	inStart  int
	outStart int
	/* CRC32 checksum hash used in Index */
	crc32 hash.Hash
	/* Hashes used in Blocks */
	checkCRC32  hash.Hash
	checkCRC64  hash.Hash
	checkSHA256 hash.Hash
	/* for checkTypes CRC32/CRC64/SHA256, check is one of the above 3 hashes */
	check hash.Hash
	/* Embedded stream header struct containing CheckType */
	*Header
	/*
	 * True if the next call to xzDecRun is allowed to return
	 * xzBufError.
	 */
	allowBufError bool
	/* Information stored in Block Header */
	blockHeader struct {
		/*
		 * Value stored in the Compressed Size field, or
		 * vliUnknown if Compressed Size is not present.
		 */
		compressed vliType
		/*
		 * Value stored in the Uncompressed Size field, or
		 * vliUnknown if Uncompressed Size is not present.
		 */
		uncompressed vliType
		/* Size of the Block Header field */
		size int
	}
	/* Information collected when decoding Blocks */
	block struct {
		/* Observed compressed size of the current Block */
		compressed vliType
		/* Observed uncompressed size of the current Block */
		uncompressed vliType
		/* Number of Blocks decoded so far */
		count vliType
		/*
		 * Hash calculated from the Block sizes. This is used to
		 * validate the Index field.
		 */
		hash xzDecHash
	}
	/* Variables needed when verifying the Index field */
	index struct {
		/* Position in decIndex */
		sequence xzDecIndexSeq
		/* Size of the Index in bytes */
		size vliType
		/* Number of Records (matches block.count in valid files) */
		count vliType
		/*
		 * Hash calculated from the Records (matches block.hash in
		 * valid files).
		 */
		hash xzDecHash
	}
	/*
	 * Temporary buffer needed to hold Stream Header, Block Header,
	 * and Stream Footer. The Block Header is the biggest (1 KiB)
	 * so we reserve space according to that. bufArray has to be aligned
	 * to a multiple of four bytes; the variables before it
	 * should guarantee this.
	 */
	temp struct {
		pos      int
		buf      []byte // slice buf will be backed by bufArray
		bufArray [1024]byte
	}
	// chain is the function (or to be more precise, closure) which
	// does the decompression and will call into the lzma2 and other
	// filter code as needed. It is constructed by decBlockHeader
	chain func(b *xzBuf) xzRet
	// lzma2 holds the state of the last filter (which must be LZMA2)
	lzma2 *xzDecLZMA2
	// pointers to allocated BCJ/Delta filters
	bcjs   []*xzDecBCJ
	deltas []*xzDecDelta
	// number of currently in use BCJ/Delta filters from the above
	bcjsUsed   int
	deltasUsed int
}

/* Sizes of the Check field with different Check IDs */
var checkSizes = [...]byte{
	0,
	4, 4, 4,
	8, 8, 8,
	16, 16, 16,
	32, 32, 32,
	64, 64, 64,
}

/*
 * Fill s.temp by copying data starting from b.in[b.inPos]. Caller
 * must have set s.temp.pos to indicate how much data we are supposed
 * to copy into s.temp.buf. Return true once s.temp.pos has reached
 * len(s.temp.buf).
 */
func fillTemp(s *xzDec, b *xzBuf) bool {
	copySize := len(b.in) - b.inPos
	tempRemaining := len(s.temp.buf) - s.temp.pos
	if copySize > tempRemaining {
		copySize = tempRemaining
	}
	copy(s.temp.buf[s.temp.pos:], b.in[b.inPos:])
	b.inPos += copySize
	s.temp.pos += copySize
	if s.temp.pos == len(s.temp.buf) {
		s.temp.pos = 0
		return true
	}
	return false
}

/* Decode a variable-length integer (little-endian base-128 encoding) */
func decVLI(s *xzDec, in []byte, inPos *int) xzRet {
	var byte byte
	if s.pos == 0 {
		s.vli = 0
	}
	for *inPos < len(in) {
		byte = in[*inPos]
		*inPos++
		s.vli |= vliType(byte&0x7f) << uint(s.pos)
		if byte&0x80 == 0 {
			/* Don't allow non-minimal encodings. */
			if byte == 0 && s.pos != 0 {
				return xzDataError
			}
			s.pos = 0
			return xzStreamEnd
		}
		s.pos += 7
		if s.pos == 7*vliBytesMax {
			return xzDataError
		}
	}
	return xzOK
}

/*
 * Decode the Compressed Data field from a Block. Update and validate
 * the observed compressed and uncompressed sizes of the Block so that
 * they don't exceed the values possibly stored in the Block Header
 * (validation assumes that no integer overflow occurs, since vliType
 * is uint64). Update s.check if presence of the CRC32/CRC64/SHA256
 * field was indicated in Stream Header.
 *
 * Once the decoding is finished, validate that the observed sizes match
 * the sizes possibly stored in the Block Header. Update the hash and
 * Block count, which are later used to validate the Index field.
 */
func decBlock(s *xzDec, b *xzBuf) xzRet {
	var ret xzRet
	s.inStart = b.inPos
	s.outStart = b.outPos
	ret = s.chain(b)
	s.block.compressed += vliType(b.inPos - s.inStart)
	s.block.uncompressed += vliType(b.outPos - s.outStart)
	/*
	 * There is no need to separately check for vliUnknown since
	 * the observed sizes are always smaller than vliUnknown.
	 */
	if s.block.compressed > s.blockHeader.compressed ||
		s.block.uncompressed > s.blockHeader.uncompressed {
		return xzDataError
	}
	switch s.CheckType {
	case CheckCRC32, CheckCRC64, CheckSHA256:
		_, _ = s.check.Write(b.out[s.outStart:b.outPos])
	}
	if ret == xzStreamEnd {
		if s.blockHeader.compressed != vliUnknown &&
			s.blockHeader.compressed != s.block.compressed {
			return xzDataError
		}
		if s.blockHeader.uncompressed != vliUnknown &&
			s.blockHeader.uncompressed != s.block.uncompressed {
			return xzDataError
		}
		s.block.hash.unpadded +=
			vliType(s.blockHeader.size) + s.block.compressed
		s.block.hash.unpadded += vliType(checkSizes[s.CheckType])
		s.block.hash.uncompressed += s.block.uncompressed
		var buf [2 * 8]byte // 2*Sizeof(vliType)
		putLE64(uint64(s.block.hash.unpadded), buf[:])
		putLE64(uint64(s.block.hash.uncompressed), buf[8:])
		_, _ = s.block.hash.sha256.Write(buf[:])
		s.block.count++
	}
	return ret
}

/* Update the Index size and the CRC32 hash. */
func indexUpdate(s *xzDec, b *xzBuf) {
	inUsed := b.inPos - s.inStart
	s.index.size += vliType(inUsed)
	_, _ = s.crc32.Write(b.in[s.inStart : s.inStart+inUsed])
}

/*
 * Decode the Number of Records, Unpadded Size, and Uncompressed Size
 * fields from the Index field. That is, Index Padding and CRC32 are not
 * decoded by this function.
 *
 * This can return xzOK (more input needed), xzStreamEnd (everything
 * successfully decoded), or xzDataError (input is corrupt).
 */
func decIndex(s *xzDec, b *xzBuf) xzRet {
	var ret xzRet
	for {
		ret = decVLI(s, b.in, &b.inPos)
		if ret != xzStreamEnd {
			indexUpdate(s, b)
			return ret
		}
		switch s.index.sequence {
		case seqIndexCount:
			s.index.count = s.vli
			/*
			 * Validate that the Number of Records field
			 * indicates the same number of Records as
			 * there were Blocks in the Stream.
			 */
			if s.index.count != s.block.count {
				return xzDataError
			}
			s.index.sequence = seqIndexUnpadded
		case seqIndexUnpadded:
			s.index.hash.unpadded += s.vli
			s.index.sequence = seqIndexUncompressed
		case seqIndexUncompressed:
			s.index.hash.uncompressed += s.vli
			var buf [2 * 8]byte // 2*Sizeof(vliType)
			putLE64(uint64(s.index.hash.unpadded), buf[:])
			putLE64(uint64(s.index.hash.uncompressed), buf[8:])
			_, _ = s.index.hash.sha256.Write(buf[:])
			s.index.count--
			s.index.sequence = seqIndexUnpadded
		}
		if !(s.index.count > 0) {
			break
		}
	}
	return xzStreamEnd
}

/*
 * Validate that the next 4 bytes match s.crc32.Sum(nil). s.pos must
 * be zero when starting to validate the first byte.
 */
func crcValidate(s *xzDec, b *xzBuf) xzRet {
	sum := s.crc32.Sum(nil)
	// CRC32 - reverse slice
	sum[0], sum[1], sum[2], sum[3] = sum[3], sum[2], sum[1], sum[0]
	for {
		if b.inPos == len(b.in) {
			return xzOK
		}
		if sum[s.pos] != b.in[b.inPos] {
			return xzDataError
		}
		b.inPos++
		s.pos++
		if !(s.pos < 4) {
			break
		}
	}
	s.crc32.Reset()
	s.pos = 0
	return xzStreamEnd
}

/*
 * Validate that the next 4/8/32 bytes match s.check.Sum(nil). s.pos
 * must be zero when starting to validate the first byte.
 */
func checkValidate(s *xzDec, b *xzBuf) xzRet {
	sum := s.check.Sum(nil)
	if s.CheckType == CheckCRC32 || s.CheckType == CheckCRC64 {
		// CRC32/64 - reverse slice
		for i, j := 0, len(sum)-1; i < j; i, j = i+1, j-1 {
			sum[i], sum[j] = sum[j], sum[i]
		}
	}
	for {
		if b.inPos == len(b.in) {
			return xzOK
		}
		if sum[s.pos] != b.in[b.inPos] {
			return xzDataError
		}
		b.inPos++
		s.pos++
		if !(s.pos < len(sum)) {
			break
		}
	}
	s.check.Reset()
	s.pos = 0
	return xzStreamEnd
}

/*
 * Skip over the Check field when the Check ID is not supported.
 * Returns true once the whole Check field has been skipped over.
 */
func checkSkip(s *xzDec, b *xzBuf) bool {
	for s.pos < int(checkSizes[s.CheckType]) {
		if b.inPos == len(b.in) {
			return false
		}
		b.inPos++
		s.pos++
	}
	s.pos = 0
	return true
}

/* polynomial table used in decStreamHeader below */
var xzCRC64Table = crc64.MakeTable(crc64.ECMA)

/* Decode the Stream Header field (the first 12 bytes of the .xz Stream). */
func decStreamHeader(s *xzDec) xzRet {
	if string(s.temp.buf[:len(headerMagic)]) != headerMagic {
		return xzFormatError
	}
	if crc32.ChecksumIEEE(s.temp.buf[len(headerMagic):len(headerMagic)+2]) !=
		getLE32(s.temp.buf[len(headerMagic)+2:]) {
		return xzDataError
	}
	if s.temp.buf[len(headerMagic)] != 0 {
		return xzOptionsError
	}
	/*
	 * Of integrity checks, we support none (Check ID = 0),
	 * CRC32 (Check ID = 1), CRC64 (Check ID = 4) and SHA256 (Check ID = 10)
	 * However, we will accept other check types too, but then the check
	 * won't be verified and a warning (xzUnsupportedCheck) will be given.
	 */
	s.CheckType = CheckID(s.temp.buf[len(headerMagic)+1])
	if s.CheckType > checkMax {
		return xzOptionsError
	}
	switch s.CheckType {
	case CheckNone:
		// CheckNone: no action needed
	case CheckCRC32:
		if s.checkCRC32 == nil {
			s.checkCRC32 = crc32.NewIEEE()
		} else {
			s.checkCRC32.Reset()
		}
		s.check = s.checkCRC32
	case CheckCRC64:
		if s.checkCRC64 == nil {
			s.checkCRC64 = crc64.New(xzCRC64Table)
		} else {
			s.checkCRC64.Reset()
		}
		s.check = s.checkCRC64
	case CheckSHA256:
		if s.checkSHA256 == nil {
			s.checkSHA256 = sha256.New()
		} else {
			s.checkSHA256.Reset()
		}
		s.check = s.checkSHA256
	default:
		return xzUnsupportedCheck
	}
	return xzOK
}

/* Decode the Stream Footer field (the last 12 bytes of the .xz Stream) */
func decStreamFooter(s *xzDec) xzRet {
	if string(s.temp.buf[10:10+len(footerMagic)]) != footerMagic {
		return xzDataError
	}
	if crc32.ChecksumIEEE(s.temp.buf[4:10]) != getLE32(s.temp.buf) {
		return xzDataError
	}
	/*
	 * Validate Backward Size. Note that we never added the size of the
	 * Index CRC32 field to s->index.size, thus we use s->index.size / 4
	 * instead of s->index.size / 4 - 1.
	 */
	if s.index.size>>2 != vliType(getLE32(s.temp.buf[4:])) {
		return xzDataError
	}
	if s.temp.buf[8] != 0 || CheckID(s.temp.buf[9]) != s.CheckType {
		return xzDataError
	}
	/*
	 * Use xzStreamEnd instead of xzOK to be more convenient
	 * for the caller.
	 */
	return xzStreamEnd
}

/* Decode the Block Header and initialize the filter chain. */
func decBlockHeader(s *xzDec) xzRet {
	var ret xzRet
	/*
	 * Validate the CRC32. We know that the temp buffer is at least
	 * eight bytes so this is safe.
	 */
	crc := getLE32(s.temp.buf[len(s.temp.buf)-4:])
	s.temp.buf = s.temp.buf[:len(s.temp.buf)-4]
	if crc32.ChecksumIEEE(s.temp.buf) != crc {
		return xzDataError
	}
	s.temp.pos = 2
	/*
	 * Catch unsupported Block Flags.
	 */
	if s.temp.buf[1]&0x3C != 0 {
		return xzOptionsError
	}
	/* Compressed Size */
	if s.temp.buf[1]&0x40 != 0 {
		if decVLI(s, s.temp.buf, &s.temp.pos) != xzStreamEnd {
			return xzDataError
		}
		if s.vli >= 1<<63-8 {
			// the whole block must stay smaller than 2^63 bytes
			// the block header cannot be smaller than 8 bytes
			return xzDataError
		}
		if s.vli == 0 {
			// compressed size must be non-zero
			return xzDataError
		}
		s.blockHeader.compressed = s.vli
	} else {
		s.blockHeader.compressed = vliUnknown
	}
	/* Uncompressed Size */
	if s.temp.buf[1]&0x80 != 0 {
		if decVLI(s, s.temp.buf, &s.temp.pos) != xzStreamEnd {
			return xzDataError
		}
		s.blockHeader.uncompressed = s.vli
	} else {
		s.blockHeader.uncompressed = vliUnknown
	}
	// get total number of filters (1-4)
	filterTotal := int(s.temp.buf[1]&0x03) + 1
	// slice to hold decoded filters
	filterList := make([]struct {
		id    xzFilterID
		props uint32
	}, filterTotal)
	// decode the non-last filters which cannot be LZMA2
	for i := 0; i < filterTotal-1; i++ {
		/* Valid Filter Flags always take at least two bytes. */
		if len(s.temp.buf)-s.temp.pos < 2 {
			return xzDataError
		}
		s.temp.pos += 2
		switch id := xzFilterID(s.temp.buf[s.temp.pos-2]); id {
		case idDelta:
			// delta filter
			if s.temp.buf[s.temp.pos-1] != 0x01 {
				return xzOptionsError
			}
			/* Filter Properties contains distance - 1 */
			if len(s.temp.buf)-s.temp.pos < 1 {
				return xzDataError
			}
			props := uint32(s.temp.buf[s.temp.pos])
			s.temp.pos++
			filterList[i] = struct {
				id    xzFilterID
				props uint32
			}{id: id, props: props}
		case idBCJX86, idBCJPowerPC, idBCJIA64,
			idBCJARM, idBCJARMThumb, idBCJSPARC:
			// bcj filter
			var props uint32
			switch s.temp.buf[s.temp.pos-1] {
			case 0x00:
				props = 0
			case 0x04:
				if len(s.temp.buf)-s.temp.pos < 4 {
					return xzDataError
				}
				props = getLE32(s.temp.buf[s.temp.pos:])
				s.temp.pos += 4
			default:
				return xzOptionsError
			}
			filterList[i] = struct {
				id    xzFilterID
				props uint32
			}{id: id, props: props}
		default:
			return xzOptionsError
		}
	}
	/*
	 * decode the last filter which must be LZMA2
	 */
	if len(s.temp.buf)-s.temp.pos < 2 {
		return xzDataError
	}
	/* Filter ID = LZMA2 */
	if xzFilterID(s.temp.buf[s.temp.pos]) != idLZMA2 {
		return xzOptionsError
	}
	s.temp.pos++
	/* Size of Properties = 1-byte Filter Properties */
	if s.temp.buf[s.temp.pos] != 0x01 {
		return xzOptionsError
	}
	s.temp.pos++
	/* Filter Properties contains LZMA2 dictionary size. */
	if len(s.temp.buf)-s.temp.pos < 1 {
		return xzDataError
	}
	props := uint32(s.temp.buf[s.temp.pos])
	s.temp.pos++
	filterList[filterTotal-1] = struct {
		id    xzFilterID
		props uint32
	}{id: idLZMA2, props: props}
	/*
	 * KissMirror patch: the previous Block's filters are done with, so
	 * this Block reuses their states (each is reset below) instead of
	 * allocating and keeping new ones until the Stream ends.
	 */
	s.bcjsUsed = 0
	s.deltasUsed = 0
	/*
	 * Process the filter list and create s.chain, going from last
	 * filter (LZMA2) to first filter
	 *
	 * First, LZMA2.
	 */
	ret = xzDecLZMA2Reset(s.lzma2, byte(filterList[filterTotal-1].props))
	if ret != xzOK {
		return ret
	}
	s.chain = func(b *xzBuf) xzRet {
		return xzDecLZMA2Run(s.lzma2, b)
	}
	/*
	 * Now the non-last filters
	 */
	for i := filterTotal - 2; i >= 0; i-- {
		switch id := filterList[i].id; id {
		case idDelta:
			// delta filter
			var delta *xzDecDelta
			if s.deltasUsed < len(s.deltas) {
				delta = s.deltas[s.deltasUsed]
			} else {
				delta = xzDecDeltaCreate()
				s.deltas = append(s.deltas, delta)
			}
			s.deltasUsed++
			ret = xzDecDeltaReset(delta, int(filterList[i].props)+1)
			if ret != xzOK {
				return ret
			}
			chain := s.chain
			s.chain = func(b *xzBuf) xzRet {
				return xzDecDeltaRun(delta, b, chain)
			}
		case idBCJX86, idBCJPowerPC, idBCJIA64,
			idBCJARM, idBCJARMThumb, idBCJSPARC:
			// bcj filter
			var bcj *xzDecBCJ
			if s.bcjsUsed < len(s.bcjs) {
				bcj = s.bcjs[s.bcjsUsed]
			} else {
				bcj = xzDecBCJCreate()
				s.bcjs = append(s.bcjs, bcj)
			}
			s.bcjsUsed++
			ret = xzDecBCJReset(bcj, id, int(filterList[i].props))
			if ret != xzOK {
				return ret
			}
			chain := s.chain
			s.chain = func(b *xzBuf) xzRet {
				return xzDecBCJRun(bcj, b, chain)
			}
		}
	}
	/* The rest must be Header Padding. */
	for s.temp.pos < len(s.temp.buf) {
		if s.temp.buf[s.temp.pos] != 0x00 {
			return xzOptionsError
		}
		s.temp.pos++
	}
	s.temp.pos = 0
	s.block.compressed = 0
	s.block.uncompressed = 0
	return xzOK
}

func decMain(s *xzDec, b *xzBuf) xzRet {
	var ret xzRet
	/*
	 * Store the start position for the case when we are in the middle
	 * of the Index field.
	 */
	s.inStart = b.inPos
	for {
		switch s.sequence {
		case seqStreamHeader:
			/*
			 * Stream Header is copied to s.temp, and then
			 * decoded from there. This way if the caller
			 * gives us only little input at a time, we can
			 * still keep the Stream Header decoding code
			 * simple. Similar approach is used in many places
			 * in this file.
			 */
			if !fillTemp(s, b) {
				return xzOK
			}
			/*
			 * If decStreamHeader returns
			 * xzUnsupportedCheck, it is still possible
			 * to continue decoding. Thus, update s.sequence
			 * before calling decStreamHeader.
			 */
			s.sequence = seqBlockStart
			ret = decStreamHeader(s)
			if ret != xzOK {
				return ret
			}
			fallthrough
		case seqBlockStart:
			/* We need one byte of input to continue. */
			if b.inPos == len(b.in) {
				return xzOK
			}
			/* See if this is the beginning of the Index field. */
			if b.in[b.inPos] == 0 {
				s.inStart = b.inPos
				b.inPos++
				s.sequence = seqIndex
				break
			}
			/*
			 * Calculate the size of the Block Header and
			 * prepare to decode it.
			 */
			s.blockHeader.size = (int(b.in[b.inPos]) + 1) * 4
			s.temp.buf = s.temp.bufArray[:s.blockHeader.size]
			s.temp.pos = 0
			s.sequence = seqBlockHeader
			fallthrough
		case seqBlockHeader:
			if !fillTemp(s, b) {
				return xzOK
			}
			ret = decBlockHeader(s)
			if ret != xzOK {
				return ret
			}
			s.sequence = seqBlockUncompress
			fallthrough
		case seqBlockUncompress:
			ret = decBlock(s, b)
			if ret != xzStreamEnd {
				return ret
			}
			s.sequence = seqBlockPadding
			fallthrough
		case seqBlockPadding:
			/*
			 * Size of Compressed Data + Block Padding
			 * must be a multiple of four. We don't need
			 * s->block.compressed for anything else
			 * anymore, so we use it here to test the size
			 * of the Block Padding field.
			 */
			for s.block.compressed&3 != 0 {
				if b.inPos == len(b.in) {
					return xzOK
				}
				if b.in[b.inPos] != 0 {
					return xzDataError
				}
				b.inPos++
				s.block.compressed++
			}
			s.sequence = seqBlockCheck
			fallthrough
		case seqBlockCheck:
			switch s.CheckType {
			case CheckCRC32, CheckCRC64, CheckSHA256:
				ret = checkValidate(s, b)
				if ret != xzStreamEnd {
					return ret
				}
			default:
				if !checkSkip(s, b) {
					return xzOK
				}
			}
			s.sequence = seqBlockStart
		case seqIndex:
			ret = decIndex(s, b)
			if ret != xzStreamEnd {
				return ret
			}
			s.sequence = seqIndexPadding
			fallthrough
		case seqIndexPadding:
			for (s.index.size+vliType(b.inPos-s.inStart))&3 != 0 {
				if b.inPos == len(b.in) {
					indexUpdate(s, b)
					return xzOK
				}
				if b.in[b.inPos] != 0 {
					return xzDataError
				}
				b.inPos++
			}
			/* Finish the CRC32 value and Index size. */
			indexUpdate(s, b)
			/* Compare the hashes to validate the Index field. */
			if !bytes.Equal(
				s.block.hash.sha256.Sum(nil), s.index.hash.sha256.Sum(nil)) {
				return xzDataError
			}
			s.sequence = seqIndexCRC32
			fallthrough
		case seqIndexCRC32:
			ret = crcValidate(s, b)
			if ret != xzStreamEnd {
				return ret
			}
			s.temp.buf = s.temp.bufArray[:streamHeaderSize]
			s.sequence = seqStreamFooter
			fallthrough
		case seqStreamFooter:
			if !fillTemp(s, b) {
				return xzOK
			}
			return decStreamFooter(s)
		}
	}
	/* Never reached */
}

/**
 * xzDecRun - Run the XZ decoder
 * @s:         Decoder state allocated using xzDecInit
 * @b:         Input and output buffers
 *
 * See xzRet for details of return values.
 *
 * xzDecRun is a wrapper for decMain to handle some special cases.
 *
 * We must return xzBufError when it seems clear that we are not
 * going to make any progress anymore. This is to prevent the caller
 * from calling us infinitely when the input file is truncated or
 * otherwise corrupt. Since zlib-style API allows that the caller
 * fills the input buffer only when the decoder doesn't produce any
 * new output, we have to be careful to avoid returning xzBufError
 * too easily: xzBufError is returned only after the second
 * consecutive call to xzDecRun that makes no progress.
 */
func xzDecRun(s *xzDec, b *xzBuf) xzRet {
	inStart := b.inPos
	outStart := b.outPos
	ret := decMain(s, b)
	if ret == xzOK && inStart == b.inPos && outStart == b.outPos {
		if s.allowBufError {
			ret = xzBufError
		}
		s.allowBufError = true
	} else {
		s.allowBufError = false
	}
	return ret
}

/**
 * xzDecInit - Allocate and initialize a XZ decoder state
 * @dictMax:    Maximum size of the LZMA2 dictionary (history buffer) for
 *              decoding. LZMA2 dictionary is always 2^n bytes
 *              or 2^n + 2^(n-1) bytes (the latter sizes are less common
 *              in practice), so other values for dictMax don't make sense.
 *
 * dictMax specifies the maximum allowed dictionary size that xzDecRun
 * may allocate once it has parsed the dictionary size from the stream
 * headers. This way excessive allocations can be avoided while still
 * limiting the maximum memory usage to a sane value to prevent running the
 * system out of memory when decompressing streams from untrusted sources.
 *
 * xzDecInit returns a pointer to an xzDec, which is ready to be used with
 * xzDecRun.
 */
func xzDecInit(dictMax uint32, header *Header) *xzDec {
	s := new(xzDec)
	s.crc32 = crc32.NewIEEE()
	s.Header = header
	s.block.hash.sha256 = sha256.New()
	s.index.hash.sha256 = sha256.New()
	s.lzma2 = xzDecLZMA2Create(dictMax)
	xzDecReset(s)
	return s
}

/**
 * xzDecReset - Reset an already allocated decoder state
 * @s:          Decoder state allocated using xzDecInit
 *
 * This function can be used to reset the decoder state without
 * reallocating memory with xzDecInit.
 */
func xzDecReset(s *xzDec) {
	s.sequence = seqStreamHeader
	s.allowBufError = false
	s.pos = 0
	s.crc32.Reset()
	s.check = nil
	s.CheckType = checkUnset
	s.block.compressed = 0
	s.block.uncompressed = 0
	s.block.count = 0
	s.block.hash.unpadded = 0
	s.block.hash.uncompressed = 0
	s.block.hash.sha256.Reset()
	s.index.sequence = seqIndexCount
	s.index.size = 0
	s.index.count = 0
	s.index.hash.unpadded = 0
	s.index.hash.uncompressed = 0
	s.index.hash.sha256.Reset()
	s.temp.pos = 0
	s.temp.buf = s.temp.bufArray[:streamHeaderSize]
	s.chain = nil
	s.bcjsUsed = 0
	s.deltasUsed = 0
}
```

Replace `internal/xz/doc.go`:

```go
// Package xz implements XZ decompression natively in Go.
//
// # Usage
//
// For ease of use, this package is designed to have a similar API to
// compress/gzip. See the examples for further details.
//
// # Implementation
//
// This package is a translation from C to Go of XZ Embedded
// (http://tukaani.org/xz/embedded.html) with enhancements made so as
// to implement all mandatory and optional parts of the XZ file format
// specification v1.0.4. It supports all filters and block check
// types, supports multiple streams, and performs index verification
// using SHA-256 as recommended by the specification.
//
// # Speed
//
// On the author's Intel Ivybridge i5, decompression speed is about
// half that of the standard XZ Utils (tested with a recent linux
// kernel tarball).
//
// # Thanks
//
// Thanks are due to Lasse Collin and Igor Pavlov, the authors of XZ
// Embedded, on whose code package xz is based. It would not exist
// without their decision to allow others to modify and reuse their
// code.
//
// # Bug reports
//
// For bug reports relating to this package please contact the author
// through https://github.com/xi2/xz/issues, and not the authors of XZ
// Embedded.
package xz
```

Replace `internal/xz/example_test.go`:

```go
/*
 * Package xz examples
 *
 * Author: Michael Cross <https://github.com/xi2>
 *
 * This file has been put into the public domain.
 * You can do whatever you want with this file.
 */

package xz_test

import (
	"bytes"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"os"
	"path/filepath"

	"github.com/jonhicks/kissmirror/internal/xz"
)

func ExampleNewReader() {
	// load some XZ data into memory
	data, err := ioutil.ReadFile(
		filepath.Join("testdata", "xz-utils", "good-1-check-sha256.xz"))
	if err != nil {
		log.Fatal(err)
	}
	// create an xz.Reader to decompress the data
	r, err := xz.NewReader(bytes.NewReader(data), 0)
	if err != nil {
		log.Fatal(err)
	}
	// write the decompressed data to os.Stdout
	_, err = io.Copy(os.Stdout, r)
	if err != nil {
		log.Fatal(err)
	}
	// Output:
	// Hello
	// World!
}

func ExampleReader_Multistream() {
	// load some XZ data into memory
	data, err := ioutil.ReadFile(
		filepath.Join("testdata", "xz-utils", "good-1-check-sha256.xz"))
	if err != nil {
		log.Fatal(err)
	}
	// create a MultiReader that will read the data twice
	mr := io.MultiReader(bytes.NewReader(data), bytes.NewReader(data))
	// create an xz.Reader from the MultiReader
	r, err := xz.NewReader(mr, 0)
	if err != nil {
		log.Fatal(err)
	}
	// set Multistream mode to false
	r.Multistream(false)
	// decompress the first stream
	_, err = io.Copy(os.Stdout, r)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Read first stream")
	// reset the XZ reader so it is ready to read the second stream
	err = r.Reset(nil)
	if err != nil {
		log.Fatal(err)
	}
	// set Multistream mode to false again
	r.Multistream(false)
	// decompress the second stream
	_, err = io.Copy(os.Stdout, r)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Read second stream")
	// reset the XZ reader so it is ready to read further streams
	err = r.Reset(nil)
	// confirm that the second stream was the last one
	if err == io.EOF {
		fmt.Println("No more streams")
	}
	// Output:
	// Hello
	// World!
	// Read first stream
	// Hello
	// World!
	// Read second stream
	// No more streams
}
```

Replace `internal/xz/reader_test.go`:

```go
/*
 * Package xz tests
 *
 * Author: Michael Cross <https://github.com/xi2>
 *
 * This file has been put into the public domain.
 * You can do whatever you want with this file.
 */

package xz_test

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/jonhicks/kissmirror/internal/xz"
)

type testFile struct {
	file   string
	md5sum string
	err    error
}

// Note that the md5sums below were generated with XZ Utils and
// XZ Embedded, not with this package.

var badFiles = []testFile{
	{
		file:   "bad-0-backward_size.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-0cat-alone.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrFormat,
	},
	{
		file:   "bad-0cat-header_magic.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrFormat,
	},
	{
		file:   "bad-0catpad-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-0-empty-truncated.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrBuf,
	},
	{
		file:   "bad-0-footer_magic.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-0-header_magic.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrFormat,
	},
	{
		file:   "bad-0-nonempty_index.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-0pad-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-1.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-2.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-3.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-4.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-5.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-block_header-6.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-check-crc32.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-check-crc64.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-check-sha256.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-1.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-2.xz",
		md5sum: "211dbb3d39f3c244585397f6d3c09be3",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-3.xz",
		md5sum: "211dbb3d39f3c244585397f6d3c09be3",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-4.xz",
		md5sum: "6492b8d167aee3ca222d07a49d24015a",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-5.xz",
		md5sum: "6492b8d167aee3ca222d07a49d24015a",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-6.xz",
		md5sum: "09f7e02f1290be211da707a266f153b3",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-7.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-lzma2-8.xz",
		md5sum: "211dbb3d39f3c244585397f6d3c09be3",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-stream_flags-1.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-stream_flags-2.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-stream_flags-3.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-vli-1.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-1-vli-2.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-compressed_data_padding.xz",
		md5sum: "09f7e02f1290be211da707a266f153b3",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-index-1.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-index-2.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-index-3.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-index-4.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
	{
		file:   "bad-2-index-5.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    xz.ErrData,
	},
}

var goodFiles = []testFile{
	{
		file:   "good-0cat-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    nil,
	},
	{
		file:   "good-0catpad-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    nil,
	},
	{
		file:   "good-0-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    nil,
	},
	{
		file:   "good-0pad-empty.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    nil,
	},
	{
		file:   "good-1-3delta-lzma2.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    nil,
	},
	{
		file:   "good-1-block_header-1.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-block_header-2.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-block_header-3.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-check-crc32.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-check-crc64.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-check-none.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-check-sha256.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
	{
		file:   "good-1-delta-lzma2.tiff.xz",
		md5sum: "c692be6d1987989af5eeafc329085ad2",
		err:    nil,
	},
	{
		file:   "good-1-lzma2-1.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    nil,
	},
	{
		file:   "good-1-lzma2-2.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    nil,
	},
	{
		file:   "good-1-lzma2-3.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    nil,
	},
	{
		file:   "good-1-lzma2-4.xz",
		md5sum: "c214a5e586cb3f0673cc6138f7de25ab",
		err:    nil,
	},
	{
		file:   "good-1-lzma2-5.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    nil,
	},
	{
		file:   "good-1-sparc-lzma2.xz",
		md5sum: "835f2865f1d7c7ad2c7de0d5fd07faef",
		err:    nil,
	},
	{
		file:   "good-1-x86-lzma2.xz",
		md5sum: "ce212d6a1cfe73d8395a2b42f94c2419",
		err:    nil,
	},
	{
		file:   "good-2-lzma2.xz",
		md5sum: "fbf68a8e34b2ded53bba54e68794b4fe",
		err:    nil,
	},
}

var unsupportedFiles = []testFile{
	{
		file:   "unsupported-block_header.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrOptions,
	},
	{
		file:   "unsupported-check.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrUnsupportedCheck,
	},
	{
		file:   "unsupported-filter_flags-1.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrOptions,
	},
	{
		file:   "unsupported-filter_flags-2.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrOptions,
	},
	{
		file:   "unsupported-filter_flags-3.xz",
		md5sum: "d41d8cd98f00b204e9800998ecf8427e",
		err:    xz.ErrOptions,
	},
}

var otherFiles = []testFile{
	{
		file:   "good-1-x86-lzma2-offset-2048.xz",
		md5sum: "ce212d6a1cfe73d8395a2b42f94c2419",
		err:    nil,
	},
	{
		file:   "good-2-lzma2-corrupt.xz",
		md5sum: "d9c5223e7e6e305e6c1c6ed73789df88",
		err:    xz.ErrData,
	},
	{
		file:   "words.xz",
		md5sum: "00e28a90cb4a975fdaa3b375d3124a66",
		err:    nil,
	},
	{
		file:   "random-1mb.xz",
		md5sum: "3f04b090e5d26a1cbeea53c21ebcad03",
		err:    nil,
	},
	{
		file:   "zeros-100mb.xz",
		md5sum: "0f86d7c5a6180cf9584c1d21144d85b0",
		err:    nil,
	},
}

func openTestFile(file string) (*os.File, error) {
	f, err := os.Open(filepath.Join("testdata", "xz-utils", file))
	if err == nil {
		return f, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	f, err = os.Open(filepath.Join("testdata", "other", file))
	if err == nil {
		return f, nil
	}
	return nil, err
}

func readTestFile(file string) ([]byte, error) {
	b, err := ioutil.ReadFile(filepath.Join("testdata", "xz-utils", file))
	if err == nil {
		return b, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	b, err = ioutil.ReadFile(filepath.Join("testdata", "other", file))
	if err == nil {
		return b, nil
	}
	return nil, err
}

// testFileData returns the data (md5sum and err) associated with the
// named testFile
func testFileData(file string) (md5sum string, err error) {
	fileList := badFiles
	fileList = append(fileList, goodFiles...)
	fileList = append(fileList, unsupportedFiles...)
	fileList = append(fileList, otherFiles...)
	for _, f := range fileList {
		if f.file == file {
			return f.md5sum, f.err
		}
	}
	return "", nil
}

// testFileList tests the decoding of a list of files against their
// expected error and md5sum.
func testFileList(t *testing.T, files []testFile, reuseReader bool) {
	var r *xz.Reader
	var err error
	if reuseReader {
		r, err = xz.NewReader(nil, 0)
	}
	for _, f := range files {
		func() {
			var fr *os.File
			fr, err = openTestFile(f.file)
			if err != nil {
				t.Fatal(err)
			}
			defer fr.Close()
			hash := md5.New()
			switch reuseReader {
			case true:
				err = r.Reset(fr)
			case false:
				r, err = xz.NewReader(fr, 0)
			}
			if err == nil {
				_, err = io.Copy(hash, r)
			}
			if err != f.err {
				t.Fatalf("%s: wanted error: %v, got: %v\n", f.file, f.err, err)
			}
			md5sum := fmt.Sprintf("%x", hash.Sum(nil))
			if f.md5sum != md5sum {
				t.Fatalf(
					"%s: wanted md5: %v, got: %v\n", f.file, f.md5sum, md5sum)
			}
		}()
	}
}

// testFileListByteReads tests the decoding of a list of files against
// their expected error and md5sum. It uses a one byte input buffer
// and one byte output buffer for each run of the decoder.
func testFileListByteReads(t *testing.T, files []testFile) {
	for _, f := range files {
		func() {
			fr, err := openTestFile(f.file)
			if err != nil {
				t.Fatal(err)
			}
			defer fr.Close()
			hash := md5.New()
			obr := iotest.OneByteReader(fr)
			r, err := xz.NewReader(obr, 0)
			if err == nil {
				b := make([]byte, 1)
				var n int
				for err == nil {
					n, err = r.Read(b)
					if n == 1 {
						_, _ = hash.Write(b)
					}
				}
				if err == io.EOF {
					err = nil
				}
			}
			if err != f.err {
				t.Fatalf("%s: wanted error: %v, got: %v\n", f.file, f.err, err)
			}
			md5sum := fmt.Sprintf("%x", hash.Sum(nil))
			if f.md5sum != md5sum {
				t.Fatalf(
					"%s: wanted md5: %v, got: %v\n", f.file, f.md5sum, md5sum)
			}
		}()
	}
}

func TestBadFiles(t *testing.T) {
	testFileList(t, badFiles, false)
}

func TestGoodFiles(t *testing.T) {
	testFileList(t, goodFiles, false)
}

func TestUnsupportedFiles(t *testing.T) {
	testFileList(t, unsupportedFiles, false)
}

func TestOtherFiles(t *testing.T) {
	testFileList(t, otherFiles, false)
}

func TestMemlimit(t *testing.T) {
	data, err := readTestFile("words.xz")
	if err != nil {
		t.Fatal(err)
	}
	r, err := xz.NewReader(bytes.NewReader(data), 1<<25)
	if err == nil {
		b := new(bytes.Buffer)
		_, err = io.Copy(b, r)
	}
	if err != xz.ErrMemlimit {
		t.Fatalf("wanted error: %v, got: %v\n", xz.ErrMemlimit, err)
	}
}

// test to ensure that decoder errors are not returned prematurely
// the test file returns 6 decoded bytes before corruption occurs
func TestPrematureError(t *testing.T) {
	data, err := readTestFile("good-2-lzma2-corrupt.xz")
	if err != nil {
		t.Fatal(err)
	}
	r, err := xz.NewReader(bytes.NewReader(data), 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	n, err := r.Read(b)
	if n != 2 || err != nil {
		t.Fatalf("Read returned: (%d,%v), expected: (2,%v)\n", n, err, nil)
	}
	n, err = r.Read(b)
	if n != 2 || err != nil {
		t.Fatalf("Read returned: (%d,%v), expected: (2,%v)\n", n, err, nil)
	}
	n, err = r.Read(b)
	if n != 2 || err != xz.ErrData {
		t.Fatalf("Read returned: (%d,%v), expected: (2,%v)\n",
			n, err, xz.ErrData)
	}
}

func TestMultipleBadReads(t *testing.T) {
	data, err := readTestFile("good-2-lzma2-corrupt.xz")
	if err != nil {
		t.Fatal(err)
	}
	r, err := xz.NewReader(bytes.NewReader(data), 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 100)
	n, err := r.Read(b)
	if n != 6 || err != xz.ErrData {
		t.Fatalf("Read returned: (%d,%v), expected: (6,%v)\n",
			n, err, xz.ErrData)
	}
	n, err = r.Read(b)
	if n != 0 || err != xz.ErrData {
		t.Fatalf("Read returned: (%d,%v), expected: (0,%v)\n",
			n, err, xz.ErrData)
	}
	n, err = r.Read(b)
	if n != 0 || err != xz.ErrData {
		t.Fatalf("Read returned: (%d,%v), expected: (0,%v)\n",
			n, err, xz.ErrData)
	}
}

// TestByteReads decodes the test files with a one byte input buffer
// and one byte output buffer. This should exercise the stream decoder
// and filter code nicely by testing most of the xzOK exits paths.
func TestByteReads(t *testing.T) {
	fileList := badFiles
	fileList = append(fileList, goodFiles...)
	fileList = append(fileList, unsupportedFiles...)
	fileList = append(fileList, otherFiles...)
	fileListSmall := []testFile{}
	for _, f := range fileList {
		if f.file != "zeros-100mb.xz" {
			fileListSmall = append(fileListSmall, f)
		}
	}
	testFileListByteReads(t, fileListSmall)
}

func TestMultistream(t *testing.T) {
	files := []string{
		"good-1-x86-lzma2-offset-2048.xz",
		"random-1mb.xz",
		"words.xz",
		"good-1-x86-lzma2-offset-2048.xz",
		"random-1mb.xz",
		"words.xz",
	}
	var readers []io.Reader
	for _, f := range files {
		data, err := readTestFile(f)
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, bytes.NewReader(data))
	}
	mr := io.MultiReader(readers...)
	r, err := xz.NewReader(mr, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		r.Multistream(false)
		hash := md5.New()
		_, err = io.Copy(hash, r)
		if err != nil {
			t.Fatalf("%s: wanted copy error: %v, got: %v\n", f, nil, err)
		}
		md5sum := fmt.Sprintf("%x", hash.Sum(nil))
		wantedMD5, _ := testFileData(f)
		if wantedMD5 != md5sum {
			t.Fatalf(
				"%s: wanted md5: %v, got: %v\n", f, wantedMD5, md5sum)
		}
		err = r.Reset(nil)
		var wantedErr error
		switch {
		case i < len(files)-1:
			wantedErr = nil
		case i == len(files)-1:
			wantedErr = io.EOF
		}
		if wantedErr != err {
			t.Fatalf("%s: wanted reset error: %v, got: %v\n",
				f, wantedErr, err)
		}
	}
}

// TestReuseReader decodes the test files reusing the same Reader for
// all files instead of allocating a new Reader for each file.
func TestReuseReader(t *testing.T) {
	fileList := badFiles
	fileList = append(fileList, goodFiles...)
	fileList = append(fileList, unsupportedFiles...)
	fileList = append(fileList, otherFiles...)
	testFileList(t, fileList, true)
}

// TestReuseReaderPartialReads repeatedly tests decoding a file with a
// reused Reader that has been used immediately before to partially
// decode a file. The amount of partial decoding before the full
// decode is varied on each loop iteration.
func TestReuseReaderPartialReads(t *testing.T) {
	data, err := readTestFile("words.xz")
	if err != nil {
		t.Fatal(err)
	}
	z, err := xz.NewReader(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= 80000; i += 10000 {
		err = z.Reset(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, i)
		_, err = io.ReadFull(z, b)
		if err != nil {
			t.Fatalf("io.ReadFull: wanted error: %v, got: %v\n", nil, err)
		}
		err = z.Reset(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		hash := md5.New()
		_, err = io.Copy(hash, z)
		if err != nil {
			t.Fatalf("io.Copy: wanted error: %v, got: %v\n", nil, err)
		}
		md5sum := fmt.Sprintf("%x", hash.Sum(nil))
		wantedMD5, _ := testFileData("words.xz")
		if wantedMD5 != md5sum {
			t.Fatalf(
				"hash.Sum: wanted md5: %v, got: %v\n", wantedMD5, md5sum)
		}
	}
}
```

Create `internal/format/apt/paths.go`:

```go
package apt

import (
	"net/url"
	"slices"
	"strings"
)

// class is what the format does with a path (apt spec §4.1). The class
// decides the handling, not the upstream: every layout of the presets maps
// one to one onto its upstream's, and is sorted by the same rules.
type class int

const (
	// classListing is a directory: a path that ends in "/", or one of the
	// directories classify names, a repo root among them. Proxied, never
	// cached.
	classListing class = iota
	// classRelease is <root>dists/<suite>/InRelease, Release or
	// Release.gpg: a revalidated object (§4.2).
	classRelease
	// classIndex is any other path under <root>dists/<suite>/ outside its
	// pool/: an immutable file named by the hash its InRelease gives (§4.3).
	classIndex
	// classPackage is a binary or source package file: an immutable file
	// verified through a held index (§4.4).
	classPackage
	// classOther is everything else whose name has an extension, a signing
	// key or a README.txt: a revalidated object, as raw (§4.5).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classRelease:
		return "release"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// The three release files of a suite (§4.2).
const (
	inRelease  = "InRelease"
	release    = "Release"
	releaseGPG = "Release.gpg"
)

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// root is everything before the first "dists" segment: "" or a path that
	// ends in "/". suite is the one segment after "dists", and rel what
	// follows "dists/<suite>/". All three are empty when the path has no
	// "dists/<suite>/<rel>" part.
	root, suite, rel string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// release, index, package, other.
//
// A listing is not only a path that ends in "/": the directories of an
// archive asked without it — <root>dists, <root>dists/<suite>, pool and
// anything under a pool segment that is not a package file — are too, and so
// is any other path whose last segment has no ".": a repo root such as
// microsoft's debian/12/prod, a PPA's <owner>/<ppa>/ubuntu or docker-ce's
// debian. The upstream answers them with a redirect and an HTML page, which
// stored would sit at a key that is the parent of every key below it, and
// the store could then hold none of them. The rule costs the files named
// without an extension outside dists/: a README, and docker-ce's key
// (<distro>/gpg), are proxied and not kept; the keys of the other presets
// (.asc, .gpg, .key) are kept.
//
// Under dists/<suite>/, a package file is one under the suite's own pool/:
// that is Docker's layout, which keeps its packages there. Any other file of
// the suite is an index file, whatever its name: the AppStream icons
// (main/dep11/icons-48x48.tar.gz) and the installer's images
// (main/installer-amd64/.../netboot.tar.gz) are listed in the release file
// like the Packages indexes, and verified the same way. A package name there
// that the release file does not list (a flat repository keeping its .deb
// files beside its indexes) is handed to the package path by serveIndex.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	segs := strings.Split(p, "/")
	name := segs[len(segs)-1]
	// The first "dists" segment decides.
	if i := slices.Index(segs, "dists"); i >= 0 {
		if i+2 >= len(segs) {
			// <root>dists or <root>dists/<suite>: a directory.
			l.class = classListing
			return l
		}
		l.root = strings.Join(segs[:i], "/")
		if l.root != "" {
			l.root += "/"
		}
		l.suite = segs[i+1]
		l.rel = strings.Join(segs[i+2:], "/")
		switch {
		case l.rel == inRelease || l.rel == release || l.rel == releaseGPG:
			l.class = classRelease
		case l.rel == "pool" || strings.HasPrefix(l.rel, "pool/"):
			l.class = classListing
			if isPackageFile(name) {
				l.class = classPackage
			}
		default:
			l.class = classIndex
		}
		return l
	}
	switch {
	case isPackageFile(name):
		l.class = classPackage
	case slices.Contains(segs, "pool") || !strings.Contains(name, "."):
		l.class = classListing
	default:
		l.class = classOther
	}
	return l
}

// isPackageFile reports whether a file name is a binary or source package
// file (§4.1): .deb, .udeb, .ddeb, .dsc, .diff.gz, or a name that contains
// ".tar." (orig and debian tarballs, whatever their compression).
func isPackageFile(name string) bool {
	for _, ext := range []string{".deb", ".udeb", ".ddeb", ".dsc", ".diff.gz"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	return strings.Contains(name, ".tar.")
}

// isBinaryPackage reports whether a package file is a binary package, which
// a Packages index lists; the others are source files, which Sources lists.
func isBinaryPackage(name string) bool {
	return strings.HasSuffix(name, ".deb") || strings.HasSuffix(name, ".udeb") || strings.HasSuffix(name, ".ddeb")
}

// packageArch is the architecture a binary package's file name ends with:
// "amd64" for hello_2.10-3_amd64.deb, "all" for an architecture-independent
// one, "" when the name does not follow the <name>_<version>_<arch> rule.
func packageArch(name string) string {
	i := strings.LastIndexByte(name, '.')
	j := strings.LastIndexByte(name, '_')
	if i < 0 || j < 0 || j > i {
		return ""
	}
	return name[j+1 : i]
}

// byHash splits a path relative to dists/<suite>/ of the form
// <dir>/by-hash/<algo>/<hex>. dir is "" for a by-hash directory at the top
// of the suite.
func byHash(rel string) (dir, algo, hex string, ok bool) {
	segs := strings.Split(rel, "/")
	n := len(segs)
	if n < 3 || segs[n-3] != "by-hash" {
		return "", "", "", false
	}
	return strings.Join(segs[:n-3], "/"), segs[n-2], segs[n-1], true
}

// indexKey is the store key of an index file (§4.1, brief §C): the by-hash
// name of its sha256 in the directory the file is listed in, so that a plain
// path and its by-hash name are one stored object.
func indexKey(root, suite, dir, hex string) string {
	k := root + "dists/" + suite + "/"
	if dir != "" {
		k += dir + "/"
	}
	return k + "by-hash/SHA256/" + hex
}

// dirOf is the directory of a path relative to dists/<suite>/, "" at the
// top of the suite.
func dirOf(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}

// lastSegment is the file name of a path.
func lastSegment(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// isSHA256Hex reports whether s is a sha256 in lowercase hex, which is how
// every archive writes it and how the store keys by-hash names.
func isSHA256Hex(s string) bool { return len(s) == 64 && isLowerHex(s) }

// isSHA512Hex is isSHA256Hex for a sha512.
func isSHA512Hex(s string) bool { return len(s) == 128 && isLowerHex(s) }

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// engineHash is the sha256 as the engine's Resolve takes it: "<algo>:<hex>",
// the algorithm named, the hex in lower case (npm spec §4.4). It is the one
// place that says so (brief §C).
func engineHash(hex string) string { return "sha256:" + hex }

// Content types, used when the upstream sends none (brief §C).
const (
	textPlainUTF8 = "text/plain; charset=utf-8"
	debPackage    = "application/vnd.debian.binary-package"
	octetStream   = "application/octet-stream"
)

// contentType is what an object of a class is labelled with when the
// upstream says nothing (deb.debian.org sends no Content-Type on by-hash
// names), from its file name. A by-hash name says nothing of what it holds:
// it is application/octet-stream here, and serveIndex labels it from the
// path the release file gives its hash, when a table held gives one. The
// label is stored with the object, so it is also what the plain path served
// from the same object goes out with.
func contentType(l location) string {
	name := lastSegment(l.path)
	switch l.class {
	case classRelease:
		if name == releaseGPG {
			return "application/pgp-signature"
		}
		return textPlainUTF8
	case classIndex:
		if _, _, _, ok := byHash(l.rel); ok {
			return octetStream
		}
		return compressionType(name)
	case classPackage:
		if isBinaryPackage(name) {
			return debPackage
		}
	}
	return octetStream
}

// compressionType is the content type of an index file by its extension.
func compressionType(name string) string {
	switch {
	case strings.HasSuffix(name, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(name, ".bz2"):
		return "application/x-bzip2"
	case strings.HasSuffix(name, ".zst"):
		return "application/zstd"
	case strings.HasSuffix(name, ".lzma"):
		return "application/x-lzma"
	}
	return "text/plain"
}
```

Create `internal/format/apt/release.go`:

```go
package apt

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// releaseFile is what the format reads from a suite's InRelease or Release
// (apt spec §4.2): the hash table of its index files, and the few fields
// that decide how they are fetched. Every other field is ignored.
type releaseFile struct {
	Suite, Codename string
	// AcquireByHash says that the upstream keeps every index file under
	// <dir>/by-hash/SHA256/<hex> too, where the objects of the previous
	// generations stay for a while (§13): a fill asks for that URL, which
	// can never hold other bytes than the ones named.
	AcquireByHash bool
	// ValidUntil is when apt stops accepting this file; zero when the field
	// is absent or unreadable (§4.6).
	ValidUntil time.Time
	// SHA256 maps the path of each index file, relative to dists/<suite>/, to
	// its hash. It is nil when the file has no SHA256 section, or none that
	// parses: the suite's index files are then served as other-class objects
	// (§4.3).
	SHA256 map[string]fileHash
	// SHA512 maps a sha512 to the path it names. apt asks for
	// by-hash/SHA512/<hex> when a Release lists SHA512 (apt-ftparchive
	// writes it by default), and the store keeps each index file once, under
	// its sha256: this is how the one is found from the other. nil when the
	// section is absent.
	SHA512 map[string]string
}

// fileHash is one line of a SHA256 section.
type fileHash struct {
	Hex  string
	Size int64
}

// errNotSigned is the error of an InRelease that does not start with the
// clearsign framing: apt refuses it, and the format does not read it.
var errNotSigned = errors.New("apt: the InRelease is not a clearsigned message")

// The clearsign framing of RFC 4880 §7.
const (
	beginSigned    = "-----BEGIN PGP SIGNED MESSAGE-----"
	beginSignature = "-----BEGIN PGP SIGNATURE-----"
)

// parseInRelease reads a clearsigned InRelease without verifying it (§2:
// the signatures pass through, and the clients verify them). It strips the
// framing — the BEGIN line, the Hash: armor headers up to the blank line,
// the signature block — undoes the dash-escaping of lines that start with
// "- ", accepts LF and CRLF, and parses the signed body.
func parseInRelease(b []byte) (*releaseFile, error) {
	lines := splitLines(string(b))
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i == len(lines) || strings.TrimRight(lines[i], " \t") != beginSigned {
		return nil, errNotSigned
	}
	// The armor headers ("Hash: SHA512") end at the first blank line.
	for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
		if !strings.Contains(lines[i], ":") {
			return nil, errors.New("apt: the InRelease has a malformed armor header")
		}
	}
	if i == len(lines) {
		return nil, errors.New("apt: the InRelease has no signed text")
	}
	var body []string
	signed := false
	for i++; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimRight(line, " \t") == beginSignature {
			signed = true
			break
		}
		// Dash-escaping (RFC 4880 §7.1): a line of the text that starts with
		// "-" is written "- -..."; the escape is dropped here.
		body = append(body, strings.TrimPrefix(line, "- "))
	}
	if !signed {
		return nil, errors.New("apt: the InRelease has no signature block")
	}
	return parseReleaseFields(body)
}

// parseRelease reads an unsigned Release: the same fields, no framing.
func parseRelease(b []byte) (*releaseFile, error) {
	return parseReleaseFields(splitLines(string(b)))
}

// splitLines splits a text into lines, LF or CRLF.
func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// parseReleaseFields parses the first deb822 paragraph of a Release body.
// Field names are case-insensitive; a line that starts with a space or a tab
// continues the field before it; a line that starts with "#" is a comment.
// A line of a hash section that does not read "<hex> <size> <path>", with a
// path that could be a key, is skipped: one bad line must not take the
// suite's consistency away.
func parseReleaseFields(lines []string) (*releaseFile, error) {
	rf := &releaseFile{}
	field, seen := "", false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if seen {
				break // the end of the first paragraph
			}
			continue
		}
		if line[0] == '#' {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if field == "" {
				return nil, errors.New("apt: a Release starts with a continuation line")
			}
			switch field {
			case "sha256":
				if p, h, ok := hashLine(line, isSHA256Hex); ok {
					rf.SHA256[p] = h
				}
			case "sha512":
				if p, h, ok := hashLine(line, isSHA512Hex); ok {
					rf.SHA512[h.Hex] = p
				}
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" {
			return nil, errors.New("apt: a Release line is neither a field nor a continuation")
		}
		field, seen = strings.ToLower(strings.TrimSpace(name)), true
		value = strings.TrimSpace(value)
		switch field {
		case "suite":
			rf.Suite = value
		case "codename":
			rf.Codename = value
		case "acquire-by-hash":
			rf.AcquireByHash = strings.EqualFold(value, "yes")
		case "valid-until":
			rf.ValidUntil = parseReleaseDate(value)
		case "sha256":
			if rf.SHA256 == nil {
				rf.SHA256 = map[string]fileHash{}
			}
		case "sha512":
			if rf.SHA512 == nil {
				rf.SHA512 = map[string]string{}
			}
		}
	}
	if !seen {
		return nil, errors.New("apt: the Release has no fields")
	}
	if len(rf.SHA256) == 0 {
		rf.SHA256 = nil
	}
	if len(rf.SHA512) == 0 {
		rf.SHA512 = nil
	}
	return rf, nil
}

// hashLine parses " <hex> <size> <path>". The path must be a valid key
// segment list: it becomes part of a store key and of an upstream URL.
func hashLine(line string, valid func(string) bool) (string, fileHash, bool) {
	f := strings.Fields(line)
	if len(f) != 3 || !valid(f[0]) {
		return "", fileHash{}, false
	}
	size, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || size < 0 || store.ValidateKey(f[2]) != nil {
		return "", fileHash{}, false
	}
	return f[2], fileHash{Hex: f[0], Size: size}, true
}

// releaseDateLayouts are the spellings of a Release date: RFC 2822, with a
// zone name ("UTC") or an offset, and a day of one or two digits.
var releaseDateLayouts = []string{
	"Mon, 02 Jan 2006 15:04:05 MST",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon, 02 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 -0700",
}

// parseReleaseDate reads a Date or Valid-Until value; zero when it does not
// parse, which the format treats as no date at all.
func parseReleaseDate(v string) time.Time {
	for _, layout := range releaseDateLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
```

Create `internal/format/apt/index.go`:

```go
package apt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/xz"
)

// indexKind says which index a file is, and so which fields name its files.
type indexKind int

const (
	// packagesIndex is a Packages index: one stanza per binary package, whose
	// Filename is the file's path from the archive root and SHA256 its hash.
	packagesIndex indexKind = iota
	// sourcesIndex is a Sources index: one stanza per source package, whose
	// Directory is the path of its files and Checksums-Sha256 one line per
	// file, "<hex> <size> <name>".
	sourcesIndex
)

// The compressions an index is read through, in the order the lookup
// prefers them when none is held (apt spec §4.4 step 2: the smallest first).
// Only what the standard library and internal/xz decode is here: an
// archive that publishes nothing else (bz2, lzma or zstd only) has its
// indexes skipped as candidates, and its package files proxied.
var readableCompressions = []string{".xz", ".gz", ""}

// splitCompression splits an index path into the index it names and the
// compression of this variant: "main/binary-amd64/Packages.xz" gives
// "main/binary-amd64/Packages" and ".xz".
func splitCompression(p string) (base, ext string) {
	for _, e := range []string{".xz", ".gz", ".bz2", ".lzma", ".zst"} {
		if b, ok := strings.CutSuffix(p, e); ok {
			return b, e
		}
	}
	return p, ""
}

// decompress returns a reader of an index's text, by its compression.
//
// An xz index is read by internal/xz (github.com/xi2/xz, a port of XZ
// Embedded, vendored and patched), under a dictionary ceiling of maxXZDict:
// a block whose LZMA2 filter declares more fails the read that brings its
// header, before anything is allocated for it, in any block of any stream,
// and the index is unreadable (§4.4 step 2: skipped, with an event). The
// reader keeps one dictionary for all the blocks and streams of a file,
// grown only when a block asks for a larger one, so a file of many small
// blocks costs one dictionary, not one per block; and it refuses an LZMA2
// chunk whose declared compressed size is not exactly what it decodes, so
// no bytes hide inside a chunk. Streams concatenated, stream padding and
// every check (none, CRC32, CRC64, SHA256) are read as xz does.
//
// A compressed index, xz or gz, is also read under an overhead guard: once
// the compressed bytes read outrun the text produced by maxIndexOverhead,
// the read fails with errIndexOverhead and the index is unreadable (skipped,
// with an event). Past the dictionary, an xz reader holds one filter state
// per BCJ or delta filter of a block, reused by the next block (the patch
// to xi2/xz: upstream kept those of every block until the stream ended),
// so what it holds does not grow with the blocks; a block that decodes to
// nothing still costs time and a few bytes of garbage, which the guard
// stops, like empty gzip members, within the first MiB of such an index.
func decompress(r io.Reader, ext string) (io.Reader, error) {
	g := &overheadGuard{}
	g.in.g, g.in.r = g, r
	switch ext {
	case ".xz":
		rd, err := xz.NewReader(&g.in, maxXZDict)
		if err != nil {
			return nil, fmt.Errorf("apt: cannot read an xz index: %w", err)
		}
		g.text = rd
		return g, nil
	case ".gz":
		rd, err := gzip.NewReader(&g.in)
		if err != nil {
			return nil, fmt.Errorf("apt: cannot read a gzip index: %w", err)
		}
		g.text = rd
		return g, nil
	case "":
		return r, nil
	}
	return nil, fmt.Errorf("apt: cannot read an index compressed as %q", ext)
}

// maxIndexOverhead is how far the compressed bytes of an index may outrun
// its text. A real Packages, Sources or Contents index always expands
// several-fold (Debian's Packages.xz is a sixth of its text), so the guard
// never trips on a genuine archive; even a text stored uncompressed costs
// only a few bytes per 64 KiB. An index of blocks or members that decode to
// nothing fails within this many bytes: xz blocks of three delta filters
// around an empty LZMA2 cost about 7 bytes of garbage per byte read (7 MiB
// allocated, none of it held), once per load at most.
const maxIndexOverhead = 1 << 20

// maxTextRead is the most text one read of a compressed index asks the
// decoder for. The text is counted when a read returns, so what the decoder
// consumes during a read is not yet matched by its text; bounding a read
// keeps that lag to maxTextRead and the decoder's input buffer (8 KiB for
// xz, 4 KiB for gzip), well inside maxIndexOverhead even for a stored text.
const maxTextRead = 64 << 10

var errIndexOverhead = errors.New("apt: an index whose compressed bytes outrun its text")

// overheadGuard is the text of a compressed index read under
// maxIndexOverhead: in is what the decoder reads the compressed bytes
// through, and text the decoder.
type overheadGuard struct {
	text      io.Reader
	in        guardedInput
	read, out int64 // compressed bytes read, text bytes produced
	tripped   bool
}

// guardedInput is the compressed input of an index, which refuses to read
// further once the bytes read outrun the text by maxIndexOverhead.
type guardedInput struct {
	g *overheadGuard
	r io.Reader
}

func (in *guardedInput) Read(p []byte) (int, error) {
	g := in.g
	if g.read > g.out+maxIndexOverhead {
		g.tripped = true
		return 0, errIndexOverhead
	}
	n, err := in.r.Read(p)
	g.read += int64(n)
	return n, err
}

func (g *overheadGuard) Read(p []byte) (int, error) {
	if len(p) > maxTextRead {
		p = p[:maxTextRead]
	}
	n, err := g.text.Read(p)
	g.out += int64(n)
	// Whatever the decoder makes of its input's refusal, the index is
	// refused.
	if g.tripped {
		return n, errIndexOverhead
	}
	return n, err
}

// maxLine is the longest line the index parser reads whole. The fields it
// needs are a path and a hash; a longer line — a Description, a list of
// Binary names — is only looked at for its field name, and the rest skipped.
const maxLine = 64 << 10

// parseIndex reads a Packages or Sources index and calls add for each file it
// lists, with the file's path from the archive root and its sha256 (§4.4
// step 2). A stanza that lacks what names its files, or names them with a
// path that could not be a key, is skipped; the input as a whole is refused
// only when it cannot be read. When add returns false the parse stops there,
// without reading further: that is how the lookup keeps an index within its
// budget.
func parseIndex(r io.Reader, kind indexKind, add func(p string, sum [32]byte) bool) error {
	br := bufio.NewReaderSize(r, maxLine)
	var st stanza
	for {
		line, err := readLine(br)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			// A blank line ends the paragraph.
			if !st.flush(kind, add) {
				return nil
			}
		} else {
			st.line(line, kind)
		}
		if errors.Is(err, io.EOF) {
			st.flush(kind, add)
			return nil
		}
	}
}

// readLine returns the next line without its end of line, or its first
// maxLine bytes when it is longer. It returns io.EOF with the last line
// when the input ends; a nil line with io.EOF means there was none.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// A long line: its start is all the parser may need, and the rest
		// is skipped up to the end of the line.
		head := append([]byte(nil), line...)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return head, err
	}
	if len(line) == 0 && err != nil {
		return nil, err
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, err
}

// maxStanzaFiles is the most files one Sources stanza lists to the parser;
// the Checksums-Sha256 lines past it are ignored. A source package has a
// handful of files (a .dsc, an orig tarball or a few, a debian tarball or
// diff, their signatures); without a bound, one stanza of a million lines —
// a small Sources.xz — would be held whole until its blank line, which the
// lookup's budget cannot stop since nothing reaches add before it.
const maxStanzaFiles = 256

// stanza collects the fields of one paragraph that name its files.
type stanza struct {
	field     string // the lowercase name of the field being read
	filename  string
	sha256    string
	directory string
	files     []sourceFile // from Checksums-Sha256, at most maxStanzaFiles
}

// sourceFile is one Checksums-Sha256 line of a Sources stanza, parsed as it
// arrives.
type sourceFile struct {
	sum  [32]byte
	name string
}

// line takes one line of a paragraph, which is not blank.
func (s *stanza) line(b []byte, kind indexKind) {
	if b[0] == ' ' || b[0] == '\t' {
		if s.field == "checksums-sha256" && kind == sourcesIndex && len(s.files) < maxStanzaFiles {
			if f, ok := parseChecksumLine(b); ok {
				s.files = append(s.files, f)
			}
		}
		return
	}
	name, value, ok := bytes.Cut(b, []byte(":"))
	if !ok {
		return // not a field: a broken line is skipped, not fatal
	}
	s.field = strings.ToLower(string(bytes.TrimSpace(name)))
	v := string(bytes.TrimSpace(value))
	switch s.field {
	case "filename":
		s.filename = v
	case "sha256":
		s.sha256 = v
	case "directory":
		s.directory = v
	}
}

// flush hands the files of the paragraph to add and starts the next one. It
// returns false when add asked to stop.
func (s *stanza) flush(kind indexKind, add func(string, [32]byte) bool) bool {
	more := true
	switch kind {
	case packagesIndex:
		if p, ok := cleanIndexPath(s.filename); ok {
			if sum, ok := parseSHA256(s.sha256); ok {
				more = add(p, sum)
			}
		}
	case sourcesIndex:
		for _, f := range s.files {
			if p, ok := cleanIndexPath(path.Join(s.directory, f.name)); ok {
				if more = add(p, f.sum); !more {
					break
				}
			}
		}
	}
	// The files' array is kept for the next stanza: it is never longer
	// than maxStanzaFiles.
	*s = stanza{files: s.files[:0]}
	return more
}

// parseChecksumLine reads a Checksums-Sha256 line, "<hex> <size> <name>",
// without allocating unless it is kept: a line that is not three fields, or
// whose name could not be one segment of a key (a "/", or longer than
// store.MaxSegment), is skipped.
func parseChecksumLine(b []byte) (sourceFile, bool) {
	var f [3][]byte
	n := 0
	for field := range bytes.FieldsSeq(b) {
		if n == len(f) {
			return sourceFile{}, false
		}
		f[n] = field
		n++
	}
	if n != len(f) || len(f[2]) > store.MaxSegment || bytes.IndexByte(f[2], '/') >= 0 {
		return sourceFile{}, false
	}
	var sum [32]byte
	if len(f[0]) != 64 {
		return sourceFile{}, false
	}
	if _, err := hex.Decode(sum[:], f[0]); err != nil {
		return sourceFile{}, false
	}
	return sourceFile{sum: sum, name: string(f[2])}, true
}

// cleanIndexPath makes a Filename or a Directory-joined name a path from the
// archive root: without the "./" a flat repository writes, and valid as a
// key, since it becomes one (§6: package URLs are built from a Filename
// checked by store.ValidateKey, so they never leave the upstream's host).
func cleanIndexPath(p string) (string, bool) {
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	if p == "" || store.ValidateKey(p) != nil {
		return "", false
	}
	return p, true
}

// parseSHA256 reads a sha256 in hex, either case.
func parseSHA256(s string) ([32]byte, bool) {
	var sum [32]byte
	if len(s) != 64 {
		return sum, false
	}
	if _, err := hex.Decode(sum[:], []byte(s)); err != nil {
		return sum, false
	}
	return sum, true
}

// maxXZDict is the largest LZMA2 dictionary an xz index may declare. The
// decoder allocates the dictionary a block header asks for, whole, before it
// decodes a byte, and a header may ask for up to 4 GiB: a crafted index of a
// few hundred bytes would reserve that much, once per concurrent load. 64 MiB
// is what xz -9 uses; Debian's and Ubuntu's indexes use 8 MiB.
const maxXZDict = 64 << 20
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apt/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/apt/archive_test.go internal/format/apt/index.go internal/format/apt/index_test.go internal/format/apt/paths.go internal/format/apt/paths_test.go internal/format/apt/release.go internal/format/apt/release_test.go internal/xz
git commit -m "feat(apt): path classes, the InRelease/Release reader, the streaming and bounded Packages/Sources parser, internal/xz (vendored xi2/xz, filter state reused per block) (apt spec §4.1–§4.4, §15)"
```

---

### Task 4: Format apt: the guides

Eight environments, rendered for the instance and for the repo they are asked for (apt spec §9.1 as amended in §15): `debian` and `ubuntu` (deb822 and one-line sources, one anchored `sed` that rewrites the image's own files, `apt.check` with `apt-cache policy`), `dockerfile` (`ARG APT_MIRROR`, one `RUN` that rewrites, updates, installs and restores the originals from `*.kissmirror.bak`), and one per third-party repository (`docker-ce`, `microsoft`, `postgresql`, `nodesource`, `ppa`: the key fetched through the mirror, a deb822 file with `Signed-By`, the suite from `/etc/os-release`). Every guide carries the five pitfalls of §9.1, with a plain-HTTP and an HTTPS variant of the first.

**Files:**
- Create: `internal/format/apt/guides.go`
- Create: `internal/format/apt/guides/common.tmpl`
- Create: `internal/format/apt/guides/debian.tmpl`
- Create: `internal/format/apt/guides/docker-ce.tmpl`
- Create: `internal/format/apt/guides/dockerfile.tmpl`
- Create: `internal/format/apt/guides/microsoft.tmpl`
- Create: `internal/format/apt/guides/nodesource.tmpl`
- Create: `internal/format/apt/guides/postgresql.tmpl`
- Create: `internal/format/apt/guides/ppa.tmpl`
- Create: `internal/format/apt/guides/ubuntu.tmpl`
- Test: `internal/format/apt/guides_test.go`

**Interfaces:**
- Consumes: `internal/guides` (`Template`, `Guide`, `Data`, `DataForHost`, `Registry`), `config.Repo` and its upstreams' presets.
- Produces: `func Templates() []guides.Template` (envs `debian`, `ubuntu`, `dockerfile`, `docker-ce`, `microsoft`, `postgresql`, `nodesource`, `ppa`; snippet ids `debian.sources`, `sources.list.debian`, `apt.check`, `ubuntu.sources`, `sources.list.ubuntu`, `dockerfile.debian`, `dockerfile.ubuntu`, `docker-ce.sources`, `microsoft.sources`, `postgresql.sources`, `nodesource.sources`, `ppa.sources`), used by `Format.Guides` in Task 5 and by the matrix in Task 7.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apt/guides_test.go`:

```go
package apt

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of apt spec §9.1: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"debian":     {"debian.sources", "sources.list.debian", "apt.check"},
	"ubuntu":     {"ubuntu.sources", "sources.list.ubuntu", "apt.check"},
	"dockerfile": {"dockerfile.debian", "dockerfile.ubuntu"},
	"docker-ce":  {"docker-ce.sources"},
	"microsoft":  {"microsoft.sources"},
	"postgresql": {"postgresql.sources"},
	"nodesource": {"nodesource.sources"},
	"ppa":        {"ppa.sources"},
}

func aptRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatAPT, Upstreams: []*config.Upstream{
		{Preset: preset, Name: preset, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: a
// distribution's, its security and ports companions, and a third party's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"),
		aptRepo("ubuntu-ports", "ports.ubuntu.com", "http://ports.ubuntu.com/ubuntu-ports/"),
		aptRepo("docker-ce", "download.docker.com", "https://download.docker.com/linux/"),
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

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatAPT, tpl)
	}
	envs := reg.Envs(config.FormatAPT)
	if strings.Join(envs, ",") != "debian,ubuntu,dockerfile,docker-ce,microsoft,postgresql,nodesource,ppa" {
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
				if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || (s.Lang != "bash" && s.Lang != "dockerfile") {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>"} {
						if strings.Contains(s.Body+g.Check+g.Purpose, bad) {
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

// sedExprRE finds the expressions of a rendered sed command: -e 's#…#…#' in
// a command, -e "s#…#…#" in a Dockerfile.
var sedExprRE = regexp.MustCompile(`-e (?:'s#([^#]*)#([^#]*)#'|"s#([^#]*)#([^#]*)#")`)

// applySed applies the sed -E expressions of a snippet to a file, line by
// line and first match per line, as sed does. The expressions use nothing
// that POSIX extended expressions and Go's syntax spell differently but
// the back-references, and, in a Dockerfile, the shell's quoting.
func applySed(t *testing.T, snippet, file string) string {
	t.Helper()
	type expr struct {
		re   *regexp.Regexp
		repl string
	}
	var exprs []expr
	for _, m := range sedExprRE.FindAllStringSubmatch(snippet, -1) {
		from, to := m[1], m[2]
		if m[3] != "" {
			from = strings.ReplaceAll(m[3], `\$`, "$")
			to = strings.ReplaceAll(m[4], "${APT_MIRROR}", "http://mirror.example:8080")
		}
		to = regexp.MustCompile(`\\([0-9])`).ReplaceAllString(to, "$${$1}")
		exprs = append(exprs, expr{regexp.MustCompile(from), to})
	}
	if len(exprs) == 0 {
		t.Fatalf("no sed expression in:\n%s", snippet)
	}
	lines := strings.Split(file, "\n")
	for i, l := range lines {
		for _, e := range exprs {
			if loc := e.re.FindStringSubmatchIndex(l); loc != nil {
				var dst []byte
				dst = e.re.ExpandString(dst, e.repl, l, loc)
				l = l[:loc[0]] + string(dst) + l[loc[1]:]
			}
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

// The sed of the Debian and Ubuntu guides, run over the files the images
// and the installers write, rewrites the host and the path and nothing
// else: the security archive is not taken for the main one, whose URL is a
// prefix of it, and a trailing slash does not matter (§5.1).
func TestSedRewritesTheDistributionFiles(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		env, id, in, want string
	}{
		{"debian", "debian.sources",
			"Types: deb\nURIs: http://deb.debian.org/debian\nSuites: bookworm bookworm-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\n" +
				"Types: deb\nURIs: http://deb.debian.org/debian-security\nSuites: bookworm-security\n",
			"Types: deb\nURIs: " + m + "/debian\nSuites: bookworm bookworm-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\n" +
				"Types: deb\nURIs: " + m + "/debian-security\nSuites: bookworm-security\n"},
		{"debian", "sources.list.debian",
			"deb http://deb.debian.org/debian bullseye main\ndeb https://security.debian.org/debian-security/ bullseye-security main\ndeb-src http://deb.debian.org/debian/ bullseye main\n# deb http://deb.debian.org/debian-debug bullseye main\n",
			"deb " + m + "/debian bullseye main\ndeb " + m + "/debian-security bullseye-security main\ndeb-src " + m + "/debian bullseye main\n# deb http://deb.debian.org/debian-debug bullseye main\n"},
		{"ubuntu", "ubuntu.sources",
			"Types: deb\nURIs: http://archive.ubuntu.com/ubuntu/\nSuites: noble noble-updates\n\nTypes: deb\nURIs: http://security.ubuntu.com/ubuntu/\nSuites: noble-security\n\nTypes: deb\nURIs: http://ports.ubuntu.com/ubuntu-ports/\nSuites: noble noble-security\n",
			"Types: deb\nURIs: " + m + "/ubuntu\nSuites: noble noble-updates\n\nTypes: deb\nURIs: " + m + "/ubuntu-security\nSuites: noble-security\n\nTypes: deb\nURIs: " + m + "/ubuntu-ports\nSuites: noble noble-security\n"},
		{"ubuntu", "sources.list.ubuntu",
			"deb http://fr.archive.ubuntu.com/ubuntu/ jammy main restricted\ndeb http://security.ubuntu.com/ubuntu/ jammy-security main\ndeb http://ports.ubuntu.com/ubuntu-ports/ jammy main\n",
			"deb " + m + "/ubuntu jammy main restricted\ndeb " + m + "/ubuntu-security jammy-security main\ndeb " + m + "/ubuntu-ports jammy main\n"},
	} {
		// The guide of any repo of the family names the same three.
		for _, name := range []string{c.env, c.env + "-security", c.env + "-ports"} {
			snips := renderAll(t, guides.DataForHost(m, aptRepo(name, "", "http://x/"), ""))
			if got := applySed(t, snips[c.env][c.id], c.in); got != c.want {
				t.Errorf("%s/%s for %s:\n%s\nwant\n%s", c.env, c.id, name, got, c.want)
			}
			// The Dockerfile's sed is the same, with the mirror a variable.
			build := snips["dockerfile"]["dockerfile."+c.env]
			if got := applySed(t, build, c.in); got != c.want {
				t.Errorf("dockerfile.%s for %s:\n%s\nwant\n%s", c.env, name, got, c.want)
			}
		}
	}
}

// The Dockerfile snippets (§9.1): the mirror is a build argument whose
// default is this instance, one sed covers both file forms, and the restore
// line is the last of the one RUN, after the lists are removed.
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://mirror.example:8080", aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"), ""))
	for id, c := range map[string]struct{ from, file string }{
		"dockerfile.debian": {"FROM debian:13", "/etc/apt/sources.list.d/debian.sources /etc/apt/sources.list"},
		"dockerfile.ubuntu": {"FROM ubuntu:24.04", "/etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list"},
	} {
		body := snips["dockerfile"][id]
		for _, want := range []string{c.from, "ARG APT_MIRROR=http://mirror.example:8080\n", "--build-arg APT_MIRROR= .", c.file,
			"sed -i.kissmirror.bak -E", `"s#`, "${APT_MIRROR}/", "apt-get update", "apt-get install -y --no-install-recommends $PACKAGES",
			"rm -rf /var/lib/apt/lists/*"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", id, want, body)
			}
		}
		lines := strings.Split(body, "\n")
		if last := lines[len(lines)-1]; !strings.Contains(last, `mv "$f.kissmirror.bak" "$f"`) || strings.HasSuffix(last, `\`) {
			t.Errorf("%s: the restore is not the last line: %q", id, last)
		}
		if n := strings.Count(body, "\nRUN "); n != 1 {
			t.Errorf("%s: %d RUN instructions, want the one", id, n)
		}
		if strings.Contains(body, "'s#") {
			t.Errorf("%s: a single-quoted expression cannot read $APT_MIRROR:\n%s", id, body)
		}
	}
}

// The third-party guides fetch the key through the mirror, write a deb822
// file naming the mirror with Signed-By, and take the suite from
// /etc/os-release (§9.1).
func TestThirdPartyGuides(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		repo, env, id string
		want          []string
	}{
		{"docker-ce", "docker-ce", "docker-ce.sources", []string{
			`curl -fsSL "` + m + `/docker-ce/$(. /etc/os-release; echo "$ID")/gpg" -o /etc/apt/keyrings/docker.asc`,
			`URIs: ` + m + `/docker-ce/$(. /etc/os-release; echo "$ID")`, "Components: stable", "Signed-By: /etc/apt/keyrings/docker.asc",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
		{"microsoft", "microsoft", "microsoft.sources", []string{
			`curl -fsSL "` + m + `/microsoft/keys/microsoft.asc"`,
			`URIs: ` + m + `/microsoft/$(. /etc/os-release; echo "$ID/$VERSION_ID")/prod`, "Components: main",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
		{"postgresql", "postgresql", "postgresql.sources", []string{
			`curl -fsSL "` + m + `/postgresql/ACCC4CF8.asc"`, "URIs: " + m + "/postgresql\n",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)-pgdg\n"}},
		{"nodesource", "nodesource", "nodesource.sources", []string{
			`curl -fsSL "` + m + `/nodesource/gpgkey/nodesource-repo.gpg.key"`, "URIs: " + m + "/nodesource/node_$NODE_MAJOR.x\n",
			"Suites: nodistro\n", `NODE_MAJOR="${NODE_MAJOR:-22}"`}},
		{"ppa", "ppa", "ppa.sources", []string{
			"URIs: " + m + "/ppa/$PPA/ubuntu\n", "https://keyserver.ubuntu.com/pks/lookup", `[ -s "$KEY" ] ||`,
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
	} {
		body := renderAll(t, guides.DataForHost(m, aptRepo(c.repo, "", "http://x/"), ""))[c.env][c.id]
		for _, want := range c.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", c.id, want, body)
			}
		}
		// The here-document is unquoted, so that the shell fills the suite in
		// when the file is written, not apt when it reads it. The snippet
		// ends there: apt-get update and the install are the user's own.
		if !strings.Contains(body, "<<EOF\nTypes: deb\n") || !strings.HasSuffix(body, "\nEOF") {
			t.Errorf("%s: the sources file is not written as a here-document:\n%s", c.id, body)
		}
	}
}

// The pitfalls of §9.1 are in every guide, and the plain-http one follows
// the instance's scheme.
func TestPitfallsCoverSpec91(t *testing.T) {
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, aptRepo("debian", "", "http://x/"), ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, want := range []string{"ca-certificates", "`apt-get update` must go through the mirror", "image layer",
				"Valid-Until", "`Release.gpg`"} {
				if !strings.Contains(p, want) {
					t.Errorf("%s over %s: the pitfalls never say %q", tpl.Env(), host, want)
				}
			}
			if insecure := strings.HasPrefix(host, "http://"); insecure != strings.Contains(p, "addressed over plain http") {
				t.Errorf("%s over %s: the plain-http pitfall:\n%s", tpl.Env(), host, p)
			}
			for _, s := range g.Snippets {
				if strings.Contains(s.Body, "http://") && !strings.HasPrefix(host, "http://") && !strings.Contains(s.Body, "https://keyserver") {
					t.Errorf("%s/%s names plain http over TLS:\n%s", tpl.Env(), s.ID, s.Body)
				}
			}
		}
	}
}

// A distribution guide rendered for one of that distribution's repos names
// the repos after it; rendered for any other repo, it names the catalogue's.
func TestDistributionRepoNames(t *testing.T) {
	for _, c := range []struct {
		repo     *config.Repo
		deb, ubu distro
	}{
		{aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
		{aptRepo("km-deb-security", "deb.debian.org-security", "http://x/"),
			distro{"km-deb", "km-deb-security", "km-deb-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
		{aptRepo("km-ubuntu-ports", "ports.ubuntu.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"km-ubuntu", "km-ubuntu-security", "km-ubuntu-ports"}},
		{aptRepo("apt-u22", "archive.ubuntu.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"apt-u22", "apt-u22-security", "apt-u22-ports"}},
		{aptRepo("docker-ce", "download.docker.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
	} {
		v, err := newView(guides.DataForHost("http://m:8080", c.repo, ""))
		if err != nil {
			t.Fatal(err)
		}
		if v.Debian != c.deb || v.Ubuntu != c.ubu {
			t.Errorf("%s: %+v %+v", c.repo.Name, v.Debian, v.Ubuntu)
		}
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", aptRepo("apt-u22", "archive.ubuntu.com", "http://x/"), ""))["ubuntu"]["sources.list.ubuntu"]
	if !strings.Contains(body, "#http://m:8080/apt-u22\\2#") || !strings.Contains(body, "#http://m:8080/apt-u22-security\\1#") {
		t.Errorf("the sed does not name the guide's repos:\n%s", body)
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range Templates() {
		if _, err := tpl.Render(guides.Data{Host: "https://m.example"}); err == nil {
			t.Errorf("%s: rendered without a repo", tpl.Env())
		}
	}
}

// Debian testing and unstable have no VERSION_ID in /etc/os-release, so the
// microsoft sources line names debian//prod there: the guide says so, and
// what to write instead.
func TestMicrosoftPitfallReleasesWithoutAVersion(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "microsoft" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("http://mirror.example", aptRepo("microsoft", "", "http://x/"), ""))
		if err != nil {
			t.Fatal(err)
		}
		p := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{"VERSION_ID", "testing", "debian/13/prod"} {
			if !strings.Contains(p, want) {
				t.Errorf("the microsoft pitfalls never say %q:\n%s", want, p)
			}
		}
	}
}

// apt.check's first grep fails when no source names the mirror: under
// `sh -e` that stops the script, which is the check failing. The snippet
// says so, so that nobody appends `|| true` to it.
func TestAptCheckSaysWhatItsExitStatusMeans(t *testing.T) {
	all := renderAll(t, guides.DataForHost("http://mirror.example", aptRepo("debian", "", "http://x/"), ""))
	for _, env := range []string{"debian", "ubuntu"} {
		if body := all[env]["apt.check"]; !strings.Contains(body, "# grep exits 1") {
			t.Errorf("%s apt.check does not say what its exit status means:\n%s", env, body)
		}
	}
}

// The third-party guides fetch their key with curl. From the mirror over
// plain http it needs no ca-certificates, and the pitfall does not send the
// reader to install it; over https, or from keyserver.ubuntu.com (ppa), it
// does. They also say what a republished file costs: a "Hash Sum mismatch"
// until the stored copy is purged, and the command that purges it.
func TestThirdPartyPitfalls(t *testing.T) {
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		for _, tpl := range Templates() {
			env := tpl.Env()
			if !slices.Contains([]string{"docker-ce", "microsoft", "postgresql", "nodesource", "ppa"}, env) {
				continue
			}
			g, err := tpl.Render(guides.DataForHost(host, aptRepo(env, "", "http://x/"), ""))
			if err != nil {
				t.Fatal(err)
			}
			var curl string
			for _, p := range g.Pitfalls {
				if strings.Contains(p, "fetched with curl") {
					curl = p
				}
			}
			needsCA := env == "ppa" || strings.HasPrefix(host, "https://")
			if strings.Contains(curl, "install `curl` and `ca-certificates`") != needsCA || curl == "" {
				t.Errorf("%s over %s: the curl pitfall, ca-certificates needed %v:\n%s", env, host, needsCA, curl)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, want := range []string{"Hash Sum mismatch", "kissmirror admin purge " + env + " '"} {
				if !strings.Contains(p, want) {
					t.Errorf("%s over %s: the pitfalls never say %q:\n%s", env, host, want, p)
				}
			}
		}
	}
}

// Over https, the plain-http pitfall says what serving http as well takes:
// the main listener speaks one or the other.
func TestHTTPSPitfallNamesASecondListener(t *testing.T) {
	g, err := Templates()[0].Render(guides.DataForHost("https://mirror.example", aptRepo("debian", "", "http://x/"), ""))
	if err != nil {
		t.Fatal(err)
	}
	if p := strings.Join(g.Pitfalls, "\n"); !strings.Contains(p, "second instance") {
		t.Errorf("the https pitfall does not say what serving http as well takes:\n%s", p)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apt/`
Expected: build failure: `undefined: Templates`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/apt/guides.go`:

```go
package apt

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
// vocabulary the client matrix runs (apt spec §9.1).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of apt spec §9.1, in the order the index lists
// them: the two distributions, the Dockerfile, then the third-party
// repositories.
var specs = []guideSpec{
	{env: "debian", title: "Debian", snippets: []snippetSpec{
		{id: "debian.sources", title: "Debian 12 and later: debian.sources", lang: "bash"},
		{id: "sources.list.debian", title: "The one-line form: sources.list", lang: "bash"},
		{id: "apt.check", title: "Check that every source goes through the mirror", lang: "bash"},
	}},
	{env: "ubuntu", title: "Ubuntu", snippets: []snippetSpec{
		{id: "ubuntu.sources", title: "Ubuntu 24.04 and later: ubuntu.sources", lang: "bash"},
		{id: "sources.list.ubuntu", title: "Ubuntu 22.04: sources.list", lang: "bash"},
		{id: "apt.check", title: "Check that every source goes through the mirror", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.debian", title: "A Debian image", lang: "dockerfile"},
		{id: "dockerfile.ubuntu", title: "An Ubuntu image", lang: "dockerfile"},
	}},
	{env: "docker-ce", title: "Docker's apt repository", snippets: []snippetSpec{
		{id: "docker-ce.sources", title: "The key and docker.sources", lang: "bash"},
	}},
	{env: "microsoft", title: "Microsoft's apt repository", snippets: []snippetSpec{
		{id: "microsoft.sources", title: "The key and microsoft-prod.sources", lang: "bash"},
	}},
	{env: "postgresql", title: "PostgreSQL's apt repository (PGDG)", snippets: []snippetSpec{
		{id: "postgresql.sources", title: "The key and pgdg.sources", lang: "bash"},
	}},
	{env: "nodesource", title: "NodeSource", snippets: []snippetSpec{
		{id: "nodesource.sources", title: "The key and nodesource.sources", lang: "bash"},
	}},
	{env: "ppa", title: "A Launchpad PPA", snippets: []snippetSpec{
		{id: "ppa.sources", title: "The key and the PPA's .sources file", lang: "bash"},
	}},
}

// Templates are the apt guides of §9.1, one per environment.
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
// pitfalls §9.1 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("apt: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("apt: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: config.FormatAPT, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("apt: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("apt: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("apt: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo: the repo's URL, what a sources file names
	Insecure bool   // plain http

	// Debian and Ubuntu are the repos a distribution's sources file is
	// rewritten to (§5.1: one repo per host a sources file names).
	Debian, Ubuntu distro

	// DebianSed and UbuntuSed are the sed expressions that rewrite the
	// distribution's hosts to the mirror, one "-e '...'" per line, for a
	// command run as it is; DebianSedBuild and UbuntuSedBuild are the same
	// with the mirror's host taken from $APT_MIRROR, for a Dockerfile.
	DebianSed, UbuntuSed           string
	DebianSedBuild, UbuntuSedBuild string
}

// distro names the repos of one distribution: its archive, its security
// archive and, for Ubuntu, the ports archive of the other architectures.
type distro struct{ Main, Security, Ports string }

// distroRepos names a distribution's repos the way the catalogue names its
// own: debian and debian-security; ubuntu, ubuntu-security and
// ubuntu-ports. When the guide is rendered for a repo of that distribution
// (one of its presets), the names are built from that repo's instead, less
// a -security or -ports suffix, so that the guide of any one of them names
// the same repos: a repo called mirror-debian gives mirror-debian and
// mirror-debian-security.
func distroRepos(repo *config.Repo, def string, presets ...string) distro {
	base := def
	for _, up := range repo.Upstreams {
		if slices.Contains(presets, up.Preset) {
			base = repo.Name
			for _, suffix := range []string{"-security", "-ports"} {
				if b, ok := strings.CutSuffix(base, suffix); ok && b != "" {
					base = b
					break
				}
			}
			break
		}
	}
	return distro{Main: base, Security: base + "-security", Ports: base + "-ports"}
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("apt: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure,
		Debian: distroRepos(d.Repo, "debian", "deb.debian.org", "deb.debian.org-security"),
		Ubuntu: distroRepos(d.Repo, "ubuntu", "archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com"),
	}
	v.DebianSed = sedArgs(debianRewrites(v), "'", host, "  ")
	v.UbuntuSed = sedArgs(ubuntuRewrites(v), "'", host, "  ")
	v.DebianSedBuild = sedArgs(debianRewrites(v), `"`, "${APT_MIRROR}", "        ")
	v.UbuntuSedBuild = sedArgs(ubuntuRewrites(v), `"`, "${APT_MIRROR}", "        ")
	return v, nil
}

// rewrite is one host of a distribution's sources file and the repo it is
// rewritten to. from is an extended regular expression (sed -E) matching
// the URL up to its end, a white space or the end of the line, which it
// captures as group n so the replacement can put it back: the URL is a
// prefix of another archive's URL (…/debian of …/debian-security), and
// only the whole word may match. An optional trailing slash is dropped.
type rewrite struct {
	from, repo string
	n          int
}

// debianRewrites are Debian's archive and its security archive, under the
// names Debian's images and installer write: deb.debian.org, and
// security.debian.org for the security archive before Debian 12.
func debianRewrites(v view) []rewrite {
	return []rewrite{
		{`https?://(deb|security)\.debian\.org/debian-security/?([[:space:]]|$)`, v.Debian.Security, 2},
		{`https?://deb\.debian\.org/debian/?([[:space:]]|$)`, v.Debian.Main, 1},
	}
}

// ubuntuRewrites are Ubuntu's archive (with its country mirrors), its
// security archive, and the ports archive of every other architecture,
// which serves security too.
func ubuntuRewrites(v view) []rewrite {
	return []rewrite{
		{`https?://([a-z]+\.)?archive\.ubuntu\.com/ubuntu/?([[:space:]]|$)`, v.Ubuntu.Main, 2},
		{`https?://security\.ubuntu\.com/ubuntu/?([[:space:]]|$)`, v.Ubuntu.Security, 1},
		{`https?://ports\.ubuntu\.com/ubuntu-ports/?([[:space:]]|$)`, v.Ubuntu.Ports, 1},
	}
}

// sedArgs writes the "-e" arguments of the rewrites, one per line with a
// continuation, in single quotes for a command (the mirror spelled out) or
// in double quotes for a Dockerfile (the mirror a variable, and the "$" of
// the expression escaped from the shell). Every line after the first is
// indented by indent.
func sedArgs(rs []rewrite, quote, mirror, indent string) string {
	var b strings.Builder
	for i, r := range rs {
		from := r.from
		if quote == `"` {
			from = strings.ReplaceAll(from, "$", `\$`)
		}
		if i > 0 {
			b.WriteString(" \\\n" + indent)
		}
		fmt.Fprintf(&b, "-e %ss#%s#%s/%s\\%d#%s", quote, from, mirror, r.repo, r.n, quote)
	}
	return b.String()
}
```

Create `internal/format/apt/guides/common.tmpl`:

```gotemplate
{{/*
Blocks shared by every environment: the pitfalls of apt spec §9.1, one line
each, since a pitfall is one line of the guide.
*/}}

{{define "pitfall:http"}}
{{- if .Insecure}}This instance is addressed over plain http, which is what a fresh image needs: it has no `ca-certificates` yet. apt checks integrity itself, through the signed `InRelease` and the hashes it names, so http loses nothing apt relies on.
{{- else}}A fresh image has no `ca-certificates`, so apt cannot reach {{.Host}} over https until that package is installed (with your CA, for a private certificate authority). Serve the mirror over plain http as well and use that URL in images: apt checks integrity itself, through the signed `InRelease` and the hashes it names. The main listener speaks either http or https, so plain http takes a second instance, or a reverse proxy in front of this one.
{{- end}}
{{- end}}

{{define "pitfalls:common"}}
{{template "pitfall:http" .}}
`apt-get update` must go through the mirror too, not only `apt-get install`: a package file is cached when the mirror served the index that lists it, and is proxied on every request otherwise.
A sources file rewritten in a `RUN` step carries the mirror's URL into that image layer, and `/var/lib/apt/lists` carries it in its file names: put the original sources back and remove the lists in the same `RUN`, as the Dockerfile guide's last line does.
A mirror cut off from its upstream keeps serving what it holds, but apt refuses an `InRelease` past its `Valid-Until`: Debian security sets 7 days, so that is how long it stays usable. The mirror's events say when a suite comes within a day of it.
A client of the legacy `Release` and `Release.gpg` pair, rather than `InRelease`, may see a bad signature once while the upstream publishes a new generation; the next `apt-get update` succeeds. Every supported apt reads `InRelease` first.
{{end}}

{{define "pitfall:curl"}}
{{- if .Insecure}}The key is fetched with curl, which a fresh image does not have: install `curl` from the distribution's archive first, through the Debian or Ubuntu guide. It comes from the mirror over plain http, so it needs no `ca-certificates`.
{{- else}}The key is fetched with curl, which a fresh image does not have: install `curl` and `ca-certificates` from the distribution's archive first, through the Debian or Ubuntu guide, since it comes from the mirror over https.
{{- end}}
{{- end}}

{{define "pitfall:curl-keyserver"}}
The key is fetched with curl from keyserver.ubuntu.com over https, and a fresh image has neither: install `curl` and `ca-certificates` from the distribution's archive first, through the Ubuntu guide.
{{- end}}

{{define "pitfall:republished"}}
A third-party repository sometimes publishes new bytes under a file name it published before, which Debian and Ubuntu never do: while the mirror holds the first copy, apt fails with "Hash Sum mismatch" on that file. Purge the stored copy with `kissmirror admin purge {{.Repo}} '<path>'`, the file's path below {{.Mirror}}, and the next request fetches the new one.
{{- end}}

{{define "pitfall:codename"}}
The suite comes from `/etc/os-release`: an image of a release this repository does not publish yet gets a 404 from `apt-get update`, exactly as it would from the upstream itself.
{{- end}}
```

Create `internal/format/apt/guides/debian.tmpl`:

```gotemplate
{{define "purpose"}}
Point a Debian system at this instance: the archive through {{.Debian.Main}}, security updates through {{.Debian.Security}}. Only the host and the path change, so the suites, the components and the keys stay what the system had.
{{end}}

{{define "snippet:debian.sources"}}
# Debian 12 and later, as root: the deb822 file of the image or the installer.
sed -i -E \
  {{.DebianSed}} \
  /etc/apt/sources.list.d/debian.sources
apt-get update
{{end}}

{{define "snippet:sources.list.debian"}}
# The one-line form (Debian 11 and earlier, and any system that kept it), as root.
sed -i -E \
  {{.DebianSed}} \
  /etc/apt/sources.list
apt-get update
{{end}}

{{define "snippet:apt.check"}}
apt-get update
# The sources apt reads, which all name the mirror.
# grep exits 1 when none does: under sh -e that stops the script, and that
# is the check failing.
apt-cache policy | grep -F '{{.Host}}/'
apt-cache policy | grep -E '(deb|security)\.debian\.org' || echo "every Debian source goes through {{.Host}}"
{{end}}

{{define "check"}}
Every `Get:` and `Hit:` line of `apt-get update` names {{.Host}}/{{.Debian.Main}} or {{.Host}}/{{.Debian.Security}}, and `curl -fsI {{.Host}}/{{.Debian.Main}}/dists/<codename>/InRelease` answers with an `X-KissMirror-Cache` header. Install a package on two machines: the dashboard at {{.Host}}/ counts a miss for the first and a hit for the second in the {{.Debian.Main}} row.
{{end}}

{{define "pitfalls"}}
The rewrite sends the archive to {{.Debian.Main}} and security updates to {{.Debian.Security}}: with repos named otherwise on this instance, change the names in the sed before running it.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/docker-ce.tmpl`:

```gotemplate
{{define "purpose"}}
Install Docker Engine from Docker's apt repository through {{.Repo}}, the signing key included, on Debian or Ubuntu. Then `apt-get update` and `apt-get install docker-ce`, as usual.
{{end}}

{{define "snippet:docker-ce.sources"}}
# As root, on Debian or Ubuntu. The key comes through the mirror too.
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "{{.Mirror}}/$(. /etc/os-release; echo "$ID")/gpg" -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
cat > /etc/apt/sources.list.d/docker.sources <<EOF
Types: deb
URIs: {{.Mirror}}/$(. /etc/os-release; echo "$ID")
Suites: $(. /etc/os-release; echo $VERSION_CODENAME)
Components: stable
Signed-By: /etc/apt/keyrings/docker.asc
EOF
{{end}}

{{define "check"}}
`apt-cache policy docker-ce` names {{.Mirror}}, and `curl -fsI {{.Mirror}}/ubuntu/dists/<codename>/InRelease` answers with an `X-KissMirror-Cache` header. The dashboard at {{.Host}}/ counts the downloads in the {{.Repo}} row.
{{end}}

{{define "pitfalls"}}
{{template "pitfall:curl" .}}
{{template "pitfall:codename" .}}
Docker keeps its packages under `dists/<codename>/pool/`, not beside `dists/`; the mirror serves that layout as it is.
{{template "pitfall:republished" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/dockerfile.tmpl`:

```gotemplate
{{define "purpose"}}
Install a Debian or Ubuntu image's packages through this instance while it builds, and ship an image that does not name the mirror.
{{end}}

{{define "snippet:dockerfile.debian"}}
# Builds through KissMirror by default; from Debian's own archives with:
#   docker build --build-arg APT_MIRROR= .
FROM debian:13
ARG APT_MIRROR={{.Host}}
ARG PACKAGES="ca-certificates curl"
# One sed rewrites whichever form the image has, debian.sources or
# sources.list. The last line is optional: it puts the original sources
# back, so that the image does not carry the mirror's URL.
RUN set -e; \
    files=$(ls /etc/apt/sources.list.d/debian.sources /etc/apt/sources.list 2>/dev/null || true); \
    [ -z "$APT_MIRROR" ] || sed -i.kissmirror.bak -E \
        {{.DebianSedBuild}} \
        $files; \
    apt-get update; \
    apt-get install -y --no-install-recommends $PACKAGES; \
    rm -rf /var/lib/apt/lists/*; \
    for f in $files; do [ ! -f "$f.kissmirror.bak" ] || mv "$f.kissmirror.bak" "$f"; done
{{end}}

{{define "snippet:dockerfile.ubuntu"}}
# Builds through KissMirror by default; from Ubuntu's own archives with:
#   docker build --build-arg APT_MIRROR= .
FROM ubuntu:24.04
ARG APT_MIRROR={{.Host}}
ARG PACKAGES="ca-certificates curl"
# One sed rewrites whichever form the image has, ubuntu.sources or
# sources.list, on every architecture. The last line is optional: it puts
# the original sources back, so that the image does not carry the mirror's
# URL.
RUN set -e; \
    files=$(ls /etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list 2>/dev/null || true); \
    [ -z "$APT_MIRROR" ] || sed -i.kissmirror.bak -E \
        {{.UbuntuSedBuild}} \
        $files; \
    apt-get update; \
    apt-get install -y --no-install-recommends $PACKAGES; \
    rm -rf /var/lib/apt/lists/*; \
    for f in $files; do [ ! -f "$f.kissmirror.bak" ] || mv "$f.kissmirror.bak" "$f"; done
{{end}}

{{define "check"}}
Build twice with `docker build --no-cache .`: the dashboard at {{.Host}}/ counts misses for the first build and hits for the second. `docker run --rm <image> grep -rs {{.Host}} /etc/apt /var/lib/apt/lists` prints nothing when the last line ran.
{{end}}

{{define "pitfalls"}}
The mirror is a build argument whose default is the mirror: a CI job builds through it with no flag, and `--build-arg APT_MIRROR=` builds from the distribution's archives where the mirror cannot be reached.
The sed, `apt-get update`, the install, the removal of the lists and the restore are one `RUN`: split across several, the rewritten sources and the lists stay in a layer of the image even when a later step puts them back.
The backups end in `.bak`, which apt ignores in `sources.list.d`, and the last line moves them back.
The rewrite sends Debian to {{.Debian.Main}} and {{.Debian.Security}}, Ubuntu to {{.Ubuntu.Main}}, {{.Ubuntu.Security}} and {{.Ubuntu.Ports}}: with repos named otherwise on this instance, change the names in the sed.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/microsoft.tmpl`:

```gotemplate
{{define "purpose"}}
Install Microsoft's packages (.NET, PowerShell, the Azure CLI and the rest of packages.microsoft.com) through {{.Repo}}, the signing key included. Then `apt-get update` and `apt-get install` of what you need, as usual.
{{end}}

{{define "snippet:microsoft.sources"}}
# As root, on Debian or Ubuntu. The key comes through the mirror too.
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "{{.Mirror}}/keys/microsoft.asc" -o /etc/apt/keyrings/microsoft.asc
chmod a+r /etc/apt/keyrings/microsoft.asc
cat > /etc/apt/sources.list.d/microsoft-prod.sources <<EOF
Types: deb
URIs: {{.Mirror}}/$(. /etc/os-release; echo "$ID/$VERSION_ID")/prod
Suites: $(. /etc/os-release; echo $VERSION_CODENAME)
Components: main
Signed-By: /etc/apt/keyrings/microsoft.asc
EOF
{{end}}

{{define "check"}}
`apt-cache policy` names {{.Mirror}}/<distribution>/<version>/prod, and the dashboard at {{.Host}}/ counts the downloads in the {{.Repo}} row.
{{end}}

{{define "pitfalls"}}
{{template "pitfall:curl" .}}
{{template "pitfall:codename" .}}
Debian testing and unstable have no `VERSION_ID` in `/etc/os-release`: there the line names `debian//prod`, which the mirror refuses with a 400, and the codename is one Microsoft does not publish. Write the stable release's instead, such as `debian/13/prod` with the suite `trixie`.
Microsoft publishes one repository per distribution and version, `<distribution>/<version>/prod`, and a few per product under `repos/<name>`: each is the same path under {{.Mirror}} as under packages.microsoft.com.
{{template "pitfall:republished" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/nodesource.tmpl`:

```gotemplate
{{define "purpose"}}
Install Node.js from NodeSource through {{.Repo}}, the signing key included. Then `apt-get update` and `apt-get install nodejs`, as usual.
{{end}}

{{define "snippet:nodesource.sources"}}
# As root, on Debian or Ubuntu. NODE_MAJOR is the Node.js line to install.
NODE_MAJOR="${NODE_MAJOR:-22}"
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "{{.Mirror}}/gpgkey/nodesource-repo.gpg.key" -o /etc/apt/keyrings/nodesource.asc
chmod a+r /etc/apt/keyrings/nodesource.asc
cat > /etc/apt/sources.list.d/nodesource.sources <<EOF
Types: deb
URIs: {{.Mirror}}/node_$NODE_MAJOR.x
Suites: nodistro
Components: main
Signed-By: /etc/apt/keyrings/nodesource.asc
EOF
{{end}}

{{define "check"}}
`apt-cache policy nodejs` names {{.Mirror}}/node_<major>.x, and the dashboard at {{.Host}}/ counts the downloads in the {{.Repo}} row.
{{end}}

{{define "pitfalls"}}
{{template "pitfall:curl" .}}
NodeSource publishes one repository per Node.js line, `node_<major>.x`, each with the single suite `nodistro` for every distribution: the codename plays no part.
{{template "pitfall:republished" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/postgresql.tmpl`:

```gotemplate
{{define "purpose"}}
Install PostgreSQL's own packages (PGDG) through {{.Repo}}, the signing key included. Then `apt-get update` and `apt-get install postgresql-<major>`, as usual.
{{end}}

{{define "snippet:postgresql.sources"}}
# As root, on Debian or Ubuntu. The key comes through the mirror too.
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "{{.Mirror}}/ACCC4CF8.asc" -o /etc/apt/keyrings/postgresql.asc
chmod a+r /etc/apt/keyrings/postgresql.asc
cat > /etc/apt/sources.list.d/pgdg.sources <<EOF
Types: deb
URIs: {{.Mirror}}
Suites: $(. /etc/os-release; echo $VERSION_CODENAME)-pgdg
Components: main
Signed-By: /etc/apt/keyrings/postgresql.asc
EOF
{{end}}

{{define "check"}}
`apt-cache policy postgresql` names {{.Mirror}}, and the dashboard at {{.Host}}/ counts the downloads in the {{.Repo}} row.
{{end}}

{{define "pitfalls"}}
{{template "pitfall:curl" .}}
{{template "pitfall:codename" .}}
PGDG's suites are the distribution's codename followed by `-pgdg`: bookworm-pgdg, noble-pgdg.
{{template "pitfall:republished" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/ppa.tmpl`:

```gotemplate
{{define "purpose"}}
Use a Launchpad PPA through {{.Repo}}: one repo serves every PPA, and which ones may be used is this instance's deny list. Then `apt-get update` and `apt-get install`, as usual.
{{end}}

{{define "snippet:ppa.sources"}}
# As root, on Ubuntu. PPA is owner/name, as in ppa:owner/name; FINGERPRINT
# is its signing key's, from the PPA's Launchpad page.
PPA="${PPA:?set PPA to owner/name, as in ppa:deadsnakes/ppa}"
FINGERPRINT="${FINGERPRINT:?set FINGERPRINT to the fingerprint of the PPA signing key}"
KEY="/etc/apt/keyrings/ppa-$(echo "$PPA" | tr / -).asc"
install -m 0755 -d /etc/apt/keyrings
# The one step that needs keyserver.ubuntu.com, which the mirror does not
# serve; a key already in place is kept.
[ -s "$KEY" ] || curl -fsSL "https://keyserver.ubuntu.com/pks/lookup?op=get&options=mr&search=0x$FINGERPRINT" -o "$KEY"
chmod a+r "$KEY"
cat > "/etc/apt/sources.list.d/ppa-$(echo "$PPA" | tr / -).sources" <<EOF
Types: deb
URIs: {{.Mirror}}/$PPA/ubuntu
Suites: $(. /etc/os-release; echo $VERSION_CODENAME)
Components: main
Signed-By: $KEY
EOF
{{end}}

{{define "check"}}
`apt-cache policy` names {{.Mirror}}/<owner>/<name>/ubuntu, and the dashboard at {{.Host}}/ counts the downloads in the {{.Repo}} row.
{{end}}

{{define "pitfalls"}}
The key comes from keyserver.ubuntu.com, the one host this guide needs besides the mirror: fetch it once where that host is reachable and keep the file beside your images. `add-apt-repository` would write the PPA's own host into the sources, not the mirror's.
{{template "pitfall:curl-keyserver" .}}
{{template "pitfall:codename" .}}
{{template "pitfall:republished" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/apt/guides/ubuntu.tmpl`:

```gotemplate
{{define "purpose"}}
Point an Ubuntu system at this instance: the archive through {{.Ubuntu.Main}}, security updates through {{.Ubuntu.Security}}, and every architecture other than amd64 and i386 through {{.Ubuntu.Ports}}. Only the host and the path change, so the suites, the components and the keys stay what the system had.
{{end}}

{{define "snippet:ubuntu.sources"}}
# Ubuntu 24.04 and later, as root: the deb822 file of the image or the installer.
sed -i -E \
  {{.UbuntuSed}} \
  /etc/apt/sources.list.d/ubuntu.sources
apt-get update
{{end}}

{{define "snippet:sources.list.ubuntu"}}
# Ubuntu 22.04 and earlier, as root: the one-line form.
sed -i -E \
  {{.UbuntuSed}} \
  /etc/apt/sources.list
apt-get update
{{end}}

{{define "snippet:apt.check"}}
apt-get update
# The sources apt reads, which all name the mirror.
# grep exits 1 when none does: under sh -e that stops the script, and that
# is the check failing.
apt-cache policy | grep -F '{{.Host}}/'
apt-cache policy | grep -E '(archive|security|ports)\.ubuntu\.com' || echo "every Ubuntu source goes through {{.Host}}"
{{end}}

{{define "check"}}
Every `Get:` and `Hit:` line of `apt-get update` names {{.Host}}/{{.Ubuntu.Main}}, {{.Host}}/{{.Ubuntu.Security}} or {{.Host}}/{{.Ubuntu.Ports}}, and `curl -fsI {{.Host}}/{{.Ubuntu.Main}}/dists/<codename>/InRelease` answers with an `X-KissMirror-Cache` header. Install a package on two machines: the dashboard at {{.Host}}/ counts a miss for the first and a hit for the second.
{{end}}

{{define "pitfalls"}}
The rewrite sends the archive to {{.Ubuntu.Main}}, security updates to {{.Ubuntu.Security}} and the ports archive to {{.Ubuntu.Ports}}: with repos named otherwise on this instance, change the names in the sed before running it.
The Ubuntu archive and its security archive serve amd64 and i386 only: an arm64 system's sources name ports.ubuntu.com, which the same sed sends to {{.Ubuntu.Ports}}, security included.
{{template "pitfalls:common" .}}
{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apt/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/apt/guides internal/format/apt/guides.go internal/format/apt/guides_test.go
git commit -m "feat(apt): guides for Debian, Ubuntu, Dockerfiles and the five third-party repositories (apt spec §9.1, §15)"
```

---

### Task 5: Format apt: the registry, the lookup and the handler

The format itself. The handler dispatches each class to the engine: release files through `Engine.Page`, parsed and noted in the registry, written with `ServeContent`; `Release.gpg` and other files through `ServeRevalidated`; index files through `ServeFile` under their by-hash key, resolved through the registry's two generations; package files through `Engine.Held` for a hit, else the lookup, else `ServePassthrough`; listings through `ServePassthrough`. The lookup narrows the held suites' indexes by architecture, component and Docker's layout, ranks them once across all of an upstream's suites by cost (already parsed, then served to a client, then the rest), matches `.udeb` files only against installer indexes and every other package only outside them, and reads through `Engine.OpenFile` only indexes that are already parsed, held in the store or were served to a client: a lookup never fetches an index no client asked for, and a path found in no index is remembered as unlisted (bounded) until a suite of the repo changes. Parsed tables sit in an LRU bounded by `apt.index_cache`; the served set is evicted in order. `PackageName` maps pool keys to the source package. Events are deduplicated and bounded.

**Files:**
- Create: `internal/format/apt/package.go`
- Create: `internal/format/apt/lookup.go`
- Create: `internal/format/apt/handler.go`
- Create: `internal/format/apt/events.go`
- Test: `internal/format/apt/harness_test.go`
- Test: `internal/format/apt/handler_test.go`
- Test: `internal/format/apt/index_serve_test.go`
- Test: `internal/format/apt/lookup_test.go`
- Test: `internal/format/apt/package_test.go`

**Interfaces:**
- Consumes: Task 1 (`OpenFile`, `Held`, `ErrUnavailable`), Task 2 (`FormatAPT`, `Deps.Config`, `APT.IndexCache`, `DefaultAPTIndexCache`), Task 3 (classes and parsers), Task 4 (`Templates`); the engine's `Page`, `ServeRevalidated`, `ServeFile`, `ServePassthrough`, `Record`, `Fail`; `metrics.Events`.
- Produces: `type Format`; `func New(d format.Deps) *Format`; `Name() string` = `"apt"`; `Handler(repo *config.Repo) http.Handler`; `PackageName(key string) string`; `Guides() []guides.Template`. Registered in Task 6.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/apt/harness_test.go`:

```go
package apt

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

func sum512(body string) string {
	s := sha512.Sum512([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- A small archive, built in Go ----
//
// The format never verifies a signature (spec §2), so the archives below
// carry a fake armored signature block: what is under test is the framing,
// the hash chain and the layouts, which a real signature would not change.

// deb is one binary package of a test archive.
type deb struct {
	name, version, arch, component string
	body                           string
	// filename overrides the Filename field, relative to the archive root:
	// Docker's dists/<suite>/pool/... layout. The default is
	// pool/<component>/<first letter>/<name>/<name>_<version>_<arch>.deb.
	filename string
}

func (d deb) path() string {
	if d.filename != "" {
		return d.filename
	}
	return fmt.Sprintf("pool/%s/%s/%s/%s_%s_%s.deb", d.component, d.name[:1], d.name, d.name, d.version, d.arch)
}

// dsc is one source package: its files, in pool/<component>/<p>/<name>/.
type dsc struct {
	name, component string
	files           map[string]string // file name → bytes
}

func (s dsc) dir() string { return fmt.Sprintf("pool/%s/%s/%s", s.component, s.name[:1], s.name) }

// suite describes one suite of a test archive, as an upstream publishes it.
type suite struct {
	root, name string // "" or "ubuntu/"; "kmtest"
	archs      []string
	components []string
	debs       []deb
	srcs       []dsc
	byHash     bool
	sha512     bool   // the release file lists SHA512 too, as apt-ftparchive writes it
	noSHA256   bool   // MD5Sum only, as some old third-party archives
	validUntil string // the Valid-Until field, "" for none
	crlf       bool   // the InRelease is written with CRLF line ends
	// broken is an InRelease that is not a clearsigned message at all.
	broken bool
	// only is the index compressions published: "" plain, ".gz", ".xz".
	only []string
}

// files builds the suite: the package files, every index in every
// compression with its by-hash copies, and the three release files. Paths are
// relative to the upstream's URL.
func (s suite) files() map[string]string {
	out := map[string]string{}
	for _, d := range s.debs {
		out[s.root+d.path()] = d.body
	}
	for _, src := range s.srcs {
		for n, b := range src.files {
			out[s.root+src.dir()+"/"+n] = b
		}
	}
	indexes := map[string]string{} // relative to dists/<suite>/
	for _, comp := range s.components {
		for _, arch := range s.archs {
			// A .udeb goes to the installer's index, as Debian publishes it:
			// <component>/debian-installer/binary-<arch>/Packages, which
			// exists only when the component has one.
			var b, udebs strings.Builder
			for _, d := range s.debs {
				if d.component != comp || (d.arch != arch && d.arch != "all") {
					continue
				}
				to := &b
				if strings.HasSuffix(d.path(), ".udeb") {
					to = &udebs
				}
				fmt.Fprintf(to, "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n"+
					"Description: the %s test package\n a continuation line\n .\n Filename: not/a/field.deb\n\n",
					d.name, d.version, d.arch, d.path(), len(d.body), sum(d.body), d.name)
			}
			indexes[comp+"/binary-"+arch+"/Packages"] = b.String()
			if udebs.Len() > 0 {
				indexes[comp+"/debian-installer/binary-"+arch+"/Packages"] = udebs.String()
			}
		}
		var b strings.Builder
		for _, src := range s.srcs {
			if src.component != comp {
				continue
			}
			fmt.Fprintf(&b, "Package: %s\nBinary: %s\nDirectory: %s\nChecksums-Sha256:\n", src.name, src.name, src.dir())
			names := make([]string, 0, len(src.files))
			for n := range src.files {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintf(&b, " %s %d %s\n", sum(src.files[n]), len(src.files[n]), n)
			}
			b.WriteString("\n")
		}
		indexes[comp+"/source/Sources"] = b.String()
	}
	listed := map[string]string{}
	for p, text := range indexes {
		for _, ext := range s.compressions() {
			listed[p+ext] = compress(text, ext)
		}
	}
	dists := s.root + "dists/" + s.name + "/"
	var paths []string
	for p, b := range listed {
		paths = append(paths, p)
		out[dists+p] = b
		if s.byHash {
			out[dists+dirOf(p)+"/by-hash/SHA256/"+sum(b)] = b
			if s.sha512 {
				out[dists+dirOf(p)+"/by-hash/SHA512/"+sum512(b)] = b
			}
		}
	}
	sort.Strings(paths)

	var rel strings.Builder
	fmt.Fprintf(&rel, "Origin: KissMirror test\nSuite: %s\nCodename: %s\nDate: Thu, 25 Sep 2026 10:00:00 UTC\n", s.name, s.name)
	if s.validUntil != "" {
		fmt.Fprintf(&rel, "Valid-Until: %s\n", s.validUntil)
	}
	if s.byHash {
		rel.WriteString("Acquire-By-Hash: yes\n")
	}
	fmt.Fprintf(&rel, "Architectures: %s\nComponents: %s\nDescription: a line\n", strings.Join(s.archs, " "), strings.Join(s.components, " "))
	rel.WriteString("MD5Sum:\n")
	for _, p := range paths {
		fmt.Fprintf(&rel, " %032x %d %s\n", len(p), len(listed[p]), p)
	}
	if !s.noSHA256 {
		rel.WriteString("SHA256:\n")
		for _, p := range paths {
			fmt.Fprintf(&rel, " %s %d %s\n", sum(listed[p]), len(listed[p]), p)
		}
	}
	if s.sha512 {
		rel.WriteString("SHA512:\n")
		for _, p := range paths {
			fmt.Fprintf(&rel, " %s %d %s\n", sum512(listed[p]), len(listed[p]), p)
		}
	}
	out[dists+"Release"] = rel.String()
	out[dists+"Release.gpg"] = "-----BEGIN PGP SIGNATURE-----\n\nZmFrZQ==\n-----END PGP SIGNATURE-----\n"
	out[dists+"InRelease"] = clearsign(rel.String(), s.crlf)
	if s.broken {
		out[dists+"InRelease"] = "this is not an InRelease\n"
	}
	return out
}

func (s suite) compressions() []string {
	if s.only != nil {
		return s.only
	}
	return []string{"", ".gz", ".xz"}
}

// ---- The fake upstream ----

// fakeUpstream serves an archive under /<base>/ and counts the requests of
// each path. publish adds a generation over the files already there, the way
// an archive push leaves the by-hash objects of the previous one.
type fakeUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	files  map[string]string // path below the base → body
	hits   map[string]int    // full request path → count
	down   bool              // every request fails with 500
	base   string            // "/debian/"
	served map[string]string // override: path → body served instead of files, for a mismatch
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, served: map[string]string{}, base: "/debian/"}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		p := strings.TrimPrefix(r.URL.Path, u.base)
		body, ok := u.files[p]
		if alt, bad := u.served[p]; bad {
			body, ok = alt, true
		}
		down := u.down
		u.mu.Unlock()
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		// No Content-Type, not even a sniffed one: what the format labels a
		// file with when the upstream says nothing is under test.
		w.Header()["Content-Type"] = nil
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) publish(files map[string]string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for p, b := range files {
		u.files[p] = b
	}
}

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

// corrupt makes the upstream serve other bytes under a path.
func (u *fakeUpstream) corrupt(p, body string) {
	u.mu.Lock()
	u.served[p] = body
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

func (u *fakeUpstream) totalHits() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, c := range u.hits {
		n += c
	}
	return n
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

// nopIndex is the engine's index: the format never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error      { return nil }
func (nopIndex) Delete(_, _, _ string) error { return nil }

type answer struct {
	path string
	out  cache.Outcome
}

// replacingStore is the store as the engine sees it. Once replace names a
// key, every Open of it finds the copy replaced since it was looked up — its
// sidecar a revalidation ahead of the one the lookup read, which is what a
// concurrent 200 or 304 leaves — so that a page's Body is cache.ErrReplaced
// every time.
type replacingStore struct {
	*store.FS
	mu  sync.Mutex
	key string
}

func (s *replacingStore) replace(key string) {
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
}

func (s *replacingStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := s.FS.Open(ctx, id)
	s.mu.Lock()
	k := s.key
	s.mu.Unlock()
	if err == nil && k != "" && id.Key == k {
		ahead := *m
		ahead.CheckedAt = ahead.CheckedAt.Add(time.Second)
		m = &ahead
	}
	return obj, m, err
}

// rigOptions shape a rig.
type rigOptions struct {
	upstreams  []string // names, in order; default one, "up"
	ttl        time.Duration
	indexCache config.Size
	deny       []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /debian the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	opens   *replacingStore // st as the engine sees it
	repo    *config.Repo
	cfg     *config.Config
	fmt     *Format
	ups     map[string]*fakeUpstream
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
		t: t, st: st, opens: &replacingStore{FS: st}, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "debian", Format: config.FormatAPT, Deny: o.deny},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t)
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl},
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, APT: config.APT{IndexCache: o.indexCache}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.opens, Index: nopIndex{}, Registry: metrics.NewRegistry(),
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
	g.front = httptest.NewServer(http.StripPrefix("/debian", g.fmt.Handler(g.repo)))
}

func (g *rig) do(method, p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+"/debian/"+p, nil)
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

// refused asks for a path whose fill must fail its hash check, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming —
// the engine withholds the last byte until the check passed, so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/debian/" + p)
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
	return store.ID{Repo: "debian", Upstream: upstream, Key: key}
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, g.id(upstream, key))
	return err == nil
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

// ---- The archive most tests use ----

const kmSuite = "kmtest"

// helloAmd64 and the others are the packages of the default archive: an
// arch-specific binary for two architectures, an arch-independent one, and a
// source package.
var (
	helloAmd64 = deb{name: "km-hello", version: "1.0", arch: "amd64", component: "main", body: "KM-APT-OK g1 amd64"}
	helloArm64 = deb{name: "km-hello", version: "1.0", arch: "arm64", component: "main", body: "KM-APT-OK g1 arm64"}
	dataAll    = deb{name: "km-data", version: "1.0", arch: "all", component: "main", body: "KM data g1"}
	helloSrc   = dsc{name: "km-hello", component: "main", files: map[string]string{
		"km-hello_1.0.dsc":    "Format: 3.0 (native)\nSource: km-hello\n",
		"km-hello_1.0.tar.xz": "the source tarball g1",
	}}
)

// g1 is the first generation of the default archive, with by-hash.
func g1() suite {
	return suite{
		name: kmSuite, archs: []string{"amd64", "arm64"}, components: []string{"main"},
		debs: []deb{helloAmd64, helloArm64, dataAll}, srcs: []dsc{helloSrc}, byHash: true,
	}
}

// g2 is the archive after a push: new versions, new indexes, a new InRelease.
func g2() suite {
	s := g1()
	s.debs = []deb{
		{name: "km-hello", version: "1.1", arch: "amd64", component: "main", body: "KM-APT-OK g2 amd64"},
		{name: "km-hello", version: "1.1", arch: "arm64", component: "main", body: "KM-APT-OK g2 arm64"},
		{name: "km-data", version: "1.1", arch: "all", component: "main", body: "KM data g2"},
	}
	return s
}

// indexPath is the path of an index file of the default suite.
func indexPath(rel string) string { return "dists/" + kmSuite + "/" + rel }

// update does what apt-get update does against the rig: the InRelease, then
// the xz Packages of each architecture and the xz Sources, by hash when
// the suite says so.
func (g *rig) update(s suite) {
	g.t.Helper()
	files := s.files()
	g.want(s.root+"dists/"+s.name+"/InRelease", http.StatusOK, files[s.root+"dists/"+s.name+"/InRelease"], "")
	for _, comp := range s.components {
		rels := []string{comp + "/source/Sources.xz"}
		for _, a := range s.archs {
			rels = append(rels, comp+"/binary-"+a+"/Packages.xz")
		}
		for _, rel := range rels {
			body := files[s.root+"dists/"+s.name+"/"+rel]
			p := s.root + "dists/" + s.name + "/" + rel
			if s.byHash {
				p = s.root + "dists/" + s.name + "/" + dirOf(rel) + "/by-hash/SHA256/" + sum(body)
			}
			g.want(p, http.StatusOK, body, "")
		}
	}
}
```

Create `internal/format/apt/handler_test.go`:

```go
package apt

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
)

func TestWritesAreRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, _ := g.do(m, "dists/kmtest/InRelease")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d, Allow %q", m, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if got := g.recorded("dists/kmtest/InRelease"); len(got) != 3 || got[0].Result != "" {
		t.Errorf("recorded %+v: a refused method is counted, with no result", got)
	}
}

func TestInvalidKeysAreBadRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"dists//kmtest/InRelease", "pool/main/%01/x.deb", "dists/kmtest/./InRelease", "a//"} {
		resp, _ := g.do(http.MethodGet, p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", p, resp.StatusCode)
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// Other-class files — the signing keys of §4.5 — are revalidated objects,
// like raw files; a listing is proxied and never kept. Docker's key, named
// without an extension, is taken for a directory: proxied, not kept.
func TestOtherFilesAndListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	u.publish(map[string]string{"ubuntu/gpg": "the docker key", "keys/microsoft.asc": "the microsoft key"})
	g.want("keys/microsoft.asc", http.StatusOK, "the microsoft key", cache.Miss)
	g.want("keys/microsoft.asc", http.StatusOK, "the microsoft key", cache.Hit)
	if !g.held("up", "keys/microsoft.asc") {
		t.Error("a key is kept")
	}
	g.want("ubuntu/gpg", http.StatusOK, "the docker key", cache.Passthrough)
	if g.held("up", "ubuntu/gpg") {
		t.Error("an extensionless name is never kept")
	}
	g.want("pool/", http.StatusNotFound, "", cache.NotFound)
	u.publish(map[string]string{"pool/": "a listing"})
	g.clock.advance(2 * time.Minute) // past the not_found_ttl of the 404
	g.want("pool/", http.StatusOK, "a listing", cache.Passthrough)
	if g.held("up", "pool") {
		t.Error("a listing is never kept")
	}
}

// The directories of an archive, asked without their trailing slash, are
// listings (§4.1): proxied, never stored. Stored, a page at "dists" or at
// "pool/main/k/km-hello" would be the parent of every key below it, and the
// store could then hold none of the suite's files. The suite's release,
// index and package files are stored as ever after them.
func TestDirectoriesAreListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	dirs := []string{"dists", indexPath(""), "dists/" + kmSuite, "pool", "pool/main/k/km-hello",
		"dists/" + kmSuite + "/pool", "pool/main/k/km-hello/changelog"}
	for _, d := range dirs {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
	}
	for _, d := range dirs {
		if d == indexPath("") {
			continue // "dists/kmtest/" ends in a slash: a listing already
		}
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
	}
	if got := g.keys(); len(got) != 0 {
		t.Fatalf("a listing was stored: %q", got)
	}

	g.update(s)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], cache.Hit)
	// A directory of a suite whose table is held, asked without its slash:
	// the table does not list it, and it is a listing all the same, not a
	// 404 (§15 row 4.1).
	for _, d := range []string{indexPath("main"), indexPath("main/binary-amd64")} {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
		if g.held("up", d) {
			t.Errorf("%s was stored", d)
		}
	}
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Hit)
	for _, k := range []string{in, byHashOf(files, "main/binary-amd64/Packages.xz"), helloAmd64.path()} {
		if !g.held("up", k) {
			t.Errorf("%s is not stored", k)
		}
	}
}

// A repo root asked without its slash is a listing too (§4.1): microsoft's
// debian/12/prod, a PPA's <owner>/<ppa>/ubuntu, docker-ce's debian. Stored,
// the page would sit at the parent key of the whole archive, and none of its
// release, index or package files could be stored after it.
func TestRepoRootsAreListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.root = "debian/12/prod/"
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	dirs := []string{"debian", "debian/12", "debian/12/prod"}
	for _, d := range dirs {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
	}
	for _, d := range dirs {
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
	}
	if got := g.keys(); len(got) != 0 {
		t.Fatalf("a listing was stored: %q", got)
	}

	g.update(s)
	in := s.root + indexPath("InRelease")
	deb := s.root + helloAmd64.path()
	g.want(in, http.StatusOK, files[in], cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)
	xz := files[s.root+indexPath("main/binary-amd64/Packages.xz")]
	for _, k := range []string{in, s.root + indexPath("main/binary-amd64/by-hash/SHA256/"+sum(xz)), deb} {
		if !g.held("up", k) {
			t.Errorf("%s is not stored", k)
		}
	}
}

// Release files are revalidated every ttl, confirmed by a 304, and held
// (§4.2).
func TestReleaseFilesAreRevalidated(t *testing.T) {
	g := newRig(t, rigOptions{ttl: 5 * time.Minute})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	in := indexPath("InRelease")

	resp := g.want(in, http.StatusOK, files[in], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q: capped at the ttl", cc)
	}
	etag := resp.Header.Get("ETag")
	if etag != `"`+sum(files[in])+`"` {
		t.Errorf("ETag %q", etag)
	}
	g.want(in, http.StatusOK, files[in], cache.Hit)
	if n := g.ups["up"].hitsOf(in); n != 1 {
		t.Errorf("a fresh InRelease asked the upstream: %d", n)
	}
	// A client's own revalidation is answered from the copy.
	resp, _ = g.get(in, "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}

	g.clock.advance(6 * time.Minute)
	g.want(in, http.StatusOK, files[in], cache.Hit) // a 304 from the upstream
	if n := g.ups["up"].hitsOf(in); n != 2 {
		t.Errorf("a stale InRelease must be revalidated: %d requests", n)
	}

	g.want(indexPath("Release"), http.StatusOK, files[indexPath("Release")], cache.Miss)
	resp = g.want(indexPath("Release.gpg"), http.StatusOK, files[indexPath("Release.gpg")], cache.Miss)
	g.want(indexPath("Release.gpg"), http.StatusOK, "", cache.Hit)
	for _, k := range []string{in, indexPath("Release"), indexPath("Release.gpg")} {
		if !g.held("up", k) {
			t.Errorf("%s is not held", k)
		}
	}
	g.want(indexPath("InRelease.old"), http.StatusNotFound, "", "")
}

// With the upstream down, a held InRelease is served stale, and the index
// and package files it leads to are served from the store (§4.2, §10).
func TestStaleWhileTheUpstreamIsDown(t *testing.T) {
	g := newRig(t, rigOptions{ttl: time.Minute})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	deb := helloAmd64.path()
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], cache.Stale)
	xzPackages := files[indexPath("main/binary-amd64/Packages.xz")]
	g.want(indexPath("main/binary-amd64/by-hash/SHA256/"+sum(xzPackages)), http.StatusOK, xzPackages, cache.Hit)
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusOK, xzPackages, cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)

	// After a restart too: the registry is empty, the InRelease is read
	// stale through the engine, and the hits are hits.
	g.restart()
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusOK, xzPackages, cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)
	// What is not held fails, and says so.
	g.want(helloArm64.path(), http.StatusBadGateway, "", cache.Failed)
}

// Nothing held and the upstream down: a 502, not a 404.
func TestReleaseWithNothingHeldAndTheUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.ups["up"].setDown(true)
	g.want(indexPath("InRelease"), http.StatusBadGateway, "", cache.Failed)
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusBadGateway, "", cache.Failed)
}

// §4.6: an InRelease within a day of its Valid-Until, or past it, raises a
// warning once per suite per day.
func TestValidUntilEvent(t *testing.T) {
	g := newRig(t, rigOptions{ttl: time.Minute})
	s := g1()
	s.validUntil = "Fri, 26 Sep 2026 06:00:00 UTC" // the rig's clock is 25 Sep, 12:00 UTC
	files := s.files()
	g.ups["up"].publish(files)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], "")
	g.want(in, http.StatusOK, files[in], "")
	got := g.eventsWith("Valid-Until")
	if len(got) != 1 || !strings.Contains(got[0], "dists/kmtest expires") {
		t.Fatalf("events %q", got)
	}
	g.clock.advance(24 * time.Hour)
	g.want(in, http.StatusOK, files[in], "")
	got = g.eventsWith("Valid-Until")
	if len(got) != 2 || !strings.Contains(got[0], "expired") {
		t.Fatalf("the next day: events %q", got)
	}

	// Far from its date: no warning.
	g2 := newRig(t, rigOptions{})
	s.validUntil = "Fri, 02 Oct 2026 06:00:00 UTC"
	g2.ups["up"].publish(s.files())
	g2.want(in, http.StatusOK, "", "")
	if got := g2.eventsWith("Valid-Until"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
}

// §4.3: a suite whose InRelease has no SHA256 section, or does not parse,
// has its index files served as other-class objects, with one warning.
func TestSuitesWithoutTheConsistencyRule(t *testing.T) {
	for name, s := range map[string]suite{
		"no SHA256":   {name: kmSuite, archs: []string{"amd64"}, components: []string{"main"}, debs: []deb{helloAmd64}, noSHA256: true},
		"not a parse": {name: kmSuite, archs: []string{"amd64"}, components: []string{"main"}, debs: []deb{helloAmd64}, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, rigOptions{})
			files := s.files()
			g.ups["up"].publish(files)
			in := indexPath("InRelease")
			g.want(in, http.StatusOK, files[in], cache.Miss)
			g.want(in, http.StatusOK, files[in], cache.Hit)
			p := indexPath("main/binary-amd64/Packages.gz")
			g.want(p, http.StatusOK, files[p], cache.Miss)
			g.want(p, http.StatusOK, files[p], cache.Hit)
			if !g.held("up", p) {
				t.Errorf("%s is kept under its own path", p)
			}
			if got := g.eventsWith("without the consistency rule"); len(got) != 1 {
				t.Errorf("events %q: one per repo and suite", got)
			}
			// A package file is not listed in any usable index: proxied.
			g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
			// A directory of the suite asked without its slash is a
			// listing: proxied, never stored at the parent key of the
			// component's index files.
			dir := indexPath("main")
			g.ups["up"].publish(map[string]string{dir: "<html>a listing</html>"})
			g.want(dir, http.StatusOK, "<html>a listing</html>", cache.Passthrough)
			if g.held("up", dir) {
				t.Errorf("%s is stored", dir)
			}
		})
	}
}

// An archive with no release file at all (a flat repository under dists/)
// has what is under dists/ served as it comes; a name with no "." is passed
// through, as in a suite whose release file gives no table.
func TestNoReleaseFileAtAll(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.ups["up"].publish(map[string]string{"dists/flat/Packages.gz": "Package: x\n", "dists/flat/Packages": "Package: x\n"})
	g.want("dists/flat/Packages.gz", http.StatusOK, "Package: x\n", cache.Miss)
	g.want("dists/flat/Packages.gz", http.StatusOK, "Package: x\n", cache.Hit)
	g.want("dists/flat/Packages", http.StatusOK, "Package: x\n", cache.Passthrough)
	// A directory of such a suite asked without its slash is a listing:
	// proxied, never stored at the parent key of the files below it (§15
	// row 4.1).
	dir := "dists/flat/main"
	g.ups["up"].publish(map[string]string{dir: "<html>a listing</html>"})
	g.want(dir, http.StatusOK, "<html>a listing</html>", cache.Passthrough)
	if g.held("up", dir) {
		t.Errorf("%s is stored", dir)
	}
}

// The deny list matches a package by its name, wherever its file is: a flat
// repository's .deb under dists/<suite>/ outside pool/ is named as one under
// pool/ is (§7), so an entry that blocks it there blocks it here.
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "*/Sources.gz", "km-flat"}})
	s := g1()
	flat := deb{name: "km-flat", version: "1", arch: "amd64", component: "main", body: "a flat package",
		filename: indexPath("main/binary-amd64/km-flat_1_amd64.deb")}
	s.debs = append(s.debs, flat)
	g.ups["up"].publish(s.files())
	g.update(s)
	g.want(helloAmd64.path(), http.StatusForbidden, "", cache.Refused)
	g.want(indexPath("main/source/Sources.gz"), http.StatusForbidden, "", cache.Refused)
	g.want(flat.path(), http.StatusForbidden, "", cache.Refused)
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	// A suite with no release file serves what is under its dists/ as it
	// comes, a package name included: the deny list matches its package
	// there too, not only its path.
	untabled := "dists/flat/km-flat_1_amd64.deb"
	g.ups["up"].publish(map[string]string{untabled: "a flat package of a suite with no release file"})
	g.want(untabled, http.StatusForbidden, "", cache.Refused)
	if g.held("up", untabled) {
		t.Errorf("%s was stored", untabled)
	}
}

func TestNewReadsTheIndexCacheSize(t *testing.T) {
	if got := New(format.Deps{}).lookups.max; got != int64(config.DefaultAPTIndexCache) {
		t.Errorf("no configuration: %d", got)
	}
	cfg := &config.Config{APT: config.APT{IndexCache: 1 << 20}}
	if got := New(format.Deps{Config: cfg}).lookups.max; got != 1<<20 {
		t.Errorf("apt.index_cache: %d", got)
	}
	if New(format.Deps{}).Name() != config.FormatAPT {
		t.Error("Name")
	}
}

func TestGuidesAreTheTemplates(t *testing.T) {
	if got, want := len(New(format.Deps{}).Guides()), len(Templates()); got != want || want == 0 {
		t.Errorf("the format's Guides are not its Templates: %d guides, %d templates", got, want)
	}
}
```

Create `internal/format/apt/index_serve_test.go`:

```go
package apt

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// §2, §4.3: the upstream moves to a new InRelease between a client's
// InRelease and its Packages request. The client gets the bytes its
// InRelease named, by plain path or by hash, whether or not the mirror's
// copy of the InRelease went stale in between.
func TestAClientGetsTheIndexItsInReleaseNamed(t *testing.T) {
	for _, stale := range []bool{false, true} {
		g := newRig(t, rigOptions{ttl: 5 * time.Minute})
		u := g.ups["up"]
		old, next := g1().files(), g2().files()
		u.publish(old)
		in := indexPath("InRelease")
		g.want(in, http.StatusOK, old[in], "")

		u.publish(next) // the push: new InRelease and plain paths, the old by-hash objects kept
		if stale {
			g.clock.advance(time.Hour)
		}
		plain := indexPath("main/binary-amd64/Packages.xz")
		if old[plain] == next[plain] {
			t.Fatal("the two generations must differ")
		}
		g.want(plain, http.StatusOK, old[plain], "")
		g.want(indexPath("main/binary-amd64/by-hash/SHA256/"+sum(old[plain])), http.StatusOK, old[plain], cache.Hit)

		// The next client's apt-get update, once the copy is stale, takes the
		// new generation.
		g.clock.advance(time.Hour)
		g.want(in, http.StatusOK, next[in], "")
		g.want(plain, http.StatusOK, next[plain], cache.Miss)
	}
}

// A plain path and its by-hash name are one stored object (§4.3), asked
// from the upstream once, under its by-hash URL.
func TestPlainPathAndByHashNameShareOneObject(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	plain := indexPath("main/binary-arm64/Packages.gz")
	h := sum(files[plain])
	byHashPath := indexPath("main/binary-arm64/by-hash/SHA256/" + h)

	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	resp := g.want(plain, http.StatusOK, files[plain], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" && ct != "application/x-gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	g.want(byHashPath, http.StatusOK, files[plain], cache.Hit)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)

	if n := u.hitsOf(byHashPath); n != 1 {
		t.Errorf("the by-hash URL was asked %d times", n)
	}
	if n := u.hitsOf(plain); n != 0 {
		t.Errorf("with Acquire-By-Hash the plain URL is never asked: %d", n)
	}
	want := []string{"up:" + byHashPath, "up:" + indexPath("InRelease")}
	slices.Sort(want)
	if got := g.keys(); !slices.Equal(got, want) {
		t.Errorf("held %q, want %q", got, want)
	}
}

// Without Acquire-By-Hash the plain URL is asked, and verified: bytes of
// another generation are refused — a 502, or a transfer broken before its
// last byte — and nothing is stored (§4.3).
func TestAnIndexThatDoesNotMatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	s1, s2 := g1(), g2()
	s1.byHash, s2.byHash = false, false
	old, next := s1.files(), s2.files()
	u := g.ups["up"]
	u.publish(old)
	in, plain := indexPath("InRelease"), indexPath("main/binary-amd64/Packages")
	g.want(in, http.StatusOK, old[in], "")
	u.publish(next) // the plain path now holds bytes this client's InRelease does not name
	if !g.refused(plain) {
		t.Fatal("bytes the InRelease does not name were served")
	}
	if g.held("up", indexKey("", kmSuite, "main/binary-amd64", sum(old[plain]))) || g.held("up", indexKey("", kmSuite, "main/binary-amd64", sum(next[plain]))) {
		t.Error("a mismatch stores nothing")
	}
	// The engine raises the event (once per failed fill: a client may
	// retry a broken transfer).
	if got := g.eventsWith("hash mismatch"); len(got) == 0 {
		t.Error("no hash mismatch event")
	}
	// A held copy is what a client of that InRelease gets, whatever the
	// upstream publishes: a second rig fetched it before the push.
	g2 := newRig(t, rigOptions{})
	g2.ups["up"].publish(old)
	g2.want(in, http.StatusOK, old[in], "")
	g2.want(plain, http.StatusOK, old[plain], cache.Miss)
	g2.ups["up"].publish(next)
	g2.want(plain, http.StatusOK, old[plain], cache.Hit)
}

// A path the suite's release file does not list is a 404 that asks nothing
// upstream; so is a by-hash name of an algorithm the format does not key. A
// name with no "." is a directory, a listing (TestDirectoriesAreListings).
func TestUnlistedIndexPathsAreNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.sha512 = true
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	before := u.totalHits()
	for _, p := range []string{
		indexPath("main/binary-amd64/Packages.bz2"),
		indexPath("main/i18n/Translation-en.xz"),
		indexPath("main/binary-amd64/by-hash/MD5Sum/0123456789abcdef0123456789abcdef"),
		indexPath("main/binary-amd64/by-hash/SHA256/not-a-hash"),
		indexPath("main/binary-amd64/by-hash/SHA512/" + sum512("not listed")),
	} {
		g.want(p, http.StatusNotFound, "", cache.NotFound)
	}
	if n := u.totalHits(); n != before {
		t.Errorf("the upstream was asked %d times", n-before)
	}
}

// A flat repository keeps its .deb files under dists/<suite>/ outside pool/:
// a package name the release file does not list is handed to the package
// path (§4.3), which finds it in the held Packages index, verifies it and
// stores it. One no index lists is proxied, as any unlisted package file.
func TestPackageFilesUnderDistsOutsidePool(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	flat := deb{name: "km-flat", version: "1", arch: "amd64", component: "main", body: "a flat package",
		filename: indexPath("main/binary-amd64/km-flat_1_amd64.deb")}
	s.debs = append(s.debs, flat)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	g.want(flat.path(), http.StatusOK, flat.body, cache.Miss)
	g.want(flat.path(), http.StatusOK, flat.body, cache.Hit)
	if !g.held("up", flat.path()) {
		t.Errorf("%s is not stored", flat.path())
	}
	other := indexPath("main/binary-amd64/km-other_1_amd64.deb")
	u.publish(map[string]string{other: "not listed"})
	g.want(other, http.StatusOK, "not listed", cache.Passthrough)
}

// apt asks for by-hash/SHA512/<hex> when the release file lists SHA512: the
// file is found through the table and stored once, under its sha256.
func TestSHA512ByHashNames(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.sha512 = true
	files := s.files()
	g.ups["up"].publish(files)
	plain := indexPath("main/source/Sources.xz")
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(indexPath("main/source/by-hash/SHA512/"+sum512(files[plain])), http.StatusOK, files[plain], cache.Miss)
	g.want(indexPath("main/source/by-hash/SHA256/"+sum(files[plain])), http.StatusOK, files[plain], cache.Hit)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)
}

// An upstream that dropped the object behind a by-hash name answers 404,
// and so does the mirror: apt's next update takes the next InRelease.
func TestADroppedByHashObjectIsNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	plain := indexPath("main/binary-amd64/Packages.xz")
	byHashPath := indexPath("main/binary-amd64/by-hash/SHA256/" + sum(files[plain]))
	u.remove(byHashPath)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(plain, http.StatusNotFound, "", cache.NotFound)
	g.want(byHashPath, http.StatusNotFound, "", cache.NotFound)
}

// An upstream that publishes no InRelease: apt falls back to Release and
// Release.gpg, and so does the format, served or looked up after a start.
func TestReleaseOnlySuites(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	u.remove(indexPath("InRelease"))
	g.want(indexPath("InRelease"), http.StatusNotFound, "", cache.NotFound)
	g.want(indexPath("Release"), http.StatusOK, files[indexPath("Release")], cache.Miss)
	g.want(indexPath("Release.gpg"), http.StatusOK, files[indexPath("Release.gpg")], cache.Miss)
	plain := indexPath("main/binary-amd64/Packages.gz")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)

	g.restart()
	plain = indexPath("main/binary-arm64/Packages.gz")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
}

// After a start, an index path is resolved through the suite's InRelease,
// looked up again. When the copy is replaced under both reads, the upstream
// is taken to be changing: the answer is a 502, not the Release, which this
// upstream does not publish — the index would then be served as if the
// suite had no release file, and stored at its plain path outside the
// consistency rule (§4.3).
func TestAReleaseReplacedUnderEveryReadIsNotReplacedByRelease(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	u.remove(indexPath("Release"))
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], cache.Miss)

	g.restart()
	g.opens.replace(indexPath("InRelease"))
	plain := indexPath("main/binary-amd64/Packages.gz")
	g.want(plain, http.StatusBadGateway, "", cache.Failed)
	if g.held("up", plain) {
		t.Errorf("%s is stored at its plain path", plain)
	}
	if n := u.hitsOf(indexPath("Release")); n != 0 {
		t.Errorf("the Release was asked %d times", n)
	}

	// Once the copy reads again, the index is served through the InRelease.
	g.opens.replace("")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
}

// A client one generation behind — its InRelease from before the push, the
// mirror's from after — asks for the by-hash names of its own InRelease:
// SHA512 names (packages.microsoft.com, apt-ftparchive's default) are found
// through the previous generation's table too, and answer that generation's
// bytes, labelled by the path the table gives them. Two generations are kept:
// the one before them is forgotten.
func TestByHashNamesOfThePreviousGeneration(t *testing.T) {
	g := newRig(t, rigOptions{ttl: 5 * time.Minute})
	u := g.ups["up"]
	s1 := g1()
	s1.sha512 = true
	s2 := g2()
	s2.sha512 = true
	s3 := g2()
	s3.sha512 = true
	s3.debs = append(s3.debs, deb{name: "km-extra", version: "1", arch: "amd64", component: "main", body: "g3"})
	f1, f2, f3 := s1.files(), s2.files(), s3.files()
	in := indexPath("InRelease")
	plain := indexPath("main/binary-amd64/Packages.xz")

	u.publish(f1)
	g.want(in, http.StatusOK, f1[in], "")
	u.publish(f2)
	g.clock.advance(time.Hour)
	g.want(in, http.StatusOK, f2[in], "") // the mirror now holds g2's

	old512 := indexPath("main/binary-amd64/by-hash/SHA512/" + sum512(f1[plain]))
	resp := g.want(old512, http.StatusOK, f1[plain], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-xz" {
		t.Errorf("%s: Content-Type %q", old512, ct)
	}
	g.want(indexPath("main/binary-amd64/by-hash/SHA512/"+sum512(f2[plain])), http.StatusOK, f2[plain], cache.Miss)
	// The plain path is resolved through the newest table.
	g.want(plain, http.StatusOK, f2[plain], cache.Hit)

	// A third generation: the first is forgotten, the second still answers.
	u.publish(f3)
	g.clock.advance(time.Hour)
	g.want(in, http.StatusOK, f3[in], "")
	arm := indexPath("main/binary-arm64/Packages.xz")
	if f1[arm] == f2[arm] || f2[arm] != f3[arm] {
		t.Fatal("the arm64 index must change from g1 to g2 and not from g2 to g3")
	}
	g.want(indexPath("main/binary-arm64/by-hash/SHA512/"+sum512(f2[arm])), http.StatusOK, f2[arm], cache.Miss)
	g.want(indexPath("main/binary-arm64/by-hash/SHA512/"+sum512(f1[arm])), http.StatusNotFound, "", cache.NotFound)
}

// A by-hash name is labelled by the path its hash has in the release file,
// not by its hex, and so is the plain path served from the same object
// (§4.3). A name no table gives is application/octet-stream, never text.
func TestByHashNamesAreLabelledByTheirPath(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	plain := indexPath("main/binary-amd64/Packages.xz")
	for _, p := range []string{byHashOf(files, "main/binary-amd64/Packages.xz"), plain} {
		if ct := g.want(p, http.StatusOK, files[plain], "").Header.Get("Content-Type"); ct != "application/x-xz" {
			t.Errorf("%s: Content-Type %q", p, ct)
		}
	}
	stray := indexPath("main/binary-amd64/by-hash/SHA256/" + sum("an object of no generation held"))
	u.publish(map[string]string{stray: "an object of no generation held"})
	if ct := g.want(stray, http.StatusOK, "", cache.Miss).Header.Get("Content-Type"); ct != octetStream {
		t.Errorf("%s: Content-Type %q", stray, ct)
	}
}
```

Create `internal/format/apt/lookup_test.go`:

```go
package apt

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

// byHashOf is the by-hash path of an index file of the default suite.
func byHashOf(files map[string]string, rel string) string {
	return indexPath(dirOf(rel) + "/by-hash/SHA256/" + sum(files[indexPath(rel)]))
}

// §4.4: a miss is verified through the held index and stored; the next
// request is a hit. Binary and source files alike.
func TestPackageFilesAreVerifiedThroughTheHeldIndexes(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)

	for _, p := range []string{helloAmd64.path(), helloArm64.path(), dataAll.path(),
		helloSrc.dir() + "/km-hello_1.0.dsc", helloSrc.dir() + "/km-hello_1.0.tar.xz"} {
		resp := g.want(p, http.StatusOK, files[p], cache.Miss)
		if strings.HasSuffix(p, ".deb") && resp.Header.Get("Content-Type") != debPackage {
			t.Errorf("%s: Content-Type %q", p, resp.Header.Get("Content-Type"))
		}
		g.want(p, http.StatusOK, files[p], cache.Hit)
		if !g.held("up", p) {
			t.Errorf("%s is not held under its path", p)
		}
		if n := u.hitsOf(p); n != 1 {
			t.Errorf("%s asked %d times", p, n)
		}
	}
	// The indexes the update fetched were read from the store: none was
	// asked for again.
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/binary-arm64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 1 {
			t.Errorf("%s asked %d times", rel, n)
		}
	}
}

// A hit reads no index (§4.4): after a start, with an empty registry and an
// empty LRU, a held file is a hit, and nothing is asked upstream.
func TestAHitReadsNoIndex(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	g.want(helloAmd64.path(), http.StatusOK, files[helloAmd64.path()], cache.Miss)

	g.restart()
	before := u.totalHits()
	g.want(helloAmd64.path(), http.StatusOK, files[helloAmd64.path()], cache.Hit)
	resp, _ := g.get(helloAmd64.path(), "Range", "bytes=0-4")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get(cache.CacheHeader) != string(cache.Hit) {
		t.Errorf("a Range on a hit: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	if n := u.totalHits(); n != before {
		t.Errorf("a hit asked the upstream %d times", n-before)
	}
	if g.fmt.lookups.used != 0 || len(g.fmt.suites.suites) != 0 {
		t.Error("a hit read an index")
	}
}

// A hit is one served object: it records one access stamp, as a hit of any
// format does (step-1 spec §6.7). Asking the store whether the file is held
// must not count as a second use, or cleanup would see hits twice.
func TestAHitRecordsOneAccessStamp(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	g.update(s)
	p := helloAmd64.path()
	g.want(p, http.StatusOK, files[p], cache.Miss)

	g.eng.Stamps().Drain()
	g.want(p, http.StatusOK, files[p], cache.Hit)
	var hits int64
	for _, a := range g.eng.Stamps().Drain() {
		if a.Key == p {
			hits += a.Hits
		}
	}
	if hits != 1 {
		t.Errorf("a hit recorded %d access stamps, want 1", hits)
	}
}

// §4.4 step 1: the candidates are restricted by architecture ("_all" going
// to every one), and an index a client was served that the store no longer
// holds is fetched again by hash — the case of an index evicted by cleanup —
// before the file is served.
func TestLookupNarrowsByArchitecture(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	// Every index served, then the arm64 one evicted by cleanup.
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/binary-arm64/Packages.xz", "main/source/Sources.xz"} {
		g.want(byHashOf(files, rel), http.StatusOK, files[indexPath(rel)], cache.Miss)
		if err := g.st.Delete(ctx, g.id("up", byHashOf(files, rel))); err != nil {
			t.Fatal(err)
		}
	}

	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-arm64/Packages.xz")); n != 2 {
		t.Errorf("the arm64 index, served then evicted, was asked %d times, want 2", n)
	}
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 1 {
			t.Errorf("%s was read for an arm64 package", rel)
		}
	}
	// _all: every architecture's index lists it, and the one already in the
	// LRU (arm64, read above) answers, without reading another (§4.4 step 1).
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-amd64/Packages.xz")); n != 1 {
		t.Errorf("binary-amd64 was read for an _all package the arm64 index lists: %d", n)
	}

	// With no index in the LRU, the one a client was served comes first: that
	// is the architecture the clients use, and it is held.
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, "main/binary-arm64/Packages.xz"), http.StatusOK, "", cache.Hit)
	if err := g.st.Delete(ctx, g.id("up", dataAll.path())); err != nil {
		t.Fatal(err)
	}
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-amd64/Packages.xz")); n != 1 {
		t.Errorf("binary-amd64 was read for an _all package the served arm64 index lists: %d", n)
	}

	// A suite that publishes one architecture only still lists _all there.
	g2 := newRig(t, rigOptions{})
	one := g1()
	one.archs = []string{"arm64"}
	g2.ups["up"].publish(one.files())
	g2.update(one)
	g2.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
}

// A path under pool/<component>/ reads that component's indexes only;
// Debian security's pool/updates/<component>/ is matched on its second
// segment.
func TestLookupNarrowsByComponent(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.components = []string{"contrib", "main"}
	extra := deb{name: "km-extra", version: "1", arch: "amd64", component: "contrib", body: "contrib package"}
	sec := deb{name: "km-sec", version: "1", arch: "amd64", component: "main", body: "security fix",
		filename: "pool/updates/main/k/km-sec/km-sec_1_amd64.deb"}
	s.debs = append(s.debs, extra, sec)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)

	g.want(extra.path(), http.StatusOK, extra.body, cache.Miss)
	if !g.fmt.lookups.has(sum(files[indexPath("contrib/binary-amd64/Packages.xz")])) ||
		g.fmt.lookups.has(sum(files[indexPath("main/binary-amd64/Packages.xz")])) {
		t.Error("a contrib file read main's index, or not contrib's")
	}
	g.want(sec.path(), http.StatusOK, sec.body, cache.Miss)
	if !g.fmt.lookups.has(sum(files[indexPath("main/binary-amd64/Packages.xz")])) {
		t.Error("pool/updates/main/ is main's")
	}
	if g.fmt.PackageName(sec.path()) != "km-sec" {
		t.Error("PackageName")
	}
}

// Docker keeps its pool under dists/<suite>/pool/: a file there is looked up
// in that suite's indexes only (§4.4 step 1).
func TestLookupDockerLayout(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	var all []suite
	for _, name := range []string{"jammy", "noble"} {
		s := suite{root: "ubuntu/", name: name, archs: []string{"amd64"}, components: []string{"stable"}, byHash: true,
			debs: []deb{{name: "containerd.io", version: "1.7", arch: "amd64", component: "stable", body: "containerd for " + name,
				filename: "dists/" + name + "/pool/stable/amd64/containerd.io_1.7_amd64.deb"}}}
		u.publish(s.files())
		all = append(all, s)
		g.update(s)
	}
	p := "ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb"
	g.want(p, http.StatusOK, "containerd for noble", cache.Miss)
	jammy := all[0].files()
	if g.fmt.lookups.has(sum(jammy["ubuntu/dists/jammy/stable/binary-amd64/Packages.xz"])) {
		t.Error("the jammy index was read for a noble file")
	}
	if g.fmt.PackageName(p) != "containerd.io" {
		t.Error("PackageName")
	}
}

// §4.4 step 3, §5.3: the upstreams are asked in order, and the first whose
// held index lists the file gives it; a suite only the second upstream has
// is looked up there.
func TestLookupFirstMatchAcrossUpstreams(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	shared := deb{name: "km-shared", version: "1", arch: "amd64", component: "main"}
	a := suite{name: "one", archs: []string{"amd64"}, components: []string{"main"}, byHash: true}
	a.debs = []deb{withBody(shared, "from first")}
	b := suite{name: "two", archs: []string{"amd64"}, components: []string{"main"}, byHash: true}
	only := deb{name: "km-only", version: "1", arch: "amd64", component: "main", body: "only in second"}
	b.debs = []deb{withBody(shared, "from second"), only}
	g.ups["first"].publish(a.files())
	g.ups["second"].publish(b.files())
	// The second upstream's pool file of km-shared is at the same path.
	g.update(a)
	g.update(b) // the first answers 404: failover

	g.want(shared.path(), http.StatusOK, "from first", cache.Miss)
	g.want(only.path(), http.StatusOK, "only in second", cache.Miss)
	want := []string{"first:dists/one/InRelease", "first:" + shared.path(), "second:dists/two/InRelease", "second:" + only.path()}
	var got []string
	for _, k := range g.keys() {
		if !strings.Contains(k, "by-hash") {
			got = append(got, k)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("held %q, want %q", got, want)
	}
	// Held under the second upstream, it is a hit there.
	g.restart()
	g.want(only.path(), http.StatusOK, "only in second", cache.Hit)
}

func withBody(d deb, body string) deb { d.body = body; return d }

// §4.4 step 2, §15 row 4.4: the candidates are ranked across all the suites
// of an upstream, not within each. An "_all" package only a later suite
// lists (bookworm-updates' tzdata) is found in that suite's served index
// before an earlier suite's unserved indexes are fetched: the clients'
// architecture is read in every suite, and no other architecture is fetched.
func TestLookupRanksAcrossSuites(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	tz := deb{name: "km-tz", version: "2", arch: "all", component: "main", body: "an update of km-tz"}
	base := suite{name: kmSuite, archs: []string{"amd64", "arm64"}, components: []string{"main"}, byHash: true,
		debs: []deb{helloAmd64, helloArm64}}
	updates := suite{name: kmSuite + "-updates", archs: []string{"amd64", "arm64"}, components: []string{"main"}, byHash: true,
		debs: []deb{tz}}
	for _, s := range []suite{base, updates} {
		files := s.files()
		u.publish(files)
		// A client on amd64: the InRelease and the amd64 index of each suite.
		in := "dists/" + s.name + "/InRelease"
		g.want(in, http.StatusOK, files[in], "")
		plain := "dists/" + s.name + "/main/binary-amd64/Packages.xz"
		g.want("dists/"+s.name+"/main/binary-amd64/by-hash/SHA256/"+sum(files[plain]), http.StatusOK, files[plain], "")
	}
	before := u.totalHits()
	g.want(tz.path(), http.StatusOK, tz.body, cache.Miss)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("the upstream was asked %d times for an _all package the served index of the later suite lists, want 1 (the file)", n)
	}
	for _, s := range []suite{base, updates} {
		files := s.files()
		plain := "dists/" + s.name + "/main/binary-arm64/Packages.xz"
		if n := u.hitsOf("dists/" + s.name + "/main/binary-arm64/by-hash/SHA256/" + sum(files[plain])); n != 0 {
			t.Errorf("the arm64 index of %s was fetched %d times", s.name, n)
		}
	}
}

// §4.4 step 4: a file no held index lists is proxied from the first
// upstream, not stored, with one event per repo per start, which names the
// first such file: a client whose lists did not come through the mirror asks
// for many, and one line says what to do about all of them.
func TestAnUnlistedFileIsProxiedNotStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	stray := "pool/main/s/stray/stray_1_amd64.deb"
	u.publish(map[string]string{stray: "not in any index"})
	g.update(s)

	g.want(stray, http.StatusOK, "not in any index", cache.Passthrough)
	g.want(stray, http.StatusOK, "not in any index", cache.Passthrough)
	if g.held("up", stray) {
		t.Error("an unlisted file is never stored")
	}
	other := "pool/main/s/stray/stray-doc_1_all.deb"
	u.publish(map[string]string{other: "not in any index either"})
	g.want(other, http.StatusOK, "not in any index either", cache.Passthrough)
	if got := g.eventsWith("listed in no index"); len(got) != 1 || !strings.Contains(got[0], stray) {
		t.Errorf("events %q, want one naming %s", got, stray)
	}
	g.want("pool/main/s/stray/gone_1_amd64.deb", http.StatusNotFound, "", cache.NotFound)

	// After a start, before the next update: the same rule for a listed
	// file, which is then proxied too.
	g.restart()
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if g.held("up", helloAmd64.path()) {
		t.Error("stored without a verified hash")
	}
}

// §4.4 step 1: a lookup reads only the indexes a client was served or the
// store holds. A package file no index lists — a superseded "_all" package,
// a name made up — walks the served indexes and fetches no other one: not
// another architecture's, not the installer's, not the Sources. The mirror
// fetches for a lookup nothing its clients did not ask for first.
func TestAnUnlistedFileFetchesNoIndexNoClientWasServed(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	udeb := deb{name: "km-udeb", version: "1.0", arch: "amd64", component: "main", body: "an installer package",
		filename: "pool/main/k/km-udeb/km-udeb_1.0_amd64.udeb"}
	s.debs = append(s.debs, udeb)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	stray := "pool/main/s/stray/stray_0.0.1_all.deb"
	u.publish(map[string]string{stray: "listed nowhere"})
	// A client on amd64: the InRelease and the amd64 index only.
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], "")
	g.want(byHashOf(files, "main/binary-amd64/Packages.xz"), http.StatusOK, "", cache.Miss)

	before := u.totalHits()
	g.want(stray, http.StatusOK, "listed nowhere", cache.Passthrough)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("an unlisted file asked the upstream %d times, want 1 (the file)", n)
	}
	for _, rel := range []string{"main/binary-arm64/Packages.xz", "main/debian-installer/binary-amd64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 0 {
			t.Errorf("%s, which no client was served, was fetched %d times", rel, n)
		}
	}
	// A listed file of an architecture no client was served is proxied too.
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Passthrough)
	if n := u.hitsOf(byHashOf(files, "main/binary-arm64/Packages.xz")); n != 0 {
		t.Errorf("the arm64 index was fetched %d times", n)
	}

	// After a start the served set is empty, but an index the store holds
	// is read from it: a listed file is verified, nothing else is fetched.
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], cache.Hit)
	before = u.totalHits()
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("a file the held index lists asked the upstream %d times, want 1 (the file)", n)
	}
}

// indexReads counts the index objects read from the store since the last
// call: each read records an access stamp (cache.Engine.OpenFile), and a
// lookup that parses no index records none.
func indexReads(g *rig) int {
	n := 0
	for _, a := range g.eng.Stamps().Drain() {
		if strings.Contains(a.Key, "/by-hash/") {
			n++
		}
	}
	return n
}

// §4.4 step 4: a file no index lists is remembered as unlisted until one of
// the repo's suites has a new generation, or a client is served an index it
// was not before: asked again, it is proxied with no lookup at all. An
// anonymous client cannot make the mirror parse its indexes over and over
// with one name.
func TestAnUnlistedFileIsLookedUpOnceUntilANewGeneration(t *testing.T) {
	// A bound of 10 bytes keeps no table in the LRU: every lookup reads
	// the held indexes from the store, and indexReads sees it.
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	stray := deb{name: "km-stray", version: "0.0.1", arch: "all", component: "main", body: "listed in the next push"}
	u.publish(map[string]string{stray.path(): stray.body})
	g.update(s)
	indexReads(g)

	g.want(stray.path(), http.StatusOK, stray.body, cache.Passthrough)
	if n := indexReads(g); n == 0 {
		t.Fatal("the first request read no index")
	}
	g.want(stray.path(), http.StatusOK, stray.body, cache.Passthrough)
	if n := indexReads(g); n != 0 {
		t.Errorf("the second request for an unlisted file read %d indexes", n)
	}

	// A push lists it: the new generation is looked up, and the file is
	// verified and stored. It comes first in its index, which the bound of
	// 10 bytes reads no further than.
	next := g2()
	next.debs = append([]deb{stray}, next.debs...)
	u.publish(next.files())
	g.clock.advance(10 * time.Minute) // past the ttl: the InRelease is revalidated
	g.update(next)
	g.want(stray.path(), http.StatusOK, stray.body, cache.Miss)
	if !g.held("up", stray.path()) {
		t.Error("a file the new generation lists was not stored")
	}
}

// An index served for the first time is new to the lookups as a generation
// is: a client on another architecture runs apt-get update, and the files
// only its index lists, proxied until then, are verified and stored.
func TestANewlyServedIndexEndsTheUnlistedMemory(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, "main/binary-amd64/Packages.xz"), http.StatusOK, "", cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Passthrough)
	g.want(byHashOf(files, "main/binary-arm64/Packages.xz"), http.StatusOK, "", cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
}

// A .deb is looked up outside debian-installer and a .udeb only inside it
// (§4.4 step 1): the installer's indexes list no .deb, and the others no
// .udeb, so neither is read for the other.
func TestLookupSplitsTheInstallerIndexes(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.archs = []string{"amd64"}
	udeb := deb{name: "km-udeb", version: "1.0", arch: "amd64", component: "main", body: "an installer package",
		filename: "pool/main/k/km-udeb/km-udeb_1.0_amd64.udeb"}
	s.debs = append(s.debs, udeb)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	regular, installer := "main/binary-amd64/Packages.xz", "main/debian-installer/binary-amd64/Packages.xz"
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, regular), http.StatusOK, "", cache.Miss)
	g.want(byHashOf(files, installer), http.StatusOK, "", cache.Miss)
	regularHex, installerHex := sum(files[indexPath(regular)]), sum(files[indexPath(installer)])

	strayDeb, strayUdeb := "pool/main/s/stray/stray_1_all.deb", "pool/main/s/stray/stray-udeb_1_all.udeb"
	u.publish(map[string]string{strayDeb: "a deb", strayUdeb: "a udeb"})
	g.want(strayDeb, http.StatusOK, "a deb", cache.Passthrough)
	if g.fmt.lookups.has(installerHex) || !g.fmt.lookups.has(regularHex) {
		t.Errorf("a .deb read the installer's index (%v) or not the regular one (%v)",
			g.fmt.lookups.has(installerHex), g.fmt.lookups.has(regularHex))
	}
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(strayUdeb, http.StatusOK, "a udeb", cache.Passthrough)
	if g.fmt.lookups.has(regularHex) || !g.fmt.lookups.has(installerHex) {
		t.Errorf("a .udeb read the regular index (%v) or not the installer's (%v)",
			g.fmt.lookups.has(regularHex), g.fmt.lookups.has(installerHex))
	}
	g.want(udeb.path(), http.StatusOK, udeb.body, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
}

// The served set is bounded, and past its bound it forgets the index served
// longest ago, one at a time: not every index at once, which would send the
// lookups back to fetching.
func TestServedSetEvictsInOrder(t *testing.T) {
	g := newRegistry()
	for i := range maxServed + 1 {
		g.markServed("r", fmt.Sprintf("%064x", i))
	}
	if g.wasServed(fmt.Sprintf("%064x", 0)) {
		t.Error("the index served first was kept past the bound")
	}
	for _, i := range []int{1, maxServed / 2, maxServed} {
		if !g.wasServed(fmt.Sprintf("%064x", i)) {
			t.Errorf("index %d was forgotten", i)
		}
	}
	// Served again, an index is the newest: the next one out is another.
	g.markServed("r", fmt.Sprintf("%064x", 1))
	g.markServed("r", "new")
	if !g.wasServed(fmt.Sprintf("%064x", 1)) || g.wasServed(fmt.Sprintf("%064x", 2)) {
		t.Error("the served set is not evicted in order of use")
	}
}

// The memory of unlisted files is bounded, evicted in order, and an entry
// holds only for the epoch it was recorded in.
func TestUnlistedMemoryIsBounded(t *testing.T) {
	c := newUnlisted()
	for i := range maxUnlisted + 1 {
		c.add(fmt.Sprint(i), 1)
	}
	if c.has("0", 1) {
		t.Error("the entry recorded first was kept past the bound")
	}
	if !c.has("1", 1) || !c.has(fmt.Sprint(maxUnlisted), 1) {
		t.Error("an entry within the bound was forgotten")
	}
	if c.has("1", 2) {
		t.Error("an entry holds past its epoch")
	}
	if n := len(c.items); n != maxUnlisted {
		t.Errorf("%d entries", n)
	}
}

// A package file whose bytes do not match its index is refused, nothing is
// stored, and a good copy held keeps serving (§4.4 step 3, §10 criterion 5).
func TestAPackageThatDoesNotMatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	g.update(s)
	u.corrupt(helloAmd64.path(), "KM-APT-OK g1 amd6X")
	if !g.refused(helloAmd64.path()) {
		t.Fatal("altered bytes were served")
	}
	if g.held("up", helloAmd64.path()) {
		t.Error("a mismatch stores nothing")
	}
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	u.corrupt(helloArm64.path(), "altered")
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Hit)
}

// An index the engine cannot hold now — a nearly full disk — is no match:
// the file is proxied (brief §A.1).
func TestLowDiskProxiesPackageFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	g.ups["up"].publish(s.files())
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.eng.SetLowDisk(true)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if g.held("up", helloAmd64.path()) {
		t.Error("stored on a full disk")
	}
	if got := g.eventsWith("could not be read"); len(got) != 0 {
		t.Errorf("events %q: a full disk is not a broken index", got)
	}
}

// An index that does not parse is skipped as a candidate, with an event;
// its bytes are still served, since they passed the hash check (§4.4). So is
// one whose compressed bytes outrun its text (maxIndexOverhead).
func TestAnIndexThatDoesNotParseIsSkipped(t *testing.T) {
	// A Packages.xz that is not xz, which the InRelease names all the same.
	t.Run("not xz", func(t *testing.T) { testAnUnreadableIndex(t, "not xz at all") })
	t.Run("empty delta blocks", func(t *testing.T) { testAnUnreadableIndex(t, string(deltaBlocks(100_000))) })
}

func testAnUnreadableIndex(t *testing.T, bad string) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.only = []string{".xz"}
	files := s.files()
	rel := "main/binary-amd64/Packages.xz"
	files[indexPath(rel)] = bad
	files[indexPath("main/binary-amd64/by-hash/SHA256/"+sum(bad))] = bad
	in := strings.Replace(files[indexPath("InRelease")], sum(compress(indexText(s, "amd64"), ".xz")), sum(bad), 1)
	files[indexPath("InRelease")] = in
	g.ups["up"].publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, in, "")
	g.want(indexPath(rel), http.StatusOK, bad, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if got := g.eventsWith("could not be read"); len(got) != 1 {
		t.Errorf("events %q", got)
	}
}

// indexText is the Packages text of the default suite for an architecture,
// as suite.files builds it.
func indexText(s suite, arch string) string {
	var b strings.Builder
	for _, d := range s.debs {
		if d.arch == arch || d.arch == "all" {
			fmt.Fprintf(&b, "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n"+
				"Description: the %s test package\n a continuation line\n .\n Filename: not/a/field.deb\n\n",
				d.name, d.version, d.arch, d.path(), len(d.body), sum(d.body), d.name)
		}
	}
	return b.String()
}

// The LRU of §4.4 step 2 under apt.index_cache: a table that does not fit is
// used and not kept, and the package is served all the same.
func TestIndexCacheBound(t *testing.T) {
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	g.ups["up"].publish(s.files())
	g.update(s)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	if g.fmt.lookups.used != 0 || g.fmt.lookups.order.Len() != 0 {
		t.Errorf("a table larger than the bound was kept: %d bytes", g.fmt.lookups.used)
	}
}

// An index larger than apt.index_cache is read up to the bound and no
// further (§4.4 step 2): the files it lists before the bound are verified
// and stored, the ones after it are proxied as unlisted, and the memory a
// lookup takes stays near the bound however large the index.
func TestAnIndexPastTheBoundIsReadNoFurther(t *testing.T) {
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	g.ups["up"].publish(s.files())
	g.update(s)
	// Each binary index lists km-hello first and km-data after it.
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Passthrough)
	if g.held("up", dataAll.path()) {
		t.Error("a file past the bound was stored")
	}
	if got := g.eventsWith("could not be read"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
}

// The text of an index is read up to a multiple of apt.index_cache and no
// further, like the table's own bound (§4.4 step 2, §15 row 4.4): text that
// never lists a file — a garbage index that decompresses at a high ratio —
// is not decoded to its end. Reaching that point stops the parse as the
// budget does: the files read are used and the table is not kept; the stanza
// cut there lists nothing.
func TestAnIndexTextPastTheBoundIsReadNoFurther(t *testing.T) {
	const budget = 1 << 10
	stanza := "Package: p\nFilename: pool/p_1_all.deb\nSHA256: " + hexA + "\n\n"
	r := io.MultiReader(
		strings.NewReader(stanza),
		&repeated{line: "Description: nothing to list\n", n: 1 << 20}, // 29 MiB, far past the bound
		strings.NewReader("Filename: pool/q_1_all.deb\nSHA256: "+hexB+"\n\n"),
		iotest.ErrReader(errors.New("read to the end")))
	files, cost, err := parseTable(r, packagesIndex, 0, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["pool/p_1_all.deb"] == ([32]byte{}) {
		t.Errorf("files %v", files)
	}
	if cost <= budget {
		t.Errorf("cost %d: a table cut short would be kept", cost)
	}
	// Garbage alone: read up to the bound and no further, not the 32 MiB
	// there are.
	garbage := &repeated{line: "x\n", n: 1 << 24}
	if _, _, err := parseTable(garbage, packagesIndex, 0, budget); err != nil {
		t.Fatal(err)
	}
	// The bound, and the byte past it that shows the text goes on.
	if read := int64(2<<24 - garbage.rest()); read != indexTextBound(budget)+1 {
		t.Errorf("read %d bytes of garbage", read)
	}
}

// A text of exactly indexTextBound bytes is read whole: only a byte past the
// bound cuts it, so its table costs what it lists and is kept.
func TestAnIndexTextOfExactlyTheBoundIsReadWhole(t *testing.T) {
	const budget = 1 << 10
	stanza := "Package: p\nFilename: pool/p_1_all.deb\nSHA256: " + hexA + "\n\n"
	filler := strings.Repeat("x", int(indexTextBound(budget))-len(stanza)-1) + "\n"
	files, cost, err := parseTable(strings.NewReader(stanza+filler), packagesIndex, 0, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || cost > budget {
		t.Errorf("%d files, cost %d: a text of the bound was cut", len(files), cost)
	}
}

func table(n int) (lookupTable, int64) {
	t := lookupTable{}
	var cost int64
	for i := range n {
		p := fmt.Sprintf("pool/main/p/p%d/p%d_1_all.deb", i, i)
		t[p] = [32]byte{}
		cost += int64(len(p)) + 32
	}
	return t, cost
}

func TestLookupsEvictTheLeastRecentlyUsed(t *testing.T) {
	a, costA := table(10)
	c := newLookups(2*costA + costA/2) // room for two tables of that size
	for _, k := range []string{"a", "b", "c"} {
		if _, err := c.load(k, func() (lookupTable, int64, error) { return a, costA, nil }); err != nil {
			t.Fatal(err)
		}
		if k == "b" {
			c.get("a") // a is used again: b is now the least recently used
		}
	}
	if _, ok := c.get("b"); ok {
		t.Error("b should have been evicted")
	}
	for _, k := range []string{"a", "c"} {
		if _, ok := c.get(k); !ok {
			t.Errorf("%s was evicted", k)
		}
	}
	if c.used != 2*costA {
		t.Errorf("used %d, want %d", c.used, 2*costA)
	}
	// An error is not kept: the next load tries again.
	calls := 0
	for range 2 {
		_, _ = c.load("bad", func() (lookupTable, int64, error) { calls++; return nil, 0, fmt.Errorf("no") })
	}
	if calls != 2 {
		t.Errorf("a failed load was kept: %d calls", calls)
	}
}

// Concurrent loads of one index share one parse.
func TestLookupsShareOneLoad(t *testing.T) {
	c := newLookups(1 << 20)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			files, err := c.load("x", func() (lookupTable, int64, error) {
				calls.Add(1)
				<-release
				tb, cost := table(3)
				return tb, cost, nil
			})
			if err != nil || len(files) != 3 {
				t.Errorf("%v %d", err, len(files))
			}
		}()
	}
	eventually(t, "the first load to start", func() bool { return calls.Load() == 1 })
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("%d loads", n)
	}
}

func TestRegistryIsBounded(t *testing.T) {
	g := newRegistry()
	for i := range maxHeldSuites + 5 {
		g.note(suiteKey{repo: "ppa", upstream: "up", root: fmt.Sprintf("o%d/ppa/ubuntu/", i), suite: "noble"}, "x",
			func() (*releaseFile, error) { return &releaseFile{}, nil })
	}
	if n := len(g.suites); n != maxHeldSuites {
		t.Errorf("%d suites held", n)
	}
	if g.latest("ppa", "o0/ppa/ubuntu/", "noble") != nil {
		t.Error("the oldest suite was kept")
	}
	// The same bytes are not parsed twice.
	parses := 0
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	for range 3 {
		g.note(k, "same", func() (*releaseFile, error) { parses++; return &releaseFile{}, nil })
	}
	if parses != 1 {
		t.Errorf("%d parses", parses)
	}
}

// A suite keeps its last two generations, newest first; the one before them
// is forgotten, and bytes of the older one noted again make it the newest
// without a parse.
func TestRegistryKeepsTwoGenerations(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	parses := 0
	note := func(sum string) *heldSuite {
		return g.note(k, sum, func() (*releaseFile, error) { parses++; return &releaseFile{}, nil })
	}
	sums := func() []string {
		var out []string
		for _, hs := range g.generations(k) {
			out = append(out, hs.sum)
		}
		return out
	}
	note("a")
	note("b")
	note("c")
	if got := sums(); !slices.Equal(got, []string{"c", "b"}) {
		t.Errorf("generations %q", got)
	}
	if hs := note("b"); hs != g.latest("r", "", "s") || parses != 3 {
		t.Errorf("b noted again: latest %q, %d parses", g.latest("r", "", "s").sum, parses)
	}
	if got := sums(); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("generations %q", got)
	}
}

// Requests for a new generation that arrive together all parse it — the
// parse runs unlocked — and every one of them must find, once it has, the
// generation another one recorded first: noting it again would push the
// previous generation out, and with it the by-hash names of a client one
// push behind.
func TestRegistryConcurrentNotesOfOneGeneration(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	g.note(k, "g1", func() (*releaseFile, error) { return &releaseFile{}, nil })
	const n = 8
	entered, gate := make(chan struct{}), make(chan struct{})
	got := make([]*heldSuite, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = g.note(k, "g2", func() (*releaseFile, error) {
				entered <- struct{}{}
				<-gate
				return &releaseFile{}, nil
			})
		}()
	}
	for range n {
		<-entered // every note is past its first look, and parsing
	}
	close(gate)
	wg.Wait()
	var sums []string
	for _, hs := range g.generations(k) {
		sums = append(sums, hs.sum)
	}
	if !slices.Equal(sums, []string{"g2", "g1"}) {
		t.Errorf("generations %q, want [g2 g1]", sums)
	}
	for i, hs := range got {
		if hs != got[0] {
			t.Errorf("note %d returned another entry than note 0", i)
		}
	}
}

// A generation is its hash table, not the bytes it was read from: the
// InRelease and the Release of one push are one generation, and noting the
// second keeps the generation before.
func TestRegistryInReleaseAndReleaseAreOneGeneration(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	table := func(hx string) func() (*releaseFile, error) {
		return func() (*releaseFile, error) {
			return &releaseFile{SHA256: map[string]fileHash{"main/binary-amd64/Packages.xz": {Hex: hx, Size: 1}}}, nil
		}
	}
	g.note(k, "g1 InRelease", table(hexA))
	g.note(k, "g2 InRelease", table(hexB))
	g.note(k, "g2 Release", table(hexB))
	var sums []string
	for _, hs := range g.generations(k) {
		sums = append(sums, hs.sum)
	}
	if len(sums) != 2 || sums[1] != "g1 InRelease" {
		t.Errorf("generations %q: g1 was pushed out by g2's Release", sums)
	}
	if want, _ := g.byHashName(k, "SHA256", hexA); want != hexA {
		t.Errorf("a by-hash name of g1 is not resolved")
	}
	if _, p := g.byHashName(k, "SHA256", hexA); p != "main/binary-amd64/Packages.xz" {
		t.Errorf("g1's table is not held: %q", p)
	}
}
```

Create `internal/format/apt/package_test.go`:

```go
package apt

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// TestPackageName runs §7 over pool, Docker and flat keys, and over keys
// that are not packages.
func TestPackageName(t *testing.T) {
	f := New(format.Deps{})
	for key, want := range map[string]string{
		// A pool key maps to its source package, binary or source file alike.
		"pool/main/n/nginx/nginx-common_1.26.0-1_all.deb":                             "nginx",
		"pool/main/n/nginx/libnginx-mod-http-geoip_1.26.0-1_amd64.deb":                "nginx",
		"pool/main/n/nginx/nginx_1.26.0-1.dsc":                                        "nginx",
		"pool/main/n/nginx/nginx_1.26.0.orig.tar.gz":                                  "nginx",
		"pool/main/libx/libxml2/libxml2_2.9.14_arm64.deb":                             "libxml2",
		"pool/updates/main/o/openssl/libssl3_3.0.17-1~deb12u2_amd64.deb":              "openssl",
		"ubuntu/24.04/prod/pool/main/p/powershell/powershell_7.4_amd64.deb":           "powershell",
		"deadsnakes/ppa/ubuntu/pool/main/p/python3.13/libpython3.13_3.13.0_amd64.deb": "python3.13",
		// Docker's layout and a flat repository: the file name before "_".
		"ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb": "containerd.io",
		"docker-ce-cli_28.0.1-1~ubuntu.24.04~noble_amd64.deb":                   "docker-ce-cli",
		"repo/km-tool_2.0_all.deb":                                              "km-tool",
		"pool/km-flat_1_all.deb":                                                "km-flat",
		// A flat repository's package file under dists/<suite>/ outside pool/
		// (index-class, handed to the package path): the file-name rule too.
		"dists/kmtest/main/binary-amd64/km-flat_1_amd64.deb": "km-flat",
		"dists/stable/km-flat_1.0.orig.tar.gz":               "km-flat",
		// Not packages.
		"dists/noble/InRelease":                                "",
		"dists/noble/main/binary-amd64/by-hash/SHA256/" + hexA: "",
		"dists/noble/main/binary-amd64/Packages.xz":            "",
		// Index files named like packages: dep11 icons and installer images
		// have no "_" and are no package; nor is anything by-hash.
		"dists/noble/main/dep11/icons-48x48.tar.gz":                              "",
		"dists/noble/main/installer-amd64/current/images/netboot/netboot.tar.gz": "",
		"dists/noble/main/binary-amd64/by-hash/SHA256/km-flat_1_amd64.deb":       "",
		"ubuntu/gpg":         "",
		"keys/microsoft.asc": "",
		"pool/main/n/nginx/": "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/apt/`
Expected: build failure: `undefined: Format` and `undefined: New` (the harness builds the format over a real engine and store).

- [ ] **Step 3: Write the implementation**

Create `internal/format/apt/package.go`:

```go
package apt

import "strings"

// packageName is the package a key belongs to, for the index (apt spec §7):
//
//   - a package file under <root>pool/<component>/<prefix>/<source>/ belongs
//     to <source>, the source package, so that a purge or a search of nginx
//     acts on every binary and source file of it. The source is the
//     directory the file is in: Debian's security archive has one segment
//     more (pool/updates/main/o/openssl/), and the directory is the same
//     either way;
//   - any other package file (Docker's dists/<suite>/pool/<component>/<arch>/,
//     a flat repository) belongs to the part of its file name before the
//     first "_";
//   - release, index and other keys belong to no package: they are not
//     packages, and a listing of packages does not show them.
//
// A flat repository's package file under dists/<suite>/ outside pool/ is
// index-class (§4.1) and served by the package path (§4.3): it is named by
// the file-name rule too, so that it is listed, purged and searched with its
// package, and a deny entry that blocks the package under pool/ blocks it
// there. Such a name is a package name with a "_" (name_version...), not a
// by-hash name: the index files stored under dists/ are by-hash keys, and
// the .tar. files a release file lists (dep11 icons, installer images) have
// no "_".
func packageName(key string) string {
	l := classify(key)
	segs := strings.Split(key, "/")
	name := segs[len(segs)-1]
	switch l.class {
	case classPackage:
	case classIndex:
		if _, _, _, ok := byHash(l.rel); ok || !isPackageFile(name) || !strings.Contains(name, "_") {
			return ""
		}
		before, _, _ := strings.Cut(name, "_")
		return before
	default:
		return ""
	}
	for i, s := range segs {
		if s != "pool" {
			continue
		}
		// pool/<component>/<prefix>/<source>/<file>: four segments at least
		// after "pool", and the file's directory is the source.
		if len(segs)-i-1 >= 4 && (i < 2 || segs[i-2] != "dists") {
			return segs[len(segs)-2]
		}
		break
	}
	before, _, _ := strings.Cut(name, "_")
	return before
}
```

Create `internal/format/apt/lookup.go`:

```go
package apt

import (
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// suiteKey names a suite as one upstream of one repo publishes it.
type suiteKey struct{ repo, upstream, root, suite string }

// heldSuite is the release file of a suite the format served or read last
// (brief §A.4): the table its index files are resolved through, and the
// Packages and Sources indexes the package lookup reads (apt spec §4.4 step
// 1).
type heldSuite struct {
	key suiteKey
	// sum is the sha256 of the bytes the table was read from: the same bytes
	// served again are not parsed again.
	sum string
	// gen identifies the generation: the digest of the SHA256 section, so
	// that the InRelease and the Release of one push are one generation;
	// the bytes' sum when there is no table.
	gen string
	// release is nil when the file did not parse; err says why.
	release *releaseFile
	err     error
	indexes []indexGroup
	// paths maps each sha256 of the SHA256 section to its path: what a
	// by-hash name is labelled with (§4.3).
	paths map[string]string
	seq   uint64 // when it was noted, to find the latest of a suite
}

// indexGroup is one Packages or Sources index of a suite, with the variants
// the format can read, in the order it prefers them.
type indexGroup struct {
	dir      string // relative to dists/<suite>/: "main/binary-amd64", "main/source"
	name     string // "Packages" or "Sources"
	kind     indexKind
	variants []indexVariant
}

type indexVariant struct{ ext, hex string }

// rel is the path of a variant relative to dists/<suite>/.
func (g indexGroup) rel(v indexVariant) string {
	if g.dir == "" {
		return g.name + v.ext
	}
	return g.dir + "/" + g.name + v.ext
}

// groupIndexes lists the Packages and Sources indexes of a release file,
// sorted by directory, with the variants the parser can read in the order
// of readableCompressions. An index whose every variant is unreadable is
// left out.
func groupIndexes(rf *releaseFile) []indexGroup {
	byBase := map[string]map[string]string{} // base path → ext → hex
	for p, h := range rf.SHA256 {
		base, ext := splitCompression(p)
		name := lastSegment(base)
		if name != "Packages" && name != "Sources" {
			continue
		}
		if byBase[base] == nil {
			byBase[base] = map[string]string{}
		}
		byBase[base][ext] = h.Hex
	}
	var out []indexGroup
	for base, exts := range byBase {
		g := indexGroup{dir: dirOf(base), name: lastSegment(base), kind: packagesIndex}
		if g.name == "Sources" {
			g.kind = sourcesIndex
		}
		for _, ext := range readableCompressions {
			if hx, ok := exts[ext]; ok {
				g.variants = append(g.variants, indexVariant{ext: ext, hex: hx})
			}
		}
		if len(g.variants) > 0 {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b indexGroup) int {
		return cmp.Or(cmp.Compare(a.dir, b.dir), cmp.Compare(a.name, b.name))
	})
	return out
}

// maxHeldSuites bounds the registry. The ppa repo lets a client name any
// suite of any PPA; past this many, the suite noted longest ago is
// forgotten, and its next package miss is proxied until the next update.
const maxHeldSuites = 1024

// maxServed bounds the memory of which index files were served: the ones
// the lookup may read, and fetch again by hash once cleanup evicted them
// (§4.4 step 2). Past it, the index served longest ago is forgotten; one
// the store still holds is read all the same.
const maxServed = 4096

// registry is the in-memory table of held suites of brief §A.4. It is empty
// after a start until the clients run apt-get update again; until then a
// package-file miss is proxied uncached (§4.4 step 4), and a hit is served
// as ever.
//
// Each suite keeps its last two generations: the newest, which resolves
// plain index paths and package lookups, and the one before, which by-hash
// names are also resolved through. A client that read its InRelease before
// a push asks for the by-hash names of that generation; a SHA256 name is
// taken as it is, but a SHA512 name can only be found in the table that
// lists it.
//
// Each repo has an epoch, which moves whenever what its lookups could find
// grows: a suite noted for the first time or with another generation, an
// index served for the first time. A file found unlisted is remembered as
// such for the epoch it was looked up in (unlisted).
type registry struct {
	mu     sync.Mutex
	seq    uint64
	suites map[suiteKey]*heldSuite
	older  map[suiteKey]*heldSuite // the generation before suites[k]
	// served is the set of index files served, by sha256, in the order of
	// their last serve: front is the most recent.
	served      map[string]*list.Element
	servedOrder *list.List
	epochs      map[string]uint64 // repo → epoch
}

func newRegistry() *registry {
	return &registry{
		suites: map[suiteKey]*heldSuite{}, older: map[suiteKey]*heldSuite{},
		served: map[string]*list.Element{}, servedOrder: list.New(), epochs: map[string]uint64{},
	}
}

// epoch returns a repo's epoch.
func (g *registry) epoch(repo string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.epochs[repo]
}

// note records the release file a suite was just served or read with. The
// same bytes as a generation already held are not parsed again; either way
// the entry becomes the latest of its suite, and the one it replaces the
// generation before it.
//
// A generation is its hash table (heldSuite.gen), not its bytes: other bytes
// with the table of a generation held — the Release of an InRelease, a
// refreshed Valid-Until — replace that generation's entry, in its place, and
// push nothing out.
//
// The parse runs unlocked, so concurrent requests for a new generation may
// all parse it; each looks again once it has, and the first recorded wins.
func (g *registry) note(k suiteKey, sum string, parse func() (*releaseFile, error)) *heldSuite {
	g.mu.Lock()
	if hs := g.suites[k]; hs != nil && hs.sum == sum {
		g.seq++
		hs.seq = g.seq
		g.mu.Unlock()
		return hs
	}
	if hs := g.older[k]; hs != nil && hs.sum == sum {
		// Back to the generation before: two upstream mirrors behind one
		// name, or a client asking again with an older copy's validators.
		g.seq++
		hs.seq = g.seq
		g.older[k], g.suites[k] = g.suites[k], hs
		g.epochs[k.repo]++
		g.mu.Unlock()
		return hs
	}
	g.mu.Unlock()

	hs := &heldSuite{key: k, sum: sum, gen: "bytes:" + sum}
	hs.release, hs.err = parse()
	if hs.release != nil {
		hs.indexes = groupIndexes(hs.release)
		hs.paths = make(map[string]string, len(hs.release.SHA256))
		for p, fh := range hs.release.SHA256 {
			hs.paths[fh.Hex] = p
		}
		if hs.release.SHA256 != nil {
			hs.gen = tableDigest(hs.release.SHA256)
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	g.seq++
	cur, prev := g.suites[k], g.older[k]
	switch {
	case cur != nil && cur.sum == sum:
		// Another request noted the same bytes while this one parsed.
		cur.seq = g.seq
		return cur
	case prev != nil && prev.sum == sum:
		prev.seq = g.seq
		g.older[k], g.suites[k] = cur, prev
		g.epochs[k.repo]++
		return prev
	case cur != nil && cur.gen == hs.gen:
		// The newest generation, from other bytes: replaced in place. The
		// lookups find what they found: the epoch stays.
	case prev != nil && prev.gen == hs.gen:
		// The generation before, from other bytes: it becomes the newest.
		g.older[k] = cur
		g.epochs[k.repo]++
	case cur != nil:
		g.older[k] = cur
		g.epochs[k.repo]++
	default:
		g.epochs[k.repo]++ // a suite noted for the first time
	}
	hs.seq = g.seq
	g.suites[k] = hs
	if len(g.suites) > maxHeldSuites {
		var oldest *heldSuite
		for _, s := range g.suites {
			if oldest == nil || s.seq < oldest.seq {
				oldest = s
			}
		}
		delete(g.suites, oldest.key)
		delete(g.older, oldest.key)
	}
	return hs
}

// tableDigest is the sha256 of a SHA256 section in a canonical form, its
// lines sorted by path: what identifies a generation whatever file it was
// read from.
func tableDigest(t map[string]fileHash) string {
	paths := slices.Sorted(maps.Keys(t))
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s %d %s\n", t[p].Hex, t[p].Size, p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// generations returns the release files held for a suite, newest first: at
// most two.
func (g *registry) generations(k suiteKey) []*heldSuite {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*heldSuite
	for _, hs := range []*heldSuite{g.suites[k], g.older[k]} {
		if hs != nil {
			out = append(out, hs)
		}
	}
	return out
}

// byHashName resolves a by-hash name of a suite (§4.3 step 2) through its
// generations, newest first: the sha256 of the file it names, and the path
// the release file gives that file, "" when no table lists it. A SHA256
// name is taken as it is whether or not a table lists it — it can only ever
// name those bytes, and the upstream keeps the objects of the generations
// before; a SHA512 name is found only through a table, which maps it to the
// sha256 of the same generation, under which the file is stored.
func (g *registry) byHashName(k suiteKey, algo, hx string) (want, path string) {
	switch {
	case algo == "SHA256" && isSHA256Hex(hx):
		want = hx
	case algo == "SHA512" && isSHA512Hex(hx):
	default:
		return "", ""
	}
	for _, hs := range g.generations(k) {
		if hs.release == nil || hs.release.SHA256 == nil {
			continue
		}
		if algo == "SHA256" {
			if p, ok := hs.paths[hx]; ok {
				return hx, p
			}
			continue
		}
		if p := hs.release.SHA512[hx]; p != "" {
			if fh, ok := hs.release.SHA256[p]; ok {
				return fh.Hex, p
			}
		}
	}
	return want, ""
}

// latest returns the suite's release file noted last, whichever upstream it
// came from, or nil.
func (g *registry) latest(repo, root, suite string) *heldSuite {
	g.mu.Lock()
	defer g.mu.Unlock()
	var best *heldSuite
	for k, hs := range g.suites {
		if k.repo == repo && k.root == root && k.suite == suite && (best == nil || hs.seq > best.seq) {
			best = hs
		}
	}
	return best
}

// of returns the suites held for one upstream of a repo, in a stable order.
func (g *registry) of(repo, upstream string) []*heldSuite {
	g.mu.Lock()
	var out []*heldSuite
	for k, hs := range g.suites {
		if k.repo == repo && k.upstream == upstream {
			out = append(out, hs)
		}
	}
	g.mu.Unlock()
	slices.SortFunc(out, func(a, b *heldSuite) int {
		return cmp.Or(cmp.Compare(a.key.root, b.key.root), cmp.Compare(a.key.suite, b.key.suite))
	})
	return out
}

// markServed notes that a repo served an index file: a client uses it, so
// the lookup may read it, and fetch it again by hash once cleanup evicted
// it. An index served for the first time moves the repo's epoch: files
// looked up before it may be listed there. Past maxServed, the index served
// longest ago is forgotten, one at a time.
func (g *registry) markServed(repo, hex string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if el, ok := g.served[hex]; ok {
		g.servedOrder.MoveToFront(el)
		return
	}
	g.served[hex] = g.servedOrder.PushFront(hex)
	g.epochs[repo]++
	if g.servedOrder.Len() > maxServed {
		last := g.servedOrder.Back()
		g.servedOrder.Remove(last)
		delete(g.served, last.Value.(string))
	}
}

func (g *registry) wasServed(hex string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.served[hex]
	return ok
}

// maxUnlisted bounds the memory of unlisted package files.
const maxUnlisted = 4096

// unlisted remembers the package files a lookup found in no index, per repo
// and path, with the repo's epoch then (§4.4 step 4): asked again in the
// same epoch, such a file is proxied with no lookup. Without it, every
// request for a name no index lists — a superseded package, a made-up one —
// would parse every index read for the last. Past maxUnlisted, the entry
// recorded longest ago is forgotten, one at a time.
type unlisted struct {
	mu    sync.Mutex
	order *list.List // values are *unlistedEntry, front is the newest
	items map[string]*list.Element
}

type unlistedEntry struct {
	key   string
	epoch uint64
}

func newUnlisted() *unlisted {
	return &unlisted{order: list.New(), items: map[string]*list.Element{}}
}

// has reports whether a file was found unlisted in that epoch.
func (c *unlisted) has(key string, epoch uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	return ok && el.Value.(*unlistedEntry).epoch == epoch
}

// add records a file found unlisted in an epoch.
func (c *unlisted) add(key string, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value.(*unlistedEntry).epoch = epoch
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&unlistedEntry{key: key, epoch: epoch})
	if c.order.Len() > maxUnlisted {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*unlistedEntry).key)
	}
}

// lookupTable maps the path of each file an index lists, from the archive
// root, to its sha256.
type lookupTable map[string][32]byte

// lookups is the LRU of §4.4 step 2: the parsed indexes, keyed by the
// sha256 of the variant they were read from, so that an entry never goes
// stale — a new index is a new key. It is bounded by apt.index_cache,
// counted as the bytes of the paths and hashes it holds: the process takes
// two to three times that, for the map's own overhead. An index is read up
// to the bound and no further, its text too (parseTable). Loads of one
// index by concurrent requests are shared: a large index is parsed once.
type lookups struct {
	mu      sync.Mutex
	max     int64
	used    int64
	order   *list.List // front is the most recently used; values are *lookupEntry
	items   map[string]*list.Element
	loading map[string]*loadCall
}

type lookupEntry struct {
	hex   string
	files lookupTable
	cost  int64
}

type loadCall struct {
	done  chan struct{}
	files lookupTable
	err   error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{}}
}

// get returns the table of an index, if it is held.
func (c *lookups) get(hex string) (lookupTable, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[hex]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).files, true
}

// has reports whether the table of an index is held, without making it the
// most recently used.
func (c *lookups) has(hex string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.items[hex]
	return ok
}

// load returns the table of an index, from the LRU or from fn, which runs
// once for every caller that asks while it runs.
func (c *lookups) load(hex string, fn func() (lookupTable, int64, error)) (lookupTable, error) {
	c.mu.Lock()
	if el, ok := c.items[hex]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).files, nil
	}
	if call := c.loading[hex]; call != nil {
		c.mu.Unlock()
		<-call.done
		return call.files, call.err
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[hex] = call
	c.mu.Unlock()

	files, cost, err := fn()
	call.files, call.err = files, err

	c.mu.Lock()
	delete(c.loading, hex)
	if err == nil {
		c.put(hex, files, cost)
	}
	c.mu.Unlock()
	close(call.done)
	return files, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used by the requests that loaded it
// and not kept. c.mu is held.
func (c *lookups) put(hex string, files lookupTable, cost int64) {
	if cost > c.max {
		return
	}
	c.items[hex] = c.order.PushFront(&lookupEntry{hex: hex, files: files, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.hex)
		c.used -= e.cost
	}
}

// match is where a package file is found: the upstream whose index listed
// it, the URL to fetch, and the sha256 to verify.
type match struct {
	up  *config.Upstream
	url string
	hex string
}

// lookup is steps 1 to 3 of §4.4: the first candidate index, over the
// upstreams in order, that lists the file. The candidates of an upstream are
// those of every suite held for it that a client uses (readable), ranked
// together by what reading them costs: an "_all" package only
// bookworm-updates lists is found in the bookworm-updates index the clients
// were served, not after every architecture's index of bookworm is fetched
// and parsed (§15 row 4.4). Which suite answers does not matter: a file of
// an archive has one sha256, whichever of its suites lists it.
//
// complete is false when a candidate could not be read: a file not found
// then is not known to be unlisted, only not found this time.
func (h *repoHandler) lookup(ctx context.Context, l location) (m match, found, complete bool) {
	name := lastSegment(l.path)
	complete = true
	for _, up := range h.repo.Upstreams {
		var all []candidate
		for _, hs := range h.f.suites.of(h.repo.Name, up.Name) {
			rest, groups := candidates(hs, l.path, name)
			for _, g := range groups {
				all = append(all, candidate{hs: hs, rest: rest, g: g})
			}
		}
		for _, c := range h.readable(ctx, up, all) {
			hs, g := c.hs, c.g
			files, err := h.indexFiles(ctx, up, c)
			if err != nil {
				complete = false
				if !errors.Is(err, cache.ErrUnavailable) {
					h.f.events.add("index\x00"+h.repo.Name+"\x00"+c.v.hex, "warn", h.repo.Name, up.Name,
						"the index %sdists/%s/%s could not be read for package lookups (%v): the files it lists are proxied, not cached",
						hs.key.root, hs.key.suite, g.rel(c.v), err)
				}
				continue
			}
			if sum, ok := files[c.rest]; ok {
				return match{up: up, url: up.URL + escapePath(l.path), hex: hex.EncodeToString(sum[:])}, true, true
			}
		}
	}
	return match{}, false, complete
}

// candidate is one index that could list a package file: the held suite it
// is an index of, the file's path from that suite's archive root, and the
// variant readable chose to read.
type candidate struct {
	hs   *heldSuite
	rest string
	g    indexGroup
	v    indexVariant
}

// candidates is step 1 of §4.4 for one held suite: the indexes that could
// list the file, and the file's path from the suite's archive root, which is
// how those indexes name it. Packages indexes for a binary package,
// restricted to the architecture of its file name (every architecture for
// "_all"), and to the installer's indexes (<component>/debian-installer/)
// for a .udeb and to the others for a .deb or .ddeb: neither lists the
// other's files. Sources indexes for a source file. A path under
// <root>pool/ is restricted to its component; one under
// <root>dists/<suite>/pool/ (Docker's layout) to that suite and its
// component; one elsewhere under <root>dists/<suite>/ (a flat repository's,
// handed over by serveIndex) to that suite and the first segment below it.
//
// The component is the first segment after "pool/", or the second: Debian's
// security archive keeps main's files under pool/updates/main/. A narrowing
// that lets one index too many through costs a parse; one that shuts the
// right index out would proxy every file of it.
func candidates(hs *heldSuite, p, name string) (string, []indexGroup) {
	if hs.release == nil {
		return "", nil
	}
	rest, ok := strings.CutPrefix(p, hs.key.root)
	if !ok {
		return "", nil
	}
	after, ok := strings.CutPrefix(rest, "pool/")
	if !ok {
		if after, ok = strings.CutPrefix(rest, "dists/"+hs.key.suite+"/pool/"); !ok {
			if after, ok = strings.CutPrefix(rest, "dists/"+hs.key.suite+"/"); !ok {
				return "", nil
			}
		}
	}
	segs := strings.Split(after, "/")
	var comps []string
	if len(segs) >= 2 {
		comps = append(comps, segs[0])
	}
	if len(segs) >= 3 {
		comps = append(comps, segs[1])
	}
	binary, arch := isBinaryPackage(name), packageArch(name)
	udeb := strings.HasSuffix(name, ".udeb")
	var out []indexGroup
	for _, g := range hs.indexes {
		if binary != (g.kind == packagesIndex) {
			continue
		}
		last := lastSegment(g.dir)
		switch {
		case !binary:
			if last != "source" {
				continue
			}
		case udeb != slices.Contains(strings.Split(g.dir, "/"), "debian-installer"):
			continue
		case arch == "" || arch == "all":
			if !strings.HasPrefix(last, "binary-") {
				continue
			}
		default:
			if last != "binary-"+arch {
				continue
			}
		}
		if first, _, _ := strings.Cut(g.dir, "/"); len(comps) > 0 && !slices.Contains(comps, first) {
			continue
		}
		out = append(out, g)
	}
	return rest, out
}

// readable keeps, of the candidates of an upstream over all its suites, the
// ones a client uses, and orders them by what reading them costs (§4.4 step
// 2): an index already in the LRU; then one the store holds, to be parsed
// only; then one a client was served that cleanup has since evicted, to be
// fetched again by hash; each rank in the order given — suite by suite, then
// by directory. An index no client was served and the store does not hold
// is not read: a lookup never fetches what no client asked for, so a name
// no index lists costs the parse of the indexes the clients use and no
// download (§15 row 4.4). It matters most for an "_all" package, which every
// architecture's index of every suite lists: the ones the clients use are
// read, not binary-all or an architecture no client asked for.
//
// Each candidate gets the variant it is read from: the one in the LRU, else
// the first held (xz, gz, plain), else the first served.
func (h *repoHandler) readable(ctx context.Context, up *config.Upstream, cands []candidate) []candidate {
	held := func(c candidate, v indexVariant) bool {
		k := c.hs.key
		return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: indexKey(k.root, k.suite, c.g.dir, v.hex)})
	}
	rank := func(c *candidate) int {
		for _, v := range c.g.variants {
			if h.f.lookups.has(v.hex) {
				c.v = v
				return 0
			}
		}
		for _, v := range c.g.variants {
			if held(*c, v) {
				c.v = v
				return 1
			}
		}
		for _, v := range c.g.variants {
			if h.f.suites.wasServed(v.hex) {
				c.v = v
				return 2
			}
		}
		return -1
	}
	// Ranked once each: the LRU, the store and the served set move under
	// other requests.
	ranks := make([]int, len(cands))
	for i := range cands {
		ranks[i] = rank(&cands[i])
	}
	out := make([]candidate, 0, len(cands))
	for r := range 3 {
		for i, c := range cands {
			if ranks[i] == r {
				out = append(out, c)
			}
		}
	}
	return out
}

// indexFiles returns the table of one index: from the LRU, else parsed from
// the variant readable chose, held or fetched by hash (§4.4 step 2, which is
// also how an index evicted by cleanup is read again).
func (h *repoHandler) indexFiles(ctx context.Context, up *config.Upstream, c candidate) (lookupTable, error) {
	if files, ok := h.f.lookups.get(c.v.hex); ok {
		return files, nil
	}
	// The load is shared by every request that needs this index: one that
	// leaves must not fail the others.
	ctx = context.WithoutCancel(ctx)
	return h.f.lookups.load(c.v.hex, func() (lookupTable, int64, error) {
		return h.readIndex(ctx, up, c.hs, c.g, c.v)
	})
}

// readIndex opens an index through the engine — held, or fetched and
// verified against the hash the release file gives — and parses it.
func (h *repoHandler) readIndex(ctx context.Context, up *config.Upstream, hs *heldSuite, g indexGroup, v indexVariant) (lookupTable, int64, error) {
	k := hs.key
	obj, _, err := h.f.deps.Engine.OpenFile(ctx, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: indexKey(k.root, k.suite, g.dir, v.hex), Kind: store.KindFile,
		ContentType: compressionType(v.ext),
		Resolve: func(context.Context) (string, string, error) {
			return indexURL(up, hs, g.dir, g.rel(v), v.hex), engineHash(v.hex), nil
		},
	})
	if err != nil {
		return nil, 0, err
	}
	defer obj.Close()
	rd, err := decompress(obj, v.ext)
	if err != nil {
		return nil, 0, err
	}
	return parseTable(rd, g.kind, int64(len(v.hex)), h.f.lookups.max)
}

// parseTable reads the table of an index whose text rd is, starting from
// cost, within budget. The parse stops once the table costs more than the
// whole LRU: such a table is used by the requests that loaded it and not
// kept (put), and what it holds is what the lookup answers from. A file the
// index lists past that point is not matched, and proxied as unlisted (§4.4
// step 4), rather than a huge or hostile index being read whole into memory
// at every lookup.
//
// The text is bounded the same way, at indexTextBound(budget) bytes: text
// that lists nothing costs the table nothing, and an index of garbage that
// decompresses at a ratio of a thousand would otherwise be decoded to its
// end. Reaching that bound is the budget reached (§15 row 4.4), not an
// unreadable index: the files read are used and the table is not kept; the
// stanza cut there lists nothing.
func parseTable(rd io.Reader, kind indexKind, cost, budget int64) (lookupTable, int64, error) {
	files := lookupTable{}
	text := &boundedText{r: rd, left: indexTextBound(budget)}
	err := parseIndex(text, kind, func(p string, sum [32]byte) bool {
		if _, dup := files[p]; !dup {
			cost += int64(len(p)) + int64(len(sum))
		}
		files[p] = sum
		return cost <= budget
	})
	if errors.Is(err, errIndexTextBound) {
		return files, max(cost, budget+1), nil
	}
	if err != nil {
		return nil, 0, err
	}
	return files, cost, nil
}

// indexTextBound is how much text of an index is read for a table of budget
// bytes: 16 times it, 1 GiB at the default apt.index_cache, and at least
// 1 MiB, so that a small budget still reads the first stanzas whole. A
// stanza of a Packages or Sources index is about ten times the table cost of
// the files it lists (a Description, Depends, the other hashes), so an index
// that fits the budget is read whole, and one past it is stopped by the
// budget first.
func indexTextBound(budget int64) int64 {
	if budget > math.MaxInt64/16 {
		return math.MaxInt64
	}
	return max(16*budget, 1<<20)
}

var errIndexTextBound = errors.New("apt: index text past its bound")

// boundedText reads an index's text up to left bytes. Once they are read, a
// byte past them fails with errIndexTextBound, which parseIndex returns
// without listing the stanza it was reading; a text that ends exactly at the
// bound ends as it would unbounded.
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

// indexURL is where an upstream keeps an index file (§4.3 step 3): its
// by-hash name when the release file says Acquire-By-Hash, which can only
// ever hold the bytes named, and its plain path otherwise.
func indexURL(up *config.Upstream, hs *heldSuite, dir, rel, hex string) string {
	k := hs.key
	if hs.release.AcquireByHash {
		return up.URL + escapePath(indexKey(k.root, k.suite, dir, hex))
	}
	return up.URL + escapePath(k.root+"dists/"+k.suite+"/"+rel)
}
```

Create `internal/format/apt/handler.go`:

```go
// Package apt is the apt repository format (apt spec): a pull-through cache
// of Debian and Ubuntu archives and of the third-party repositories laid out
// like them. InRelease is the anchor: it is revalidated, and every index
// file is served as the immutable object the hash in the held InRelease
// names, so that a client never sees an index that disagrees with the
// InRelease it was served. Package files are verified against the hash of
// an index that is itself verified against InRelease.
package apt

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Format is the apt repository format (format.Format).
type Format struct {
	deps     format.Deps
	now      func() time.Time
	events   *onceEvents
	suites   *registry
	lookups  *lookups
	unlisted *unlisted
}

// New builds the format. The size of the lookup LRU is apt.index_cache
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
	size := config.DefaultAPTIndexCache
	if d.Config != nil && d.Config.APT.IndexCache > 0 {
		size = d.Config.APT.IndexCache
	}
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		suites: newRegistry(), lookups: newLookups(int64(size)), unlisted: newUnlisted(),
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatAPT }

// PackageName is the package a key belongs to, for the index (§7).
func (f *Format) PackageName(key string) string { return packageName(key) }

// Guides are the apt integration guides of §9.1.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one apt repo. The request's path has the repo prefix
// stripped, so it starts with "/".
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
	case classRelease:
		h.serveRelease(w, r, l, start)
	case classIndex:
		h.serveIndex(w, r, l, start)
	case classPackage:
		h.servePackage(w, r, l, start)
	default:
		h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
	}
}

// otherRequest describes a revalidated object that is served as it is
// stored: an other-class file, a listing, and an index file of a suite whose
// release file gives no SHA256 (§4.3, §4.5). Pins and the deny list match
// the path, as raw.
func (h *repoHandler) otherRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
		ContentType: contentType(l),
	}
}

// releaseRequest describes a release file: a page, revalidated every ttl,
// served stale while the upstream is down (§4.2).
func (h *repoHandler) releaseRequest(p string) cache.LookupRequest {
	l := classify(p)
	return cache.LookupRequest{
		Repo: h.repo, Name: p, Key: p, Kind: store.KindPage,
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(p) },
		ContentType: contentType(l),
	}
}

// serveRelease answers InRelease, Release and Release.gpg (§4.2). The first
// two are read as they go out: each one served becomes the table its suite's
// index files are resolved through, and the source of the suite's
// candidates for package lookups (brief §A.4). Release.gpg is served as it
// is stored.
func (h *repoHandler) serveRelease(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if l.rel == releaseGPG {
		q := h.releaseRequest(l.path)
		h.f.deps.Engine.ServeRevalidated(w, r, q)
		return
	}
	// Two rounds at most: a copy replaced between the lookup that described
	// it and the read of its bytes is looked up once more.
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), h.releaseRequest(l.path), nil)
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			h.f.deps.Logger.Error("apt: release file not read", "repo", h.repo.Name, "path", l.path, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, pg.Upstream.Name, "the release file could not be read", start)
			return
		}
		hs := h.note(l, pg, body)
		h.checkValidUntil(hs)
		h.record(r, h.send(w, r, body, pg), start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the release file kept changing while it was read", start)
}

// note records a release file in the registry and raises the events of a
// suite whose index files lose the consistency rule (§4.2, §4.3): once per
// repo and suite per start.
func (h *repoHandler) note(l location, pg *cache.Page, body []byte) *heldSuite {
	parse := parseRelease
	if l.rel == inRelease {
		parse = parseInRelease
	}
	k := suiteKey{repo: h.repo.Name, upstream: pg.Upstream.Name, root: l.root, suite: l.suite}
	hs := h.f.suites.note(k, pg.Meta.SHA256, func() (*releaseFile, error) { return parse(body) })
	suite := l.root + "dists/" + l.suite
	switch {
	case hs.release == nil:
		h.f.events.add("unparsed\x00"+h.repo.Name+"\x00"+suite, "warn", h.repo.Name, pg.Upstream.Name,
			"the %s of %s does not parse (%v): its index files are served as they come, without the consistency rule", l.rel, suite, hs.err)
	case hs.release.SHA256 == nil:
		h.f.events.add("nosha256\x00"+h.repo.Name+"\x00"+suite, "warn", h.repo.Name, pg.Upstream.Name,
			"the %s of %s has no SHA256 section: its index files are served as they come, without the consistency rule", l.rel, suite)
	}
	return hs
}

// validUntilWarning is how close to its Valid-Until a suite's release file
// is when a warning is raised (§4.6).
const validUntilWarning = 24 * time.Hour

// checkValidUntil raises the warning of §4.6, once per suite per day: apt
// refuses a release file past its Valid-Until whatever the mirror does, so
// a mirror cut off from its upstream keeps a suite usable until then only.
func (h *repoHandler) checkValidUntil(hs *heldSuite) {
	if hs.release == nil || hs.release.ValidUntil.IsZero() {
		return
	}
	now := h.f.now()
	until := hs.release.ValidUntil
	if until.Sub(now) >= validUntilWarning {
		return
	}
	suite := hs.key.root + "dists/" + hs.key.suite
	verb := "expires"
	if !until.After(now) {
		verb = "expired"
	}
	h.f.events.add("validuntil\x00"+h.repo.Name+"\x00"+suite+"\x00"+now.UTC().Format(time.DateOnly), "warn", h.repo.Name, hs.key.upstream,
		"the release file of %s %s at %s (Valid-Until): apt refuses it after that, whatever the mirror holds", suite, verb, until.Format(time.RFC1123))
}

// maxReleaseAge caps the max-age of a release file for a forever ttl.
const maxReleaseAge = time.Hour

// send writes a release file from its bytes: the upstream's content type and
// Last-Modified, the sha256 as ETag, and a max-age capped at the ttl (§4.2).
// http.ServeContent answers the conditional requests, the ranges and HEAD.
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, body []byte, pg *cache.Page) cache.Outcome {
	hd := w.Header()
	hd.Set("Content-Type", pg.Meta.ContentType)
	hd.Set("ETag", `"`+pg.Meta.SHA256+`"`)
	age := maxReleaseAge
	if ttl := pg.Upstream.TTL; !ttl.Forever && ttl.D < age {
		age = max(ttl.D, 0)
	}
	hd.Set("Cache-Control", "max-age="+strconv.FormatInt(int64(age/time.Second), 10))
	hd.Set(cache.CacheHeader, string(pg.Result))
	var modified time.Time
	if t, err := http.ParseTime(pg.Meta.LastModified); err == nil {
		modified = t
	}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	http.ServeContent(cw, r, "", modified, bytes.NewReader(body))
	return cache.Outcome{Result: pg.Result, Status: cw.status, Upstream: pg.Upstream.Name, Bytes: cw.n}
}

// countingWriter counts what a response sent, for the outcome.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// serveIndex answers an index file (§4.3): the suite's release file gives
// its sha256, and the file is served as the immutable object of that hash,
// so that a plain path and its by-hash name are one stored object and a
// client gets exactly the bytes its InRelease named. A name the table does
// not list answers 404, except a package name, which the package path
// answers, and a name with no "." — a directory asked without its slash —
// which is a listing (§15 row 4.1).
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	// A package name here is matched by its package too, whichever branch
	// serves it: the package path, or serveUntabled, which stores it.
	names := []string{l.path}
	if pkg := packageName(l.path); pkg != "" {
		names = append(names, pkg)
	}
	if cache.Denied(h.repo, names...) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	hs, err := h.heldRelease(r.Context(), l)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		// No release file at all: what is under dists/ is served as it
		// comes, like any other file.
		h.serveUntabled(w, r, l)
		return
	case err != nil:
		h.pageError(w, r, err, start)
		return
	}
	up := h.upstream(hs.key.upstream)
	if hs.release == nil || hs.release.SHA256 == nil || up == nil {
		h.serveUntabled(w, r, l)
		return
	}
	ct := contentType(l)
	var dir, want, url string
	if d, algo, hx, ok := byHash(l.rel); ok {
		// A by-hash name is taken as it is (§4.3 step 2): it names bytes of
		// this generation or of one before, which the upstream keeps and the
		// client asked for by their hash. A sha512 name is the file of that
		// sha512 in the release file of this generation or the one before,
		// kept under its sha256. The name says nothing of what the file is:
		// it is labelled by the path the table gives its hash.
		var named string
		want, named = h.f.suites.byHashName(hs.key, algo, hx)
		dir, url = d, up.URL+escapePath(l.path)
		if named != "" {
			ct = compressionType(named)
		}
	} else if fh, ok := hs.release.SHA256[l.rel]; ok {
		// A plain path is resolved through the newest table only: the one
		// the client asking was most likely served.
		dir, want = dirOf(l.rel), fh.Hex
		url = indexURL(up, hs, dir, l.rel, want)
	} else if isPackageFile(lastSegment(l.path)) {
		// A package name the table does not list: a flat repository keeping
		// its .deb files under dists/<suite>/ outside pool/. The package
		// path finds it in a held index, or proxies it.
		h.servePackage(w, r, l, start)
		return
	} else if !strings.Contains(lastSegment(l.path), ".") {
		// A directory of the suite asked without its slash (main,
		// main/binary-amd64): a listing, passed through and never stored, as
		// serveUntabled answers it (§15 row 4.1).
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
		return
	}
	if want == "" {
		// Not in this suite: apt takes a 404 for an optional file that is
		// not published, and moves on.
		h.failUp(w, r, http.StatusNotFound, cache.NotFound, up.Name, "not listed in the suite's release file", start)
		return
	}
	out := h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: indexKey(l.root, l.suite, dir, want), Kind: store.KindFile,
		ContentType: ct,
		Resolve: func(context.Context) (string, string, error) {
			return url, engineHash(want), nil
		},
	})
	if out.Status == http.StatusOK {
		h.f.suites.markServed(h.repo.Name, want)
	}
}

// serveUntabled answers a path under dists/<suite>/ of a suite with no table
// to resolve it through — no release file at all, one that does not parse,
// or one with no SHA256 section (§4.3): as it comes, like an other-class
// file. Nor is there a table to tell a file from a directory (main,
// main/binary-amd64 asked without the slash): a name with no "." is passed
// through, as classify does outside dists/, so that no listing is stored at
// the parent key of the suite's files (§15 row 4.1). Only the uncompressed
// Packages, Sources and Release of such a suite go uncached.
func (h *repoHandler) serveUntabled(w http.ResponseWriter, r *http.Request, l location) {
	if !strings.Contains(lastSegment(l.path), ".") {
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
		return
	}
	h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
}

// heldRelease returns the release file an index path is resolved through:
// the one the format served or read last for the suite, which is what the
// client asking for the index was most likely served. When none is known
// (after a start), the suite's InRelease is looked up through the engine,
// revalidated if stale and held while the upstream is down, and Release when
// the upstream publishes no InRelease.
//
// Only a release file that is not found moves on to the next name. One
// replaced under both reads of its two rounds is there, and changing: it is
// an upstream failure, as serveRelease answers it, not a reason to take the
// Release — which an upstream may not publish, and the index would then be
// served as if the suite had no release file at all, outside the
// consistency rule (§4.3).
func (h *repoHandler) heldRelease(ctx context.Context, l location) (*heldSuite, error) {
	if hs := h.f.suites.latest(h.repo.Name, l.root, l.suite); hs != nil {
		return hs, nil
	}
	for _, name := range []string{inRelease, release} {
		rl := classify(l.root + "dists/" + l.suite + "/" + name)
		hs, err := h.readRelease(ctx, rl)
		if errors.Is(err, cache.ErrNotFound) {
			continue
		}
		return hs, err
	}
	return nil, cache.ErrNotFound
}

// readRelease looks a release file up through the engine and notes it: in
// two rounds at most, as serveRelease does, a copy replaced between the
// lookup and the read of its bytes being looked up once more. It returns
// cache.ErrNotFound only when the upstream has no such file.
func (h *repoHandler) readRelease(ctx context.Context, rl location) (*heldSuite, error) {
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(ctx, h.releaseRequest(rl.path), nil)
		if err != nil {
			return nil, err
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return nil, cache.ErrUpstream
		}
		return h.note(rl, pg, body), nil
	}
	return nil, cache.ErrUpstream
}

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the indexes the clients use (readable) say which upstream lists it and
// with which sha256; a file none of them lists is proxied from the first
// upstream, not stored, and remembered as unlisted until the repo's epoch
// moves (registry).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := packageName(l.path)
	if cache.Denied(h.repo, pkg, lastSegment(l.path)) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, string, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only.
				if m, ok, _ := h.lookup(ctx, l); ok && m.up == up {
					return m.url, engineHash(m.hex), nil
				}
				return "", "", cache.ErrNotFound
			})
			return
		}
	}
	// A file found unlisted in this epoch is not looked up again (§4.4 step
	// 4): the indexes that could list it are the ones already read.
	key, epoch := h.repo.Name+"\x00"+l.path, h.f.suites.epoch(h.repo.Name)
	if !h.f.unlisted.has(key, epoch) {
		m, ok, complete := h.lookup(r.Context(), l)
		if ok {
			h.serveFile(w, r, l, pkg, m.up, func(context.Context) (string, string, error) {
				return m.url, engineHash(m.hex), nil
			})
			return
		}
		if complete {
			h.f.unlisted.add(key, epoch)
		}
	}
	// No match (§4.4 step 4): a client whose lists did not come through the
	// mirror, an index gone from the store and the upstream, an index no
	// client was served, or a start since the last apt-get update. apt
	// verifies the file against its own lists. One event per repo per start,
	// naming the first such file: such a client asks for many, the event ring
	// is small, and one line says what to do about all of them. Each file is
	// in the request log as a passthrough.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no index the mirror holds: proxied, not cached; so is every other such file of this repo, each in the request log (run apt-get update through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package = store.KindFile, pkg
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, string, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: pkg,
		ContentType: contentType(l), Resolve: resolve,
	})
}

// held reports whether the store holds a package file under an upstream,
// without reading an index, fetching anything or recording an access stamp:
// the serve that follows records the hit's one stamp.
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

// pageError maps the errors of a release lookup to answers.
func (h *repoHandler) pageError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case errors.Is(err, context.Canceled) || r.Context().Err() != nil:
		// The client left before it was answered: nothing is sent, and the
		// request has no result (step-1 spec §6.8).
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the upstream failed and nothing is held", start)
	}
}

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.failUp(w, r, status, res, "", msg, start)
}

func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}
```

Create `internal/format/apt/events.go`:

```go
package apt

import (
	"fmt"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. Their keys
// name a repo and a suite or an index, which a ppa repo can multiply: past
// this many the memory is cleared rather than allowed to grow, and the next
// ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per start, or once per
// what its key says (§4.2 to §4.6): "once per repo and suite", "once per
// repo", "once per suite per day". An event is a line for an
// operator, not a line per request.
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/apt/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/apt/events.go internal/format/apt/handler.go internal/format/apt/handler_test.go internal/format/apt/harness_test.go internal/format/apt/index_serve_test.go internal/format/apt/lookup.go internal/format/apt/lookup_test.go internal/format/apt/package.go internal/format/apt/package_test.go
git commit -m "feat(apt): the format: InRelease-anchored index files, verified package files through held indexes, listings never stored, bounded events (apt spec §4, §7, §15)"
```

---

### Task 6: Registration and serve

One line registers the format in the binary, and one line hands `serve`'s configuration to the formats so that `apt.index_cache` reaches the LRU. The tests start the real `serve` with an apt repo and render a guide through `client-config`.

**Files:**
- Replace: `cmd/kissmirror/formats.go`
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `cmd/kissmirror/serve_apt_test.go`

**Interfaces:**
- Consumes: `apt.New` (Task 5), `format.Deps.Config` (Task 2).
- Produces: `newFormats` returns an `"apt"` entry; `serve` builds `format.Deps{…, Config: cfg}`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/kissmirror/serve_apt_test.go`:

```go
package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An apt repo is served by the binary (apt spec §4): a file beside the
// archive comes through it, a write is refused as on a read-only mirror, and
// the apt guides are listed and rendered with the others.
func TestServeAPT(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/linux/ubuntu/gpg": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"})
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
apt: { index_cache: 1MiB }
repos:
  docker-ce:
    format: apt
    upstreams:
      - preset: download.docker.com
        url: %q
`, data, up.URL+"/linux/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	in := &instance{
		t: t, data: data, configPath: cfg, signal: make(chan os.Signal, 2), code: make(chan int, 1),
		out: &syncBuffer{}, log: &syncBuffer{},
	}
	ready := make(chan string, 1)
	go func() {
		in.code <- serveWith([]string{"--config", cfg, "--allow-case-insensitive-fs"}, in.out, in.log, serveHooks{
			signals: in.signal,
			ready:   func(addr, _ string) { ready <- addr },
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

	if resp, body := in.get("/docker-ce/ubuntu/gpg"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "-----BEGIN PGP") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodPut, "http://"+in.addr+"/docker-ce/ubuntu/gpg", strings.NewReader("x"))
	if resp, err := harnessClient.Do(req); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("a write: %v, %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if resp, body := in.get("/_guides/"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/docker-ce/docker-ce") {
		t.Errorf("the guides index: %d", resp.StatusCode)
	}
	if resp, body := in.get("/_guides/docker-ce/docker-ce"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "http://"+in.addr+"/docker-ce/") {
		t.Errorf("the docker-ce guide: %d", resp.StatusCode)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}

// client-config prints the apt guides like any other format's.
func TestClientConfigAPT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:8080"
data: %q
repos:
  debian:
    format: apt
    upstreams: [{preset: deb.debian.org}]
`, t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("client-config", "debian", "--env", "debian", "--config", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"http://127.0.0.1:8080/debian", "http://127.0.0.1:8080/debian-security", "/etc/apt/sources.list.d/debian.sources"} {
		if !strings.Contains(out, want) {
			t.Errorf("the guide does not contain %q:\n%s", want, out)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: `TestServeAPT` and `TestClientConfigAPT` fail: `repo … has format "apt", which this build does not serve`.

- [ ] **Step 3: Write the implementation**

Replace `cmd/kissmirror/formats.go`:

```go
package main

import (
	"runtime"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/format"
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

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now, Trusted: cfg.TrustsProxy, Config: cfg})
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

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/formats.go cmd/kissmirror/serve_apt_test.go cmd/kissmirror/serve_cmd.go
git commit -m "feat(cmd): register the apt format and pass the configuration to the formats"
```

---

### Task 7: Fixture archive, matrix rows, live case

The signed fixture archive (`gen.sh` and its committed output: km-hello for amd64 and arm64, km-data for all, a source package, two generations with by-hash objects, a Docker-layout variant, suites `kmtest` and `nodistro`, a test key) and the `APT` fixture server that serves it under every preset's layout, with per-family counters and the generation switch. The harness starts it and gives each apt row a repo of its own; seventeen rows are appended to the matrix (Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04, `apt-get source`, ports on arm64, the push, two Dockerfile builds, the five third-party repositories, and two edge rows); the live case installs through the ten real repos. The OCI fixture's single-name image gets digests of its own, which makes the `dockerd-mirror` row deterministic. The Makefile gains `e2e-edge` and the two apt fuzz targets.

**Files:**
- Create: `test/e2e/fixture/apt/gen.sh`
- Create: `test/e2e/fixture/apt.go`
- Replace: `test/e2e/fixture/oci.go`
- Replace: `test/e2e/fixture/oci_image.go`
- Create: `test/e2e/apt_test.go`
- Replace: `test/e2e/e2e_test.go`
- Replace: `test/e2e/instance_test.go`
- Replace: `test/e2e/matrix.yaml`
- Replace: `test/e2e/matrix_test.go`
- Replace: `test/e2e/oci_test.go`
- Replace: `test/e2e/rows_test.go`
- Create: `test/live/apt_test.go`
- Replace: `test/live/live_test.go`
- Replace: `Makefile`
- Create: `test/e2e/fixture/apt/g1/`, `g2/`, `test-key.asc`, `test-key.gpg` (the signed archive, unpacked from the block in the implementation step)
- Test: `test/e2e/fixture/apt_test.go`
- Test: `test/e2e/fixture/oci_test.go` (replace)

**Interfaces:**
- Consumes: the whole format (Tasks 1–6); `fixture` package conventions (families, counters, `Start*` helpers); `matrix.yaml` row schema.
- Produces: `fixture.APT`, `NewAPT`, `StartAPT`, `APTOptions`, `UpstreamURL(family, preset)`, `SetGeneration`, `CorruptPackages`, `APTExpect` (assertion keys `apt_packages_min`, `apt_packages_last`, `apt_package_repeats_max`, `apt_indexes_min`); row keys `apt_preset`, `apt_ttl`, `apt_generation`, `repo`; `build.after_from`, `build.own_args`; `tier: edge`; `make e2e-edge`; `TestLiveAPT`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/apt_test.go`:

```go
package fixture_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apt fixture is what every apt row believes: an index that names bytes
// the fixture does not serve would read as a mirror failure. apt itself
// verifies the signatures (the manual check of the plan, and every row); these
// tests hold the rest of the chain, InRelease to index to package file, under
// every layout, with the fixture's own handler.

// aptLayout is one archive the fixture serves: where a preset's URL points
// plus the path a client names under it, and what gen.sh put there.
type aptLayout struct {
	preset, sub string
	suite, comp string
	sources     bool
}

var aptLayouts = []aptLayout{
	{"deb.debian.org", "", fixture.APTSuite, fixture.APTComponent, true},
	{"deb.debian.org-security", "", fixture.APTSuite, fixture.APTComponent, true},
	{"archive.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"security.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"ports.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"download.docker.com", "ubuntu/", fixture.APTSuite, fixture.APTDockerComponent, false},
	{"download.docker.com", "debian/", fixture.APTSuite, fixture.APTDockerComponent, false},
	{"packages.microsoft.com", "ubuntu/24.04/prod/", fixture.APTSuite, fixture.APTComponent, true},
	{"packages.microsoft.com", "debian/12/prod/", fixture.APTSuite, fixture.APTComponent, true},
	{"packages.microsoft.com", "repos/code/", fixture.APTSuite, fixture.APTComponent, true},
	{"apt.postgresql.org", "", fixture.APTSuite, fixture.APTComponent, true},
	{"deb.nodesource.com", "node_22.x/", fixture.APTNodistroSuite, fixture.APTComponent, true},
	{"ppa.launchpadcontent.net", "deadsnakes/ppa/ubuntu/", fixture.APTSuite, fixture.APTComponent, true},
}

// root is the archive root as a request path.
func (l aptLayout) root(a *fixture.APT, family string) string {
	return a.UpstreamURL(family, l.preset) + l.sub
}

func aptGet(t *testing.T, h http.Handler, method, p string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, p, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func mustGet(t *testing.T, h http.Handler, p string) []byte {
	t.Helper()
	rec := aptGet(t, h, http.MethodGet, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", p, rec.Code)
	}
	return rec.Body.Bytes()
}

func aptSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// release is what the tests read of an InRelease: its fields and its SHA256
// table.
type release struct {
	fields map[string]string
	sha256 map[string]string // path -> hex
	size   map[string]int
	signed string // the text between the armor headers and the signature
}

func parseInRelease(t *testing.T, b []byte) release {
	t.Helper()
	text := string(b)
	head, body, ok := strings.Cut(text, "\n\n")
	if !ok || !strings.HasPrefix(head, "-----BEGIN PGP SIGNED MESSAGE-----\nHash: ") {
		t.Fatalf("InRelease is not clearsigned:\n%s", text)
	}
	signed, sig, ok := strings.Cut(body, "\n-----BEGIN PGP SIGNATURE-----\n")
	if !ok || !strings.HasSuffix(sig, "-----END PGP SIGNATURE-----\n") {
		t.Fatalf("InRelease has no signature block:\n%s", text)
	}
	r := release{fields: map[string]string{}, sha256: map[string]string{}, size: map[string]int{}, signed: signed + "\n"}
	section := ""
	sc := bufio.NewScanner(strings.NewReader(signed))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, " ") {
			if section == "SHA256" {
				f := strings.Fields(line)
				n, _ := strconv.Atoi(f[1])
				r.sha256[f[2]], r.size[f[2]] = f[0], n
			}
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		section = k
		r.fields[k] = strings.TrimSpace(v)
	}
	return r
}

// stanzas splits a deb822 index into its paragraphs, continuation lines
// joined to their field with a newline.
func stanzas(b []byte) []map[string]string {
	var out []map[string]string
	for _, para := range strings.Split(strings.TrimSpace(string(b)), "\n\n") {
		m := map[string]string{}
		last := ""
		for _, line := range strings.Split(para, "\n") {
			if strings.HasPrefix(line, " ") {
				m[last] += "\n" + strings.TrimSpace(line)
				continue
			}
			k, v, _ := strings.Cut(line, ":")
			last = k
			m[k] = strings.TrimSpace(v)
		}
		out = append(out, m)
	}
	return out
}

// TestAPTArchiveChain walks every layout in both generations the way apt
// does: InRelease, each index it names by path and by hash, each package and
// source file each index names, all with matching sha256 and size.
func TestAPTArchiveChain(t *testing.T) {
	for _, gen := range []string{fixture.APTGen1, fixture.APTGen2} {
		a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
		if err := a.SetGeneration("fam", gen); err != nil {
			t.Fatal(err)
		}
		h := a.Handler()
		for _, l := range aptLayouts {
			t.Run(gen+"/"+l.preset+"/"+l.sub, func(t *testing.T) {
				dists := l.root(a, "fam") + "dists/" + l.suite + "/"
				rel := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
				for k, want := range map[string]string{
					"Suite": l.suite, "Codename": l.suite, "Components": l.comp,
					"Acquire-By-Hash": "yes", "Architectures": "amd64 arm64",
				} {
					if rel.fields[k] != want {
						t.Errorf("InRelease %s = %q, want %q", k, rel.fields[k], want)
					}
				}
				if _, ok := rel.fields["Valid-Until"]; ok {
					t.Error("InRelease has a Valid-Until: the committed archive would expire")
				}
				if got := string(mustGet(t, h, dists+"Release")); got != rel.signed {
					t.Errorf("Release is not the signed text of InRelease:\n%s\n---\n%s", got, rel.signed)
				}
				if sig := mustGet(t, h, dists+"Release.gpg"); !bytes.HasPrefix(sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
					t.Errorf("Release.gpg is not an armored signature: %q", sig)
				}

				want := []string{"binary-amd64/Packages", "binary-arm64/Packages"}
				if l.sources {
					want = append(want, "source/Sources")
				}
				for _, w := range want {
					for _, ext := range []string{"", ".gz", ".xz"} {
						if rel.sha256[l.comp+"/"+w+ext] == "" {
							t.Errorf("InRelease does not list %s/%s%s", l.comp, w, ext)
						}
					}
				}

				for p, hexsum := range rel.sha256 {
					body := mustGet(t, h, dists+p)
					if aptSum(body) != hexsum || len(body) != rel.size[p] {
						t.Errorf("%s: sha256 %s size %d, InRelease says %s %d", p, aptSum(body), len(body), hexsum, rel.size[p])
					}
					byHash := dists + path.Dir(p) + "/by-hash/SHA256/" + hexsum
					if got := mustGet(t, h, byHash); !bytes.Equal(got, body) {
						t.Errorf("%s by hash is not the same bytes as by path", p)
					}
				}

				files := 0
				for p := range rel.sha256 {
					switch path.Base(p) {
					case "Packages":
						for _, s := range stanzas(mustGet(t, h, dists+p)) {
							files++
							if s["Version"] != fixture.APTVersion(gen) {
								t.Errorf("%s lists %s %s, want version %s", p, s["Package"], s["Version"], fixture.APTVersion(gen))
							}
							if l.comp == fixture.APTDockerComponent && !strings.HasPrefix(s["Filename"], "dists/"+l.suite+"/pool/stable/") {
								t.Errorf("Docker's layout lists %s outside dists/%s/pool/stable/", s["Filename"], l.suite)
							}
							if body := mustGet(t, h, l.root(a, "fam")+s["Filename"]); aptSum(body) != s["SHA256"] {
								t.Errorf("%s: sha256 %s, %s says %s", s["Filename"], aptSum(body), p, s["SHA256"])
							}
						}
					case "Sources":
						for _, s := range stanzas(mustGet(t, h, dists+p)) {
							for _, line := range strings.Split(strings.TrimSpace(s["Checksums-Sha256"]), "\n") {
								f := strings.Fields(line)
								files++
								if body := mustGet(t, h, l.root(a, "fam")+s["Directory"]+"/"+f[2]); aptSum(body) != f[0] {
									t.Errorf("%s: sha256 %s, %s says %s", f[2], aptSum(body), p, f[0])
								}
							}
						}
					}
				}
				wantFiles := 4 // km-hello and km-data in two Packages
				if l.sources {
					wantFiles += 2 // the .dsc and the .tar.xz
				}
				if files != wantFiles {
					t.Errorf("the indexes name %d files, want %d", files, wantFiles)
				}
			})
		}
	}
}

// TestAPTPushKeepsTheOldObjects is the archive as a push leaves it (spec
// §9.2): after the move to g2, a client still holding g1's lists gets every
// index by hash and every package file they name.
func TestAPTPushKeepsTheOldObjects(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range aptLayouts {
		dists := l.root(a, "fam") + "dists/" + l.suite + "/"
		if err := a.SetGeneration("fam", fixture.APTGen1); err != nil {
			t.Fatal(err)
		}
		old := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
		packages := map[string]string{}
		for p := range old.sha256 {
			if path.Base(p) == "Packages" {
				for _, s := range stanzas(mustGet(t, h, dists+p)) {
					packages[s["Filename"]] = s["SHA256"]
				}
			}
		}
		if err := a.SetGeneration("fam", fixture.APTGen2); err != nil {
			t.Fatal(err)
		}
		cur := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
		if cur.fields["Date"] == old.fields["Date"] {
			t.Errorf("%s: g2's InRelease has g1's Date %s", l.preset, cur.fields["Date"])
		}
		for p, hexsum := range old.sha256 {
			if cur.sha256[p] == hexsum {
				t.Errorf("%s: %s did not change across the push", l.preset, p)
			}
			if got := mustGet(t, h, dists+path.Dir(p)+"/by-hash/SHA256/"+hexsum); aptSum(got) != hexsum {
				t.Errorf("%s: g1's %s by hash is gone or altered after the push", l.preset, p)
			}
		}
		for f, hexsum := range packages {
			if got := mustGet(t, h, l.root(a, "fam")+f); aptSum(got) != hexsum {
				t.Errorf("%s: g1's %s is gone or altered after the push", l.preset, f)
			}
		}
	}
}

func TestAPTFamiliesAreSeparate(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	deb := aptLayouts[0]
	if err := a.SetGeneration("two", fixture.APTGen2); err != nil {
		t.Fatal(err)
	}
	if a.Generation("one") != fixture.APTGen1 || a.Generation("two") != fixture.APTGen2 {
		t.Fatalf("generations = %s, %s", a.Generation("one"), a.Generation("two"))
	}
	one := parseInRelease(t, mustGet(t, h, deb.root(a, "one")+"dists/kmtest/InRelease"))
	two := parseInRelease(t, mustGet(t, h, deb.root(a, "two")+"dists/kmtest/InRelease"))
	if one.fields["Date"] == two.fields["Date"] {
		t.Error("moving one family moved the other")
	}
	if rec := aptGet(t, h, http.MethodGet, "/three/debian/dists/kmtest/InRelease"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown family answered %d", rec.Code)
	}
	if err := a.SetGeneration("three", fixture.APTGen2); err == nil {
		t.Error("SetGeneration accepted an unknown family")
	}
	if err := a.SetGeneration("one", "g3"); err == nil {
		t.Error("SetGeneration accepted an unknown generation")
	}
	for _, p := range []string{
		"/one/nowhere/dists/kmtest/InRelease", // not a layout
		"/one/debian/dists/kmtest/",           // a listing
		"/one/debian/dists/kmtest/main",       // a directory
		"/one/debian/dists/nosuch/InRelease",
		"/one/linux/ubuntu/pool/main/k/km-hello/km-hello_1.0_amd64.deb", // Docker has no pool/ at its root
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestAPTRevalidationAndMethods(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	p := "/fam/debian/dists/kmtest/InRelease"
	first := aptGet(t, h, http.MethodGet, p)
	etag, lm := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
	if etag == "" || lm == "" {
		t.Fatalf("InRelease has no validators: %v", first.Header())
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match = %d, want 304", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since = %d, want 304", rec.Code)
	}
	if err := a.SetGeneration("fam", fixture.APTGen2); err != nil {
		t.Fatal(err)
	}
	for _, hdr := range [][]string{{"If-None-Match", etag}, {"If-Modified-Since", lm}} {
		if rec := aptGet(t, h, http.MethodGet, p, hdr...); rec.Code != http.StatusOK || bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("%s after the push = %d, want 200 and g2's InRelease", hdr[0], rec.Code)
		}
	}
	if ct := first.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("InRelease Content-Type = %q", ct)
	}
	if rec := aptGet(t, h, http.MethodPost, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	deb := "/fam/debian/pool/main/k/km-hello/km-hello_1.1_amd64.deb"
	if rec := aptGet(t, h, http.MethodHead, deb); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/vnd.debian.binary-package" {
		t.Errorf("HEAD %s = %d, %q", deb, rec.Code, rec.Header().Get("Content-Type"))
	}
	c := a.Snapshot()
	if c[fixture.HeadKey(deb)] != 1 || c[deb] != 0 {
		t.Errorf("a HEAD is counted as %v", c.Paths())
	}
}

func TestAPTKeys(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	key := fixture.APTKey()
	if !bytes.HasPrefix(key, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		t.Fatalf("APTKey is not an armored public key: %q", key)
	}
	// A binary public key starts with a public-key packet: tag 6, in the old
	// format (0x98, 0x99) or the new one (0xc6).
	if ring := fixture.APTKeyring(); len(ring) == 0 || !slices.Contains([]byte{0x98, 0x99, 0xc6}, ring[0]) {
		t.Fatalf("APTKeyring is not a binary public key: % x", ring[:min(len(ring), 4)])
	}
	for _, p := range fixture.APTKeyPaths {
		if got := mustGet(t, h, "/fam/"+p); !bytes.Equal(got, key) {
			t.Errorf("%s does not serve the test key", p)
		}
	}
}

func TestAPTCorruptPackages(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	deb := "/fam/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb"
	index := "/fam/debian/dists/kmtest/main/binary-amd64/Packages"
	good, goodIndex := mustGet(t, h, deb), mustGet(t, h, index)
	a.CorruptPackages("fam", true)
	bad := mustGet(t, h, deb)
	if len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Error("a corrupt package file is not the same size with other bytes")
	}
	if !bytes.Equal(mustGet(t, h, index), goodIndex) {
		t.Error("corrupting package files altered an index")
	}
	a.CorruptPackages("fam", false)
	if !bytes.Equal(mustGet(t, h, deb), good) {
		t.Error("the package file did not come back whole")
	}
}

func TestAPTClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/debian/dists/kmtest/InRelease":                                  fixture.APTClassRelease,
		"/f/debian/dists/kmtest/Release.gpg":                                fixture.APTClassRelease,
		"/f/debian/dists/kmtest/main/binary-amd64/Packages.xz":              fixture.APTClassIndex,
		"/f/debian/dists/kmtest/main/source/by-hash/SHA256/00ff":            fixture.APTClassIndex,
		"/f/debian/dists/kmtest/main/binary-amd64/Release":                  fixture.APTClassIndex,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb":             fixture.APTClassPackage,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0.dsc":                   fixture.APTClassPackage,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0.tar.xz":                fixture.APTClassPackage,
		"/f/linux/ubuntu/dists/kmtest/pool/stable/amd64/km-hello_1.0.deb":   fixture.APTClassPackage,
		"/f/linux/ubuntu/gpg":                                               fixture.APTClassOther,
		"/f/gpgkey/nodesource-repo.gpg.key":                                 fixture.APTClassOther,
		"/f/deadsnakes/ppa/ubuntu/dists/kmtest/main/i18n/Translation-en.xz": fixture.APTClassIndex,
	} {
		if got := fixture.APTClass(p); got != want {
			t.Errorf("APTClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestAPTCountsAndExpect(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	for _, fam := range []string{"one", "two"} {
		mustGet(t, h, "/"+fam+"/debian/dists/kmtest/InRelease")
		mustGet(t, h, "/"+fam+"/debian/dists/kmtest/main/binary-amd64/Packages.xz")
	}
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb")
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-data_1.0_all.deb")
	mid := a.Snapshot()
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb")
	aptGet(t, h, http.MethodGet, "/one/debian/pool/main/k/km-hello/km-hello_9.9_amd64.deb") // a 404 is still asked
	total := a.Snapshot()
	runs := []fixture.Counts{mid, total.Since(mid)}

	if n := total.APTPackages("one"); n != 4 {
		t.Errorf("APTPackages(one) = %d, want 4 (%v)", n, total.Paths())
	}
	if n := total.APTPackages("two"); n != 0 {
		t.Errorf("APTPackages(two) = %d, want 0", n)
	}
	if n := total.APTIndexes("one"); n != 1 {
		t.Errorf("APTIndexes(one) = %d, want 1", n)
	}
	if n := total.APTReleases("two"); n != 1 {
		t.Errorf("APTReleases(two) = %d, want 1", n)
	}
	if n := total.APTPackageRepeats("one"); n != 2 {
		t.Errorf("APTPackageRepeats(one) = %d, want 2", n)
	}

	zero, one := 0, 1
	pass := fixture.APTExpect{PackagesFirstMin: 2, IndexesMin: 1}
	if errs := pass.Check("one", runs[0], runs[1], total); len(errs) != 0 {
		t.Errorf("a satisfied expectation failed: %v", errs)
	}
	fail := fixture.APTExpect{PackagesFirstMin: 3, PackagesLast: &zero, PackageRepeatsMax: &one, IndexesMin: 2}
	if errs := fail.Check("one", runs[0], runs[1], total); len(errs) != 4 {
		t.Errorf("an unsatisfied expectation reported %d failures, want 4: %v", len(errs), errs)
	}
}

func TestAPTPresetURLs(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	if n := len(fixture.APTPresets()); n != 10 {
		t.Errorf("APTPresets has %d presets, want the ten of spec §5.1", n)
	}
	for _, p := range fixture.APTPresets() {
		if u := a.UpstreamURL("fam", p); !strings.HasPrefix(u, "/fam/") || !strings.HasSuffix(u, "/") {
			t.Errorf("UpstreamURL(fam, %s) = %q", p, u)
		}
	}
	if got := fixture.APTOutput(fixture.APTGen2, "arm64"); got != "KM-APT-OK g2 arm64 data=g2" {
		t.Errorf("APTOutput = %q", got)
	}
}
```

Replace `test/e2e/fixture/oci_test.go`:

```go
package fixture_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The registry fixture is what every oci row of the client matrix pulls. A
// config whose diff_ids do not match its layers, or an index whose digests
// do not match its bytes, would read as a client failure, so the content is
// checked here the way dockerd and containerd check it.

func TestOCIContentIsConsistent(t *testing.T) {
	r := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	app := r.Image(fixture.AppName("demo"), "latest")
	if app == nil {
		t.Fatal("no demo/app:latest")
	}
	checkDigest(t, "index", app.Index)
	var idx struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
			Platform  struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(app.Index.Bytes, &idx); err != nil {
		t.Fatalf("the index is not JSON: %v", err)
	}
	if idx.MediaType != fixture.MediaOCIIndex {
		t.Errorf("index mediaType = %q", idx.MediaType)
	}
	if len(idx.Manifests) != 2 {
		t.Fatalf("the index lists %d manifests, want 2", len(idx.Manifests))
	}
	for i, want := range fixture.Platforms {
		d := idx.Manifests[i]
		if got := d.Platform.OS + "/" + d.Platform.Architecture; got != want {
			t.Errorf("manifest %d is for %s, want %s", i, got, want)
		}
		p := app.Platform(want)
		if p == nil {
			t.Fatalf("no %s image", want)
		}
		if d.Digest != p.Manifest.Digest || d.Size != int64(len(p.Manifest.Bytes)) {
			t.Errorf("%s: the index says %s (%d bytes), the manifest is %s (%d bytes)",
				want, d.Digest, d.Size, p.Manifest.Digest, len(p.Manifest.Bytes))
		}
		checkPlatform(t, p, want)
	}

	amd, arm := app.Platform("linux/amd64"), app.Platform("linux/arm64")
	if amd.Layers[0].Digest != arm.Layers[0].Digest {
		t.Errorf("layer 1 must be shared between the platforms")
	}
	for i := 1; i < 3; i++ {
		if amd.Layers[i].Digest == arm.Layers[i].Digest {
			t.Errorf("layer %d must differ between the platforms", i+1)
		}
	}
	base := r.Image(fixture.BaseName("demo"), "latest")
	if base == nil {
		t.Fatal("no demo/base:latest")
	}
	if got := base.Platform("linux/arm64").Layers[0].Digest; got != arm.Layers[0].Digest {
		t.Errorf("base's layer 1 must be app's layer 1 (dedup across images)")
	}
	if base.Index.Digest == app.Index.Digest {
		t.Errorf("base and app must be different images")
	}
	// docker/<family> is an image of Docker Hub's own docker/ namespace,
	// whose first segment is the default repo's name: its content must not
	// be the one-segment image's, or a mirror that took "docker" for the repo
	// and served <family> instead would go unnoticed.
	ns := r.Image(fixture.DockerNamespaceName("demo"), "latest")
	if ns == nil || fixture.DockerNamespaceName("demo") != "docker/demo" {
		t.Fatal("no docker/demo:latest")
	}
	if single := r.Image(r.SingleName("demo"), "latest"); ns.Index.Digest == single.Index.Digest {
		t.Errorf("docker/demo must not be the same image as %s", r.SingleName("demo"))
	}
	// The one-segment image shares app's layers but not its config: its
	// platform manifests are then its own, and a daemon that already pulled
	// app must still fetch them under the one-segment name.
	single := r.Image(r.SingleName("demo"), "latest")
	for _, p := range fixture.Platforms {
		sp, ap := single.Platform(p), app.Platform(p)
		if sp.Manifest.Digest == ap.Manifest.Digest || sp.Config.Digest == ap.Config.Digest {
			t.Errorf("%s: %s must not share app's manifest or config", p, r.SingleName("demo"))
		}
		for i := range ap.Layers {
			if sp.Layers[i].Digest != ap.Layers[i].Digest {
				t.Errorf("%s: %s must share app's layer %d", p, r.SingleName("demo"), i+1)
			}
		}
	}

	again := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	if again.Image(fixture.AppName("demo"), "latest").Index.Digest != app.Index.Digest {
		t.Errorf("the content must be the same on every run: a pinned digest in a row depends on it")
	}
	other := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"other"}})
	seen := map[string]bool{}
	for _, b := range app.Blobs() {
		seen[b.Digest] = true
	}
	for _, b := range other.Image(fixture.AppName("other"), "latest").Blobs() {
		if seen[b.Digest] {
			t.Errorf("two families share blob %s: parallel rows would see each other's downloads", b.Digest)
		}
	}
}

// checkPlatform is what a client checks of one platform: the manifest's
// descriptors match the blobs, and the config's diff_ids are the digests of
// the uncompressed layers, which dockerd refuses to load without.
func checkPlatform(t *testing.T, p *fixture.PlatformImage, platform string) {
	t.Helper()
	checkDigest(t, platform+" manifest", p.Manifest)
	checkDigest(t, platform+" config", p.Config)
	var m struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Config        struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"config"`
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(p.Manifest.Bytes, &m); err != nil {
		t.Fatalf("%s: the manifest is not JSON: %v", platform, err)
	}
	if m.SchemaVersion != 2 || m.Config.Digest != p.Config.Digest || m.Config.Size != int64(len(p.Config.Bytes)) {
		t.Errorf("%s: config descriptor %+v", platform, m.Config)
	}
	if len(m.Layers) != len(p.Layers) {
		t.Fatalf("%s: %d layer descriptors for %d layers", platform, len(m.Layers), len(p.Layers))
	}
	var cfg struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		RootFS       struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(p.Config.Bytes, &cfg); err != nil {
		t.Fatalf("%s: the config is not JSON: %v", platform, err)
	}
	if got := cfg.OS + "/" + cfg.Architecture; got != platform {
		t.Errorf("the config says %s, want %s", got, platform)
	}
	if cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(p.Layers) {
		t.Fatalf("%s: rootfs %+v", platform, cfg.RootFS)
	}
	for i, l := range p.Layers {
		checkDigest(t, platform+" layer", l)
		if m.Layers[i].Digest != l.Digest || m.Layers[i].Size != int64(len(l.Bytes)) {
			t.Errorf("%s: layer %d descriptor %+v", platform, i+1, m.Layers[i])
		}
		zr, err := gzip.NewReader(bytes.NewReader(l.Bytes))
		if err != nil {
			t.Fatalf("%s: layer %d is not gzip: %v", platform, i+1, err)
		}
		raw, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if want := "sha256:" + hex.EncodeToString(sum[:]); cfg.RootFS.DiffIDs[i] != want {
			t.Errorf("%s: diff_id %d = %s, the uncompressed layer is %s", platform, i+1, cfg.RootFS.DiffIDs[i], want)
		}
		tr := tar.NewReader(bytes.NewReader(raw))
		files := 0
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: layer %d is not a tar: %v", platform, i+1, err)
			}
			if h.Typeflag == tar.TypeReg {
				files++
			}
		}
		if files == 0 {
			t.Errorf("%s: layer %d holds no file", platform, i+1)
		}
	}
}

func checkDigest(t *testing.T, what string, c fixture.Content) {
	t.Helper()
	sum := sha256.Sum256(c.Bytes)
	if want := "sha256:" + hex.EncodeToString(sum[:]); c.Digest != want {
		t.Errorf("%s: digest %s, the bytes hash to %s", what, c.Digest, want)
	}
	if c.Hex() != strings.TrimPrefix(c.Digest, "sha256:") {
		t.Errorf("%s: Hex() = %q", what, c.Hex())
	}
}

func TestOCIDockerMediaTypesKeepTheBlobs(t *testing.T) {
	oci := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	dkr := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}, DockerMediaTypes: true})
	a, b := oci.Image(fixture.AppName("demo"), "latest"), dkr.Image(fixture.AppName("demo"), "latest")
	if a.Index.MediaType != fixture.MediaOCIIndex || b.Index.MediaType != fixture.MediaDockerList {
		t.Errorf("index media types %q and %q", a.Index.MediaType, b.Index.MediaType)
	}
	pa, pb := a.Platform("linux/amd64"), b.Platform("linux/amd64")
	if pa.Manifest.MediaType != fixture.MediaOCIManifest || pb.Manifest.MediaType != fixture.MediaDockerManifest {
		t.Errorf("manifest media types %q and %q", pa.Manifest.MediaType, pb.Manifest.MediaType)
	}
	if !bytes.Contains(pb.Manifest.Bytes, []byte(fixture.MediaDockerLayer)) ||
		!bytes.Contains(pb.Manifest.Bytes, []byte(fixture.MediaDockerConfig)) {
		t.Errorf("the Docker manifest must name Docker layer and config types:\n%s", pb.Manifest.Bytes)
	}
	if a.Index.Digest == b.Index.Digest {
		t.Errorf("the two families of media types must give two indexes")
	}
	// The blobs are the same bytes: the dedup row pulls one family through
	// a registry of each kind.
	for i := range pa.Layers {
		if pa.Layers[i].Digest != pb.Layers[i].Digest {
			t.Errorf("layer %d differs between the media-type families", i+1)
		}
	}
	if pa.Config.Digest != pb.Config.Digest {
		t.Errorf("the config differs between the media-type families")
	}
}

func TestOCIEndpoints(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	app := r.Image(fixture.AppName("demo"), "latest")
	arm := app.Platform("linux/arm64")

	resp, body := do(t, http.MethodGet, r.URL()+"/v2/", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" ||
		strings.TrimSpace(string(body)) != "{}" {
		t.Errorf("/v2/: %d %q %q", resp.StatusCode, resp.Header.Get("Docker-Distribution-API-Version"), body)
	}

	tagPath := fixture.ManifestPath(fixture.AppName("demo"), "latest")
	resp, body = do(t, http.MethodGet, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, app.Index.Bytes) {
		t.Fatalf("GET %s: %d, %d bytes", tagPath, resp.StatusCode, len(body))
	}
	if resp.Header.Get("Content-Type") != fixture.MediaOCIIndex || resp.Header.Get("Docker-Content-Digest") != app.Index.Digest {
		t.Errorf("GET %s: %q %q", tagPath, resp.Header.Get("Content-Type"), resp.Header.Get("Docker-Content-Digest"))
	}
	resp, body = do(t, http.MethodHead, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Docker-Content-Digest") != app.Index.Digest ||
		resp.ContentLength != int64(len(app.Index.Bytes)) {
		t.Errorf("HEAD %s: %d %q %d", tagPath, resp.StatusCode, resp.Header.Get("Docker-Content-Digest"), resp.ContentLength)
	}

	byDigest := fixture.ManifestPath(fixture.AppName("demo"), arm.Manifest.Digest)
	resp, body = do(t, http.MethodGet, r.URL()+byDigest, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, arm.Manifest.Bytes) ||
		resp.Header.Get("Content-Type") != fixture.MediaOCIManifest {
		t.Errorf("GET %s: %d %q", byDigest, resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	layer := arm.Layers[2]
	blobPath := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)
	resp, body = do(t, http.MethodGet, r.URL()+blobPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, layer.Bytes) || resp.Header.Get("Docker-Content-Digest") != layer.Digest {
		t.Errorf("GET %s: %d, %d bytes", blobPath, resp.StatusCode, len(body))
	}
	resp, body = do(t, http.MethodGet, r.URL()+blobPath, http.Header{"Range": {"bytes=0-9"}})
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, layer.Bytes[:10]) {
		t.Errorf("a range of %s: %d, %d bytes", blobPath, resp.StatusCode, len(body))
	}
	// A blob of another image of the same family is not this repository's.
	other := r.Image(fixture.BaseName("demo"), "latest").Platform("linux/arm64").Layers[1]
	resp, body = do(t, http.MethodGet, r.URL()+fixture.BlobPath(fixture.AppName("demo"), other.Digest), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte("BLOB_UNKNOWN")) {
		t.Errorf("a blob of another repository: %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodGet, r.URL()+"/v2/"+fixture.AppName("demo")+"/tags/list", nil)
	var tags struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &tags) != nil || tags.Name != fixture.AppName("demo") ||
		strings.Join(tags.Tags, ",") != "1.0,2.0,latest" {
		t.Errorf("tags/list: %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodGet, r.URL()+fixture.ManifestPath("nobody/here", "latest"), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(`"NAME_UNKNOWN"`)) ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("an unknown name: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	resp, body = do(t, http.MethodGet, r.URL()+fixture.ManifestPath(fixture.AppName("demo"), "nope"), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(`"MANIFEST_UNKNOWN"`)) {
		t.Errorf("an unknown tag: %d %s", resp.StatusCode, body)
	}
	resp, _ = do(t, http.MethodPut, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", resp.StatusCode)
	}

	c := r.Snapshot()
	if c[tagPath] != 1 || c[fixture.HeadKey(tagPath)] != 1 || c[blobPath] != 2 {
		t.Errorf("counts: GET tag %d, HEAD tag %d, GET blob %d (%v)",
			c[tagPath], c[fixture.HeadKey(tagPath)], c[blobPath], c.Paths())
	}
}

func TestOCILibraryPrefix(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, LibraryPrefix: true})
	if got := r.SingleName("demo"); got != "library/demo" {
		t.Fatalf("SingleName = %q", got)
	}
	resp, _ := do(t, http.MethodGet, r.URL()+fixture.ManifestPath("library/demo", "latest"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("library/demo: %d", resp.StatusCode)
	}
	// The bare name is what the mirror must turn into library/demo itself.
	resp, _ = do(t, http.MethodGet, r.URL()+fixture.ManifestPath("demo", "latest"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("the bare name must be unknown under LibraryPrefix, got %d", resp.StatusCode)
	}
	plain := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	if got := plain.SingleName("demo"); got != "demo" {
		t.Errorf("SingleName without the prefix = %q", got)
	}
	resp, _ = do(t, http.MethodGet, plain.URL()+fixture.ManifestPath("demo", "latest"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("demo without the prefix: %d", resp.StatusCode)
	}
}

func TestOCIBearerTokens(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{
		Families: []string{"demo"}, Bearer: true, Username: "ci", Password: "s3cret",
	})
	name := fixture.AppName("demo")
	path := fixture.ManifestPath(name, "latest")
	resp, body := do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("UNAUTHORIZED")) {
		t.Fatalf("without a token: %d %s", resp.StatusCode, body)
	}
	want := `Bearer realm="` + r.URL() + `/token",service="fixture",scope="` + fixture.Scope(name) + `"`
	if got := resp.Header.Get("WWW-Authenticate"); got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}

	tokenURL := r.URL() + "/token?service=fixture&scope=" + url.QueryEscape(fixture.Scope(name))
	resp, _ = do(t, http.MethodGet, tokenURL, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a token without the account: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, tokenURL, nil)
	req.SetBasicAuth("ci", "s3cret")
	tok := tokenOf(t, req)

	resp, _ = do(t, http.MethodGet, r.URL()+path, http.Header{"Authorization": {"Bearer " + tok}})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("with the token: %d", resp.StatusCode)
	}
	// A token is good for its own scope only: that is what makes the mirror's
	// cache per scope observable.
	base := fixture.ManifestPath(fixture.BaseName("demo"), "latest")
	resp, _ = do(t, http.MethodGet, r.URL()+base, http.Header{"Authorization": {"Bearer " + tok}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a token of another scope: %d", resp.StatusCode)
	}
	resp, _ = do(t, http.MethodGet, r.URL()+path, http.Header{"Authorization": {"Bearer forged"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a forged token: %d", resp.StatusCode)
	}

	c := r.Snapshot()
	if c[fixture.TokenKey(fixture.Scope(name))] != 1 {
		t.Errorf("token requests for %s = %d (%v)", name, c[fixture.TokenKey(fixture.Scope(name))], c.Paths())
	}
	if c[path] != 1 || c[fixture.UnauthorisedKey(http.MethodGet, path)] != 2 {
		t.Errorf("GET %s answered %d times, refused %d times (%v)", path, c[path],
			c[fixture.UnauthorisedKey(http.MethodGet, path)], c.Paths())
	}
}

func tokenOf(t *testing.T, req *http.Request) string {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&doc) != nil || doc.Token == "" {
		t.Fatalf("token: %d %+v", resp.StatusCode, doc)
	}
	if doc.ExpiresIn <= 30 {
		t.Errorf("expires_in = %d: the mirror keeps a token until 30s before its end", doc.ExpiresIn)
	}
	return doc.Token
}

func TestOCIBasicAuth(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, Username: "ci", Password: "s3cret"})
	path := fixture.ManifestPath(fixture.AppName("demo"), "latest")
	resp, _ := do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
		t.Errorf("without credentials: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	req, _ := http.NewRequest(http.MethodGet, r.URL()+path, nil)
	req.SetBasicAuth("ci", "s3cret")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("with credentials: %d", resp2.StatusCode)
	}
}

func TestOCIBlobRedirectToTheCDN(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, BlobRedirect: true})
	layer := r.Image(fixture.AppName("demo"), "latest").Platform("linux/amd64").Layers[0]
	path := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(r.URL() + path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusTemporaryRedirect || !strings.HasPrefix(loc, r.CDNURL()+fixture.CDNPath(layer.Digest)+"?") {
		t.Fatalf("GET %s: %d, Location %q", path, resp.StatusCode, loc)
	}
	resp, body := do(t, http.MethodGet, loc, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, layer.Bytes) {
		t.Errorf("the CDN: %d, %d bytes", resp.StatusCode, len(body))
	}
	if r.CDNSawAuth() {
		t.Errorf("the CDN saw an Authorization header nobody sent")
	}
	do(t, http.MethodGet, loc, http.Header{"Authorization": {"Bearer leaked"}})
	if !r.CDNSawAuth() {
		t.Errorf("the CDN did not record the Authorization header it was sent")
	}
	c := r.Snapshot()
	if c[path] != 1 || c[fixture.CDNPath(layer.Digest)] != 2 {
		t.Errorf("counts: registry %d, CDN %d (%v)", c[path], c[fixture.CDNPath(layer.Digest)], c.Paths())
	}
}

func TestOCIRateLimitHeadersOnManifestsOnly(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{
		Families: []string{"demo"}, RateLimit: &fixture.RateLimit{Limit: 100, Remaining: 7},
	})
	app := r.Image(fixture.AppName("demo"), "latest")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, _ := do(t, method, r.URL()+fixture.ManifestPath(fixture.AppName("demo"), "latest"), nil)
		if resp.Header.Get("RateLimit-Limit") != "100;w=21600" || resp.Header.Get("RateLimit-Remaining") != "7;w=21600" {
			t.Errorf("%s manifest: %q %q", method, resp.Header.Get("RateLimit-Limit"), resp.Header.Get("RateLimit-Remaining"))
		}
	}
	resp, _ := do(t, http.MethodGet, r.URL()+fixture.BlobPath(fixture.AppName("demo"), app.Platform("linux/amd64").Config.Digest), nil)
	if resp.Header.Get("RateLimit-Limit") != "" {
		t.Errorf("a blob answer carries rate-limit headers")
	}
}

func TestOCIMoveTag(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	name := fixture.AppName("demo")
	v1, v2 := r.Image(name, "latest"), r.Image(name, "2.0")
	if v1.Index.Digest == v2.Index.Digest {
		t.Fatal("app:2.0 must be another image than app:latest")
	}
	if err := r.MoveTag(name, "latest", v2.Index.Digest); err != nil {
		t.Fatal(err)
	}
	resp, body := do(t, http.MethodGet, r.URL()+fixture.ManifestPath(name, "latest"), nil)
	if resp.Header.Get("Docker-Content-Digest") != v2.Index.Digest || !bytes.Equal(body, v2.Index.Bytes) {
		t.Errorf("after the move, latest is %s", resp.Header.Get("Docker-Content-Digest"))
	}
	if r.Image(name, "latest").Index.Digest != v2.Index.Digest {
		t.Errorf("Image(latest) does not follow the move")
	}
	// The old index is still served by digest, as a registry does.
	resp, _ = do(t, http.MethodGet, r.URL()+fixture.ManifestPath(name, v1.Index.Digest), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the old index by digest: %d", resp.StatusCode)
	}
	if err := r.MoveTag(name, "latest", "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Errorf("a move to a digest the name does not hold must fail")
	}
}

func TestOCISlowAndCutBodies(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	layer := r.Image(fixture.AppName("demo"), "latest").Platform("linux/amd64").Layers[2]
	path := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)

	r.SetBodyMode(fixture.BodySlow)
	got := make(chan []byte, 1)
	go func() {
		resp, err := http.Get(r.URL() + path)
		if err != nil {
			got <- nil
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- b
	}()
	if p := <-r.Begun(); p != path {
		t.Errorf("Begun = %q, want %q", p, path)
	}
	r.Release()
	if b := <-got; !bytes.Equal(b, layer.Bytes) {
		t.Errorf("a released slow body: %d bytes, want %d", len(b), len(layer.Bytes))
	}

	r.SetBodyMode(fixture.BodyCut)
	resp, err := http.Get(r.URL() + path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil || len(b) >= len(layer.Bytes) {
		t.Errorf("a cut body read %d of %d bytes with error %v", len(b), len(layer.Bytes), err)
	}

	r.SetBodyMode(fixture.BodyWhole)
	resp, b = do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, layer.Bytes) {
		t.Errorf("whole again: %d, %d bytes", resp.StatusCode, len(b))
	}
}

// do sends one request and returns the answer with its body read.
func do(t *testing.T, method, u string, h http.Header) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header[k] = v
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
	return resp, body
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: build failure: `undefined: fixture.APTSuite`, `undefined: fixture.APTComponent`.

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/apt/gen.sh`:

```bash
#!/usr/bin/env bash
# Regenerates the signed apt archive of the offline client matrix (apt spec
# §9.2). It is run by hand, and its output is committed next to it, so that the
# test suite needs no OpenPGP library and no network: `bash gen.sh` here, then
# `git add -A .`.
#
# Everything is built in a pinned Debian container with Debian's own tools:
# dpkg-deb for the binary packages, dpkg-source for the source package,
# dpkg-scanpackages and dpkg-scansources for the indexes, apt-ftparchive for
# Release and gpg for the signatures. The output is deterministic where the
# tools allow it (SOURCE_DATE_EPOCH, fixed mtimes, gzip -n, a frozen gpg clock);
# the signing key is not: each run makes a new one, which is harmless since the
# key, the signatures and the archive are committed together.
#
# What it writes, beside this script:
#
#   test-key.asc, test-key.gpg   the public key, armored and binary (signed-by)
#   g1/, g2/                     two generations of the archive: g1 is version
#                                1.0, g2 is 1.1 as an archive push leaves it
#                                (the 1.0 package files and every by-hash
#                                object of g1 are still there)
#   g<n>/std/                    the common layout: dists/<suite>/main/... and
#                                pool/main/k/km-hello/..., suites kmtest and
#                                nodistro (NodeSource's), with Sources
#   g<n>/docker/                 Docker's layout: component stable, packages
#                                under dists/kmtest/pool/stable/<arch>/, no
#                                Sources
#
# The packages: km-hello (amd64 and arm64) prints
# "KM-APT-OK <generation> <arch> data=<generation>" and depends on km-data
# (arch all, the same version), which holds the generation it was built for;
# the source package km-hello (3.0 native) builds both. The Release files set
# Acquire-By-Hash: yes and no Valid-Until, so the committed archive never
# expires.
set -euo pipefail

# debian:trixie, the manifest-list digest taken on 2026-09-25 with
#   docker buildx imagetools inspect debian:trixie --format '{{.Manifest.Digest}}'
# It is the digest of the matrix's Debian 13 rows.
IMAGE="debian@sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c"

# The two generations' dates: g2 is a day after g1, so that a client that
# moves from one to the other sees a newer Release, and both are in the past,
# so that apt never finds a Release "not valid yet".
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" bash /fixture/gen.sh --inside
fi

# ---------------------------------------------------------------- in the container

export DEBIAN_FRONTEND=noninteractive LC_ALL=C.UTF-8 TZ=UTC
apt-get -qq update >/dev/null
apt-get -qq install -y --no-install-recommends dpkg-dev apt-utils gnupg xz-utils >/dev/null

WORK=/work
rm -rf "$WORK"
mkdir -p "$WORK"
export GNUPGHOME="$WORK/gnupg"
mkdir -m 700 "$GNUPGHOME"

# gpg runs with its clock frozen at g1's date: the key's creation time and
# every signature's are then fixed, and ed25519 signatures are deterministic
# for a given key and text.
GPG=(gpg --batch --quiet --pinentry-mode loopback --passphrase '' --faked-system-time "${G1_EPOCH}!")
"${GPG[@]}" --quick-gen-key 'KissMirror test archive' ed25519 sign never

MAINT='KissMirror test archive <nobody@invalid>'

# stamp fixes the mtime of everything under a directory.
stamp() { find "$1" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +; }

# binary <out dir> <package> <version> <arch> <gen>: one .deb.
binary() {
  local out=$1 pkg=$2 ver=$3 arch=$4 gen=$5 root
  root="$WORK/build/${pkg}_${ver}_${arch}"
  rm -rf "$root"
  mkdir -p "$root/DEBIAN"
  if [ "$pkg" = km-hello ]; then
    mkdir -p "$root/usr/bin"
    cat >"$root/usr/bin/km-hello" <<EOF
#!/bin/sh
echo "KM-APT-OK $gen $arch data=\$(cat /usr/share/km-data/generation)"
EOF
    chmod 755 "$root/usr/bin/km-hello"
    local depends="Depends: km-data (= $ver)"
    local desc="prints KM-APT-OK and the archive generation it came from"
  else
    mkdir -p "$root/usr/share/km-data"
    echo "$gen" >"$root/usr/share/km-data/generation"
    local depends=""
    local desc="the architecture-independent data km-hello reads"
  fi
  {
    echo "Package: $pkg"
    echo "Source: km-hello"
    echo "Version: $ver"
    echo "Architecture: $arch"
    echo "Maintainer: $MAINT"
    [ -n "$depends" ] && echo "$depends"
    echo "Section: misc"
    echo "Priority: optional"
    echo "Description: KissMirror apt fixture: $desc"
    echo " A package of the KissMirror offline client matrix. It is a few bytes"
    echo " of shell and data, signed by a test key that nothing else trusts."
  } >"$root/DEBIAN/control"
  chmod -R go-w "$root"
  stamp "$root"
  mkdir -p "$out"
  dpkg-deb --root-owner-group -Zxz --build "$root" "$out/${pkg}_${ver}_${arch}.deb" >/dev/null
}

# source <out dir> <version> <gen>: the km-hello source package, .dsc and
# .tar.xz.
source_pkg() {
  local out=$1 ver=$2 gen=$3 dir
  dir="$WORK/src/km-hello-$ver"
  rm -rf "$dir"
  mkdir -p "$dir/debian/source"
  echo "3.0 (native)" >"$dir/debian/source/format"
  cat >"$dir/debian/control" <<EOF
Source: km-hello
Section: misc
Priority: optional
Maintainer: $MAINT
Standards-Version: 4.7.0

Package: km-hello
Architecture: amd64 arm64
Depends: km-data (= \${binary:Version})
Description: KissMirror apt fixture: prints KM-APT-OK
 A package of the KissMirror offline client matrix.

Package: km-data
Architecture: all
Description: KissMirror apt fixture: the data km-hello reads
 A package of the KissMirror offline client matrix.
EOF
  cat >"$dir/debian/changelog" <<EOF
km-hello ($ver) kmtest; urgency=medium

  * Generation $gen of the KissMirror test archive.

 -- $MAINT  $(date -u -R -d "@$SOURCE_DATE_EPOCH")
EOF
  printf '#!/usr/bin/make -f\n%%:\n\tdh $@\n' >"$dir/debian/rules"
  chmod 755 "$dir/debian/rules"
  echo "KM-APT-OK $gen" >"$dir/README"
  stamp "$dir"
  (cd "$WORK/src" && dpkg-source --build "km-hello-$ver" >/dev/null)
  mkdir -p "$out"
  mv "$WORK/src/km-hello_$ver.dsc" "$WORK/src/km-hello_$ver.tar.xz" "$out/"
}

# compress <file>: the .gz and .xz variants beside the plain one, as an
# archive publishes them.
compress() {
  gzip -9nkf "$1"
  xz -9kf "$1"
}

# byhash <dir>: a by-hash copy of every index file of one directory.
byhash() {
  local dir=$1 f hex
  mkdir -p "$dir/by-hash/SHA256"
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    hex=$(sha256sum "$f" | cut -d' ' -f1)
    cp "$f" "$dir/by-hash/SHA256/$hex"
  done
}

# release <archive root> <suite> <component>: Release, InRelease and
# Release.gpg of one suite, then the by-hash copies of its indexes. Release is
# written before the by-hash directories exist, so that it lists each index
# once, by its path.
release() {
  local root=$1 suite=$2 comp=$3 dists
  dists="$root/dists/$suite"
  apt-ftparchive \
    -o APT::FTPArchive::Release::Origin=KissMirror \
    -o "APT::FTPArchive::Release::Label=KissMirror test archive" \
    -o "APT::FTPArchive::Release::Suite=$suite" \
    -o "APT::FTPArchive::Release::Codename=$suite" \
    -o "APT::FTPArchive::Release::Date=$(date -u -R -d "@$SOURCE_DATE_EPOCH" | sed 's/+0000$/UTC/')" \
    -o "APT::FTPArchive::Release::Architectures=amd64 arm64" \
    -o "APT::FTPArchive::Release::Components=$comp" \
    -o "APT::FTPArchive::Release::Description=KissMirror offline client matrix, generation $GEN" \
    -o APT::FTPArchive::Release::Acquire-By-Hash=yes \
    -o APT::FTPArchive::Release::SHA1=false \
    -o APT::FTPArchive::Release::SHA512=false \
    release "$dists" >"$WORK/Release"
  mv "$WORK/Release" "$dists/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --clearsign -o "$dists/InRelease" "$dists/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --armor --detach-sign -o "$dists/Release.gpg" "$dists/Release"
  local d
  for d in "$dists/$comp"/*/; do
    byhash "${d%/}"
  done
}

# generation <gen> <version>: g<n>/std and g<n>/docker, indexes listing this
# generation's packages only.
generation() {
  GEN=$1
  local ver=$2 out="$WORK/out/$1" std docker arch suite
  std="$out/std"
  docker="$out/docker"

  local pool="$std/pool/main/k/km-hello"
  for arch in amd64 arm64; do
    binary "$pool" km-hello "$ver" "$arch" "$GEN"
  done
  binary "$pool" km-data "$ver" all "$GEN"
  source_pkg "$pool" "$ver" "$GEN"

  local dpool="$docker/dists/kmtest/pool/stable"
  for arch in amd64 arm64; do
    mkdir -p "$dpool/$arch"
    cp "$pool/km-hello_${ver}_$arch.deb" "$dpool/$arch/"
  done
  mkdir -p "$dpool/all"
  cp "$pool/km-data_${ver}_all.deb" "$dpool/all/"

  # The std layout: two suites over one pool, as NodeSource's nodistro and a
  # distribution's codename would be.
  for suite in kmtest nodistro; do
    for arch in amd64 arm64; do
      mkdir -p "$std/dists/$suite/main/binary-$arch"
      (cd "$std" && dpkg-scanpackages -a "$arch" pool 2>/dev/null) >"$std/dists/$suite/main/binary-$arch/Packages"
      compress "$std/dists/$suite/main/binary-$arch/Packages"
    done
    mkdir -p "$std/dists/$suite/main/source"
    (cd "$std" && dpkg-scansources pool 2>/dev/null) >"$std/dists/$suite/main/source/Sources"
    compress "$std/dists/$suite/main/source/Sources"
    release "$std" "$suite" main
  done

  # Docker's layout: the Filename fields name dists/kmtest/pool/stable/...
  for arch in amd64 arm64; do
    mkdir -p "$docker/dists/kmtest/stable/binary-$arch"
    (cd "$docker" && dpkg-scanpackages -a "$arch" dists/kmtest/pool/stable 2>/dev/null) \
      >"$docker/dists/kmtest/stable/binary-$arch/Packages"
    compress "$docker/dists/kmtest/stable/binary-$arch/Packages"
  done
  release "$docker" kmtest stable
}

export SOURCE_DATE_EPOCH=$G1_EPOCH
generation g1 1.0
export SOURCE_DATE_EPOCH=$G2_EPOCH
generation g2 1.1

# g2 as a push leaves it: the old package files are still in the pool and the
# old indexes are still reachable by hash, while the Release files and the
# indexes by path are g2's.
(cd "$WORK/out/g1" && find . -path '*/pool/*' -type f -o -path '*/by-hash/*' -type f) | while read -r f; do
  mkdir -p "$(dirname "$WORK/out/g2/$f")"
  cp -n "$WORK/out/g1/$f" "$WORK/out/g2/$f"
done

"${GPG[@]}" --armor --export 'KissMirror test archive' >"$WORK/out/test-key.asc"
"${GPG[@]}" --export 'KissMirror test archive' >"$WORK/out/test-key.gpg"

find "$WORK/out" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/g1 /fixture/g2 /fixture/test-key.asc /fixture/test-key.gpg
cp -a "$WORK/out/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/g1 /fixture/g2 /fixture/test-key.asc /fixture/test-key.gpg
echo "gen.sh: wrote $(find /fixture/g1 /fixture/g2 -type f | wc -l) files, $(du -sk /fixture/g1 /fixture/g2 | awk '{s+=$1} END {print s}') KiB"
```

Create `test/e2e/fixture/apt.go`:

```go
package fixture

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// APT is the fixture of the apt rows (apt spec §9.2): the signed archive
// committed under apt/, which gen.sh regenerates, served under every layout
// the apt presets use (spec §5.1), once per row family. It never reaches the
// network, and it counts every request so that a row can assert what a client
// made KissMirror ask for.
//
// A request path is /<family>/<rest>. The family comes first so that the rows
// that go through the same preset still count separately: each apt repo of the
// harness points its preset at <URL>/<family>/..., which UpstreamURL
// spells. <rest> is one of the layouts below, the archive root first and the
// path under it after, exactly as the real host has it:
//
//	debian/, debian-security/, ubuntu/, ubuntu-ports/   Debian and Ubuntu
//	linux/ubuntu/, linux/debian/                        Docker (packages under dists/<suite>/pool/)
//	ubuntu/<version>/prod/, debian/<version>/prod/,
//	repos/<name>/                                       Microsoft
//	pub/repos/apt/                                      PostgreSQL
//	node_<major>.x/                                     NodeSource (suite nodistro)
//	<owner>/<name>/ubuntu/                              a Launchpad PPA
//
// plus the key files of APTKeyPaths. Every archive has the suite kmtest; the
// common layout also has nodistro, NodeSource's only suite, over the same
// pool.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD: "no package file was fetched" is then a count of
// package paths, 404s included, since a mirror that asked for a file it could
// not get has still asked.
type APT struct {
	opts APTOptions

	mu      sync.Mutex
	gen     map[string]string // family -> APTGen1 or APTGen2
	corrupt map[string]bool   // family -> package files served altered
	counts  map[string]int

	srv *httptest.Server
}

// APTOptions configures an apt fixture.
type APTOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at APTGen1.
	Families []string
}

// The archive's generations, suites and components as gen.sh writes them.
const (
	// APTGen1 is the archive before a push: version 1.0 of every package.
	APTGen1 = "g1"
	// APTGen2 is the archive after a push: version 1.1, with 1.0's package
	// files and every by-hash object of g1 still in place, as Debian's
	// archive keeps them for a while.
	APTGen2 = "g2"

	// APTSuite is the suite of every layout.
	APTSuite = "kmtest"
	// APTNodistroSuite is NodeSource's suite, served by the common layout
	// beside APTSuite.
	APTNodistroSuite = "nodistro"
	// APTComponent is the component of the common layout; Docker's is
	// APTDockerComponent.
	APTComponent       = "main"
	APTDockerComponent = "stable"

	// APTPackage is the arch-specific package a row installs (amd64 and
	// arm64). Its command, of the same name, prints APTOutput(gen, arch);
	// it depends on km-data, which is Architecture: all. The source package
	// is km-hello too.
	APTPackage     = "km-hello"
	APTDataPackage = "km-data"
)

// APTVersion is the version of every package of a generation.
func APTVersion(gen string) string {
	if gen == APTGen2 {
		return "1.1"
	}
	return "1.0"
}

// APTOutput is what km-hello prints: what a row's stdout assertion looks
// for. The data part comes from km-data, so a client that mixed two
// generations shows it.
func APTOutput(gen, arch string) string {
	return "KM-APT-OK " + gen + " " + arch + " data=" + gen
}

// aptDates are the Date fields of the generations' Release files, which are
// also their Last-Modified: g2 is a day after g1.
var aptDates = map[string]time.Time{
	APTGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	APTGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed apt/g1 apt/g2 apt/test-key.asc apt/test-key.gpg
var aptFS embed.FS

// APTKey is the archive's public key, ASCII-armored: what a `signed-by` file
// named *.asc holds, and what every key path of the fixture serves.
func APTKey() []byte { return mustRead("apt/test-key.asc") }

// APTKeyring is the same key as a binary keyring: a `signed-by` file named
// *.gpg.
func APTKeyring() []byte { return mustRead("apt/test-key.gpg") }

func mustRead(name string) []byte {
	b, err := aptFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// APTKeyPaths are the key files of the third-party presets (apt spec §4.5),
// relative to the family: each serves APTKey.
var APTKeyPaths = []string{
	"linux/ubuntu/gpg",
	"linux/debian/gpg",
	"keys/microsoft.asc",
	"pub/repos/apt/ACCC4CF8.asc",
	"gpgkey/nodesource-repo.gpg.key",
}

// aptPresetRoots is where each apt preset's URL points, relative to a
// family: what the real host's URL has after the host.
var aptPresetRoots = map[string]string{
	"deb.debian.org":           "debian/",
	"deb.debian.org-security":  "debian-security/",
	"archive.ubuntu.com":       "ubuntu/",
	"security.ubuntu.com":      "ubuntu/",
	"ports.ubuntu.com":         "ubuntu-ports/",
	"download.docker.com":      "linux/",
	"packages.microsoft.com":   "",
	"apt.postgresql.org":       "pub/repos/apt/",
	"deb.nodesource.com":       "",
	"ppa.launchpadcontent.net": "",
}

// APTPresets are the apt presets the fixture stands in for, sorted.
func APTPresets() []string { return slices.Sorted(maps.Keys(aptPresetRoots)) }

// UpstreamURL is what an apt repo of the harness sets as its preset's url
// for one family: the fixture's base, the family, then the path the real
// preset URL has. The client-side path under the repo is then the real one:
// <mirror>/docker-ce/ubuntu, <mirror>/microsoft/ubuntu/24.04/prod,
// <mirror>/nodesource/node_22.x, <mirror>/ppa/<owner>/<name>/ubuntu.
func (a *APT) UpstreamURL(family, preset string) string {
	root, ok := aptPresetRoots[preset]
	if !ok {
		panic("fixture: no apt preset " + preset)
	}
	return a.URL() + "/" + family + "/" + root
}

// aptLayouts are the archive roots served, with the tree each one reads: the
// common layout (pool/ beside dists/) or Docker's (the pool under
// dists/<suite>/, component stable).
var aptLayouts = []struct {
	re      *regexp.Regexp
	variant string
}{
	{regexp.MustCompile(`^(debian|debian-security|ubuntu|ubuntu-ports)/$`), "std"},
	{regexp.MustCompile(`^linux/(ubuntu|debian)/$`), "docker"},
	{regexp.MustCompile(`^(ubuntu|debian)/[0-9][0-9.]*/prod/$`), "std"},
	{regexp.MustCompile(`^repos/[a-z0-9._-]+/$`), "std"},
	{regexp.MustCompile(`^pub/repos/apt/$`), "std"},
	{regexp.MustCompile(`^node_[0-9]+\.x/$`), "std"},
	{regexp.MustCompile(`^[a-z0-9._+-]+/[a-z0-9._+-]+/ubuntu/$`), "std"},
}

// aptSplit splits the path under a family into the tree it reads and the path
// in it: the archive root is everything before the first dists or pool
// segment, and must be one of aptLayouts.
func aptSplit(rest string) (variant, rel string, ok bool) {
	segs := strings.Split(rest, "/")
	for i, s := range segs {
		if s != "dists" && s != "pool" {
			continue
		}
		root := strings.Join(segs[:i], "/") + "/"
		rel = strings.Join(segs[i:], "/")
		if !fs.ValidPath(rel) {
			return "", "", false
		}
		for _, l := range aptLayouts {
			if l.re.MatchString(root) {
				return l.variant, rel, true
			}
		}
		return "", "", false
	}
	return "", "", false
}

// NewAPT builds an apt fixture without starting a listener.
func NewAPT(o APTOptions) *APT {
	a := &APT{opts: o, gen: map[string]string{}, corrupt: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		a.gen[f] = APTGen1
	}
	return a
}

// StartAPT runs an apt fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartAPT(t testing.TB, o APTOptions) *APT {
	t.Helper()
	a := NewAPT(o)
	a.srv = httptest.NewServer(a.Handler())
	t.Cleanup(a.Stop)
	return a
}

// URL is the fixture's base URL.
func (a *APT) URL() string {
	if a.srv == nil {
		return ""
	}
	return a.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (a *APT) Stop() {
	if a.srv != nil {
		a.srv.Close()
		a.srv = nil
	}
}

// SetGeneration moves a family's archive to another generation, every layout
// at once: an archive push (the apt-push row of spec §9.3).
func (a *APT) SetGeneration(family, gen string) error {
	if gen != APTGen1 && gen != APTGen2 {
		return fmt.Errorf("fixture: no apt generation %q", gen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.gen[family]; !ok {
		return fmt.Errorf("fixture: no apt family %q", family)
	}
	a.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (a *APT) Generation(family string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen[family]
}

// CorruptPackages makes a family's package files come out with their last
// byte altered, or whole again: a file changed upstream behind its index
// (acceptance criterion 5), which the mirror must refuse.
func (a *APT) CorruptPackages(family string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.corrupt[family] = on
}

// Snapshot is the request counter as it stands.
func (a *APT) Snapshot() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Counts(maps.Clone(a.counts))
}

// Handler is the fixture as an http.Handler.
func (a *APT) Handler() http.Handler { return http.HandlerFunc(a.serve) }

func (a *APT) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	family, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	a.mu.Lock()
	gen, known := a.gen[family]
	corrupt := a.corrupt[family]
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
	if slices.Contains(APTKeyPaths, rest) {
		w.Header().Set("Content-Type", "application/pgp-keys")
		http.ServeContent(w, r, "", aptDates[APTGen1], bytes.NewReader(APTKey()))
		return
	}
	variant, rel, ok := aptSplit(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := aptFS.ReadFile("apt/" + gen + "/" + variant + "/" + rel)
	if err != nil {
		// A directory is a read error too: the fixture lists nothing.
		http.NotFound(w, r)
		return
	}
	if corrupt && APTClass(rel) == APTClassPackage {
		body = bytes.Clone(body)
		body[len(body)-1] ^= 0xff
	}
	w.Header().Set("Content-Type", aptContentType(rel))
	// The ETag and Last-Modified make a revalidation of InRelease a 304
	// until the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", aptDates[gen], bytes.NewReader(body))
}

func aptContentType(p string) string {
	switch base := path.Base(p); {
	case base == "InRelease" || base == "Release":
		return "text/plain; charset=utf-8"
	case base == "Release.gpg":
		return "application/pgp-signature"
	case strings.HasSuffix(base, ".deb"):
		return "application/vnd.debian.binary-package"
	case strings.HasSuffix(base, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(base, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(base, ".dsc"):
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// The classes of apt spec §4.1, as the fixture counts them.
const (
	APTClassRelease = "release" // InRelease, Release, Release.gpg
	APTClassIndex   = "index"   // anything else under dists/<suite>/, by path or by hash
	APTClassPackage = "package" // .deb, .udeb, .ddeb, .dsc, .diff.gz, .tar.*
	APTClassOther   = "other"   // keys and the rest
)

// APTClass sorts a path — a request path, a key or a path under an archive
// root — into the class of apt spec §4.1 it belongs to.
func APTClass(p string) string {
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, ".deb"), strings.HasSuffix(base, ".udeb"), strings.HasSuffix(base, ".ddeb"),
		strings.HasSuffix(base, ".dsc"), strings.HasSuffix(base, ".diff.gz"), strings.Contains(base, ".tar."):
		return APTClassPackage
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if s != "dists" || i+2 >= len(segs) {
			continue
		}
		if i+3 == len(segs) && (base == "InRelease" || base == "Release" || base == "Release.gpg") {
			return APTClassRelease
		}
		return APTClassIndex
	}
	return APTClassOther
}

// aptFamilyClass totals a family's paths of one class; HEADs are left out,
// since only a GET transfers a file.
func (c Counts) aptFamilyClass(family, class string) int {
	prefix := "/" + family + "/"
	return c.Matching(func(p string) bool { return strings.HasPrefix(p, prefix) && APTClass(p) == class })
}

// APTPackages is how many package files a family was asked for.
func (c Counts) APTPackages(family string) int { return c.aptFamilyClass(family, APTClassPackage) }

// APTIndexes is how many index files, by path or by hash, a family was asked
// for.
func (c Counts) APTIndexes(family string) int { return c.aptFamilyClass(family, APTClassIndex) }

// APTReleases is how many InRelease, Release and Release.gpg requests a
// family answered, revalidations included.
func (c Counts) APTReleases(family string) int { return c.aptFamilyClass(family, APTClassRelease) }

// APTPackageRepeats is the most times one package file of a family was asked
// for: 1 is "every package file fetched from the upstream once".
func (c Counts) APTPackageRepeats(family string) int {
	prefix := "/" + family + "/"
	most := 0
	for p, n := range c {
		if strings.HasPrefix(p, prefix) && APTClass(p) == APTClassPackage && n > most {
			most = n
		}
	}
	return most
}

// APTExpect is what an apt row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi ones.
type APTExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"apt_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"apt_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"apt_package_repeats_max"`
	// IndexesMin is the least number of index files the row made the fixture
	// serve: apt-get update went through the mirror.
	IndexesMin int `yaml:"apt_indexes_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e APTExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.APTPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.APTPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.APTPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.Paths()))
		}
	}
	if n := total.APTIndexes(family); n < e.IndexesMin {
		out = append(out, fmt.Sprintf("the fixture served %d index files, want at least %d (%v)",
			n, e.IndexesMin, total.Paths()))
	}
	return out
}
```

Replace `test/e2e/fixture/oci.go`:

```go
package fixture

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Registry is the fixture of the oci rows (OCI spec §10): the pull side of the
// distribution API over generated images, with the modes the public
// registries have (Bearer tokens from a realm, Basic auth, blob downloads
// redirected to a CDN on another port, Docker Hub's rate-limit headers and
// its library/ namespace) and the slow or cut bodies the crash suite needs.
// It never reaches the network, and it counts every request so that a row can
// assert what a client made KissMirror ask for.
//
// Counts are keyed by request path for an answered GET, "HEAD <path>" for an
// answered HEAD, "401 <method> <path>" for a request refused for want of
// credentials, and "/token?scope=<scope>" for a token issued: "one upstream
// download per blob" is then one count per blob path, whatever the auth
// round trips around it.
type Registry struct {
	opts RegistryOptions

	mu      sync.Mutex
	repos   map[string]*ociRepo // by served name
	blobs   map[string]Content  // every blob of every repository, by digest
	counts  map[string]int
	tokens  map[string]string // token -> the scope it was issued for
	issued  int
	sawAuth bool
	mode    BodyMode
	release chan struct{}
	begun   chan string

	srv *httptest.Server
	cdn *httptest.Server
}

// RegistryOptions configures a registry fixture.
type RegistryOptions struct {
	// Families are the image sets served, each deterministic in its name.
	Families []string
	// LibraryPrefix serves the one-segment image of a family under
	// library/, like Docker Hub, and the bare name not at all: the mirror's
	// normalisation (OCI spec §4.2) is then what makes a bare name work.
	LibraryPrefix bool
	// DockerMediaTypes serves manifests, lists, configs and layers under the
	// Docker media types instead of the OCI ones. The blobs are the same bytes.
	DockerMediaTypes bool
	// Bearer answers every request without a valid token with a Bearer
	// challenge whose realm is this registry's /token (OCI spec §7.1).
	Bearer bool
	// Service is the challenge's service; "fixture" when empty.
	Service string
	// Username and Password, when set, are required as Basic credentials: on
	// /token in Bearer mode, which is how an account raises Docker Hub's
	// limit, and on every request otherwise, which is a private registry.
	Username, Password string
	// BlobRedirect answers a blob request with a 307 to a second server, the
	// "CDN", on another port, which serves the bytes and records whether it
	// was ever sent an Authorization header (OCI spec §7.2).
	BlobRedirect bool
	// RateLimit, when set, is sent on every manifest answer the way Docker
	// Hub sends it (OCI spec §7.3).
	RateLimit *RateLimit
}

// RateLimit is Docker Hub's pull budget as its headers state it.
type RateLimit struct{ Limit, Remaining int64 }

// BodyMode is how blob bodies are sent.
type BodyMode int

const (
	// BodyWhole sends every body whole: the normal case.
	BodyWhole BodyMode = iota
	// BodySlow sends the first half of a blob's body, flushes it, reports its
	// path on Begun and holds the rest until Release: every client of that
	// blob is then certainly in the middle of a download.
	BodySlow
	// BodyCut sends the first half of a blob's body and drops the
	// connection: a transfer that breaks.
	BodyCut
)

// ociRepo is one repository of the registry: its tags and everything it
// holds by digest.
type ociRepo struct {
	tags      map[string]string  // tag -> index digest
	manifests map[string]Content // indexes and platform manifests, by digest
	blobs     map[string]bool    // the digests of its blobs
	images    map[string]*Image  // index digest -> image
}

// ManifestPath, BlobPath and CDNPath are the request paths a count is kept
// under, so that a row asserts on them without spelling URLs itself.
func ManifestPath(name, ref string) string { return "/v2/" + name + "/manifests/" + ref }
func BlobPath(name, digest string) string  { return "/v2/" + name + "/blobs/" + digest }
func CDNPath(digest string) string         { return "/cdn/sha256/" + strings.TrimPrefix(digest, "sha256:") }

// HeadKey is the count of an answered HEAD of path.
func HeadKey(path string) string { return "HEAD " + path }

// UnauthorisedKey is the count of requests refused for want of credentials.
func UnauthorisedKey(method, path string) string { return "401 " + method + " " + path }

// Scope is the pull scope of a repository, as a Bearer challenge names it.
func Scope(name string) string { return "repository:" + name + ":pull" }

// TokenKey is the count of tokens issued for a scope.
func TokenKey(scope string) string { return "/token?scope=" + scope }

// NewRegistry builds a registry and its images without starting a listener.
func NewRegistry(o RegistryOptions) *Registry {
	if o.Service == "" {
		o.Service = "fixture"
	}
	r := &Registry{
		opts:    o,
		repos:   map[string]*ociRepo{},
		blobs:   map[string]Content{},
		counts:  map[string]int{},
		tokens:  map[string]string{},
		release: make(chan struct{}),
		begun:   make(chan string, 64),
	}
	mt := typesFor(o.DockerMediaTypes)
	for _, f := range o.Families {
		v1 := buildImage(f, appVariant(f, "1"), mt)
		v2 := buildImage(f, appVariant(f, "2"), mt)
		r.add(AppName(f), map[string]*Image{"latest": v1, "1.0": v1, "2.0": v2})
		r.add(BaseName(f), map[string]*Image{"latest": buildImage(f, baseVariant(f), mt)})
		r.add(r.SingleName(f), map[string]*Image{"latest": buildImage(f, singleVariant(f), mt)})
		r.add(DockerNamespaceName(f), map[string]*Image{"latest": v2})
	}
	return r
}

func (r *Registry) add(name string, tags map[string]*Image) {
	repo := &ociRepo{tags: map[string]string{}, manifests: map[string]Content{}, blobs: map[string]bool{},
		images: map[string]*Image{}}
	for tag, im := range tags {
		repo.tags[tag] = im.Index.Digest
		repo.images[im.Index.Digest] = im
		repo.manifests[im.Index.Digest] = im.Index
		for _, p := range im.Platforms {
			repo.manifests[p.Manifest.Digest] = p.Manifest
			for _, b := range p.Blobs() {
				repo.blobs[b.Digest] = true
				r.blobs[b.Digest] = b
			}
		}
	}
	r.repos[name] = repo
}

// StartRegistry runs a registry, and its CDN when blobs are redirected, on
// loopback listeners for the duration of the test. Only KissMirror talks to
// them, so loopback is enough.
func StartRegistry(t testing.TB, o RegistryOptions) *Registry {
	t.Helper()
	r := NewRegistry(o)
	r.srv = httptest.NewServer(r.Handler())
	if o.BlobRedirect {
		r.cdn = httptest.NewServer(http.HandlerFunc(r.serveCDN))
	}
	t.Cleanup(r.Stop)
	return r
}

// URL is the registry's base URL, what an upstream entry points at.
func (r *Registry) URL() string {
	if r.srv == nil {
		return ""
	}
	return r.srv.URL
}

// CDNURL is the base URL blob redirects lead to, empty without BlobRedirect.
func (r *Registry) CDNURL() string {
	if r.cdn == nil {
		return ""
	}
	return r.cdn.URL
}

// Stop closes the listeners. The counts stay readable afterwards. A held
// body is let go first, so that closing the server does not wait on it.
func (r *Registry) Stop() {
	r.Release()
	if r.srv != nil {
		r.srv.Close()
		r.srv = nil
	}
	if r.cdn != nil {
		r.cdn.Close()
		r.cdn = nil
	}
}

// SingleName is the name the one-segment image of a family is served under.
func (r *Registry) SingleName(family string) string {
	if r.opts.LibraryPrefix {
		return "library/" + family
	}
	return family
}

// Image is what a reference of a repository resolves to now: a tag, which
// MoveTag may have moved, or an index digest. Nil when there is none.
func (r *Registry) Image(name, ref string) *Image {
	r.mu.Lock()
	defer r.mu.Unlock()
	repo := r.repos[name]
	if repo == nil {
		return nil
	}
	if d, ok := repo.tags[ref]; ok {
		ref = d
	}
	return repo.images[ref]
}

// MoveTag points a tag at another index of the same repository, which is how
// a registry publishes a new version under an old tag (OCI spec §6.3).
func (r *Registry) MoveTag(name, tag, digest string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	repo := r.repos[name]
	if repo == nil {
		return fmt.Errorf("fixture: no repository %q", name)
	}
	if repo.images[digest] == nil {
		return fmt.Errorf("fixture: %s holds no index %s", name, digest)
	}
	repo.tags[tag] = digest
	return nil
}

// Snapshot is the request counter as it stands.
func (r *Registry) Snapshot() Counts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Counts(maps.Clone(r.counts))
}

// CDNSawAuth reports whether the CDN was ever sent an Authorization header,
// which the mirror must drop on a blob redirect (OCI spec §7.2).
func (r *Registry) CDNSawAuth() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sawAuth
}

// SetBodyMode changes how blob bodies are sent from now on.
func (r *Registry) SetBodyMode(m BodyMode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = m
	if m == BodySlow {
		select {
		case <-r.release:
			r.release = make(chan struct{})
		default:
		}
	}
}

// Begun delivers the path of every slow body once its first half is out.
func (r *Registry) Begun() <-chan string { return r.begun }

// Release lets every held body finish and sends whole bodies from then on.
func (r *Registry) Release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = BodyWhole
	select {
	case <-r.release:
	default:
		close(r.release)
	}
}

func (r *Registry) count(key string) {
	r.mu.Lock()
	r.counts[key]++
	r.mu.Unlock()
}

// Handler is the registry as an http.Handler.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(r.serve)
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	path := req.URL.Path
	if path == "/token" {
		r.serveToken(w, req)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		registryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the fixture serves pulls only", nil)
		return
	}
	if path == "/v2/" || path == "/v2" {
		if !r.authorised(w, req, "") {
			return
		}
		r.countAnswer(req)
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}\n"))
		return
	}
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, kind, ref := splitRoute(rest)
	if name == "" {
		registryError(w, http.StatusNotFound, "NAME_INVALID", "not a distribution API path", nil)
		return
	}
	if !r.authorised(w, req, name) {
		return
	}
	r.countAnswer(req)
	r.mu.Lock()
	repo := r.repos[name]
	r.mu.Unlock()
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if repo == nil {
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry", map[string]string{"name": name})
		return
	}
	switch kind {
	case "manifests":
		r.serveManifest(w, req, repo, ref)
	case "blobs":
		r.serveBlob(w, req, name, repo, ref)
	case "tags":
		r.serveTags(w, name, repo)
	default:
		registryError(w, http.StatusNotFound, "UNSUPPORTED", "the fixture has no "+kind, nil)
	}
}

// splitRoute cuts "<name>/manifests/<ref>", "<name>/blobs/<digest>" and
// "<name>/tags/list" at the last marker, since a name may itself hold a
// segment called "manifests".
func splitRoute(rest string) (name, kind, ref string) {
	if n, ok := strings.CutSuffix(rest, "/tags/list"); ok {
		return n, "tags", ""
	}
	for _, marker := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, marker); i > 0 && i+len(marker) < len(rest) {
			return rest[:i], strings.Trim(marker, "/"), rest[i+len(marker):]
		}
	}
	return "", "", ""
}

// countAnswer records a request that is about to be answered.
func (r *Registry) countAnswer(req *http.Request) {
	if req.Method == http.MethodHead {
		r.count(HeadKey(req.URL.Path))
		return
	}
	r.count(req.URL.Path)
}

// authorised applies the registry's auth mode to a request for name ("" for
// /v2/ itself) and answers the 401 when it fails.
func (r *Registry) authorised(w http.ResponseWriter, req *http.Request, name string) bool {
	o := r.opts
	switch {
	case o.Bearer:
		if tok, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok {
			r.mu.Lock()
			scope, known := r.tokens[tok]
			r.mu.Unlock()
			if known && (name == "" || scope == Scope(name)) {
				return true
			}
		}
		challenge := fmt.Sprintf(`Bearer realm="%s/token",service="%s"`, r.URL(), o.Service)
		if name != "" {
			challenge += fmt.Sprintf(`,scope="%s"`, Scope(name))
		}
		w.Header().Set("WWW-Authenticate", challenge)
	case o.Username != "":
		if r.basicOK(req) {
			return true
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	default:
		return true
	}
	r.count(UnauthorisedKey(req.Method, req.URL.Path))
	registryError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
	return false
}

func (r *Registry) basicOK(req *http.Request) bool {
	user, pass, ok := req.BasicAuth()
	return ok && subtle.ConstantTimeCompare([]byte(user), []byte(r.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(r.opts.Password)) == 1
}

// serveToken is the token endpoint of the Docker registry's token protocol:
// one token per request, good for the scope asked and for five minutes.
func (r *Registry) serveToken(w http.ResponseWriter, req *http.Request) {
	if !r.opts.Bearer {
		http.NotFound(w, req)
		return
	}
	if r.opts.Username != "" && !r.basicOK(req) {
		r.count(UnauthorisedKey(req.Method, req.URL.Path))
		w.Header().Set("WWW-Authenticate", `Basic realm="fixture token"`)
		registryError(w, http.StatusUnauthorized, "UNAUTHORIZED", "the token realm needs the account", nil)
		return
	}
	scope := strings.Join(req.URL.Query()["scope"], " ")
	r.mu.Lock()
	r.issued++
	tok := fmt.Sprintf("fixture-token-%d", r.issued)
	r.tokens[tok] = scope
	r.counts[TokenKey(scope)]++
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(mustJSON(map[string]any{
		"token": tok, "access_token": tok, "expires_in": 300, "issued_at": fixtureCreated,
	}))
}

func (r *Registry) serveManifest(w http.ResponseWriter, req *http.Request, repo *ociRepo, ref string) {
	r.mu.Lock()
	digest := ref
	if d, ok := repo.tags[ref]; ok {
		digest = d
	}
	m, ok := repo.manifests[digest]
	r.mu.Unlock()
	if !ok {
		registryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown", map[string]string{"tag": ref})
		return
	}
	if rl := r.opts.RateLimit; rl != nil {
		w.Header().Set("RateLimit-Limit", fmt.Sprintf("%d;w=21600", rl.Limit))
		w.Header().Set("RateLimit-Remaining", fmt.Sprintf("%d;w=21600", rl.Remaining))
		w.Header().Set("Docker-RateLimit-Source", "127.0.0.1")
	}
	w.Header().Set("Content-Type", m.MediaType)
	w.Header().Set("Docker-Content-Digest", m.Digest)
	w.Header().Set("ETag", `"`+m.Digest+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(len(m.Bytes)))
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		w.Write(m.Bytes)
	}
}

func (r *Registry) serveBlob(w http.ResponseWriter, req *http.Request, name string, repo *ociRepo, digest string) {
	r.mu.Lock()
	known := repo.blobs[digest]
	b := r.blobs[digest]
	r.mu.Unlock()
	if !known {
		registryError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob unknown to registry", map[string]string{"digest": digest})
		return
	}
	if r.cdn != nil {
		// A signed, expiring URL on another host, as registries hand out:
		// the query is what a mirror must never log.
		loc := fmt.Sprintf("%s%s?expires=1767225600&signature=%s", r.cdn.URL, CDNPath(digest), b.Hex()[:16])
		http.Redirect(w, req, loc, http.StatusTemporaryRedirect)
		return
	}
	r.sendBlob(w, req, b)
}

// serveCDN is the second host: the bytes of any blob by digest, and a record
// of every Authorization header it was sent.
func (r *Registry) serveCDN(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	if req.Header.Get("Authorization") != "" {
		r.sawAuth = true
	}
	r.mu.Unlock()
	r.countAnswer(req)
	hex, ok := strings.CutPrefix(req.URL.Path, "/cdn/sha256/")
	r.mu.Lock()
	b, known := r.blobs["sha256:"+hex]
	r.mu.Unlock()
	if !ok || !known {
		http.NotFound(w, req)
		return
	}
	r.sendBlob(w, req, b)
}

// sendBlob answers a blob in the current body mode. A HEAD and a Range are
// always answered whole by ServeContent: the crash rows hold or cut full
// downloads, which is what a fill is.
func (r *Registry) sendBlob(w http.ResponseWriter, req *http.Request, b Content) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", b.Digest)
	w.Header().Set("ETag", `"`+b.Digest+`"`)
	r.mu.Lock()
	mode, release := r.mode, r.release
	r.mu.Unlock()
	if mode == BodyWhole || req.Method == http.MethodHead || req.Header.Get("Range") != "" {
		http.ServeContent(w, req, "", wheelEpoch, bytes.NewReader(b.Bytes))
		return
	}
	half := len(b.Bytes) / 2
	w.Header().Set("Content-Length", fmt.Sprint(len(b.Bytes)))
	w.WriteHeader(http.StatusOK)
	w.Write(b.Bytes[:half])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if mode == BodyCut {
		panic(http.ErrAbortHandler)
	}
	select {
	case r.begun <- req.URL.Path:
	default:
	}
	select {
	case <-release:
		w.Write(b.Bytes[half:])
	case <-req.Context().Done():
	}
}

func (r *Registry) serveTags(w http.ResponseWriter, name string, repo *ociRepo) {
	r.mu.Lock()
	tags := slices.Collect(maps.Keys(repo.tags))
	r.mu.Unlock()
	sort.Strings(tags)
	w.Header().Set("Content-Type", "application/json")
	w.Write(mustJSON(struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}{name, tags}))
}

// registryError is the error document of the distribution spec, which some
// clients print as the reason of a failed pull.
func registryError(w http.ResponseWriter, status int, code, message string, detail any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{
		"code": code, "message": message, "detail": detail,
	}}})
}
```

Replace `test/e2e/fixture/oci_image.go`:

```go
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// The images the registry fixture serves (OCI spec §10): generated, small and
// deterministic per family, so that rows running at the same time never share
// a blob and a digest a row learns is the same on every run.
//
// A family is an image set: <family>/app, an index for linux/amd64 and
// linux/arm64 whose platform manifests each have a config and three layers,
// layer 1 identical on both platforms; <family>/base, whose layer 1 is app's
// layer 1, which is the dedup across images of §8; the one-segment <family>,
// app's own content under a name that Docker Hub would spell
// library/<family>; and docker/<family>, an image of Docker Hub's own docker/
// namespace (docker/dockerfile is one), whose first segment is the default
// repo's name. Its content is app's second version, so that a mirror that
// took "docker" for its repo and served <family> instead is caught.

// The media types of the two families a registry may speak. Docker Hub still
// serves most images with the Docker ones; the OCI ones are what every newer
// build tool writes. The matrix runs one registry of each.
const (
	MediaOCIIndex    = "application/vnd.oci.image.index.v1+json"
	MediaOCIManifest = "application/vnd.oci.image.manifest.v1+json"
	MediaOCIConfig   = "application/vnd.oci.image.config.v1+json"
	MediaOCILayer    = "application/vnd.oci.image.layer.v1.tar+gzip"

	MediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	MediaDockerConfig   = "application/vnd.docker.container.image.v1+json"
	MediaDockerLayer    = "application/vnd.docker.image.rootfs.diff.tar.gzip"
)

// Platforms are the platforms every generated image carries, in index order.
// Both are there so that a pull works on whichever host runs the matrix, and
// so that the multi-platform rows have a platform the host does not run.
var Platforms = []string{"linux/amd64", "linux/arm64"}

// Content is one thing a registry serves by digest: a manifest, an index, a
// config or a layer.
type Content struct {
	Digest    string // sha256:<hex>
	MediaType string
	Bytes     []byte
}

// Hex is the digest without its algorithm, as the store names a blob.
func (c Content) Hex() string { return strings.TrimPrefix(c.Digest, "sha256:") }

// PlatformImage is one platform's manifest and the blobs it names.
type PlatformImage struct {
	Platform string // os/arch
	Manifest Content
	Config   Content
	Layers   []Content
}

// Blobs are the platform's config and layers, config first.
func (p *PlatformImage) Blobs() []Content { return append([]Content{p.Config}, p.Layers...) }

// Image is an index and its platforms.
type Image struct {
	Index     Content
	Platforms []*PlatformImage
}

// Platform returns the image of one platform, or nil.
func (im *Image) Platform(platform string) *PlatformImage {
	for _, p := range im.Platforms {
		if p.Platform == platform {
			return p
		}
	}
	return nil
}

// Blobs are every distinct blob of every platform, in index order.
func (im *Image) Blobs() []Content {
	var out []Content
	seen := map[string]bool{}
	for _, p := range im.Platforms {
		for _, b := range p.Blobs() {
			if !seen[b.Digest] {
				seen[b.Digest] = true
				out = append(out, b)
			}
		}
	}
	return out
}

// AppName and BaseName are the two two-segment images of a family, and
// DockerNamespaceName its image of Docker Hub's docker/ namespace.
func AppName(family string) string             { return family + "/app" }
func BaseName(family string) string            { return family + "/base" }
func DockerNamespaceName(family string) string { return "docker/" + family }

// mediaTypes is one family of media types.
type mediaTypes struct{ index, manifest, config, layer string }

func typesFor(docker bool) mediaTypes {
	if docker {
		return mediaTypes{MediaDockerList, MediaDockerManifest, MediaDockerConfig, MediaDockerLayer}
	}
	return mediaTypes{MediaOCIIndex, MediaOCIManifest, MediaOCIConfig, MediaOCILayer}
}

// layerSpec is what one layer holds: a text file saying what it is, and some
// incompressible bytes so that a body is long enough to be cut or held in
// the middle by the crash rows.
type layerSpec struct {
	family, label string
}

// variant is one version of an image: which layers each platform has.
type variant struct {
	image   string // "app", "base" or "single"
	version string // "1", "2": a moved tag points at another version
	layers  func(arch string) []layerSpec
}

func appVariant(family, version string) variant {
	return variant{image: "app", version: version, layers: func(arch string) []layerSpec {
		return []layerSpec{
			{family, "shared"},
			{family, "app-" + arch},
			{family, "app-" + arch + "-v" + version},
		}
	}}
}

// singleVariant is the one-segment image: app 1.0's layers under a config
// of its own, so that its config, platform manifests and index are its own
// digests. A daemon that pulled app first then holds none of them and must
// fetch each under the one-segment name, whatever it kept of app.
func singleVariant(family string) variant {
	v := appVariant(family, "1")
	v.image = "single"
	return v
}

func baseVariant(family string) variant {
	return variant{image: "base", version: "1", layers: func(arch string) []layerSpec {
		return []layerSpec{{family, "shared"}, {family, "base-" + arch}}
	}}
}

// buildImage makes an index and its platforms for one variant.
func buildImage(family string, v variant, mt mediaTypes) *Image {
	im := &Image{}
	type descriptor struct {
		MediaType string            `json:"mediaType"`
		Digest    string            `json:"digest"`
		Size      int               `json:"size"`
		Platform  map[string]string `json:"platform,omitempty"`
	}
	var entries []descriptor
	for _, platform := range Platforms {
		os, arch, _ := strings.Cut(platform, "/")
		p := &PlatformImage{Platform: platform}
		var diffIDs []string
		for _, spec := range v.layers(arch) {
			layer, diffID := buildLayer(spec)
			p.Layers = append(p.Layers, content(mt.layer, layer))
			diffIDs = append(diffIDs, diffID)
		}
		p.Config = content(mt.config, buildConfig(family, v, os, arch, diffIDs))
		layers := make([]descriptor, 0, len(p.Layers))
		for _, l := range p.Layers {
			layers = append(layers, descriptor{MediaType: l.MediaType, Digest: l.Digest, Size: len(l.Bytes)})
		}
		p.Manifest = content(mt.manifest, mustJSON(struct {
			SchemaVersion int          `json:"schemaVersion"`
			MediaType     string       `json:"mediaType"`
			Config        descriptor   `json:"config"`
			Layers        []descriptor `json:"layers"`
		}{2, mt.manifest, descriptor{MediaType: mt.config, Digest: p.Config.Digest, Size: len(p.Config.Bytes)}, layers}))
		im.Platforms = append(im.Platforms, p)
		entries = append(entries, descriptor{
			MediaType: mt.manifest, Digest: p.Manifest.Digest, Size: len(p.Manifest.Bytes),
			Platform: map[string]string{"os": os, "architecture": arch},
		})
	}
	im.Index = content(mt.index, mustJSON(struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []descriptor `json:"manifests"`
	}{2, mt.index, entries}))
	return im
}

// buildConfig is a minimal image configuration: what dockerd, containerd and
// the builders read before they accept an image, and nothing more.
func buildConfig(family string, v variant, os, arch string, diffIDs []string) []byte {
	type history struct {
		Created   string `json:"created"`
		CreatedBy string `json:"created_by"`
	}
	hist := make([]history, 0, len(diffIDs))
	for i := range diffIDs {
		hist = append(hist, history{fixtureCreated, fmt.Sprintf("kissmirror fixture: layer %d", i+1)})
	}
	return mustJSON(struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Created      string `json:"created"`
		Config       struct {
			Env    []string          `json:"Env"`
			Cmd    []string          `json:"Cmd"`
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
		RootFS struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
		History []history `json:"history"`
	}{
		Architecture: arch, OS: os, Created: fixtureCreated,
		Config: struct {
			Env    []string          `json:"Env"`
			Cmd    []string          `json:"Cmd"`
			Labels map[string]string `json:"Labels"`
		}{
			Env: []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
			Cmd: []string{"/km/" + family + "/shared.txt"},
			Labels: map[string]string{
				"org.kissmirror.fixture.family":  family,
				"org.kissmirror.fixture.image":   v.image,
				"org.kissmirror.fixture.version": v.version,
			},
		},
		RootFS: struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		}{"layers", diffIDs},
		History: hist,
	})
}

// fixtureCreated is the creation date of every image, the wheels' epoch: two
// runs produce the same bytes.
var fixtureCreated = wheelEpoch.Format("2006-01-02T15:04:05Z")

// layerNoise is how many incompressible bytes a layer carries. Enough that a
// held body is held in the middle of something, small enough that the matrix
// moves kilobytes.
const layerNoise = 16 << 10

// buildLayer makes a gzipped tar of a text file and some noise under
// km/<family>/, and returns it with its diff_id, the digest of the tar
// itself. Every header field that could vary between runs is fixed.
func buildLayer(s layerSpec) ([]byte, string) {
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	dir := func(name string) {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, ModTime: wheelEpoch, Format: tar.FormatPAX})
	}
	file := func(name string, body []byte) {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body)),
			ModTime: wheelEpoch, Format: tar.FormatPAX})
		tw.Write(body)
	}
	dir("km/")
	dir("km/" + s.family + "/")
	file("km/"+s.family+"/"+s.label+".txt", []byte(fmt.Sprintf("KissMirror fixture layer %q of family %q\n", s.label, s.family)))
	file("km/"+s.family+"/"+s.label+".bin", noise(s.family+"/"+s.label, layerNoise))
	tw.Close()
	diff := sha256.Sum256(tarball.Bytes())

	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	zw.ModTime = wheelEpoch
	zw.Write(tarball.Bytes())
	zw.Close()
	return gz.Bytes(), "sha256:" + hex.EncodeToString(diff[:])
}

// noise is n bytes that no compressor shrinks, the same for the same seed.
func noise(seed string, n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	block := sha256.Sum256([]byte(seed))
	for len(out) < n {
		out = append(out, block[:]...)
		block = sha256.Sum256(block[:])
	}
	return out[:n]
}

func content(mediaType string, b []byte) Content {
	sum := sha256.Sum256(b)
	return Content{Digest: "sha256:" + hex.EncodeToString(sum[:]), MediaType: mediaType, Bytes: b}
}

// mustJSON encodes a document whose shape is fixed here, so that an error
// can only be a programming mistake.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("fixture: %v", err))
	}
	return b
}
```

Create `test/e2e/apt_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apt rows of apt spec §9.3. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `apt_preset:` names and
// that preset's URL pointed at the row's family on the apt fixture: the
// guides are rendered for the real host (deb.debian.org, archive.ubuntu.com,
// download.docker.com...), so the sed of a distribution guide is under test,
// and a row counts only what its own client made the fixture serve.
//
// A row writes a sources file that names the real host with the suite
// kmtest and `Signed-By` the fixture's key, which the harness puts at
// aptKeyFile, then runs the guide's snippets verbatim. A third-party guide
// takes its suite from /etc/os-release, so its rows switch the suite to
// kmtest after the snippet.

// aptKeyFile is where the prelude of an apt row puts the fixture archive's
// public key, ASCII-armored: what the rows' own sources files name in
// Signed-By.
const aptKeyFile = "/etc/apt/keyrings/km-test.asc"

// aptDefaultTTL keeps an apt row's release files fresh for the length of a
// row, like the other formats' pages: only the push row revalidates.
const aptDefaultTTL = "10m"

func (r *Row) normaliseAPT() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.APTPresets(), r.APTPreset) {
		return fmt.Errorf("apt_preset %q is not one of %v", r.APTPreset, fixture.APTPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	if r.APTTTL == "" {
		r.APTTTL = aptDefaultTTL
	}
	if _, err := time.ParseDuration(r.APTTTL); err != nil {
		return fmt.Errorf("apt_ttl: %w", err)
	}
	switch r.APTGeneration {
	case "", fixture.APTGen1, fixture.APTGen2:
	default:
		return fmt.Errorf("apt_generation %q is not %s or %s", r.APTGeneration, fixture.APTGen1, fixture.APTGen2)
	}
	if r.APTGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("apt_generation moves the archive after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// aptRows are the apt rows of the matrix, and aptFamilies their families.
func aptRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "apt" {
			out = append(out, r)
		}
	}
	return out
}

func aptFamilies(rows []*Row) []string {
	var out []string
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// aptConfig is the repos: entries of the apt rows, appended to the
// instance's configuration: one repo per row, each with its preset pointed
// at the row's family on the fixture. Every apt repo is listed here
// explicitly: none is built in.
func (in *instance) aptConfig() string {
	var b strings.Builder
	for _, r := range in.aptRows {
		fmt.Fprintf(&b, "  %s:\n    format: apt\n    upstreams:\n      - preset: %s\n        url: %q\n        ttl: %s\n",
			r.Repo, r.APTPreset, in.apt.UpstreamURL(r.Family, r.APTPreset), r.APTTTL)
	}
	return b.String()
}

// aptPush is the archive push of the apt-push row: the family moves to the
// row's generation, every layout at once. The row's repo has a ttl of 0s,
// so the next apt-get update revalidates InRelease and sees it.
func (in *instance) aptPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.apt.SetGeneration(r.Family, r.APTGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the apt fixture moved %s to %s: an archive push", r.Family, r.APTGeneration)
}

// aptPrelude puts the fixture archive's key where the rows' sources files
// name it.
func aptPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", aptKeyFile[:strings.LastIndexByte(aptKeyFile, '/')])
	heredoc(b, aptKeyFile, string(fixture.APTKey()))
	fmt.Fprintf(b, "chmod a+r %s\n", aptKeyFile)
}

// assertAPT checks what an apt row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertAPT(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.APTExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// insertAfterFrom puts a build row's own lines after the first FROM line of
// the snippet's Dockerfile.
func insertAfterFrom(t *testing.T, dockerfile, lines string) string {
	t.Helper()
	if lines == "" {
		return dockerfile
	}
	var out []string
	done := false
	for _, l := range strings.Split(dockerfile, "\n") {
		out = append(out, l)
		if !done && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(l)), "FROM ") {
			out = append(out, strings.TrimRight(lines, "\n"))
			done = true
		}
	}
	if !done {
		t.Fatal("the Dockerfile snippet has no FROM line to insert after")
	}
	return strings.Join(out, "\n")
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
// one raw repo. builtin_repos is off, so nothing here can reach the real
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
		in.registries["1"].URL(), in.registries["2"].URL(), registryUser, registryEnv) + in.npmRepoConfig() + in.aptConfig()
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

Create `test/live/apt_test.go`:

```go
//go:build live

package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/apt"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The apt case of the live suite (apt spec §10, acceptance criterion 3): a
// real apt-get update, and a real package fetched, through each of the ten
// apt repos, with the real keys, and no package download redirected to
// another host (§5.1: the presets have no file_hosts, and this is where a
// host that starts redirecting shows).
//
// The apt repos are catalogue entries that exist only when a configuration
// lists them, so this case runs the binary with a configuration of its own,
// the ten repos listed with their presets, on ports of its own. The
// clients run the guides' own snippets (internal/format/apt/guides),
// rendered for this instance as a user reads them.
//
// What the security archives serve changes with every advisory, so their
// repos are asserted through apt-get update (InRelease and the indexes, by
// hash) rather than through a package; every other repo gives a package.
// The Ubuntu case adds the architecture the host is not, so that one
// container reaches the archive (amd64) and the ports archive (arm64)
// whatever the host is: `apt-get download` of a foreign package needs no
// emulation.

// aptRepoNames are the ten repos of apt spec §5.1, each with its preset.
var aptRepoNames = []struct{ repo, preset string }{
	{"debian", "deb.debian.org"},
	{"debian-security", "deb.debian.org-security"},
	{"ubuntu", "archive.ubuntu.com"},
	{"ubuntu-security", "security.ubuntu.com"},
	{"ubuntu-ports", "ports.ubuntu.com"},
	{"docker-ce", "download.docker.com"},
	{"microsoft", "packages.microsoft.com"},
	{"postgresql", "apt.postgresql.org"},
	{"nodesource", "deb.nodesource.com"},
	{"ppa", "ppa.launchpadcontent.net"},
}

// aptPPA is the Launchpad PPA of the ppa repo's case: long-lived, busy, and
// built for amd64 and arm64.
const aptPPA = "deadsnakes/ppa"

// aptCase is one container: the guide snippet it runs, rendered for its
// repo, and the script around it.
type aptCase struct {
	name    string
	row     string // the matrix row whose image the case runs
	repo    string // the repo whose guide it runs
	env     string
	snippet string
	extra   []string // docker run -e, besides DEBIAN_FRONTEND
	before  string   // what runs before the snippet
	after   string   // what runs after it
	// repos are the repos the case reaches: each must hold what it fetched.
	repos []string
}

// fetchSmallest is the end of a third-party case: every architecture the
// repo's lists name, the smallest package of them downloaded, verified by
// apt against the index it came from.
const fetchSmallest = `apt-get update
mkdir -p /tmp/dl && chmod 777 /tmp/dl && cd /tmp/dl
# The lists may be kept compressed (the images' docker-gzip-indexes):
# apt-helper reads them either way.
pkg=$(/usr/lib/apt/apt-helper cat-file /var/lib/apt/lists/*_{{REPO}}_*_Packages* | awk '
  /^Package:/ {p=$2} /^Architecture:/ {a=$2}
  /^Size:/ {if (min == "" || $2+0 < min) {min=$2+0; best=(a == "all" ? p : p ":" a)}}
  END {print best}')
echo "KM-PACKAGE=$pkg"
apt-get download "$pkg"
ls ./*.deb
`

func aptCases() []aptCase {
	other := "amd64"
	if runtime.GOARCH == "amd64" {
		other = "arm64"
	}
	third := func(name, env, extraSetup string, extra ...string) aptCase {
		return aptCase{
			name: name, row: "apt-microsoft", repo: name, env: env, snippet: env + ".sources", extra: extra,
			before: "rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*\ndpkg --add-architecture " + other + "\n" + extraSetup,
			after:  strings.ReplaceAll(fetchSmallest, "{{REPO}}", name),
			repos:  []string{name},
		}
	}
	return []aptCase{
		{
			name: "debian", row: "apt-debian13", repo: "debian", env: "debian", snippet: "debian.sources",
			after: "apt-get install -y --no-install-recommends hello\nhello\n",
			repos: []string{"debian", "debian-security"},
		},
		{
			// The image's own sources name the archive of its architecture
			// only; this file names both, each for its own.
			name: "ubuntu", row: "apt-ubuntu2404", repo: "ubuntu", env: "ubuntu", snippet: "ubuntu.sources",
			before: `dpkg --add-architecture ` + other + `
cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_EOF'
Types: deb
URIs: http://archive.ubuntu.com/ubuntu/
Suites: noble noble-updates
Components: main
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://security.ubuntu.com/ubuntu/
Suites: noble-security
Components: main
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://ports.ubuntu.com/ubuntu-ports/
Suites: noble noble-updates noble-security
Components: main
Architectures: arm64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
KM_EOF
`,
			after: "apt-get install -y --no-install-recommends hello\nhello\n" +
				"mkdir -p /tmp/dl && chmod 777 /tmp/dl && cd /tmp/dl\napt-get download hello:" + other + "\nls ./*.deb\n",
			repos: []string{"ubuntu", "ubuntu-security", "ubuntu-ports"},
		},
		third("docker-ce", "docker-ce", ""),
		third("microsoft", "microsoft", ""),
		third("postgresql", "postgresql", ""),
		third("nodesource", "nodesource", ""),
		third("ppa", "ppa", "", "PPA="+aptPPA),
	}
}

func TestLiveAPT(t *testing.T) {
	requireDocker(t)
	requireAPTHosts(t)
	cfgPath, cfg := aptConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	reg := guides.New()
	for _, tpl := range apt.Templates() {
		reg.Add(config.FormatAPT, tpl)
	}
	fingerprint := ppaFingerprint(t, aptPPA)

	for _, c := range aptCases() {
		t.Run(c.name, func(t *testing.T) {
			snip, err := reg.Snippet(c.env, c.snippet, guides.DataForHost(in.host, cfg.Repo(c.repo), ""))
			if err != nil {
				t.Fatal(err)
			}
			extra := c.extra
			if c.name == "ppa" {
				extra = append(extra, "FINGERPRINT="+fingerprint)
			}
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			script := "set -e\n" + c.before +
				"cat > /tmp/km-snippet <<'KM_SNIPPET'\n" + snip.Body + "\nKM_SNIPPET\n" +
				"sh -e /tmp/km-snippet\n" + c.after + "echo KM-OK\n"
			out := in.aptRun(t, ref, script, extra)
			t.Logf("%s", tail(out, 15))
			for _, repo := range c.repos {
				in.assertAPTRepo(t, cfg.Repo(repo))
			}
		})
	}
}

// aptConfig writes the configuration of the apt case: the ten repos,
// listed with their presets, and nothing else.
func aptConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nbuiltin_repos: false\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range aptRepoNames {
		fmt.Fprintf(&b, "  %s:\n    format: apt\n    upstreams: [{ preset: %s }]\n", r.repo, r.preset)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the apt case's configuration: %v", err)
	}
	return path, cfg
}

// aptRun runs one case's script in a fresh container of the image.
func (in *instance) aptRun(t *testing.T, ref, script string, env []string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	for _, e := range append([]string{"DEBIAN_FRONTEND=noninteractive"}, env...) {
		args = append(args, "-e", e)
	}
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
	for _, bad := range []string{"Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("apt said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertAPTRepo checks what the mirror holds for a repo after its case: an
// InRelease at least, and for every package file it stored, the upstream's
// own answer to that file, asked with redirects not followed. A redirect
// is what the presets were chosen without file_hosts for (§5.1): the mirror
// would refuse the other host, so a host that starts redirecting fails
// here with its name, not in production.
func (in *instance) assertAPTRepo(t *testing.T, repo *config.Repo) {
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
	var releases, packages int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/InRelease"):
			releases++
		case strings.HasSuffix(o.Key, ".deb"):
			packages++
			u := repo.Upstreams[0].URL + o.Key
			resp, err := noRedirect.Head(u)
			if err != nil {
				t.Errorf("HEAD %s: %v", u, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				t.Errorf("%s redirects its package downloads (%d to %s): the preset needs file_hosts",
					u, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
	}
	if releases == 0 {
		t.Errorf("%s holds no InRelease: apt-get update did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if !strings.HasSuffix(repo.Name, "-security") && packages == 0 {
		t.Errorf("%s holds no package file: the case fetched nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d InRelease, %d package files, none redirected", repo.Name, len(res.Objects), releases, packages)
}

// ppaFingerprint asks Launchpad for a PPA's signing key fingerprint, which
// the ppa guide takes as FINGERPRINT.
func ppaFingerprint(t *testing.T, ppa string) string {
	t.Helper()
	owner, name, _ := strings.Cut(ppa, "/")
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get("https://api.launchpad.net/devel/~" + owner + "/+archive/ubuntu/" + name)
	if err != nil {
		t.Fatalf("Launchpad: %v", err)
	}
	defer resp.Body.Close()
	var archive struct {
		Fingerprint string `json:"signing_key_fingerprint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&archive); err != nil || archive.Fingerprint == "" {
		t.Fatalf("Launchpad gave no fingerprint for %s (%d): %v", ppa, resp.StatusCode, err)
	}
	return archive.Fingerprint
}

// requireAPTHosts skips the case when the archives cannot be reached.
func requireAPTHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{"https://deb.debian.org/debian/dists/stable/InRelease", "http://archive.ubuntu.com/ubuntu/dists/noble/InRelease"} {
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
	admin   string // 127.0.0.1:port of the admin listener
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
	args := []string{"--data", data}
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

	return launch(t, bin, args...)
}

// launch runs `serve` with args and waits for /_health: start's binary with
// no configuration file (or with its listeners moved), or a case of its own
// with one (the apt case).
func launch(t *testing.T, bin string, args ...string) *instance {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, append(append([]string{"serve"}, args...), "--allow-case-insensitive-fs")...)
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
		listened = make(chan [2]string, 1)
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
			var rec struct{ Msg, Addr, Admin string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				select {
				case listened <- [2]string{rec.Addr, rec.Admin}:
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
	case addrs := <-listened:
		_, port, err := net.SplitHostPort(addrs[0])
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", addrs[0], err)
		}
		in.addr = "127.0.0.1:" + port
		if _, adminPort, err := net.SplitHostPort(addrs[1]); err == nil {
			in.admin = "127.0.0.1:" + adminPort
		}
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
	t.Logf("kissmirror on %s (%s); containers reach it at %s", in.addr, strings.Join(args, " "), in.host)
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

Unpack `test/e2e/fixture/apt/` (164 files, the output of `gen.sh` that the tests were run against; `gen.sh` makes a new signing key on every run, so run the block, not the script):

```bash
base64 -d <<'ARCHIVE' | tar -xzf - -C test/e2e/fixture/apt/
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
ZFVnbNavuDTvvuX+dW1mZhxVeXFG13t38fAD+kXVeRcOjcyc7z7ydhFF03u9V7rrPw3eMXHrYd+s
YZe7zxX3m2lV1jkgaNo2RH9Cb4eu9y57dDE5xmy9cu+Iofw1UHm1yuj1vStInwcKNUvVlOojl9Y1
nl7ALe466oo4FIsc+vxMA/u7GyobZL3xbs8u77+5icr4oswJCY5Hwg3rcLW9xfnL7hZP7d3S2JRb
c73E0IGz9TQcfsLs0kuVrrVlehUdSi2KjTmNxWCFbGUmLLbPNoPgyAzPnsFZLbZPvz7iYpPqK+qJ
S2MvDlaxcHIbdV/ds2Bjm372z+P7m9s+0B4zReoONG9wM61NwFrRVMPRS2KX18xcqxLQZKnOnOij
08rf3Gp/3/eKllfBeo20lXE5ZXbPxqaPMpP3PZjbcHhZelfOjEvYOrbr9Zd26zZkWLBs0JD+qGd5
506VJ4BuYW8ch8RKRKIZZ9aGV0709BSpTGl0qJlIVOb34o4Q8/3t2u+x/nfVn77MBfc5+A/hEIz+
++//fMhYBfwX8F/AfwH//1X4/6UxH59j/4Fw+L9Q/+nfgP+C/Uew/wj2HwH//7j6zxdGGH6O/18p
/2MC/gv+f8H/L/j/Bf+/4P8X/P8/zP/zZaWf/o7/52Pxf7Dg/xf4v8D/hbx/P4L/C9n+BP4v8P+v
Uvrpb8V/gDD8+/gPof7j97f/TjkNtCq7+7qtImyRbdir/CVV6Y3TDxeMbew21L/8MKERfUvS+7Tj
gBFXtFqSRbkTuoX1ecBlJ9zdaFays+UBauMCwsFn1QR63ZwH6T9H6G51nTjy+jUXxwqpxq1jOgU3
OhY0Llnjs/iu+8i/kwA+ILrj+Iiiygfrz96ac+XW0DlLbz2dZZI3PVN6O4nZ1LtC+kxyOXpAk+2r
e3LLrnbRN9xw1dHXy0k2K81zX9ta5yl6KTZ3mCnT8SUxB8JW51Y75Y9v5qrpMd3bzkPNmpz5qMuS
9uUeNmeQzbs2u9Wme69K25Xv5VZ3Cs1t1Wut/fb5qIFvL1f57VXtJ4flH3w2r83pF8FTPO+Z37uB
TLgIvC5fk7AweMyAwRbxiy72MK0dYngxz8C/weZyk/tbchpe8V4QOPWal4aqWYfmPqUXD2u3uJ34
MuJRVZG/YbOwa7ufmeRdGJJ3jxyVklx1OD7YaVOhdN60y36l5+aPODfwYVb24PbMlU0nus4vUNG+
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
BAA=
ARCHIVE
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live,crash,bench ./test/... && go test -count=1 ./test/e2e/fixture/ && make build && go test -tags e2e -count=1 -run 'TestE2E/rows/apt-|TestMatrixRunsEverySnippet' ./test/e2e/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. 15 apt rows pass and the two edge rows are skipped (about 25 s on a warm machine); `make e2e-quick` and `make e2e` pass. `make e2e-edge` runs the edge rows. The live case needs the internet: `go test -tags live -run TestLiveAPT ./test/live/` (about 20 s).

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e/apt_test.go test/e2e/e2e_test.go test/e2e/fixture/apt test/e2e/fixture/apt.go test/e2e/fixture/apt_test.go test/e2e/fixture/oci.go test/e2e/fixture/oci_image.go test/e2e/fixture/oci_test.go test/e2e/instance_test.go test/e2e/matrix.yaml test/e2e/matrix_test.go test/e2e/oci_test.go test/e2e/rows_test.go test/live/apt_test.go test/live/live_test.go
git commit -m "test(apt): signed fixture archive and server, seventeen matrix rows, the live case over the ten repos; distinct single-name OCI fixture image"
```

---

## Rebase onto Plan G (done) and the defaults step (its own)

The branch was rebased onto `7985ec3` after Plan G merged. What changed in the rebase:

| Where | Change |
|---|---|
| `internal/format/apt/paths.go` `engineHash` | returns `"sha256:" + hex`: Plan G's `FileRequest.Resolve` gives `"<algo>:<hex>"`; every apt `Resolve` goes through it |
| `internal/cache/open.go` | `OpenFile` builds its fill as Plan G's `serveFile` does (the hash read by `parseHash`, `Meta.Verified` recorded by the fill); an unreadable hash fetches nothing (`TestOpenFileUnreadableHash`) |
| `internal/config/resolve.go` | the format check lists pypi, raw, oci, npm and apt; `file_hosts` is allowed on pypi, npm and apt; `defaultTTL` has both entries |
| `internal/format/format.go`, `cmd/kissmirror` | `Deps` carries Plan G's `Trusted` and this plan's `Config`; both formats registered |
| `test/e2e`, `test/live`, `Makefile` | npm's rows, fixture and fuzz targets beside apt's; apt's `tier: edge` (`KISSMIRROR_E2E_TIER=edge`) and npm's edge column (`KISSMIRROR_E2E_EDGE=1`) coexist |

The defaults-first-run step, which lands after this plan, moves the built-in repos to `catalogue:`; it adds the ten apt entries below and drops `builtin_repos: false` from `test/live/apt_test.go` and the e2e instance configuration.

The catalogue entries and their notes:

```yaml
  debian:          { format: apt, note: "Debian packages, every architecture", upstreams: [{ preset: deb.debian.org }] }
  debian-security: { format: apt, note: "Debian security updates; list it with debian", upstreams: [{ preset: deb.debian.org-security }] }
  ubuntu:          { format: apt, note: "Ubuntu on amd64 and i386: release, updates, backports", upstreams: [{ preset: archive.ubuntu.com }] }
  ubuntu-security: { format: apt, note: "Ubuntu security updates on amd64 and i386; list it with ubuntu", upstreams: [{ preset: security.ubuntu.com }] }
  ubuntu-ports:    { format: apt, note: "Ubuntu on arm64 and other non-x86 hosts, security included", upstreams: [{ preset: ports.ubuntu.com }] }
  docker-ce:       { format: apt, note: "Docker Engine packages for Debian and Ubuntu", upstreams: [{ preset: download.docker.com }] }
  microsoft:       { format: apt, note: "Microsoft packages: .NET, PowerShell, VS Code, Azure CLI", upstreams: [{ preset: packages.microsoft.com }] }
  postgresql:      { format: apt, note: "PostgreSQL's own packages (PGDG) for Debian and Ubuntu", upstreams: [{ preset: apt.postgresql.org }] }
  nodesource:      { format: apt, note: "Node.js packages from NodeSource", upstreams: [{ preset: deb.nodesource.com }] }
  ppa:             { format: apt, note: "any Launchpad PPA, as /ppa/<owner>/<name>/ubuntu", upstreams: [{ preset: ppa.launchpadcontent.net }] }
```

## Amendments, rulings and deferred minors

The spec amendments are written in the spec's §15. The review's findings and what became of them:

| Finding | Ruling |
|---|---|
| F1 Critical: a bare directory URL was stored as a raw object at the parent key of the archive, making every later fill beneath it fail | Fixed in two rounds: `<root>dists`, `<root>dists/<suite>`, non-package paths under `pool`, then (re-review) any other-class path whose last segment has no `.`, such as a repo root, and the same rule in the no-SHA256 fallback (Task 3 `classify`, Task 5 `TestDirectoriesAreListings`) |
| F2: `.tar.*` indexes under `dists/<suite>/` (dep11 icons, installer images) were classified as packages and proxied | Fixed: package class inside a suite only under `pool/` |
| F3: the `unlisted` event per path flooded the 50-entry event ring | Fixed: once per repo per start, naming the first path |
| F4: SHA512 by-hash names (packages.microsoft.com) failed across a push | Fixed: the registry keeps two generations per suite; the re-review found concurrent notes of a new generation dropped the previous one and `InRelease`/`Release` of one push took both slots: a generation is now identified by its parsed table and re-checked under the lock |
| F2 regression (re-review): a `.deb` under `dists/` outside `pool/` answered 404 | Fixed: a package name the table does not list goes to the package path |
| F5: by-hash objects were labelled `text/plain` | Fixed: the type of the path that names the hex, else `application/octet-stream` |
| F6: `_all` lookups read an index no client asked for | Fixed: candidates ordered by cost |
| F7: the deny list matches the request path for index files; a by-hash name offers the hex only | Recorded (spec §15) |
| F8: `apt.index_cache` counts entry bytes, RSS is 2–3×; a huge index was parsed whole | Fixed: parsing stops at the budget; documented |
| F9: `apt-push` switches between two containers | Recorded; the window is `TestAClientGetsTheIndexItsInReleaseNamed` |
| F10: `HEAD`/`Range` on an unheld package file are relayed | Recorded (engine rule) |
| F11: guide texts (Microsoft on releases without `VERSION_ID`, `apt.check` exit status) | Fixed; the per-repo guide index trimming is deferred |
| dockerd-mirror quick-tier flake (pre-existing, made likelier by the added rows) | Fixed in the OCI fixture: the single-name image has digests of its own |

## Execution rulings (from the ledger)

| Where | Ruling | Cost if wrong |
|---|---|---|
| Task 3 review | Bound the index parser rather than accept the risk: a `Sources` stanza keeps 256 files, text is capped at 16 × `apt.index_cache` (1 MiB floor) and treated as the budget | a few dozen lines |
| Task 3, round 1 re-review | A framing guard in front of `ulikunitz/xz` was bypassable (the library does not consume declared LZMA chunk sizes exactly) and it allocated a dictionary per block: replaced by `github.com/xi2/xz`, which enforces the ceiling and the chunk sizes itself | a dependency swap |
| Task 3, round 2 re-review | `xi2/xz` kept filter state per block: first a compressed-versus-text guard (1 MiB), which stops empty blocks | CPU on hostile input |
| Task 3, round 3 re-review | Blocks carrying a little text each still held ≈22× their size: `xi2/xz` vendored as `internal/xz` with a two-line patch reusing filter state per block; the external dependency dropped (`go.mod` unchanged over main); the guard kept | ≈4,000 lines of public-domain code owned by the project, unmaintained upstream since 2017 |
| Task 5 review | Rank candidates across an upstream's suites; pass through a directory of a suite without release files; package names for flat repositories (the deny list matched them otherwise); no `Release` fallback after replaced `InRelease` rounds | one fix round |
| Final review F1 | A lookup never fetches an index no client was served; installer indexes only for `.udeb`; a bounded negative cache per path until a suite changes; the served set evicted in order (live: an unlisted request went from 18 s and 140 MB of indexes to 1.7 s and none) | none known |
| Final review F4, F6, F8, F2 | Deny by package name on the untabled branch; directories of a tabled suite pass through; guide wording; a pitfall naming `kissmirror admin purge` for republished files | none |
| Final review F3 | Deferred: retrying a by-hash 404 by plain path needs an engine change and contradicts §4.3; packages.microsoft.com serves both SHA256 and SHA512 by-hash names | an upstream with SHA512-only by-hash would 404 index fills |
| Final review F5, F7 | Deferred: release `max-age` is the full ttl (apt ignores it); the OCI fixture change is named in the merge description | none for apt clients |

Deferred minors, for a later cycle:

- A repo root whose last segment has a dot (NodeSource's `node_22.x`), asked without its trailing slash, is still stored as an other-class object and makes the fills beneath it fail until an operator purges it; the complete fix is an engine rule: never store a response the upstream reached by redirecting to `<path>/`.

- Every apt guide is listed under every apt repo (8 environments × N repos); an `AppliesTo` hook in `internal/guides` would trim the index.
- `apt-push` cannot switch the fixture inside one container run; the harness has no mid-run hook.
- pdiff patches asked by plain path answer 404 (apt falls back to the full index); indexes published only as bz2, lzma or zstd are not read, so their packages are proxied.
- The fixture has no `Valid-Until`, so the §4.6 event is covered by unit tests only.
- `kissmirror config check --config <file>` is refused (the path is positional); pre-existing, not apt's.
