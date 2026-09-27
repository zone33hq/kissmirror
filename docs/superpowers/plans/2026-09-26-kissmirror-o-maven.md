# KissMirror Plan O — Maven Pull-Through Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 8 of KissMirror: Maven (3.9 and 4), Gradle (8 and 9) and sbt, in CI jobs and Dockerfiles, fetch dependencies and plugins through the mirror from Maven Central, Google's Maven repository and the Gradle Plugin Portal; an artifact is fetched once, verified against the checksum its upstream publishes beside it, and served from disk after; a team leaving Nexus changes the mirror URL and nothing else.

**Architecture:** A new format, `internal/format/maven`, parses each path against the Maven 2 layout and sorts it into listing, metadata, computed metadata checksum, artifact checksum, snapshot, artifact or other. `maven-metadata.xml` is a revalidated page whose checksum files the mirror computes from the bytes it holds (streamed through a new engine call, `cache.(*Page).Open`), so the pair never disagrees. An artifact miss first obtains its `.sha256`, else its `.sha1`, as an immutable file through the engine, then fills the artifact with the engine's existing hash check. A bounded memory of upstream 404s spares repeated probes without ever letting an artifact go unverified. Pins match group paths (`com/acme/*`), which keeps private groups away from Central; Maven 4's prefix filter and Gradle's settings plugins are handled explicitly.

**Tech Stack:** Go 1.26; no new module dependency. The fixture repository is built by `gen.sh` with `mvn deploy:deploy-file` and Gradle in pinned containers (Maven 3.9.16 on JDK 17, Gradle 8.14.5), with small stand-in plugins compiled from `src/`; its output is committed.

**Spec:** `docs/superpowers/specs/2026-09-26-kissmirror-maven-design.md`, with its §12 (the amendments made by the drafting, the integration against real clients and the review, authoritative where the sections above it differ). It extends the step-1 spec, the OCI spec (aliases, the Nexus drop-in), the defaults spec (the catalogue), and follows the npm spec's shape (revalidated documents, immutable verified files).

**Base and landing:** drafted against `c85a259` (main with Plan K, auth) in parallel with Plan N (RPM), then rebased onto Plan N's final draft, and re-verified task by task on `main` at `175f238` once Plan N had merged (its `matrix.yaml` block is `main`'s, with the Plan N final review's Fedora rows, plus the maven rows): **execute this plan on main with Plan N**. Its shared files (the format list and `file_hosts` message in `resolve.go`, `defaults.yaml`, the goldens, the e2e harness, `matrix.yaml`, the Makefile) carry both formats, rpm first.

**How this plan was made:** as Plans B to N: the code was written and tested first in a scratch copy, by two drafting agents in parallel (the format and its configuration, run against the real upstreams with real Maven 3.9 and 4, Gradle 8 and 9, sbt and Docker builds; the fixture, the harness, the matrix rows and the live case), merged, integrated by a third against the real clients of the matrix, reviewed whole by Opus with probes (a Critical path to an unverified store through the 404 memory, Maven 4's prefix filter bypassing a pinned company group, Gradle settings plugins bypassing the mirror, all reproduced with real clients and fixed with tests and rows that fail without the fix), re-reviewed on the fixes and fixed once more, rebased onto Plan N, verified task by task on a clean copy of Plan N's draft (each task's tests fail before its code and pass after; the end state equals the draft), race-run on macOS and on Linux as root and as uid 1000, and only then assembled: every code block below is a tested file, byte for byte, and the fixture repository is one base64 block of the tested files.

**How it was executed:** subagent-driven on the branch `worktree-plan-o-maven` from `main` at `175f238` (Plan N merged): Haiku implementers transcribed each task byte for byte, Opus (Tasks 1, 4) and Sonnet (Tasks 2, 3, 5) reviewers gated each task, and an Opus final review probed the branch with the race detector, fuzzing, the live case and the real binary. Task 1's review wrote the engine's same-copy check once (the stored page's read is built on its stream); the final review reproduced a race in which a nearly full disk let a tampered artifact be stored without a hash (286 of 3000 with two upstreams), now closed: a checksum file that cannot be kept means "checksum unavailable" and the artifact is proxied, never stored (0 of 3000). This document was re-assembled from the branch afterwards, so its blocks are the executed code, verified again task by task.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. No new module dependency.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/cache` or `internal/format/maven` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests.**
- **Nothing unverified is stored** (maven spec §2, §4.3, §12): an artifact whose upstream publishes a checksum is stored only when it matches that `.sha256` or `.sha1`; the 404 memory never decides that an artifact goes unverified; an artifact with no checksum at all is stored after a length check with one event per repo.
- **What must agree is computed**: `maven-metadata.xml`'s and `.meta/prefixes.txt`'s checksum files are digests of the bytes the mirror holds, never fetched, never stored; a checksum or signature file is served from the upstream that serves its artifact.
- **Every read of upstream data and every set an anonymous request can grow is bounded**: checksum files read 4 KiB at most, computed checksums only for files up to 64 MiB and stopped when the client leaves, the 404 memory an LRU of 16384 entries honoured for `not_found_ttl`, events once per repo.
- **Private groups never reach Central**: pins and the deny list match paths (and listings with a trailing `/`); `.meta/prefixes.txt` is not served on a repo with several upstreams or any pin.
- **Listings are never stored**, including directory names the layout does not fit (`31.1-jre`, `6.0.0.Final`).
- **Read-only.** Any method other than `GET` and `HEAD` answers 405 with `Allow: GET, HEAD`.
- Errors are prefixed with the package name (`maven: …`); comments say why, in full sentences, with spec references (`maven spec §x`); English; no em-dashes.
- Commit after every task with a conventional-commit message.
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. YAML, templates, goldens and Java sources follow the same rule. The fixture repository is unpacked from its block, never regenerated.

## Review Focus

- **A checksum file asked for before its version is published** (an anonymous client can do it on purpose): when the version appears, its artifact is still verified; a tampered artifact is refused and nothing is stored. Pinned by `TestRememberedChecksum404IsAskedAgain` and `TestMissingChecksumBesideAHeldArtifactIsRemembered` (Task 4) and the tamper check (Task 5).
- **A company group pinned before Central** (`names: ["com/acme/*"]`), with Maven 4's prefix filter and with paths spelled `com/acme`, `com/acme/`, `com/acme.sha1`: resolved through the company upstream, never asked of Central. Pinned by `TestPrefixesOfOneUpstreamOnly`, `TestPinnedGroupListings` (Task 4) and the `maven-private` and `maven-4-private` rows (Task 5).
- **A `gradle init` project whose settings file applies a settings plugin**: resolved through the mirror's portal, with the build's own plugin repositories kept in order. Pinned by `TestInitScript` (Task 3) and the `gradle-settings-plugin` row (Task 5).
- **Metadata and its checksum fetched across an upstream publish**: the pair agrees, whatever the size of the file and whether the client stays. Pinned by `TestPrefixesChecksumsAreComputed`, `TestMetadataChecksumOfALargeFile`, `TestStreamSumStopsWithTheRequest` (Task 4) and `TestPageOpen` (Task 1).
- **Directory names Central answers with a redirect to a listing** (`31.1-jre`, `javax.inject`): passed through, never stored at the parent key of every artifact below them. Pinned by the layout tests (Task 4).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/cache/page_test.go                              (replaced) Task 1
internal/cache/page.go                                   (replaced) Task 1
internal/cache/result.go                                 (replaced) Task 1
internal/config/maven_test.go                            Task 2
internal/config/apt_test.go                              (replaced) Task 2
internal/config/catalogue_test.go                        (replaced) Task 2
internal/config/oci_test.go                              (replaced) Task 2
internal/config/resolve_test.go                          (replaced) Task 2
internal/config/starter_test.go                          (replaced) Task 2
cmd/kissmirror/init_cmd_test.go                          (replaced) Task 2
cmd/kissmirror/testdata/init.golden                      (replaced) Task 2
cmd/kissmirror/testdata/presets.golden                   (replaced) Task 2
internal/config/config.go                                (replaced) Task 2
internal/config/resolve.go                               (replaced) Task 2
internal/config/defaults.yaml                            (replaced) Task 2
internal/format/maven/guides_test.go                     Task 3
internal/format/maven/guides.go                          Task 3
internal/format/maven/guides/common.tmpl                 Task 3
internal/format/maven/guides/dockerfile.tmpl             Task 3
internal/format/maven/guides/gradle.tmpl                 Task 3
internal/format/maven/guides/maven.tmpl                  Task 3
internal/format/maven/guides/nexus.tmpl                  Task 3
internal/format/maven/guides/private.tmpl                Task 3
internal/format/maven/guides/sbt.tmpl                    Task 3
internal/format/maven/harness_test.go                    Task 4
internal/format/maven/layout_test.go                     Task 4
internal/format/maven/checksum_test.go                   Task 4
internal/format/maven/absent_test.go                     Task 4
internal/format/maven/handler_test.go                    Task 4
internal/format/maven/sendfile_test.go                   Task 4
internal/format/maven/names_test.go                      Task 4
internal/format/maven/fuzz_test.go                       Task 4
internal/format/maven/lowdisk_test.go                    Task 4
cmd/kissmirror/maven_cmd_test.go                         Task 4
cmd/kissmirror/serve_maven_test.go                       Task 4
internal/format/maven/layout.go                          Task 4
internal/format/maven/checksum.go                        Task 4
internal/format/maven/absent.go                          Task 4
internal/format/maven/package.go                         Task 4
internal/format/maven/events.go                          Task 4
internal/format/maven/maven.go                           Task 4
internal/format/maven/handler.go                         Task 4
cmd/kissmirror/formats.go                                (replaced) Task 4
cmd/kissmirror/config_cmd.go                             (replaced) Task 4
cmd/kissmirror/serve_cmd.go                              (replaced) Task 4
test/e2e/fixture/maven_test.go                           Task 5
test/e2e/fixture/maven/gen.sh                            Task 5
test/e2e/fixture/maven/src/gradle-settings/SettingsPlugin.java Task 5
test/e2e/fixture/maven/src/gradle/HelloPlugin.java       Task 5
test/e2e/fixture/maven/src/maven/GetMojo.java            Task 5
test/e2e/fixture/maven/src/maven/RunMojo.java            Task 5
test/e2e/fixture/maven.go                                Task 5
test/e2e/maven_test.go                                   Task 5
test/e2e/auth_test.go                                    (replaced) Task 5
test/e2e/e2e_test.go                                     (replaced) Task 5
test/e2e/instance_test.go                                (replaced) Task 5
test/e2e/matrix.yaml                                     (replaced) Task 5
test/e2e/matrix_test.go                                  (replaced) Task 5
test/e2e/oci_test.go                                     (replaced) Task 5
test/e2e/rows_test.go                                    (replaced) Task 5
test/live/maven_test.go                                  Task 5
Makefile                                                 (replaced) Task 5
test/e2e/fixture/maven/{g1,g2,tampered}                  Task 5
```

---

### Task 1: Engine: a held page opened as a stream

One addition to the cache engine (maven spec §12, §4.2): `(*Page).Open` returns the page's bytes as a stream, from the store for a held page (with the same same-copy check as its body, and no in-memory bound) or from memory for a page just fetched. The maven format computes the checksum files of `maven-metadata.xml` and `.meta/prefixes.txt` over it, so a digest covers the whole held copy without buffering it per request. Nothing else in the engine changes.

**Files:**
- Replace: `internal/cache/page.go`
- Replace: `internal/cache/result.go`
- Test: `internal/cache/page_test.go` (replace)

**Interfaces:**
- Consumes: `Page` and its fields in `page.go`, `result.go`; `store.Object`.
- Produces: `func (p *Page) Open() (io.ReadCloser, error)`.

- [ ] **Step 1: Write the failing tests**

Replace `internal/cache/page_test.go`:

```go
package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

func pageRequest(g *rig, project string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: project, Key: "simple/" + project + "/page", Kind: store.KindPage, Package: project,
		URL: func(up *config.Upstream) string { return up.URL + "simple/" + project + "/" },
	}
}

var acceptJSON = http.Header{"Accept": {"application/vnd.pypi.simple.v1+json"}}

// body is the page's body, which must be there. It is only called from the
// test's own goroutine; a concurrent caller reads Body itself and hands the
// error back.
func body(t *testing.T, p *Page) string {
	t.Helper()
	b, err := p.Body()
	if err != nil {
		t.Fatalf("the body of the page: %v", err)
	}
	return string(b)
}

func TestPageLifecycle(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", `{"v":1}`)
	q := pageRequest(g, "requests")

	p, err := g.eng.Page(ctx, q, acceptJSON)
	if err != nil || body(t, p) != `{"v":1}` || p.Result != Miss || p.Upstream.Name != "up" || p.Meta.Kind != store.KindPage || !p.Asked {
		t.Fatalf("%+v, %v", p, err)
	}
	if up.lastRequest().Header.Get("Accept") != acceptJSON.Get("Accept") {
		t.Error("the format's Accept header must reach the upstream")
	}
	if !g.held(rawID("up", "simple/requests/page")) {
		t.Fatal("the page must be stored, as the upstream sent it")
	}
	p, _ = g.eng.Page(ctx, q, acceptJSON)
	if p.Result != Hit || p.Asked || up.hitsOf("/simple/requests/") != 1 {
		t.Fatalf("fresh: %s, asked=%v, after %d requests", p.Result, p.Asked, up.hitsOf("/simple/requests/"))
	}
	if body(t, p) != `{"v":1}` {
		t.Fatal("a held page reads its body from the store when it is asked for")
	}

	g.advance(2 * time.Hour)
	if p, _ = g.eng.Page(ctx, q, acceptJSON); p.Result != Hit || body(t, p) != `{"v":1}` || !p.Asked || up.hitsOf("/simple/requests/") != 2 {
		t.Fatalf("a 304 is a hit: %s", p.Result)
	}
	up.serve("/simple/requests/", `{"v":2}`)
	g.advance(2 * time.Hour)
	if p, _ = g.eng.Page(ctx, q, acceptJSON); p.Result != Miss || body(t, p) != `{"v":2}` {
		t.Fatalf("a new version: %s %s", p.Result, body(t, p))
	}

	up.setDown(true)
	g.advance(2 * time.Hour)
	if p, err = g.eng.Page(ctx, q, acceptJSON); err != nil || p.Result != Stale || body(t, p) != `{"v":2}` {
		t.Fatalf("upstream down: %+v, %v", p, err)
	}
	if _, err = g.eng.Page(ctx, pageRequest(g, "never-seen"), acceptJSON); !errors.Is(err, ErrUpstream) {
		t.Fatalf("nothing held, nothing known: %v", err)
	}
}

// A held page is not read until its body is asked for: the rendered-page
// cache of a format is keyed on Meta and usually needs no bytes at all.
func TestAHeldPageIsNotReadUntilItsBodyIsAsked(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || p.Result != Hit {
		t.Fatalf("%+v, %v", p, err)
	}
	// The copy goes before anybody asks for the bytes: Meta is still there,
	// and Body says what happened instead of pretending.
	if err := g.eng.Delete(ctx, rawID("up", "simple/requests/page")); err != nil {
		t.Fatal(err)
	}
	if p.Meta == nil || p.Meta.Size != int64(len("the page")) {
		t.Fatalf("meta %+v", p.Meta)
	}
	if _, err := p.Body(); err == nil {
		t.Error("a copy that went away must not read as an empty page")
	}
}

// A Page describes one version of one copy. If the copy is replaced between
// the lookup and the read — which any lookup that gets a 200 in between does
// — Body says so instead of handing back bytes whose size, digest and
// fetch time its Meta does not describe.
func TestAReplacedCopyIsNotReadUnderTheOldMeta(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil) // a hit, whose bytes nobody has asked for yet
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	up.serve("/simple/requests/", "version two")
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil)
	if err != nil || second.Result != Miss {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("the older page read %v, where the copy it describes is gone", err)
	}
	if first.Meta.Size != int64(len("version one")) {
		t.Error("the older page still describes the version it was looked up at")
	}
	if body(t, second) != "version two" {
		t.Error("the page looked up after the change reads the new bytes")
	}
}

// A 304 only moves CheckedAt, and that is enough: sameCopy is what the engine
// means by "the same version" everywhere else, and a page whose Meta is a
// revalidation behind looks itself up again — one Stat, since the copy is
// held.
func TestAConfirmedCopyAlsoReplacesAnOlderPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil)
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil) // a 304: the upstream confirms the copy
	if err != nil || second.Result != Hit || !second.Asked {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("a copy whose CheckedAt moved is not the copy the older page describes: %v", err)
	}
	if body(t, second) != "the page" {
		t.Error("the page looked up after the 304 reads its body")
	}
}

// Every caller of a flight that ended in a 304 is handed a page it can read:
// the leader's Meta and a follower's are both a revalidation behind the store
// once confirm moved CheckedAt, so the sidecar is read again for all of them.
func TestEveryCallerOfA304ReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.advance(2 * time.Hour)
	// The upstream holds its 304 until every caller has joined the flight.
	release := make(chan struct{})
	etag := `"` + sum("the page")[:16] + `"`
	up.handle("/simple/requests/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		if r.Header.Get("If-None-Match") != etag {
			t.Errorf("the flight must ask conditionally: %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	})
	const callers = 4
	type answer struct {
		page *Page
		body string
		err  error
	}
	answers := make(chan answer, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Nothing is reported from here: the test goroutine judges.
			p, err := g.eng.Page(ctx, q, nil)
			if err != nil {
				answers <- answer{err: err}
				return
			}
			b, err := p.Body()
			answers <- answer{page: p, body: string(b), err: err}
		}()
	}
	eventually(t, "the followers to join the flight", func() bool { return g.eng.m.coalesced.Value("tools") == callers-1 })
	close(release)
	wg.Wait()
	close(answers)
	for got := range answers {
		if got.err != nil {
			t.Fatalf("a caller of the 304 flight: %v", got.err)
		}
		if got.body != "the page" || got.page.Result != Hit || !got.page.Asked {
			t.Fatalf("%q, %s, asked=%v", got.body, got.page.Result, got.page.Asked)
		}
	}
	if n := up.hitsOf("/simple/requests/"); n != 2 {
		t.Errorf("%d upstream requests: the four callers share one revalidation", n-1)
	}
}

// The page twin of TestAPutMetaThatFailsOnA304StillServes (lookup_test.go): a
// sidecar that cannot be rewritten must not leave a page carrying a Meta the
// store disagrees with, which no later lookup could ever agree with again.
func TestAPutMetaThatFailsOnA304StillReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	for round := 0; round < 2; round++ {
		p, err := g.eng.Page(ctx, q, nil)
		if err != nil || p.Result != Hit || !p.Asked {
			t.Fatalf("round %d: %+v, %v", round, p, err)
		}
		if b, err := p.Body(); err != nil || string(b) != "the page" {
			t.Fatalf("round %d: %q, %v", round, b, err)
		}
		g.settle() // the flight leaves the table a moment after it answered
	}
	// The copy was not confirmed, so the next lookup asks again.
	before := up.hitsOf("/simple/requests/")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if up.hitsOf("/simple/requests/") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

func TestPageErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*"}
	if _, err := g.eng.Page(ctx, pageRequest(g, "evil-pkg"), nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
	// PageFrom is an entry point of its own: a format that reaches it by its
	// own path must not be the way around the deny list.
	if _, err := g.eng.PageFrom(ctx, pageRequest(g, "evil-pkg"), g.upstream("up"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("PageFrom: %v", err)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("a denied name reached the upstream %d times", n)
	}
	if _, err := g.eng.Page(ctx, pageRequest(g, "absent"), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.eng.Page(cancelled, pageRequest(g, "other"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller who left: %v", err)
	}
}

// Requests for the same page at the same time share one upstream request.
func TestPagesAreCoalesced(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/simple/boto3/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte("page"))
	})
	const callers = 20
	var wg sync.WaitGroup
	type answer struct {
		page *Page
		body string
		err  error
	}
	results := make(chan answer, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Nothing is reported from here: the test goroutine judges.
			p, err := g.eng.Page(ctx, pageRequest(g, "boto3"), nil)
			if err != nil {
				results <- answer{err: err}
				return
			}
			b, err := p.Body()
			results <- answer{page: p, body: string(b), err: err}
		}()
	}
	// Every caller but the leader has joined the flight: they are all
	// waiting for the one request the upstream is holding.
	eventually(t, "the callers to join the flight", func() bool { return g.eng.m.coalesced.Value("tools") == callers-1 })
	close(release)
	wg.Wait()
	close(results)
	pages := map[*Page]bool{}
	for got := range results {
		if got.err != nil || got.body != "page" {
			t.Fatalf("%q, %v", got.body, got.err)
		}
		if pages[got.page] {
			t.Fatal("two callers were handed the same *Page: what one does to it is nobody else's business")
		}
		pages[got.page] = true
	}
	if n := g.ups["up"].hitsOf("/simple/boto3/"); n != 1 {
		t.Fatalf("%d upstream requests for one page", n)
	}
}

// Callers of one flight share the bytes, which are read-only, and nothing
// else: each gets its own value, and its own Meta.
func TestEveryCallerOfAFlightGetsItsOwnPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/simple/s/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, "the page")
	})
	pages := make(chan *Page, 2)
	for i := 0; i < 2; i++ {
		go func() {
			p, _ := g.eng.Page(ctx, pageRequest(g, "s"), nil)
			pages <- p
		}()
	}
	eventually(t, "the second caller to join", func() bool { return g.eng.m.coalesced.Value("tools") == 1 })
	close(release)
	a, b := <-pages, <-pages
	if a == nil || b == nil {
		t.Fatalf("%+v %+v", a, b)
	}
	if a == b || a.Meta == b.Meta {
		t.Fatal("the callers were handed the same value")
	}
	if body(t, a) != "the page" || body(t, b) != "the page" {
		t.Fatal("both must carry the page")
	}
	// The bytes themselves are shared on purpose, and read-only.
	ab, _ := a.Body()
	bb, _ := b.Body()
	if &ab[0] != &bb[0] {
		t.Error("the body of one answer is not copied per caller")
	}
	a.Result = Stale // what one caller does must not reach the other
	if b.Result != Miss {
		t.Errorf("the second caller saw %s", b.Result)
	}
}

// The flight belongs to nobody: the leader's caller leaving does not fail
// the followers.
func TestAFlightSurvivesItsLeader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/simple/leader/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte("the page"))
	})
	leaderCtx, cancel := context.WithCancel(ctx)
	leaderDone := make(chan error, 1)
	go func() {
		_, err := g.eng.Page(leaderCtx, pageRequest(g, "leader"), nil)
		leaderDone <- err
	}()
	eventually(t, "the leader's request", func() bool { return g.ups["up"].hitsOf("/simple/leader/") == 1 })

	followerDone := make(chan *Page, 1)
	go func() {
		p, _ := g.eng.Page(ctx, pageRequest(g, "leader"), nil)
		followerDone <- p
	}()
	eventually(t, "the follower to join", func() bool { return g.eng.m.coalesced.Value("tools") == 1 })
	cancel()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the leader: %v", err)
	}
	release <- struct{}{} // let the one upstream request answer
	p := <-followerDone
	if p == nil || body(t, p) != "the page" {
		t.Fatalf("the follower must still get its page: %+v", p)
	}
}

// A page that the upstream no longer has: the copy goes, like any object.
func TestAPage404RemovesTheCopy(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/dead/", "the page")
	q := pageRequest(g, "dead")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	id := rawID("up", "simple/dead/page")
	if !g.held(id) {
		t.Fatal("the page must be stored")
	}
	up.remove("/simple/dead/")
	g.advance(2 * time.Hour)
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if g.held(id) {
		t.Error("an upstream 404 removes the copy")
	}
	if _, ok, _ := g.ix.Get("tools", "up", id.Key); ok {
		t.Error("the index row must go with the copy")
	}
	// And it is remembered: the upstream is not asked again straight away.
	before := up.hitsOf("/simple/dead/")
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if up.hitsOf("/simple/dead/") != before {
		t.Error("a fresh negative entry answers without asking")
	}
}

// PageFrom is an entry point of its own, so the pin rule is checked there as
// well as the deny list: a name pinned to one upstream must not be fetched
// from another because a caller named it (spec §8.4).
func TestPageFromRefusesAnUpstreamThatIsNotACandidate(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first", names: []string{"internal-*"}}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/simple/internal-tool/", "the wrong page")
	q := pageRequest(g, "internal-tool")
	if _, err := g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("an upstream that does not serve the name: %v", err)
	}
	if n := g.ups["second"].totalHits(); n != 0 {
		t.Errorf("a pinned name reached the wrong upstream %d times", n)
	}
	// The upstream the name is pinned to still answers.
	g.ups["first"].serve("/simple/internal-tool/", "the right page")
	p, err := g.eng.PageFrom(ctx, q, g.upstream("first"), nil, false)
	if err != nil || body(t, p) != "the right page" {
		t.Fatalf("%+v, %v", p, err)
	}
}

// PageFrom asks one given upstream: what the file path of a format needs.
func TestPageFrom(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/simple/requests/", "second's page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.PageFrom(ctx, q, g.upstream("first"), nil, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first: %v", err)
	}
	p, err := g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false)
	if err != nil || body(t, p) != "second's page" {
		t.Fatalf("second: %+v, %v", p, err)
	}
	g.ups["second"].setDown(true)
	g.advance(2 * time.Hour)
	if p, err = g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false); err != nil || p.Result != Stale {
		t.Fatalf("stale: %+v, %v", p, err)
	}
	g.ups["first"].setDown(true)
	g.advance(2 * time.Hour)
	if _, err = g.eng.PageFrom(ctx, pageRequest(g, "unknown"), g.upstream("first"), nil, false); !errors.Is(err, ErrUpstream) {
		t.Fatalf("down and unknown: %v", err)
	}
}

// A file that is not on the page can mean the page is out of date: the
// format asks for it again, but not more often than revalidateFloor.
func TestPageFromWithRevalidate(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	p, err := g.eng.PageFrom(ctx, q, g.upstream("up"), nil, false)
	if err != nil || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	// The copy is fresh and was just checked: asking again would be a way to
	// hammer the upstream.
	g.advance(revalidateFloor - time.Second)
	if p, _ = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, true); p.Result != Hit || p.Asked || up.hitsOf("/simple/requests/") != 1 {
		t.Fatalf("%s, asked=%v, %d requests", p.Result, p.Asked, up.hitsOf("/simple/requests/"))
	}
	// Past the floor, and still well inside the ttl, the upstream is asked.
	g.advance(2 * time.Second)
	up.serve("/simple/requests/", "version two")
	p, err = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, true)
	if err != nil || p.Result != Miss || body(t, p) != "version two" || !p.Asked {
		t.Fatalf("%+v, %v", p, err)
	}
	// Without revalidate the fresh copy answers again.
	if p, _ = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, false); p.Result != Hit || p.Asked {
		t.Fatalf("%s, asked=%v", p.Result, p.Asked)
	}
}

func TestLowDiskPagesAreServedButNotStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.SetLowDisk(true)
	id := rawID("up", "simple/requests/page")
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" || g.held(id) {
		t.Fatalf("%+v, %v", p, err)
	}
	if p.Result != Miss || !p.Asked {
		t.Errorf("a page that came from the upstream is a miss that asked: %s, asked=%v", p.Result, p.Asked)
	}
	// Commit is what fills these three in, and it never ran: a caller must
	// still get the Meta shape a stored page has.
	if p.Meta.Repo != id.Repo || p.Meta.Upstream != id.Upstream || p.Meta.Key != id.Key {
		t.Errorf("the Meta of a page that was not stored does not name its object: %+v", p.Meta)
	}
}

// conflictStore is a store whose commits fail the way a path that is both a
// file and a directory does (spec §4.3). It counts the temporary files it was
// asked for, which is how a test sees whether a page was written again.
type conflictStore struct {
	store.Store
	temps atomic.Int32
}

func (c *conflictStore) TempFile() (*os.File, error) {
	c.temps.Add(1)
	return c.Store.TempFile()
}

func (c *conflictStore) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return store.ErrConflict
}

// A page whose path cannot be stored is served all the same, and remembered:
// the next lookups do not write it again for nothing, exactly as a download
// that conflicts is not downloaded again (receive, fill.go).
func TestAPageThatCannotBeStoredIsServedAndRemembered(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	st := &conflictStore{Store: g.eng.store}
	g.eng.store = st
	q := pageRequest(g, "requests")
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || body(t, p) != "page" || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Fatal("a commit that conflicts must cache nothing")
	}
	if n := st.temps.Load(); n != 1 {
		t.Fatalf("%d temporary files for one lookup", n)
	}
	g.settle()
	if p, err = g.eng.Page(ctx, q, nil); err != nil || body(t, p) != "page" {
		t.Fatalf("the second lookup: %+v, %v", p, err)
	}
	if n := st.temps.Load(); n != 1 {
		t.Errorf("the page was written again: %d temporary files for two lookups", n)
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "cannot be stored") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings for one unstorable page: it is raised once per key", warnings)
	}
}

// A page whose write finds no room left switches the engine to pass-through,
// just as a download that fails the same way does (e.local, fill.go).
func TestAPageThatFindsNoRoomSwitchesToPassThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.store = fullStore{g.eng.store}
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" {
		t.Fatalf("%+v, %v", p, err)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a page that could not be written for want of room must switch the engine to pass-through")
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Error("nothing is stored when there is no room")
	}
}

// Once the engine is closed no new flight starts.
func TestPageAfterClose(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.Close()
	if _, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
}

// Open streams a page: a held one from the store, whatever its size, with
// the check Body makes, and one an upstream has just sent from its bytes.
func TestPageOpen(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	read := func(p *Page) (string, error) {
		t.Helper()
		rc, err := p.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return string(b), err
	}
	fresh, err := g.eng.Page(ctx, q, nil)
	if err != nil || fresh.Result != Miss {
		t.Fatalf("%+v, %v", fresh, err)
	}
	if got, err := read(fresh); err != nil || got != "version one" {
		t.Errorf("a page just sent opened as %q, %v", got, err)
	}
	held, err := g.eng.Page(ctx, q, nil)
	if err != nil || held.Result != Hit {
		t.Fatalf("%+v, %v", held, err)
	}
	if got, err := read(held); err != nil || got != "version one" {
		t.Errorf("a held page opened as %q, %v", got, err)
	}
	up.serve("/simple/requests/", "version two")
	g.advance(2 * time.Hour)
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := read(held); !errors.Is(err, ErrReplaced) {
		t.Errorf("an older page opened with %v, where the copy it describes is gone", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: build failure: `p.Open undefined (type *Page has no field or method Open)`.

- [ ] **Step 3: Write the implementation**

Replace `internal/cache/page.go`:

```go
package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// revalidateFloor is how recently a page must have been checked for a forced
// revalidation to be skipped: an anonymous request for a file name that is
// not on the page must not become a way to hammer an upstream (spec §8.4).
const revalidateFloor = 10 * time.Second

// Page runs the lookup of spec §6.3 for a small document. The errors are
// ErrDenied, ErrNotFound, ErrUpstream, ErrClosed and the caller's own.
func (e *Engine) Page(ctx context.Context, q LookupRequest, header http.Header) (*Page, error) {
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		page, v, err := e.page(ctx, q, up, header, false)
		if err != nil {
			return nil, err
		}
		switch v {
		case served:
			return page, nil
		case stop:
			return nil, ErrUpstream
		}
	}
	return nil, ErrNotFound
}

// PageFrom is the lookup of one given upstream: a fresh copy, else a
// revalidation, else the stale copy (spec §8.4 step 3). With revalidate the
// upstream is asked even about a fresh copy, unless it was checked less than
// revalidateFloor ago.
func (e *Engine) PageFrom(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, error) {
	// A format reaches this entry point by its own path, so the deny list and
	// the pin rule are checked here too: an entry point that trusts its caller
	// to have checked is an entry point around them both.
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	if Candidate(q.Repo, up.Name, q.Name) == nil {
		return nil, ErrDenied
	}
	page, v, err := e.page(ctx, q, up, header, revalidate)
	if err != nil {
		return nil, err
	}
	switch v {
	case served:
		return page, nil
	case next:
		return nil, ErrNotFound
	}
	return nil, ErrUpstream
}

// page is the lookup of one candidate for a document.
func (e *Engine) page(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, verdict, error) {
	id := q.id(up)
	if e.client(q.Repo.Name, up) == nil {
		// A caller built a request for an upstream the engine does not have:
		// a bug of the caller, which must not read as an outage.
		e.log.Error("unknown upstream", "repo", q.Repo.Name, "upstream", up.Name)
		return nil, stop, ErrUpstream
	}
	for round := 0; round < 3; round++ {
		held := e.heldMeta(ctx, id)
		if held != nil && e.pageFresh(up, held, revalidate) {
			return e.heldPage(id, up, held, Hit, false), served, nil
		}
		if held == nil && e.negativeFresh(q, up) {
			return nil, next, nil
		}

		fl, err := e.fetchPage(ctx, q, up, header, held)
		switch {
		case errors.Is(err, errLookAgain):
			continue // the store changed under us
		case err != nil:
			return nil, stop, err
		}
		switch {
		case fl.err != nil || fl.status >= 500 || (fl.status != http.StatusOK && fl.status != http.StatusNotModified && fl.status != http.StatusNotFound && fl.status != http.StatusGone):
			// Step 5: the last known answer wins.
			if held != nil {
				return e.heldPage(id, up, held, Stale, true), served, nil
			}
			return nil, e.lastKnown(q, up), nil
		case fl.status == http.StatusOK:
			return fl.page.copy(), served, nil
		case fl.status == http.StatusNotModified:
			// The sidecar is read again, for the leader as much as for a
			// follower: the flight's confirm moved CheckedAt, so the Meta this
			// caller came in with — the leader's included — no longer describes
			// what the store holds, and heldPage's reader compares the two. One
			// Stat, since the copy is held; and when the rewrite failed, or the
			// copy went in between, what the store says is still the truth.
			held = e.heldMeta(ctx, id)
			if held == nil {
				return nil, e.lastKnown(q, up), nil
			}
			return e.heldPage(id, up, held, Hit, true), served, nil
		}
		return nil, next, nil // 404 or 410, acted on by the flight
	}
	return nil, stop, ErrUpstream
}

// pageFresh reports whether the copy can answer without asking the upstream.
func (e *Engine) pageFresh(up *config.Upstream, m *store.Meta, revalidate bool) bool {
	if !up.TTL.Fresh(m.CheckedAt, e.now()) {
		return false
	}
	return !revalidate || e.now().Sub(m.CheckedAt) < revalidateFloor
}

// heldMeta returns the sidecar of the copy the store holds, or nil.
func (e *Engine) heldMeta(ctx context.Context, id store.ID) *store.Meta {
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return nil
	}
	return m
}

// heldPage describes the copy the store holds. Its bytes are read only if
// the caller asks for them, on the engine's context: a format that keeps
// rendered pages usually needs no more than Meta.FetchedAt.
func (e *Engine) heldPage(id store.ID, up *config.Upstream, m *store.Meta, res Result, asked bool) *Page {
	e.stamps.Record(id, e.now()) // a served object, whichever way it is served (spec §6.7)
	// open checks the file against the sidecar of the moment, enforcing that
	// bytes are never served under the wrong Meta: the sidecar it returns is
	// what says whether the bytes are still the ones Meta describes.
	open := func() (io.ReadCloser, error) {
		obj, cur, err := e.store.Open(e.ctx, id)
		if err != nil {
			return nil, err
		}
		if !sameCopy(cur, m) {
			obj.Close()
			return nil, ErrReplaced
		}
		return obj, nil
	}
	p := &Page{Meta: m, Upstream: up, Result: res, Asked: asked, read: func() ([]byte, error) {
		rc, err := open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, upstream.MaxPage))
	}, open: open}
	return p
}
```

Replace `internal/cache/result.go`:

```go
package cache

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Result is how a client request ended (spec §6.8). Every request that was
// answered ends with exactly one; a request that was not answered at all — a
// client that left before it was sent anything, a method that is refused —
// has none.
type Result string

const (
	Hit         Result = "hit"         // served from the store, including after a 304
	Miss        Result = "miss"        // downloaded from an upstream and served
	Stale       Result = "stale"       // the upstream failed and a held copy was served
	NotFound    Result = "notfound"    // 404
	Passthrough Result = "passthrough" // proxied without caching
	Refused     Result = "denied"      // 403 from the deny list or the pin check
	Failed      Result = "error"       // 5xx
)

// noResult is the label the duration histogram carries for a request that
// ended with no result.
const noResult = "none"

// Errors of the lookups that return a document instead of writing a response.
var (
	ErrDenied   = errors.New("cache: denied")
	ErrNotFound = errors.New("cache: not found upstream")
	ErrUpstream = errors.New("cache: the upstream failed and nothing is held")
	ErrClosed   = errors.New("cache: the engine is closed")

	// ErrReplaced is what Body gives when the copy was replaced between the
	// lookup that described it and the read: the bytes on disk are no longer
	// the ones this page's Meta describes, and bytes that Meta does not
	// describe are worse than no bytes. A caller that sees it looks the page
	// up again, which costs one Stat: the new copy is held.
	ErrReplaced = errors.New("cache: the copy was replaced since it was looked up")
)

// Outcome describes one answered request, for the logs, the metrics and
// the tallies.
type Outcome struct {
	Result   Result
	Status   int    // HTTP status sent to the client
	Upstream string // the upstream that answered, if one did
	Bytes    int64  // body bytes sent to the client

	// abort asks the entry point to drop the connection once the request is
	// counted: the body could not be delivered whole, and the client must
	// see a broken transfer, never a short file that looks complete.
	abort bool
}

// Aborted reports whether the body could not be delivered whole and the
// connection was dropped. A request log must be able to tell that apart from
// a 200 that was delivered.
func (o Outcome) Aborted() bool { return o.abort }

// Page is a small document that a format parses before it answers: a pypi
// project page, as the upstream sent it.
type Page struct {
	Meta     *store.Meta
	Upstream *config.Upstream
	Result   Result // Hit, Miss or Stale
	Asked    bool   // the upstream was asked during the call that returned this page

	once sync.Once
	read func() ([]byte, error) // nil when the bytes are already here
	body []byte
	err  error

	// open streams a page the store holds (Open); nil when the bytes are
	// already here.
	open func() (io.ReadCloser, error)
}

// Body returns the bytes of the page. A page that the store holds is read on
// the first call and not before: a format that keeps rendered pages usually
// needs no more than Meta.FetchedAt to know that its own copy is current, and
// a copy that went away between the lookup and this call gives an error.
//
// For a page an upstream has just sent, the slice is the very one every
// follower of the same request receives: it is read-only.
// copy gives one caller of a shared request its own value, so that what it
// does with Result or Asked is nobody else's business. The bytes behind body
// are still shared, and still read-only. It is only used for a page an
// upstream just sent, whose body is already there.
func (p *Page) copy() *Page {
	m := *p.Meta
	return &Page{Meta: &m, Upstream: p.Upstream, Result: p.Result, Asked: p.Asked, body: p.body}
}

func (p *Page) Body() ([]byte, error) {
	p.once.Do(func() {
		if p.read != nil {
			p.body, p.err = p.read()
		}
	})
	return p.body, p.err
}

// Open returns the bytes of the page as a stream, for a caller that reads
// them once and keeps nothing (maven spec §4.2, a checksum computed over the
// page): a page the store holds is read from the store as it is there,
// whatever its size, rather than into memory up to upstream.MaxPage, and a
// page an upstream has just sent is read from the bytes already here. The
// caller closes it. A copy that went away since the lookup gives
// ErrReplaced, as Body does. On a held page, Open reopens the store on
// every call and may return ErrReplaced even when Body already returned the
// older bytes.
func (p *Page) Open() (io.ReadCloser, error) {
	if p.open != nil {
		return p.open()
	}
	b, err := p.Body()
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// counts turns an outcome into the tallies of spec §9.1. Bytes count as
// served from the cache for a hit or a stale answer, and as served from the
// upstream for a miss or a pass-through. A request with no result counts as
// a request and nothing else, so that it leaves the hit ratio alone.
func (o Outcome) counts() metrics.Counts {
	c := metrics.Counts{ClientRequests: 1}
	switch o.Result {
	case Hit:
		c.Hits, c.BytesFromCache = 1, o.Bytes
	case Stale:
		c.Stale, c.BytesFromCache = 1, o.Bytes
	case Miss:
		c.Misses, c.BytesFromUpstream = 1, o.Bytes
	case Passthrough:
		c.Passthrough, c.BytesFromUpstream = 1, o.Bytes
	case NotFound:
		c.NotFound = 1
	case Refused:
		c.Denied = 1
	case Failed:
		c.Errors = 1
	}
	return c
}

// Record counts one answered request of a repo: the tallies, the duration
// histogram, and the hook of Options.OnRequest, which is where a request log
// hangs. The engine calls it for the responses it writes itself; a format
// calls it for the documents it renders (pages), with the result the lookup
// gave it. A repo that is not in the configuration is ignored.
func (e *Engine) Record(r *http.Request, repo string, o Outcome, took time.Duration) {
	if e.cfg.Repo(repo) == nil {
		return
	}
	e.tallies.Add(repo, o.counts())
	result := string(o.Result)
	if result == "" {
		result = noResult
	}
	e.m.duration.Observe(took.Seconds(), repo, result)
	if e.onRequest != nil {
		e.onRequest(r, repo, o, took)
	}
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache/page.go internal/cache/page_test.go internal/cache/result.go
git commit -m "feat(cache): a page can be opened as a stream, from the store when held (maven spec §12)"
```

---

### Task 2: Configuration: format maven, three presets and catalogue entries

`format: maven` is accepted, with a default `ttl` of 10 minutes (maven spec §5.2). Three presets go into the embedded defaults (`repo1.maven.org`, `dl.google.com-maven`, `plugins.gradle.org` with its `file_hosts`) and three catalogue entries (`maven-central`, the name Nexus uses, `google`, `gradle-plugins`), which exist only once listed under `repos:`. `file_hosts` becomes valid on maven upstreams. There is no format-wide block. `kissmirror init` and `kissmirror presets` pick the entries up with no code of their own, so their goldens change here; both rpm (Plan N) and maven entries appear.

**Files:**
- Replace: `internal/config/config.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/defaults.yaml`
- Test: `internal/config/maven_test.go`
- Test: `internal/config/apt_test.go` (replace)
- Test: `internal/config/catalogue_test.go` (replace)
- Test: `internal/config/oci_test.go` (replace)
- Test: `internal/config/resolve_test.go` (replace)
- Test: `internal/config/starter_test.go` (replace)
- Test: `cmd/kissmirror/init_cmd_test.go` (replace)
- Test: `cmd/kissmirror/testdata/init.golden` (replace)
- Test: `cmd/kissmirror/testdata/presets.golden` (replace)

**Interfaces:**
- Consumes: the catalogue, `resolveRepo`, `resolveUpstream`; Plan N's `FormatRPM` and entries.
- Produces: `const FormatMaven = "maven"`; `defaultTTL[FormatMaven] = 10m`; the presets and catalogue entries of maven spec §5.1.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/maven_test.go`:

```go
package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// mavenPresets are the three maven presets of the maven spec §5.1 and their
// URLs.
var mavenPresets = map[string]string{
	"repo1.maven.org":     "https://repo1.maven.org/maven2/",
	"dl.google.com-maven": "https://dl.google.com/dl/android/maven2/",
	"plugins.gradle.org":  "https://plugins.gradle.org/m2/",
}

// mavenFileHosts are where each maven preset's files are redirected to: the
// Gradle Plugin Portal answers some with a 303 (maven spec §4.3, §5.1).
var mavenFileHosts = map[string][]string{
	"plugins.gradle.org": {"plugins-artifacts.gradle.org", "repo.maven.apache.org"},
}

// mavenRepos are the three built-in maven repos of the maven spec §5.1, the
// preset each one proxies, and its note.
var mavenRepos = map[string]struct{ preset, note string }{
	"maven-central":  {"repo1.maven.org", "Maven Central; the name Nexus uses"},
	"google":         {"dl.google.com-maven", "Google's Maven repository (Android, androidx)"},
	"gradle-plugins": {"plugins.gradle.org", "the Gradle Plugin Portal; for pluginManagement"},
}

// The three maven presets of the maven spec §5.1, each one in a maven repo
// of the user's own.
func TestMavenPresets(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  c: { format: maven, upstreams: [ { preset: repo1.maven.org } ] }
  g: { format: maven, upstreams: [ { preset: dl.google.com-maven } ] }
  p: { format: maven, upstreams: [ { preset: plugins.gradle.org } ] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(mavenPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatMaven || up.Name != up.Preset || up.URL != mavenPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// Only the Plugin Portal redirects (§5.1), and metadata is
		// revalidated every ten minutes (§5.2).
		if !slices.Equal(up.FileHosts, mavenFileHosts[up.Preset]) || len(up.Names) != 0 || up.TTL != (TTL{D: 10 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
}

// The three built-in maven repos (maven spec §5.1) are catalogue entries:
// they exist only when listed under repos:, and each one listed bare is a
// maven repo on its preset.
func TestMavenBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:":    "data: /d\n",
		"repos: {}":    "data: /d\nrepos: {}\n",
		"alpine alone": "data: /d\nrepos: { alpine: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range mavenRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}
	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatMaven {
			notes[e.Name] = e.Note
			preset := mavenRepos[e.Name].preset
			want := append([]string{strings.Split(strings.TrimPrefix(mavenPresets[preset], "https://"), "/")[0]}, mavenFileHosts[preset]...)
			if hosts := e.EgressHosts(); !slices.Equal(hosts, want) {
				t.Errorf("%s: egress hosts %v", e.Name, hosts)
			}
		}
	}
	if len(notes) != len(mavenRepos) {
		t.Errorf("the catalogue has %d maven entries, want %d: %v", len(notes), len(mavenRepos), notes)
	}
	for repo, want := range mavenRepos {
		if notes[repo] != want.note {
			t.Errorf("%s: note %q, want %q", repo, notes[repo], want.note)
		}
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatMaven ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != want.preset || r.Upstreams[0].URL != mavenPresets[want.preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos:\n  maven-central:\n  google:\n  gradle-plugins:\n", nil)
	if err != nil || len(cfg.Repos) != 3 {
		t.Fatalf("all three listed: %v, %v", cfg, err)
	}
}

// Every key a maven repo takes (§5.2, §5.3): the company repository as a
// pinned first upstream of maven-central with auth, the Nexus alias, and
// file_hosts on an upstream of the user's own.
func TestMavenKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  maven-central:
    aliases: [/repository/maven-central]
    deny: ["org.example:bad-lib"]
    upstreams:
      - name: company
        url: https://nexus.corp/repository/releases
        auth: { username: ci, password_env: MAVEN_PASSWORD }
        names: ["com/acme/*"]
        file_hosts: [cdn.corp]
      - { preset: repo1.maven.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"MAVEN_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("maven-central")
	if r == nil || r.Format != FormatMaven || len(r.Aliases) != 1 || len(r.Upstreams) != 2 || !slices.Equal(r.Deny, []string{"org.example:bad-lib"}) {
		t.Fatalf("maven-central: %+v", r)
	}
	a, b := r.Upstreams[0], r.Upstreams[1]
	if a.URL != "https://nexus.corp/repository/releases/" || a.TTL != (TTL{D: 10 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		!slices.Equal(a.Names, []string{"com/acme/*"}) || !slices.Equal(a.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
}

// The keys a maven repo does not take, and the built-in names kept to their
// format.
func TestMavenValidation(t *testing.T) {
	maven := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: maven\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"forever on maven", maven(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"maven preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: repo1.maven.org } ] } }\n", "is for format"},
		{"library_prefix on maven", maven(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"google as another format", "data: /d\nrepos: { google: { format: raw } }\n", "differs from the built-in repo google (maven)"},
		{"a maven block", "data: /d\nmaven: { x: 1 }\n", "maven"},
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

// config show lists a maven repo like the others, and its output loads
// again.
func TestShowWritesMaven(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { gradle-plugins: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  gradle-plugins:\n    format: maven\n", "preset: plugins.gradle.org", "url: https://plugins.gradle.org/m2/",
		"ttl: 10m0s", "file_hosts:\n          - plugins-artifacts.gradle.org\n          - repo.maven.apache.org\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q:\n%s", w, out)
		}
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := again.Repo("gradle-plugins"); r == nil || r.Format != FormatMaven || !slices.Equal(r.Upstreams[0].FileHosts, mavenFileHosts["plugins.gradle.org"]) {
		t.Errorf("reloaded: %+v", r)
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
		{"file_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", "file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos"},
		{"unknown format", "data: /d\nrepos: { tools: { format: ivy, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt", "apk", "rpm" or "maven", not "ivy"`},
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
		"alpine", "wolfi", "chainguard",
		"rocky", "almalinux", "centos-stream", "fedora", "epel", "oracle", "ubi", "amazonlinux",
		"docker-ce-rpm", "microsoft-rpm", "postgresql-rpm", "nodesource-rpm", "hashicorp",
		"maven-central", "google", "gradle-plugins"}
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
	if got := CatalogueFormats(); !reflect.DeepEqual(got, []string{FormatPyPI, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven}) {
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
		`repos: { pypi: { format: "" } }`: `repos.pypi: format must be "pypi", "raw", "oci", "npm", "apt", "apk", "rpm" or "maven", not ""`,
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
		{"file_hosts on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, file_hosts: [cdn] } ] } }\n", "file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos"},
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
	"fmt"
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
		{"unknown format", "data: /d\nrepos: { tools: { format: gradle, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt", "apk", "rpm" or "maven"`},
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

// An admin_listen off loopback is refused at load (auth spec §6.6, amended
// by the fix wave, I4 and N2): `kissmirror config check` says so, and serve
// stops before it opens the data directory or audits a start it will not
// make. The message is the server's, which keeps the check as a backstop.
func TestAdminListenMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8081", ":8081", "10.0.0.1:8081", "[::]:8081"} {
		_, err := loadString(t, fmt.Sprintf("data: /d\nadmin_listen: %q\n", addr), nil)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("admin_listen %q %s", addr, AdminNotLoopback)) {
			t.Errorf("admin_listen %s: %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:8081", "[::1]:8081", "127.0.0.2:0"} {
		if _, err := loadString(t, fmt.Sprintf("data: /d\nadmin_listen: %q\n", addr), nil); err != nil {
			t.Errorf("admin_listen %s: %v", addr, err)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8081", true},
		{"127.5.5.5:8081", true},
		{"[::1]:8081", true},
		{"localhost:8081", true},
		{":8081", false},
		{"0.0.0.0:8081", false},
		{"[::]:8081", false},
		{"10.0.0.1:8081", false},
		{"nonsense", false},
	} {
		if got := IsLoopback(tc.addr); got != tc.want {
			t.Errorf("IsLoopback(%q) = %v, want %v", tc.addr, got, tc.want)
		}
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
			"formats: pypi, oci, npm, apt, apk, rpm, maven;",
			"repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, " +
				"ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, " +
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, " +
				"docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp, maven-central, google, gradle-plugins;",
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
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk, rpm, maven;") ||
			!strings.Contains(errs, "repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, "+
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp, "+
				"maven-central, google, gradle-plugins;") {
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
  # rpm
  # rocky:            # Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
  # almalinux:        # AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
  # centos-stream:    # CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
  # fedora:           # Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
  # epel:             # EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
  # oracle:           # Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
  # ubi:              # Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
  # amazonlinux:      # Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
  # docker-ce-rpm:    # Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
  # microsoft-rpm:    # Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
  # postgresql-rpm:   # PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
  # nodesource-rpm:   # NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
  # hashicorp:        # HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
  # maven
  # maven-central:    # Maven Central; the name Nexus uses
  # google:           # Google's Maven repository (Android, androidx)
  # gradle-plugins:   # the Gradle Plugin Portal; for pluginManagement
```

Replace `cmd/kissmirror/testdata/presets.golden`:

```
FORMAT  REPO             UPSTREAM                                             EGRESS HOSTS                                                           NOTE
pypi    pypi             https://pypi.org/simple/                             pypi.org files.pythonhosted.org                                        the Python Package Index
oci     docker           https://registry-1.docker.io/                        registry-1.docker.io production.cloudflare.docker.com                  Docker Hub; the default repo for bare /v2/ paths
oci     ghcr             https://ghcr.io/                                     ghcr.io pkg-containers.githubusercontent.com                           GitHub Container Registry
oci     quay             https://quay.io/                                     quay.io                                                                Red Hat Quay (quay.io)
oci     gcr              https://gcr.io/                                      gcr.io storage.googleapis.com                                          Google Container Registry (gcr.io)
oci     mcr              https://mcr.microsoft.com/                           mcr.microsoft.com                                                      Microsoft Container Registry
oci     k8s              https://registry.k8s.io/                             registry.k8s.io                                                        Kubernetes images (registry.k8s.io)
oci     ecr-public       https://public.ecr.aws/                              public.ecr.aws                                                         Amazon ECR Public Gallery
npm     npm              https://registry.npmjs.org/                          registry.npmjs.org                                                     the public npm registry
apt     debian           https://deb.debian.org/debian/                       deb.debian.org                                                         the Debian archive, every architecture
apt     debian-security  https://deb.debian.org/debian-security/              deb.debian.org                                                         Debian security updates
apt     ubuntu           http://archive.ubuntu.com/ubuntu/                    archive.ubuntu.com                                                     Ubuntu amd64 and i386 (release, updates, backports)
apt     ubuntu-security  http://security.ubuntu.com/ubuntu/                   security.ubuntu.com                                                    Ubuntu amd64 and i386 security updates
apt     ubuntu-ports     http://ports.ubuntu.com/ubuntu-ports/                ports.ubuntu.com                                                       Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
apt     docker-ce        https://download.docker.com/linux/                   download.docker.com                                                    Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
apt     microsoft        https://packages.microsoft.com/                      packages.microsoft.com                                                 Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
apt     postgresql       https://apt.postgresql.org/pub/repos/apt/            apt.postgresql.org                                                     PostgreSQL (PGDG), suites <codename>-pgdg
apt     nodesource       https://deb.nodesource.com/                          deb.nodesource.com                                                     NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
apt     ppa              https://ppa.launchpadcontent.net/                    ppa.launchpadcontent.net                                               any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
apk     alpine           https://dl-cdn.alpinelinux.org/alpine/               dl-cdn.alpinelinux.org                                                 Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
apk     wolfi            https://packages.wolfi.dev/os/                       packages.wolfi.dev                                                     Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
apk     chainguard       https://apk.cgr.dev/chainguard/                      apk.cgr.dev 9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com  Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
rpm     rocky            https://dl.rockylinux.org/pub/rocky/                 dl.rockylinux.org                                                      Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
rpm     almalinux        https://repo.almalinux.org/almalinux/                repo.almalinux.org                                                     AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
rpm     centos-stream    https://mirror.stream.centos.org/                    mirror.stream.centos.org                                               CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
rpm     fedora           https://dl.fedoraproject.org/pub/fedora/linux/       dl.fedoraproject.org                                                   Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
rpm     epel             https://dl.fedoraproject.org/pub/epel/               dl.fedoraproject.org                                                   EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
rpm     oracle           https://yum.oracle.com/repo/OracleLinux/             yum.oracle.com                                                         Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
rpm     ubi              https://cdn-ubi.redhat.com/content/public/ubi/dist/  cdn-ubi.redhat.com                                                     Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
rpm     amazonlinux      https://cdn.amazonlinux.com/                         cdn.amazonlinux.com                                                    Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
rpm     docker-ce-rpm    https://download.docker.com/linux/                   download.docker.com                                                    Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
rpm     microsoft-rpm    https://packages.microsoft.com/                      packages.microsoft.com                                                 Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
rpm     postgresql-rpm   https://download.postgresql.org/pub/repos/yum/       download.postgresql.org                                                PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
rpm     nodesource-rpm   https://rpm.nodesource.com/                          rpm.nodesource.com                                                     NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
rpm     hashicorp        https://rpm.releases.hashicorp.com/                  rpm.releases.hashicorp.com                                             HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
maven   maven-central    https://repo1.maven.org/maven2/                      repo1.maven.org                                                        Maven Central; the name Nexus uses
maven   google           https://dl.google.com/dl/android/maven2/             dl.google.com                                                          Google's Maven repository (Android, androidx)
maven   gradle-plugins   https://plugins.gradle.org/m2/                       plugins.gradle.org plugins-artifacts.gradle.org repo.maven.apache.org  the Gradle Plugin Portal; for pluginManagement
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `TestInit`, `TestInitErrors` and the configuration tests fail: `maven` is not a format yet and the goldens list its entries.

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
	FormatPyPI  = "pypi"
	FormatRaw   = "raw"
	FormatOCI   = "oci"
	FormatNPM   = "npm"
	FormatAPT   = "apt"
	FormatAPK   = "apk"
	FormatRPM   = "rpm"
	FormatMaven = "maven"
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
	// Auth holds the settings of the auth spec §10: token lives, the
	// password length, how long the audit log is kept.
	Auth AuthSettings
	// APK holds the format-wide settings of the apk spec §5.2.
	APK APK
	// RPM holds the format-wide settings of the rpm spec §5.2.
	RPM RPM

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
	// rpm revalidates its repomd.xml files and the files beside the
	// repositories; index and package files are immutable (rpm spec §5.2).
	FormatRPM: {D: 5 * time.Minute},
	// maven revalidates maven-metadata.xml, plain snapshots and the files
	// beside the repository; artifacts and their checksum files are
	// immutable (maven spec §5.2). The 10 minutes of npm's documents.
	FormatMaven: {D: 10 * time.Minute},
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
	// Here and not only in server.New, which keeps it as a backstop: a
	// refusal at load is what `config check` reports, and serve stops before
	// it opens the data directory or audits a start it will not make.
	if !IsLoopback(cfg.AdminListen) {
		return nil, fmt.Errorf("admin_listen %q %s", cfg.AdminListen, AdminNotLoopback)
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
	if cfg.Auth, err = resolveAuthSettings(raw.Auth); err != nil {
		return nil, err
	}
	if cfg.APK, err = resolveAPK(raw.APK); err != nil {
		return nil, err
	}
	if cfg.RPM, err = resolveRPM(raw.RPM); err != nil {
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

// AdminNotLoopback is why an admin listener off loopback is refused (auth
// spec §6.6, amended by the fix wave, I4; it was a warning in step 1,
// §11.1). The admin API acts as root, with no authentication of its own:
// "loopback is the credential" holds only on loopback. It is exported
// because server.New refuses the same address with the same sentence, for a
// Config that was not loaded from a file.
const AdminNotLoopback = "is not a loopback address: the admin API acts as root over users and tokens, and over the cache, " +
	"with no authentication of its own, so anyone who reached it would be root. Bind admin_listen to loopback " +
	"(127.0.0.1:8081 or [::1]:8081) and reach it from another machine through SSH (ssh -L 8081:127.0.0.1:8081 <host>)"

// IsLoopback reports whether a listen address is reachable only from this
// host: an explicit loopback address, or a host name that resolves to
// loopback alone. An address with no host — ":8081" — is every interface,
// which is not loopback.
//
// It is exported because server.New asks the same question as a backstop,
// and two answers to "is this loopback?" would eventually disagree.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	// A name: it is loopback only when everything it resolves to is. A name
	// that does not resolve is not assumed to be safe.
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}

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
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q, %q, %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven, rr.Format)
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
	// from Cloudflare R2 (apk spec §5.1). A company RPM repository may send
	// its package files from another host as well (rpm spec §5.2). The Gradle
	// Plugin Portal answers some artifacts with a 303 to
	// plugins-artifacts.gradle.org or to repo.maven.apache.org (maven spec
	// §4.3, §5.1). The egress fence needs the list for all.
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM && format != FormatAPT && format != FormatAPK && format != FormatRPM && format != FormatMaven {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos", where)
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
  # RPM repositories (rpm spec §5.1). ttl is the freshness of repomd.xml and
  # of the files beside the repositories; every index file repomd.xml names
  # and every package file are immutable, and verified through the repomd.xml
  # and primary.xml the mirror served. Every host was checked on 2026-09-26:
  # none redirects package downloads, so none has file_hosts. Where an apt
  # preset has the host's name, the rpm one takes a suffix.
  dl.rockylinux.org:
    format: rpm
    url: https://dl.rockylinux.org/pub/rocky/
    ttl: 5m
  repo.almalinux.org:
    format: rpm
    url: https://repo.almalinux.org/almalinux/
    ttl: 5m
  mirror.stream.centos.org:
    format: rpm
    url: https://mirror.stream.centos.org/
    ttl: 5m
  dl.fedoraproject.org:
    format: rpm
    url: https://dl.fedoraproject.org/pub/fedora/linux/
    ttl: 5m
  dl.fedoraproject.org-epel:
    format: rpm
    url: https://dl.fedoraproject.org/pub/epel/
    ttl: 5m
  yum.oracle.com:
    format: rpm
    url: https://yum.oracle.com/repo/OracleLinux/
    ttl: 5m
  cdn-ubi.redhat.com:
    format: rpm
    url: https://cdn-ubi.redhat.com/content/public/ubi/dist/
    ttl: 5m
  cdn.amazonlinux.com:
    format: rpm
    url: https://cdn.amazonlinux.com/
    ttl: 5m
  download.docker.com-rpm:
    format: rpm
    url: https://download.docker.com/linux/
    ttl: 5m
  packages.microsoft.com-rpm:
    format: rpm
    url: https://packages.microsoft.com/
    ttl: 5m
  download.postgresql.org:
    format: rpm
    url: https://download.postgresql.org/pub/repos/yum/
    ttl: 5m
  rpm.nodesource.com:
    format: rpm
    url: https://rpm.nodesource.com/
    ttl: 5m
  rpm.releases.hashicorp.com:
    format: rpm
    url: https://rpm.releases.hashicorp.com/
    ttl: 5m
  # Maven repositories (maven spec §5.1). ttl is the freshness of
  # maven-metadata.xml, of plain snapshots and of the files beside the
  # repository; artifacts are immutable, and verified against the .sha256 or
  # .sha1 the upstream publishes beside them. Central and Google serve their
  # files themselves; the Gradle Plugin Portal answers some artifacts with a
  # 303 to plugins-artifacts.gradle.org or repo.maven.apache.org, the
  # file_hosts an egress firewall must allow.
  repo1.maven.org:
    format: maven
    url: https://repo1.maven.org/maven2/
    ttl: 10m
  dl.google.com-maven:
    format: maven
    url: https://dl.google.com/dl/android/maven2/
    ttl: 10m
  plugins.gradle.org:
    format: maven
    url: https://plugins.gradle.org/m2/
    ttl: 10m
    file_hosts: [plugins-artifacts.gradle.org, repo.maven.apache.org]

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
  # RPM repositories (rpm spec §5.1): one repo per upstream, since a
  # repomd.xml and its signature cannot be merged. The note says the path a
  # client's baseurl= names below <mirror>/<repo>.
  rocky:
    format: rpm
    note: Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
    upstreams:
      - preset: dl.rockylinux.org
  almalinux:
    format: rpm
    note: AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
    upstreams:
      - preset: repo.almalinux.org
  centos-stream:
    format: rpm
    note: CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
    upstreams:
      - preset: mirror.stream.centos.org
  fedora:
    format: rpm
    note: Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
    upstreams:
      - preset: dl.fedoraproject.org
  epel:
    format: rpm
    note: EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
    upstreams:
      - preset: dl.fedoraproject.org-epel
  oracle:
    format: rpm
    note: Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
    upstreams:
      - preset: yum.oracle.com
  ubi:
    format: rpm
    note: Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
    upstreams:
      - preset: cdn-ubi.redhat.com
  amazonlinux:
    format: rpm
    note: Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
    upstreams:
      - preset: cdn.amazonlinux.com
  docker-ce-rpm:
    format: rpm
    note: Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
    upstreams:
      - preset: download.docker.com-rpm
  microsoft-rpm:
    format: rpm
    note: Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
    upstreams:
      - preset: packages.microsoft.com-rpm
  postgresql-rpm:
    format: rpm
    note: PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
    upstreams:
      - preset: download.postgresql.org
  nodesource-rpm:
    format: rpm
    note: NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
    upstreams:
      - preset: rpm.nodesource.com
  hashicorp:
    format: rpm
    note: HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
    upstreams:
      - preset: rpm.releases.hashicorp.com
  # Maven repositories (maven spec §5.1): one repo per upstream, since
  # clients route each repository id to its own mirror and the mirror merges
  # no metadata. maven-central is the name Nexus gives the same repository.
  maven-central:
    format: maven
    note: Maven Central; the name Nexus uses
    upstreams:
      - preset: repo1.maven.org
  google:
    format: maven
    note: Google's Maven repository (Android, androidx)
    upstreams:
      - preset: dl.google.com-maven
  gradle-plugins:
    format: maven
    note: the Gradle Plugin Portal; for pluginManagement
    upstreams:
      - preset: plugins.gradle.org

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

# Tokens, passwords and the audit log (auth spec §10). Identities are not
# configuration: users, service accounts, groups and tokens live in
# <data>/auth/ and are managed from the admin UI or the CLI. There is no
# switch to turn authentication off: an open instance is one whose anonymous
# group reads every repo, which is how an upgraded instance starts.
auth:
  token_default_days: 90
  token_max_days: 365
  password_min_length: 12
  audit_keep_days: 400

# The memory kept for the APKINDEX tables a package lookup has parsed (apk
# spec §4.4, §5.2), counted as the bytes of their entries: Wolfi's index of
# about 112 000 packages costs about 10 MB. The process takes two to three
# times that. An index larger than the whole of it is not a lookup source at
# all: every file it lists is proxied, not cached, with a warning event,
# until index_cache is raised past it or the index shrinks.
apk:
  index_cache: 64MiB

# The memory kept for the repomd.xml and primary.xml tables a lookup has
# parsed (rpm spec §4.4, §5.2), counted as the bytes of their paths and
# checksums: Fedora's primary index of about 75 000 packages costs about
# 15 MB. The process takes two to three times that. A primary index larger
# than the whole of it is not a lookup source at all: every file it lists is
# proxied, not cached, with a warning event, until index_cache is raised
# past it.
rpm:
  index_cache: 64MiB
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/init_cmd_test.go cmd/kissmirror/testdata/init.golden cmd/kissmirror/testdata/presets.golden internal/config/apt_test.go internal/config/catalogue_test.go internal/config/config.go internal/config/defaults.yaml internal/config/maven_test.go internal/config/oci_test.go internal/config/resolve.go internal/config/resolve_test.go internal/config/starter_test.go
git commit -m "feat(config): format maven, Maven Central, Google and the Gradle Plugin Portal as presets and catalogue entries, file_hosts on maven upstreams"
```

---

### Task 3: Format maven: the guides

Six environments, rendered for the instance and the listed repos (maven spec §7, §12): `maven` (`settings.xml` with one `<mirror>` per repository id, lifting Maven's http blocker for a plain-http instance; `maven.check`), `gradle` (an init script that routes plugin repositories in `beforeSettings`, so a settings `plugins {}` block resolves through the mirror, and rewrites declared repositories; the `settings.gradle.kts` form; `gradle.check`), `sbt`, `dockerfile` (Maven and Gradle builds with the settings written in a heredoc), `private` (a company group pinned first, or its own repo) and `nexus` (the aliases that keep `/repository/<name>/…` URLs). The checks print the client's log when the client fails.

**Files:**
- Create: `internal/format/maven/guides.go`
- Create: `internal/format/maven/guides/common.tmpl`
- Create: `internal/format/maven/guides/dockerfile.tmpl`
- Create: `internal/format/maven/guides/gradle.tmpl`
- Create: `internal/format/maven/guides/maven.tmpl`
- Create: `internal/format/maven/guides/nexus.tmpl`
- Create: `internal/format/maven/guides/private.tmpl`
- Create: `internal/format/maven/guides/sbt.tmpl`
- Test: `internal/format/maven/guides_test.go`

**Interfaces:**
- Consumes: `internal/guides`, `config.Repo` and its presets (Task 2).
- Produces: `func Templates() []guides.Template` (envs `maven`, `gradle`, `sbt`, `dockerfile`, `private`, `nexus`; snippets `settings.xml`, `maven.check`, `init.gradle.kts`, `settings.gradle.kts`, `gradle.check`, `repositories`, `dockerfile.maven`, `dockerfile.gradle`, `settings.private.xml`, `repos.private.yaml`, `aliases.yaml`), used by `Format.Guides` in Task 4 and by the matrix in Task 5.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/maven/guides_test.go`:

```go
package maven

import (
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of maven spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"maven":      {"settings.xml", "maven.check"},
	"gradle":     {"init.gradle.kts", "settings.gradle.kts", "gradle.check"},
	"sbt":        {"repositories"},
	"dockerfile": {"dockerfile.maven", "dockerfile.gradle"},
	"private":    {"settings.private.xml", "repos.private.yaml"},
	"nexus":      {"aliases.yaml"},
}

func mavenRepo(name, preset string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatMaven, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: "https://x/"},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: the
// three public ones and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		mavenRepo("maven-central", centralPreset),
		mavenRepo("google", googlePreset),
		mavenRepo("gradle-plugins", pluginsPreset),
		mavenRepo("acme-maven", ""),
	}
}

// render renders every guide into env -> snippet id -> body.
func render(t *testing.T, d guides.Data) map[string]map[string]string {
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

// lookup is a configuration that lists the given repos.
func lookup(names ...string) func(string) *config.Repo {
	return func(n string) *config.Repo {
		for _, name := range names {
			if name == n {
				return mavenRepo(n, "")
			}
		}
		return nil
	}
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatMaven, tpl)
	}
	if envs := reg.Envs(config.FormatMaven); strings.Join(envs, ",") != "maven,gradle,sbt,dockerfile,private,nexus" {
		t.Fatalf("environments: %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	langs := map[string]bool{"xml": true, "bash": true, "kotlin": true, "dockerfile": true, "yaml": true}
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Format != config.FormatMaven || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: format %q, purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Format, g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || !langs[s.Lang] {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if !strings.Contains(s.Body, host) && s.ID != "repos.private.yaml" {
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
	for _, tpl := range Templates() {
		if _, err := tpl.Render(guides.Data{Host: "http://m"}); err == nil {
			t.Errorf("%s rendered with no repo", tpl.Env())
		}
	}
}

// settingsXML is the part of a settings file this test reads.
type settingsXML struct {
	XMLName xml.Name `xml:"settings"`
	Mirrors []struct {
		ID       string `xml:"id"`
		MirrorOf string `xml:"mirrorOf"`
		URL      string `xml:"url"`
		Blocked  string `xml:"blocked"`
	} `xml:"mirrors>mirror"`
	Servers []struct {
		ID       string `xml:"id"`
		Username string `xml:"username"`
	} `xml:"servers>server"`
	Repositories []struct {
		ID  string `xml:"id"`
		URL string `xml:"url"`
	} `xml:"profiles>profile>repositories>repository"`
	Active []string `xml:"activeProfiles>activeProfile"`
}

func parseSettings(t *testing.T, name, body string) settingsXML {
	t.Helper()
	var s settingsXML
	if err := xml.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("%s is not XML: %v\n%s", name, err, body)
	}
	return s
}

// The settings files are XML that route central and google, by id, to
// their repos, and lift Maven's http block only for a plain http instance
// (maven spec §7; checked with Maven 3.9 and 4 on 2026-09-26).
func TestSettingsXML(t *testing.T) {
	for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
		insecure := strings.HasPrefix(host, "http:")
		for _, repo := range guideRepos() {
			snips := render(t, guides.DataForHost(host, repo, ""))
			for _, id := range []string{"settings.xml", "settings.private.xml"} {
				env := map[string]string{"settings.xml": "maven", "settings.private.xml": "private"}[id]
				s := parseSettings(t, id, snips[env][id])
				got := map[string]string{}
				for _, m := range s.Mirrors {
					got[m.MirrorOf] = m.ID + " " + m.URL
				}
				if got["central"] != "kissmirror-maven-central "+host+"/maven-central/" || got["google"] != "kissmirror-google "+host+"/google/" {
					t.Errorf("%s/%s/%s: mirrors %v", host, repo.Name, id, got)
				}
				if _, blocker := got["external:dummy:*"]; blocker != insecure || len(s.Mirrors) != 2+map[bool]int{true: 1}[insecure] {
					t.Errorf("%s/%s/%s: http blocker lifted %v, %d mirrors", host, repo.Name, id, blocker, len(s.Mirrors))
				}
				if strings.Contains(snips[env][id], "<mirrorOf>*</mirrorOf>") {
					t.Errorf("%s: mirrorOf *", id)
				}
			}
			// The private settings add the company repo, with its token entry.
			s := parseSettings(t, "settings.private.xml", snips["private"]["settings.private.xml"])
			want := "acme-maven"
			if repo.Name == "acme-maven" {
				want = repo.Name
			}
			if len(s.Repositories) != 1 || s.Repositories[0].ID != "kissmirror-"+want || s.Repositories[0].URL != host+"/"+want+"/" ||
				len(s.Active) != 1 || s.Active[0] != "kissmirror-"+want || len(s.Servers) != 1 || s.Servers[0].ID != "kissmirror-"+want {
				t.Errorf("%s/%s: private settings %+v", host, repo.Name, s)
			}
			if !strings.Contains(snips["private"]["settings.private.xml"], "<password>${env.KISSMIRROR_TOKEN}</password>") {
				t.Errorf("the private settings do not read the token from the environment")
			}
		}
	}
}

// A repo that is not listed is named in a comment and routed nothing
// (maven spec §7), in every snippet.
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	d := guides.DataForHost("http://m", mavenRepo("maven-central", centralPreset), "")
	d.Lookup = lookup("maven-central")
	snips := render(t, d)
	all := ""
	for _, env := range snips {
		for id, body := range env {
			all += body
			if strings.Contains(body, "http://m/google/") || strings.Contains(body, "http://m/gradle-plugins/") {
				t.Errorf("%s routes to a repo that is not listed:\n%s", id, body)
			}
		}
	}
	for _, w := range []string{"add google: under repos:", "add gradle-plugins: under repos:"} {
		if !strings.Contains(all, w) {
			t.Errorf("no note %q", w)
		}
	}
	s := parseSettings(t, "settings.xml", snips["maven"]["settings.xml"])
	if len(s.Mirrors) != 2 || s.Mirrors[0].MirrorOf != "central" {
		t.Errorf("mirrors %+v", s.Mirrors)
	}
	if !strings.Contains(snips["gradle"]["settings.gradle.kts"], "gradlePluginPortal()") ||
		!strings.Contains(snips["gradle"]["settings.gradle.kts"], "google()") {
		t.Errorf("settings.gradle.kts drops the repos it cannot mirror:\n%s", snips["gradle"]["settings.gradle.kts"])
	}
	// Nothing listed: Central too stays on its upstream.
	d.Lookup = lookup()
	snips = render(t, d)
	if strings.Contains(snips["maven"]["settings.xml"], "<mirror>") && !strings.Contains(snips["maven"]["settings.xml"], "maven-default-http-blocker") {
		t.Errorf("a mirror with nothing listed:\n%s", snips["maven"]["settings.xml"])
	}
	if !strings.Contains(snips["maven"]["maven.check"], "add maven-central: under repos:") {
		t.Errorf("the check does not say what to list:\n%s", snips["maven"]["maven.check"])
	}
}

// A guide rendered for a repo on a preset names that repo where the
// catalogue's name would be.
func TestPublicRepoNames(t *testing.T) {
	d := guides.DataForHost("https://m", mavenRepo("central", centralPreset), "")
	snips := render(t, d)
	if !strings.Contains(snips["maven"]["settings.xml"], "<url>https://m/central/</url>") ||
		!strings.Contains(snips["gradle"]["init.gradle.kts"], `"https://repo.maven.apache.org/maven2" to "https://m/central/"`) {
		t.Errorf("the guide does not name its own repo:\n%s", snips["maven"]["settings.xml"])
	}
}

// The Dockerfile guides write the settings file and the init script in a
// RUN heredoc the shell expands: the only expansion in them is the build
// argument, and nothing of the mirror stays in the image (maven spec §7).
func TestDockerfileSnippets(t *testing.T) {
	snips := render(t, guides.DataForHost("http://m:8080", mavenRepo("maven-central", centralPreset), ""))
	for id, delim := range map[string]string{"dockerfile.maven": "XML", "dockerfile.gradle": "KTS"} {
		body := snips["dockerfile"][id]
		for _, w := range []string{"ARG MAVEN_MIRROR=http://m:8080\n", "RUN <<EOF\n", "if [ -n \"$MAVEN_MIRROR\" ]; then\n"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if strings.Contains(body, "# syntax=") || strings.Contains(body, "ADD ") || strings.Contains(body, "KISSMIRROR_TOKEN") {
			t.Errorf("%s pulls a frontend, adds a file or carries a token:\n%s", id, body)
		}
		_, rest, _ := strings.Cut(body, "<<"+delim+"\n")
		inner, _, ok := strings.Cut(rest, "\n"+delim+"\n")
		if !ok {
			t.Fatalf("%s: no %s heredoc", id, delim)
		}
		if n := strings.Count(inner, "$"); n != strings.Count(inner, "${MAVEN_MIRROR}/") || n == 0 {
			t.Errorf("%s: the heredoc has a $ the shell would expand besides the mirror's", id)
		}
		if strings.ContainsAny(inner, "`\\") {
			t.Errorf("%s: the heredoc has a backquote or a backslash", id)
		}
	}
	// The settings file in the Dockerfile is the settings guide's, on the
	// build argument.
	s := snips["maven"]["settings.xml"]
	if want := strings.ReplaceAll(s, "http://m:8080/", "${MAVEN_MIRROR}/"); !strings.Contains(snips["dockerfile"]["dockerfile.maven"], want) {
		t.Errorf("the Dockerfile's settings file differs from the guide's")
	}
	if want := strings.ReplaceAll(snips["gradle"]["init.gradle.kts"], "http://m:8080/", "${MAVEN_MIRROR}/"); !strings.Contains(snips["dockerfile"]["dockerfile.gradle"], want) {
		t.Errorf("the Dockerfile's init script differs from the guide's")
	}
}

// The init script rewrites the three public URLs, with and without the
// trailing slash Gradle writes, and turns on insecure http only for http.
// Plugin repositories are routed in beforeSettings: a settings plugins {}
// block resolves while the settings script runs, before settingsEvaluated,
// and with no repository named Gradle would go to the Portal itself (the
// gradle-settings-plugin row).
func TestInitScript(t *testing.T) {
	body := render(t, guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))["gradle"]["init.gradle.kts"]
	for _, w := range []string{
		`"https://repo.maven.apache.org/maven2" to "https://m/maven-central/"`,
		`"https://dl.google.com/dl/android/maven2" to "https://m/google/"`,
		`"https://maven.google.com" to "https://m/google/"`,
		`"https://plugins.gradle.org/m2" to "https://m/gradle-plugins/"`,
		"url.toString().trimEnd('/')", `isAllowInsecureProtocol = url.scheme == "http"`,
		"settingsEvaluated {", "pluginManagement.repositories {", "allprojects {",
		"beforeSettings {", `name = "kissmirrorGradlePlugins"`, "whenObjectAdded { if (this != implicit) remove(implicit) }",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the init script lacks %q", w)
		}
	}
	before := body[strings.Index(body, "beforeSettings {"):strings.Index(body, "settingsEvaluated {")]
	if !strings.Contains(before, "kissmirrorGradlePlugins") || !strings.Contains(before, "kissmirror()") {
		t.Errorf("the Portal's stand-in and the rewrite of plugin repositories are not in beforeSettings:\n%s", before)
	}
}

// The bash snippets are valid shell, run by sh -n: the matrix runs them in
// images whose sh is dash or bash.
func TestShellSnippetsParse(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, host := range []string{"https://m", "http://m:8080"} {
		for _, repo := range guideRepos() {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range g.Snippets {
					if s.Lang != "bash" {
						continue
					}
					if out, err := exec.Command(sh, "-n", "-c", s.Body).CombinedOutput(); err != nil {
						t.Errorf("%s/%s: %v: %s\n%s", tpl.Env(), s.ID, err, out, s.Body)
					}
				}
			}
		}
	}
}

// The configuration snippets load as serve would load them, with the
// password file the private one names.
func TestConfigSnippetsLoad(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "maven-password")
	if err := os.WriteFile(pw, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, repo := range guideRepos() {
		snips := render(t, guides.DataForHost("https://m", repo, ""))
		for _, s := range []struct{ id, body string }{
			{"repos.private.yaml", snips["private"]["repos.private.yaml"]},
			{"aliases.yaml", snips["nexus"]["aliases.yaml"]},
		} {
			text := "data: " + dir + "\n" + strings.ReplaceAll(s.body, "/etc/kissmirror/maven-password", pw)
			if s.id == "aliases.yaml" && strings.Contains(text, "\n  acme-maven:\n") {
				// The company repo's own definition is the private guide's.
				text = strings.Replace(text, "\n  acme-maven:\n", "\n  acme-maven:\n    format: maven\n    upstreams: [ { name: company, url: \"https://nexus.corp/\" } ]\n", 1)
			}
			path := filepath.Join(dir, "kissmirror.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(config.Options{Path: path})
			if err != nil {
				t.Fatalf("%s/%s: %v\n%s", repo.Name, s.id, err, text)
			}
			central := cfg.Repo("maven-central")
			if central == nil || central.Format != config.FormatMaven {
				t.Fatalf("%s/%s: no maven-central", repo.Name, s.id)
			}
			switch s.id {
			case "repos.private.yaml":
				if len(central.Upstreams) != 2 || central.Upstreams[0].Name != "company" || central.Upstreams[0].Names[0] != "com/acme/*" ||
					central.Upstreams[1].Preset != "repo1.maven.org" {
					t.Errorf("%s: the company upstream is not pinned first: %+v", repo.Name, central.Upstreams)
				}
			case "aliases.yaml":
				if strings.Join(central.Aliases, ",") != "/repository/maven-central,/repository/maven-public" {
					t.Errorf("%s: aliases %v", repo.Name, central.Aliases)
				}
			}
		}
	}
}

// Every pitfall §7 lists is in every guide.
func TestPitfallsCoverSpec7(t *testing.T) {
	want := []*regexp.Regexp{
		regexp.MustCompile(`lag the upstream by up to its ttl`),
		regexp.MustCompile("<mirrorOf>\\*</mirrorOf>` would send a company repository"),
		regexp.MustCompile(`Gradle 8 or later`),
		regexp.MustCompile("--offline"),
		regexp.MustCompile(`Credentials stay out of Dockerfiles`),
	}
	for _, tpl := range Templates() {
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(g.Pitfalls, "\n")
		for _, re := range want {
			if !re.MatchString(all) {
				t.Errorf("%s: no pitfall matching %s", tpl.Env(), re)
			}
		}
	}
}

// The private guide names Maven 4's prefix filter, which the company
// upstream pinned before Central would meet (§4.2).
func TestPrivateGuideNamesMaven4Prefixes(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "private" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		if all := strings.Join(g.Pitfalls, "\n"); !strings.Contains(all, "Maven 4 asks a repository for its .meta/prefixes.txt") {
			t.Errorf("no pitfall names Maven 4's prefix filter:\n%s", all)
		}
		return
	}
	t.Fatal("no private guide")
}

// A check whose client fails prints the client's log before it stops, so
// that its reader sees why: the checks run under sh -e, where the failing
// command would otherwise end the script with the log unread.
func TestChecksPrintTheClientLogOnFailure(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	for _, client := range []string{"mvn", "gradle"} {
		fake := "#!/bin/sh\necho KM-CLIENT-SAID-WHY\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, client), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	snips := render(t, guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
	for _, s := range []struct{ env, id string }{{"maven", "maven.check"}, {"gradle", "gradle.check"}} {
		cmd := exec.Command(sh, "-e", "-c", snips[s.env][s.id])
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("%s: the check passed with a failing client", s.id)
		}
		if !strings.Contains(string(out), "KM-CLIENT-SAID-WHY") {
			t.Errorf("%s: the client's output was not printed:\n%s", s.id, out)
		}
	}
}

// The sbt check runs sbt with the SBT_OPTS the snippet exported, whose
// -Dsbt.repository.config the pitfall says to keep: never with the
// override flag alone.
func TestSbtCheckKeepsTheRepositoryConfig(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "sbt" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(g.Check, "SBT_OPTS") || !strings.Contains(g.Check, "`sbt update`") ||
			(strings.Contains(g.Check, "-Dsbt.override.build.repos") && !strings.Contains(g.Check, "-Dsbt.repository.config")) {
			t.Errorf("the sbt check does not run sbt with the snippet's SBT_OPTS: %s", g.Check)
		}
		return
	}
	t.Fatal("no sbt guide")
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/maven/`
Expected: build failure: `undefined: centralPreset`, `undefined: Templates`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/maven/guides.go`:

```go
package maven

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
// are: what they render is a file or a command a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (maven spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of maven spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "maven", title: "Maven", snippets: []snippetSpec{
		{id: "settings.xml", title: "~/.m2/settings.xml: one mirror per repository id", lang: "xml"},
		{id: "maven.check", title: "Check that Maven fetches through the mirror", lang: "bash"},
	}},
	{env: "gradle", title: "Gradle", snippets: []snippetSpec{
		{id: "init.gradle.kts", title: "~/.gradle/init.d/kissmirror.init.gradle.kts: every build, unchanged", lang: "kotlin"},
		{id: "settings.gradle.kts", title: "settings.gradle.kts: the repositories kept in the project", lang: "kotlin"},
		{id: "gradle.check", title: "Check that a dependency and a plugin come through the mirror", lang: "bash"},
	}},
	{env: "sbt", title: "sbt", snippets: []snippetSpec{
		{id: "repositories", title: "~/.sbt/repositories, and the switch that makes builds use it", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.maven", title: "A Maven build", lang: "dockerfile"},
		{id: "dockerfile.gradle", title: "A Gradle build", lang: "dockerfile"},
	}},
	{env: "private", title: "A company Maven repository", snippets: []snippetSpec{
		{id: "settings.private.xml", title: "~/.m2/settings.xml for a company repository served by a repo of its own", lang: "xml"},
		{id: "repos.private.yaml", title: "The company repository in kissmirror.yaml", lang: "yaml"},
	}},
	{env: "nexus", title: "Leaving Nexus", snippets: []snippetSpec{
		{id: "aliases.yaml", title: "Keep the /repository/<name>/ URLs working", lang: "yaml"},
	}},
}

// Templates are the Maven guides of §7, one per environment.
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
// settings file and the init script, which the Dockerfile guide writes too,
// and the pitfalls §7 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("maven: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("maven: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: config.FormatMaven, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("maven: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("maven: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("maven: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// The presets of the catalogue entries (§5.1), which say which repo a
// guide's own repo stands for.
const (
	centralPreset = "repo1.maven.org"
	googlePreset  = "dl.google.com-maven"
	pluginsPreset = "plugins.gradle.org"
)

// placeholderRepo is the name the private guide gives a company repository's
// repo when the guide is rendered for one of the public repos.
const placeholderRepo = "acme-maven"

// buildBase is the mirror as a Dockerfile's RUN step spells it: the build
// argument, expanded by the shell.
const buildBase = "${MAVEN_MIRROR}"

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Insecure bool   // plain http

	// Base is what the URLs below start with: Host, or buildBase in a
	// Dockerfile (ForBuild).
	Base string

	// Central, Google and Plugins are the repos Maven Central, Google's
	// repository and the Plugin Portal are served by: the catalogue's
	// names, or the guide's own repo's when it is on the entry's preset.
	// The Has fields say whether the configuration lists them: a repo
	// exists only when listed (defaults spec §8), and a snippet routes
	// nothing to a repo that would answer 404; the Note fields are the
	// comment it carries instead, naming the line to add.
	Central, Google, Plugins             string
	CentralHas, GoogleHas, PluginsHas    bool
	CentralNote, GoogleNote, PluginsNote string
	CentralURL, GoogleURL, PluginsURL    string // Base/<repo>/

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is none of the three, placeholderRepo otherwise
	// (PrivateOwn false), in which case the snippets say to rename it.
	Private    string
	PrivateOwn bool
	PrivateURL string // Base/<Private>/
}

// ForBuild is the view with every URL built on the Dockerfile's build
// argument, for the settings file and the init script a RUN step writes.
func (v view) ForBuild() view {
	return v.withBase(buildBase)
}

func (v view) withBase(base string) view {
	v.Base = base
	v.CentralURL = base + "/" + v.Central + "/"
	v.GoogleURL = base + "/" + v.Google + "/"
	v.PluginsURL = base + "/" + v.Plugins + "/"
	v.PrivateURL = base + "/" + v.Private + "/"
	return v
}

// The notes a snippet carries for a public repo that is not listed.
const (
	centralNote = "Maven Central stays on repo.maven.apache.org: add %s: under repos: to mirror it."
	googleNote  = "Google's Maven repository stays on dl.google.com: add %s: under repos: to mirror it."
	pluginsNote = "The Gradle Plugin Portal stays on plugins.gradle.org: add %s: under repos: to mirror it."
)

// publicRepo is the repo of a catalogue entry: the guide's own repo when it
// is on the entry's preset, the catalogue's name otherwise.
func publicRepo(repo *config.Repo, def, preset string) string {
	if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Preset == preset }) {
		return repo.Name
	}
	return def
}

// listed reports whether the configuration has the maven repo name. Without
// a configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatMaven
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("maven: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Insecure: d.Insecure,
		Central: publicRepo(d.Repo, "maven-central", centralPreset),
		Google:  publicRepo(d.Repo, "google", googlePreset),
		Plugins: publicRepo(d.Repo, "gradle-plugins", pluginsPreset),
	}
	v.CentralHas, v.GoogleHas, v.PluginsHas = listed(d, v.Central), listed(d, v.Google), listed(d, v.Plugins)
	if !v.CentralHas {
		v.CentralNote = fmt.Sprintf(centralNote, v.Central)
	}
	if !v.GoogleHas {
		v.GoogleNote = fmt.Sprintf(googleNote, v.Google)
	}
	if !v.PluginsHas {
		v.PluginsNote = fmt.Sprintf(pluginsNote, v.Plugins)
	}
	v.Private = placeholderRepo
	if d.Repo.Name != v.Central && d.Repo.Name != v.Google && d.Repo.Name != v.Plugins {
		v.Private, v.PrivateOwn = d.Repo.Name, true
	}
	return v.withBase(host), nil
}
```

Create `internal/format/maven/guides/common.tmpl`:

```gotemplate
{{/*
Blocks shared by every environment: the settings file and the init script,
which the Dockerfile guide writes in a RUN step too (so they hold no dollar
sign, backquote or backslash of their own: the shell of that step expands
the build argument in their URLs and must find nothing else to expand), and
the pitfalls of maven spec §7, one line each.
*/}}

{{define "mirrors"}}
{{- if .CentralHas}}
    <!-- Maven Central: the repository id every build has. -->
    <mirror>
      <id>kissmirror-{{.Central}}</id>
      <mirrorOf>central</mirrorOf>
      <url>{{.CentralURL}}</url>
    </mirror>
{{- else}}
    <!-- {{.CentralNote}} -->
{{- end}}
{{- if .GoogleHas}}
    <!-- Google's Maven repository, for the builds that declare it with the id google. -->
    <mirror>
      <id>kissmirror-{{.Google}}</id>
      <mirrorOf>google</mirrorOf>
      <url>{{.GoogleURL}}</url>
    </mirror>
{{- else}}
    <!-- {{.GoogleNote}} -->
{{- end}}
{{- if .Insecure}}
    <!-- This instance is plain http, which Maven 3.8.1 and later refuse
         for any repository unless this entry, under the id of Maven's own
         blocker, lifts the refusal. -->
    <mirror>
      <id>maven-default-http-blocker</id>
      <mirrorOf>external:dummy:*</mirrorOf>
      <url>http://0.0.0.0/</url>
      <blocked>false</blocked>
    </mirror>
{{- end}}
{{- end}}

{{define "settings" -}}
<!-- ~/.m2/settings.xml: Maven fetches through KissMirror. Each repository id
     is routed to its own repo; any other id (a company repository) is left
     alone. -->
<settings xmlns="http://maven.apache.org/SETTINGS/1.2.0"
          xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
          xsi:schemaLocation="http://maven.apache.org/SETTINGS/1.2.0 https://maven.apache.org/xsd/settings-1.2.0.xsd">
  <mirrors>
{{- template "mirrors" .}}
  </mirrors>
</settings>
{{- end}}

{{define "init" -}}
// kissmirror.init.gradle.kts: every Gradle build of this user fetches
// through KissMirror, with its build files unchanged. A repository whose URL
// is one of these is rewritten to the mirror; any other (a company
// repository) is left alone. pluginManagement needs Gradle 8 or later.
val kissmirror = mapOf(
{{- if .CentralHas}}
    "https://repo.maven.apache.org/maven2" to "{{.CentralURL}}",
    "https://repo1.maven.org/maven2" to "{{.CentralURL}}",
{{- else}}
    // {{.CentralNote}}
{{- end}}
{{- if .GoogleHas}}
    "https://dl.google.com/dl/android/maven2" to "{{.GoogleURL}}",
    "https://maven.google.com" to "{{.GoogleURL}}",
{{- else}}
    // {{.GoogleNote}}
{{- end}}
{{- if .PluginsHas}}
    "https://plugins.gradle.org/m2" to "{{.PluginsURL}}",
{{- else}}
    // {{.PluginsNote}}
{{- end}}
)

fun RepositoryHandler.kissmirror() {
    all {
        if (this is MavenArtifactRepository) {
            kissmirror[url.toString().trimEnd('/')]?.let { to ->
                url = uri(to)
                isAllowInsecureProtocol = url.scheme == "http"
            }
        }
    }
}

beforeSettings {
    pluginManagement.repositories {
        // Every plugin repository the settings file declares is rewritten
        // as it is added, before its plugins {} block resolves anything.
        kissmirror()
        // A build that names no plugin repository uses the Plugin Portal:
        // the mirror's stands in for it, and gives way to the first
        // repository the build names, so that the build's order is kept.
        kissmirror["https://plugins.gradle.org/m2"]?.let { portal ->
            val implicit = maven {
                name = "kissmirrorGradlePlugins"
                url = uri(portal)
                isAllowInsecureProtocol = url.scheme == "http"
            }
            whenObjectAdded { if (this != implicit) remove(implicit) }
        }
    }
}

settingsEvaluated {
    pluginManagement.repositories.kissmirror()
    dependencyResolutionManagement.repositories.kissmirror()
}

allprojects {
    buildscript.repositories.kissmirror()
    repositories.kissmirror()
}
{{- end}}

{{define "pitfall:http"}}
{{- if .Insecure}}This instance is addressed over plain http: the settings file lifts Maven's block on http repositories (the maven-default-http-blocker entry), and the init script sets isAllowInsecureProtocol on the repositories it rewrites. Neither is needed over https.
{{- else}}This instance is addressed over https, which Maven, Gradle and sbt reach with the JDK's certificates; with a private certificate authority, import its certificate into the JDK's truststore first.
{{- end}}
{{- end}}

{{define "pitfalls:common"}}
maven-metadata.xml may lag the upstream by up to its ttl (10 minutes): a version published in that window is fetched when asked for by exact version; only LATEST, RELEASE and version ranges see it late.
Name the repository ids a mirror stands for: `<mirrorOf>*</mirrorOf>` would send a company repository to the mirror too, where it is not.
The Gradle init script sets pluginManagement, which needs Gradle 8 or later.
Gradle's own cache (~/.gradle/caches) and `--offline` are separate from the mirror, as Maven's ~/.m2/repository is: a build that finds a file there does not ask the mirror.
Credentials stay out of Dockerfiles: the Dockerfile guide builds with the mirror as a build argument and no credential; a token goes in a BuildKit secret, never in an ARG.
When the instance asks for a token, add `<server><id>kissmirror-<repo></id><username>token</username><password>${env.KISSMIRROR_TOKEN}</password></server>` to the settings file for each mirror id, or `credentials { username = "token"; password = System.getenv("KISSMIRROR_TOKEN") }` to a Gradle repository; Maven sends it when the mirror asks.
{{template "pitfall:http" .}}
{{end}}
```

Create `internal/format/maven/guides/dockerfile.tmpl`:

```gotemplate
{{define "purpose"}}
Build a Maven or Gradle project in a Dockerfile through this instance, with no file added to the build context and nothing of the mirror left in the image.
{{end}}

{{define "snippet:dockerfile.maven"}}
# Builds through KissMirror by default; from the upstreams with:
#   docker build --build-arg MAVEN_MIRROR= .
FROM maven:3.9-eclipse-temurin-21
ARG MAVEN_MIRROR={{.Host}}
WORKDIR /src
COPY . .
# The settings file lives for this step alone, outside the build context:
# the image does not carry it, and it holds no credential.
RUN <<EOF
set -e
settings="$(mktemp)"
if [ -n "$MAVEN_MIRROR" ]; then
cat > "$settings" <<XML
{{template "settings" .ForBuild}}
XML
else
echo '<settings/>' > "$settings"
fi
mvn -B -s "$settings" package
rm -f "$settings"
EOF
{{end}}

{{define "snippet:dockerfile.gradle"}}
# Builds through KissMirror by default; from the upstreams with:
#   docker build --build-arg MAVEN_MIRROR= .
FROM gradle:jdk21
ARG MAVEN_MIRROR={{.Host}}
WORKDIR /src
COPY . .
# The init script lives for this step alone, outside the build context: the
# image does not carry it, and it holds no credential.
RUN <<EOF
set -e
dir="$(mktemp -d)"
if [ -n "$MAVEN_MIRROR" ]; then
cat > "$dir/kissmirror.init.gradle.kts" <<KTS
{{template "init" .ForBuild}}
KTS
set -- --init-script "$dir/kissmirror.init.gradle.kts"
fi
gradle --no-daemon "$@" build
rm -rf "$dir"
EOF
{{end}}

{{define "check"}}
Build twice with `docker build --no-cache .`: the dashboard at {{.Host}}/ counts misses for the first build and hits for the second, and the second fetches nothing from the upstreams.
{{end}}

{{define "pitfalls"}}
The mirror is a build argument whose default is the mirror: a CI job builds through it with no flag, and `--build-arg MAVEN_MIRROR=` builds from the upstreams where the mirror cannot be reached.
The heredocs need BuildKit, the builder of Docker 23 and later, whose own Dockerfile syntax has them: no `# syntax=` line is needed, and none is written, since it would pull the frontend image from Docker Hub on every build.
A project with its own Maven or Gradle wrapper runs ./mvnw or ./gradlew in place of mvn or gradle: the wrapper's download of Maven or Gradle itself is not a Maven repository request and does not go through the mirror.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/maven/guides/gradle.tmpl`:

```gotemplate
{{define "purpose"}}
Point Gradle 8 and 9 at this instance: an init script rewrites mavenCentral(), google() and the Plugin Portal to the mirror in every build, so build files stay as they are; or the repositories in settings.gradle.kts, for a team that keeps them in the project.
{{end}}

{{define "snippet:init.gradle.kts"}}
{{template "init" .}}
{{end}}

{{define "snippet:settings.gradle.kts"}}
// settings.gradle.kts, at the top: this build's repositories, through
// KissMirror. dependencyResolutionManagement applies to the projects that
// declare no repositories of their own.
pluginManagement {
    repositories {
{{- if .PluginsHas}}
        maven {
            url = uri("{{.PluginsURL}}")
{{- if .Insecure}}
            isAllowInsecureProtocol = true
{{- end}}
        }
{{- else}}
        // {{.PluginsNote}}
        gradlePluginPortal()
{{- end}}
    }
}
dependencyResolutionManagement {
    repositories {
{{- if .CentralHas}}
        maven {
            url = uri("{{.CentralURL}}")
{{- if .Insecure}}
            isAllowInsecureProtocol = true
{{- end}}
        }
{{- else}}
        // {{.CentralNote}}
        mavenCentral()
{{- end}}
{{- if .GoogleHas}}
        maven {
            url = uri("{{.GoogleURL}}")
{{- if .Insecure}}
            isAllowInsecureProtocol = true
{{- end}}
        }
{{- else}}
        // {{.GoogleNote}}
        google()
{{- end}}
    }
}
{{end}}

{{define "snippet:gradle.check"}}
# Resolves one dependency and one plugin in an empty project, and prints the
# repository the dependency came from. grep exits 1 when it is not the
# mirror: under sh -e that stops the script, and that is the check failing.
# A Gradle that fails prints its log before the script stops.
{{- if .CentralNote}}
# {{.CentralNote}}
{{- end}}
{{- if .PluginsNote}}
# {{.PluginsNote}}
{{- end}}
dir="$(mktemp -d)"
cd "$dir"
echo 'rootProject.name = "kissmirror-check"' > settings.gradle.kts
cat > build.gradle.kts <<'EOF'
plugins {
    java
    id("com.github.ben-manes.versions") version "0.51.0"
}
repositories { mavenCentral() }
dependencies { implementation("org.apache.commons:commons-lang3:3.17.0") }
tasks.register("kissmirrorCheck") {
    val urls = repositories.filterIsInstance<MavenArtifactRepository>().map { it.url.toString() }
    val files = configurations.named("runtimeClasspath")
    doLast {
        urls.forEach { println("repository " + it) }
        files.get().forEach { println("resolved " + it.name) }
    }
}
EOF
gradle --no-daemon -q kissmirrorCheck > check.log || { cat check.log; exit 1; }
cat check.log
grep -qxF 'resolved commons-lang3-3.17.0.jar' check.log
grep -xF 'repository {{.CentralURL}}' check.log
cd - > /dev/null
rm -rf "$dir"
{{end}}

{{define "check"}}
{{- if .CentralHas}}
`gradle --info build | grep Downloading` names {{.CentralURL}}…{{if .PluginsHas}} and {{.PluginsURL}}…{{end}} for each file Gradle fetches. Build on two machines: the dashboard at {{.Host}}/ counts misses for the first and hits for the second.
{{- else}}
Until {{.Central}} is listed under `repos:`, `gradle --info build | grep Downloading` names repo.maven.apache.org.
{{- end}}
{{end}}

{{define "pitfalls"}}
The init script rewrites repositories by URL: a build that names Central, Google or the Plugin Portal by another URL (a trailing path, another host) keeps it, and so does one that declares a company repository.
A settings.gradle.kts whose dependencyResolutionManagement sets `repositoriesMode` to FAIL_ON_PROJECT_REPOS refuses the repositories a project declares; the init script only rewrites them, so it works either way.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/maven/guides/maven.tmpl`:

```gotemplate
{{define "purpose"}}
{{- if .CentralHas}}
Point Maven 3.9 and 4 at this instance: Maven Central through {{.Central}}{{if .GoogleHas}} and Google's repository through {{.Google}}{{end}}, one mirror per repository id, in ~/.m2/settings.xml. Build files stay as they are.
{{- else}}
Point Maven at this instance once {{.Central}} is listed under `repos:`: until then Maven Central is fetched from repo.maven.apache.org.
{{- end}}
{{end}}

{{define "snippet:settings.xml"}}
{{template "settings" .}}
{{end}}

{{define "snippet:maven.check"}}
# Resolves commons-lang3 into an empty local repository, so that every file
# is fetched, and prints the line that names the mirror it came from. grep
# exits 1 when no line does: that is the check failing, and Maven's log is
# printed before it stops.
{{- if .CentralNote}}
# {{.CentralNote}}
{{- end}}
repo="$(mktemp -d)"
mvn -B -Dmaven.repo.local="$repo" dependency:get -Dartifact=org.apache.commons:commons-lang3:3.17.0 -Dtransitive=false > "$repo.log" || { cat "$repo.log"; exit 1; }
grep -F 'Downloaded from kissmirror-{{.Central}}: {{.CentralURL}}org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar' "$repo.log" || { cat "$repo.log"; exit 1; }
rm -rf "$repo" "$repo.log"
{{end}}

{{define "check"}}
{{- if .CentralHas}}
`mvn -B dependency:get -Dartifact=org.apache.commons:commons-lang3:3.17.0` prints `Downloaded from kissmirror-{{.Central}}: {{.CentralURL}}…` for each file it fetches, and `curl -sI {{.CentralURL}}org/apache/commons/commons-lang3/maven-metadata.xml` shows an `X-KissMirror-Cache` header. Build on two machines: the dashboard at {{.Host}}/ counts misses for the first and hits for the second in the {{.Central}} row.
{{- else}}
Until {{.Central}} is listed under `repos:`, Maven prints `Downloaded from central: https://repo.maven.apache.org/…` for each file it fetches.
{{- end}}
{{end}}

{{define "pitfalls"}}
A build that declares Google's repository under another id than google needs its own `<mirror>`, with that id in `<mirrorOf>`, pointing at {{.GoogleURL}}.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/maven/guides/nexus.tmpl`:

```gotemplate
{{define "purpose"}}
Leave Nexus without changing a URL: the aliases keep /repository/<name>/ working, so settings files, init scripts and CI variables that name the Nexus paths go on as they are.
{{end}}

{{define "snippet:aliases.yaml"}}
# kissmirror.yaml: the Nexus paths, as aliases of the repos that now serve
# them. maven-public, Nexus's group, merged Central with the company's
# repositories; the mirror merges nothing, so it becomes an alias of
# {{.Central}}, whose pinned first upstream is the company repository (the
# private guide). Point clients at {{.Host}} in place of the Nexus host.
repos:
  {{.Central}}:
    aliases: [/repository/maven-central, /repository/maven-public]
{{- if .PrivateOwn}}
  {{.Private}}:
    aliases: [/repository/{{.Private}}]
{{- end}}
{{end}}

{{define "check"}}
`curl -sI {{.Host}}/repository/maven-central/org/apache/commons/commons-lang3/maven-metadata.xml` answers with an `X-KissMirror-Cache` header, as {{.CentralURL}}org/apache/commons/commons-lang3/maven-metadata.xml does.
{{end}}

{{define "pitfalls"}}
An alias is a second path to the same repo: its objects are stored once, and the dashboard counts them in the repo's row.
Nexus's hosted repositories (maven-releases, maven-snapshots) are hosted, not proxied: until the hosted step, they stay on Nexus and are served here as a company upstream (the private guide).
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/maven/guides/private.tmpl`:

```gotemplate
{{define "purpose"}}
Use a company Maven repository (a hosted Nexus or Artifactory repository) through this instance: as the first upstream of {{.Central}}, pinned to the company's groups, so that Maven and Gradle need nothing more than their usual settings; or as a repo of its own{{if .PrivateOwn}}, {{.Private}}{{end}}, which builds name as a repository.
{{end}}

{{define "snippet:settings.private.xml"}}
<!-- ~/.m2/settings.xml for a company repository served by the repo
     {{.Private}} of its own{{if not .PrivateOwn}} (rename it to the repo listed under repos:){{end}}.
     The profile adds it to every build; the server entry is its token,
     read from KISSMIRROR_TOKEN when Maven runs, and sent only when the
     mirror asks for one. -->
<settings xmlns="http://maven.apache.org/SETTINGS/1.2.0"
          xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
          xsi:schemaLocation="http://maven.apache.org/SETTINGS/1.2.0 https://maven.apache.org/xsd/settings-1.2.0.xsd">
  <servers>
    <server>
      <id>kissmirror-{{.Private}}</id>
      <username>token</username>
      <password>${env.KISSMIRROR_TOKEN}</password>
    </server>
  </servers>
  <mirrors>
{{- template "mirrors" .}}
  </mirrors>
  <profiles>
    <profile>
      <id>kissmirror-{{.Private}}</id>
      <repositories>
        <repository>
          <id>kissmirror-{{.Private}}</id>
          <url>{{.PrivateURL}}</url>
          <releases><enabled>true</enabled></releases>
          <snapshots><enabled>true</enabled></snapshots>
        </repository>
      </repositories>
    </profile>
  </profiles>
  <activeProfiles>
    <activeProfile>kissmirror-{{.Private}}</activeProfile>
  </activeProfiles>
</settings>
{{end}}

{{define "snippet:repos.private.yaml"}}
# kissmirror.yaml. The company repository as the first upstream of
# {{.Central}}, pinned to its groups by path: a com/acme artifact is asked
# of the company repository only, even while it is down, so a public
# artifact of the same name can never take its place (dependency
# confusion), and nothing else is ever asked of it.
repos:
  {{.Central}}:
    upstreams:
      - name: company
        url: https://nexus.corp/repository/releases/
        auth: { username: ci, password_file: /etc/kissmirror/maven-password }
        names: ["com/acme/*"]
      - preset: repo1.maven.org
  # Or a repo of its own, which settings.private.xml adds to every build.
  # Snapshots are served too: timestamped ones are verified and kept, plain
  # -SNAPSHOT files are revalidated every ttl.
  {{.Private}}:
    format: maven
    upstreams:
      - name: company
        url: https://nexus.corp/repository/maven-snapshots/
        auth: { username: ci, password_file: /etc/kissmirror/maven-password }
        ttl: 1m
{{end}}

{{define "check"}}
`curl -sI {{.CentralURL}}com/acme/<artifact>/<version>/<artifact>-<version>.pom` answers from the company repository, and the dashboard at {{.Host}}/ shows the company upstream in the {{.Central}} row; the request log names no com/acme path for Maven Central.
{{end}}

{{define "pitfalls"}}
A group the company repository publishes is pinned by its path (`com/acme/*`), not by its groupId: pins of a maven repo match the path below the repo, and so does the deny list, which matches `groupId:artifactId` too (`org.example:bad-lib`).
Maven 4 asks a repository for its .meta/prefixes.txt, and then only for the paths that file lists: Maven Central's does not list com/acme. So a repo with more than one upstream, or with a pin, answers 404 for that file, which turns Maven 4's filter off for it, and a repo with one upstream and no pin serves that upstream's own.
A company repository that publishes no checksum files has its artifacts stored unverified, with an event on the dashboard: Nexus and Artifactory publish .sha1 beside every file.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/maven/guides/sbt.tmpl`:

```gotemplate
{{define "purpose"}}
Point sbt at this instance: ~/.sbt/repositories names the mirror, and `-Dsbt.override.build.repos=true` makes every build resolve through it alone.
{{end}}

{{define "snippet:repositories"}}
# ~/.sbt/repositories replaces the repositories of the sbt launcher and,
# with sbt.override.build.repos, those of every build. sbt.repository.config
# names the file, so that sbt reads it wherever its own home is.
{{- if .CentralNote}}
# {{.CentralNote}}
{{- end}}
{{- if .GoogleNote}}
# {{.GoogleNote}}
{{- end}}
mkdir -p ~/.sbt
cat > ~/.sbt/repositories <<'EOF'
[repositories]
  local
{{- if .CentralHas}}
  {{.Central}}: {{.CentralURL}}{{if .Insecure}}, allowInsecureProtocol{{end}}
{{- else}}
  maven-central
{{- end}}
{{- if .GoogleHas}}
  {{.Google}}: {{.GoogleURL}}{{if .Insecure}}, allowInsecureProtocol{{end}}
{{- end}}
EOF
export SBT_OPTS="${SBT_OPTS:+$SBT_OPTS }-Dsbt.override.build.repos=true -Dsbt.repository.config=$HOME/.sbt/repositories"
{{end}}

{{define "check"}}
With the SBT_OPTS the snippet exported (-Dsbt.override.build.repos and -Dsbt.repository.config), `sbt update` resolves the build's dependencies through the mirror, and the dashboard at {{.Host}}/ counts them in the {{.Central}} row.
{{end}}

{{define "pitfalls"}}
sbt looks for ~/.sbt/repositories in the home of the user it runs as, which an image may set apart from $HOME (a container run as root with HOME=/home/sbtuser): the snippet names the file in SBT_OPTS with -Dsbt.repository.config, so keep that flag where SBT_OPTS is set another way.
sbt plugins published in the Ivy layout (repo.scala-sbt.org) are not a Maven repository: a build that needs them keeps that repository in the file, after the mirror.
{{template "pitfalls:common" .}}
{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/maven/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/maven/guides internal/format/maven/guides.go internal/format/maven/guides_test.go
git commit -m "feat(maven): guides for Maven, Gradle, sbt, Dockerfiles, a company repository and the Nexus drop-in (maven spec §7, §12)"
```

---

### Task 4: Format maven: the layout, checksums, the 404 memory and the handler; registration

The format itself (maven spec §4, §5.3, §6, §12). `layout.go` parses a path into group, artifact, version and file and sorts it into its class; `checksum.go` reads a checksum file's first token and computes digests over a stream; `absent.go` is the bounded memory of upstream 404s. The handler serves metadata with `ServeRevalidated`, computes its checksum files over `Page.Open` (up to 64 MiB, stopping when the client leaves), anchors each artifact on its `.sha256` or `.sha1` obtained through `OpenFile` (re-asking what the 404 memory skipped before concluding there is no checksum), serves checksum files from the artifact's upstream, answers `.meta/prefixes.txt` with 404 on a repo with several upstreams or a pin, and passes listings through. `PackageName` returns `groupId:artifactId`. The format is registered in the binary; `kissmirror config check` and serve's start warn about `names` entries that are not paths.

**Files:**
- Create: `internal/format/maven/layout.go`
- Create: `internal/format/maven/checksum.go`
- Create: `internal/format/maven/absent.go`
- Create: `internal/format/maven/package.go`
- Create: `internal/format/maven/events.go`
- Create: `internal/format/maven/maven.go`
- Create: `internal/format/maven/handler.go`
- Replace: `cmd/kissmirror/formats.go`
- Replace: `cmd/kissmirror/config_cmd.go`
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `internal/format/maven/harness_test.go`
- Test: `internal/format/maven/layout_test.go`
- Test: `internal/format/maven/checksum_test.go`
- Test: `internal/format/maven/absent_test.go`
- Test: `internal/format/maven/handler_test.go`
- Test: `internal/format/maven/sendfile_test.go`
- Test: `internal/format/maven/names_test.go`
- Test: `internal/format/maven/fuzz_test.go`
- Test: `internal/format/maven/lowdisk_test.go`
- Test: `cmd/kissmirror/maven_cmd_test.go`
- Test: `cmd/kissmirror/serve_maven_test.go`

**Interfaces:**
- Consumes: Task 1 (`Page.Open`), Task 2 (`FormatMaven`), Task 3 (`Templates`); the engine's `Page`, `ServeRevalidated`, `ServeFile`, `ServePassthrough`, `OpenFile`, `Held`, `Candidates`, `Record`, `Fail`; `metrics.Events`.
- Produces: `type Format`; `func New(d format.Deps) *Format`; `Name() string` = `"maven"`; `Handler`, `PackageName`, `Guides`; `func NameWarnings(cfg *config.Config) []NameWarning`; `newFormats` returns a `"maven"` entry; fuzz targets `FuzzMavenPath`, `FuzzMavenChecksum`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/maven/harness_test.go`:

```go
package maven

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

func sha256Of(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

func sha1Of(body string) string {
	s := sha1.Sum([]byte(body))
	return hex.EncodeToString(s[:])
}

// computeSum is the digest a metadata checksum file holds (§4.2) of b.
func computeSum(algo string, b []byte) string {
	sum, err := digest(algo, bytes.NewReader(b))
	if err != nil {
		panic(err)
	}
	return sum
}

// testDeps are the deps of a format that serves nothing: PackageName and
// the guides need no engine.
func testDeps() format.Deps { return format.Deps{} }

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ the way Maven Central
// does: an ETag, conditional requests, 404 for what it does not have. A
// path in redirects answers 303 to another URL, as the Gradle Plugin
// Portal does. It counts the requests of each path.
type fakeUpstream struct {
	*httptest.Server
	mu        sync.Mutex
	files     map[string]string // path below the base → body
	redirects map[string]string // path below the base → absolute URL
	hits      map[string]int    // path below the base → count
	down      bool              // every request fails with 500
	base      string            // "/up/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, redirects: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, u.base)
		u.mu.Lock()
		u.hits[p]++
		body, ok := u.files[p]
		to, redirected := u.redirects[p]
		down := u.down
		u.mu.Unlock()
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case redirected:
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		etag := `"` + sha256Of(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header()["Content-Type"] = nil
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

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

func (u *fakeUpstream) redirect(p, to string) {
	u.mu.Lock()
	u.redirects[p] = to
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
	return u.hits[p]
}

// asked lists the paths below the base the upstream was asked for, sorted.
func (u *fakeUpstream) asked() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for p := range u.hits {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// publish puts an artifact on an upstream with the checksum files named in
// sums ("sha1", "sha256", "md5"), each computed from the body.
func (u *fakeUpstream) publish(p, body string, sums ...string) {
	u.put(p, body)
	for _, a := range sums {
		u.put(p+"."+a, computeSum(a, []byte(body)))
	}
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

// rigOptions shape a rig.
type rigOptions struct {
	upstreams []string // names, in order; default one, "up"
	names     map[string][]string
	fileHosts map[string][]string
	ttl       time.Duration // default 10m; -1 for 0
	deny      []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /maven the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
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
	switch o.ttl {
	case 0:
		o.ttl = 10 * time.Minute
	case -1:
		o.ttl = 0
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "maven", Format: config.FormatMaven, Deny: o.deny},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t, "/"+name+"/")
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl}, Names: o.names[name],
			FileHosts: o.fileHosts[name], NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: st, Index: nopIndex{}, Registry: g.reg,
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

// restart builds a new format over the same engine and store, as a restart
// of the process leaves it: the events raised are forgotten.
func (g *rig) restart() {
	if g.front != nil {
		g.front.Close()
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Config: g.cfg})
	g.front = httptest.NewServer(http.StripPrefix("/maven", g.fmt.Handler(g.repo)))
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
	req, err := http.NewRequest(method, g.front.URL+"/maven/"+p, nil)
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

// refused asks for a path whose fill must fail its check, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the check passed).
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/maven/" + p)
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
	return store.ID{Repo: "maven", Upstream: upstream, Key: key}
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

// keys lists the keys the store holds, sorted, as upstream:key.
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

const (
	lang3Dir  = "org/apache/commons/commons-lang3/3.17.0/"
	lang3Jar  = lang3Dir + "commons-lang3-3.17.0.jar"
	lang3Pom  = lang3Dir + "commons-lang3-3.17.0.pom"
	lang3Meta = "org/apache/commons/commons-lang3/maven-metadata.xml"
	jarBody   = "PK\x03\x04 KM-MAVEN-OK commons-lang3"
	pomBody   = "<project><artifactId>commons-lang3</artifactId></project>"
	metaG1    = "<metadata><versioning><latest>3.17.0</latest><versions><version>3.17.0</version></versions></versioning></metadata>"
	metaG2    = "<metadata><versioning><latest>3.18.0</latest><versions><version>3.17.0</version><version>3.18.0</version></versions></versioning></metadata>"
)
```

Create `internal/format/maven/layout_test.go`:

```go
package maven

import "testing"

func TestClassify(t *testing.T) {
	type want struct {
		class                          class
		group, artifact, version, algo string
		timestamped                    bool
	}
	lang3 := "org/apache/commons/commons-lang3/3.17.0/"
	snap := "com/acme/widget/1.0-SNAPSHOT/"
	for p, w := range map[string]want{
		// Listings: a trailing "/", the root, and a last segment that names a
		// directory by the apk rule.
		"":                                  {class: classListing},
		"org/":                              {class: classListing},
		"org/apache/commons/commons-lang3":  {class: classListing},
		"org/apache/commons/commons-lang3/": {class: classListing},
		lang3[:len(lang3)-1]:                {class: classListing},
		"com/google/guava/guava/31.1-jre":   {class: classListing},
		"javax/inject/javax.inject":         {class: classListing},
		"org/hibernate/hibernate-core/6.0.0.Final": {class: classListing},
		snap[:len(snap)-1]:                         {class: classListing},
		// A file below the root that fits nothing is proxied, never stored.
		"org/apache/commons/archetype-catalog.xml":      {class: classListing},
		lang3 + "maven-metadata.xml.asc":                {class: classListing},
		lang3 + "other-3.17.0.jar":                      {class: classListing},
		lang3 + "commons-lang3-3.17.0":                  {class: classListing},
		lang3 + "commons-lang3-3.17.0.":                 {class: classListing},
		lang3 + "commons-lang3-3.17.0-.jar":             {class: classListing},
		lang3 + "commons-lang3-3.17.0-sources":          {class: classListing},
		lang3 + "commons-lang3-3.17.0.sha1":             {class: classListing},
		"commons-lang3/3.17.0/commons-lang3-3.17.0.jar": {class: classListing}, // no group segment
		snap + "widget-1.0-20260926.jar":                {class: classListing},
		snap + "widget-1.0-20260926.101500-.jar":        {class: classListing},
		snap + "widget-1.1-SNAPSHOT.jar":                {class: classListing},
		// Metadata at every level, and its computed checksums.
		"org/apache/commons/commons-lang3/maven-metadata.xml":        {class: classMetadata},
		"org/apache/maven/plugins/maven-metadata.xml":                {class: classMetadata},
		snap + "maven-metadata.xml":                                  {class: classMetadata},
		"maven-metadata.xml":                                         {class: classMetadata},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha1":   {class: classMetadataSum, algo: "sha1"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.md5":    {class: classMetadataSum, algo: "md5"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha256": {class: classMetadataSum, algo: "sha256"},
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha512": {class: classMetadataSum, algo: "sha512"},
		// Artifacts: a jar, a pom, a module, a classifier, an aar, a plugin
		// marker.
		lang3 + "commons-lang3-3.17.0.jar":                   {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.pom":                   {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.module":                {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0-sources.jar":           {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		lang3 + "commons-lang3-3.17.0.tar.gz":                {classArtifact, "org.apache.commons", "commons-lang3", "3.17.0", "", false},
		"androidx/core/core/1.13.1/core-1.13.1.aar":          {classArtifact, "androidx.core", "core", "1.13.1", "", false},
		"com/google/guava/guava/31.1-jre/guava-31.1-jre.jar": {classArtifact, "com.google.guava", "guava", "31.1-jre", "", false},
		"org/jetbrains/kotlin/jvm/org.jetbrains.kotlin.jvm.gradle.plugin/2.0.0/org.jetbrains.kotlin.jvm.gradle.plugin-2.0.0.pom": {
			classArtifact, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.0.0", "", false},
		"junit/junit/4.13.2/junit-4.13.2.jar": {classArtifact, "junit", "junit", "4.13.2", "", false},
		// Checksums and signatures of artifacts.
		lang3 + "commons-lang3-3.17.0.jar.sha1":     {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha1", false},
		lang3 + "commons-lang3-3.17.0.jar.md5":      {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "md5", false},
		lang3 + "commons-lang3-3.17.0.jar.sha256":   {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha256", false},
		lang3 + "commons-lang3-3.17.0.jar.sha512":   {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "sha512", false},
		lang3 + "commons-lang3-3.17.0.jar.asc":      {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc", false},
		lang3 + "commons-lang3-3.17.0.jar.asc.sha1": {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc.sha1", false},
		lang3 + "commons-lang3-3.17.0.pom.asc.md5":  {classChecksum, "org.apache.commons", "commons-lang3", "3.17.0", "asc.md5", false},
		// Snapshots: timestamped files are artifacts, plain ones are raw.
		snap + "widget-1.0-20260926.101500-3.jar":       {classArtifact, "com.acme", "widget", "1.0-SNAPSHOT", "", true},
		snap + "widget-1.0-20260926.101500-3-tests.jar": {classArtifact, "com.acme", "widget", "1.0-SNAPSHOT", "", true},
		snap + "widget-1.0-20260926.101500-3.pom.sha1":  {classChecksum, "com.acme", "widget", "1.0-SNAPSHOT", "sha1", true},
		snap + "widget-1.0-SNAPSHOT.jar":                {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "", false},
		snap + "widget-1.0-SNAPSHOT-sources.jar":        {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "", false},
		snap + "widget-1.0-SNAPSHOT.jar.sha1":           {classSnapshot, "com.acme", "widget", "1.0-SNAPSHOT", "sha1", false},
		// Other: the root's files and the dot directories.
		"archetype-catalog.xml":                          {class: classOther},
		"robots.txt":                                     {class: classOther},
		".meta/prefixes.txt":                             {class: classOther},
		".index/nexus-maven-repository-index.gz":         {class: classOther},
		".index/nexus-maven-repository-index.properties": {class: classOther},
		"maven-metadata.xml.asc":                         {class: classOther},
	} {
		l := classify(p)
		got := want{l.class, l.group, l.artifact, l.version, l.algo, l.timestamped}
		if got != w {
			t.Errorf("classify(%q) = %+v (%s), want %+v (%s)", p, got, got.class, w, w.class)
		}
		if l.path != p {
			t.Errorf("classify(%q).path = %q", p, l.path)
		}
	}
}

func TestPackageName(t *testing.T) {
	f := New(testDeps())
	for key, want := range map[string]string{
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar":      "org.apache.commons:commons-lang3",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar.sha1": "org.apache.commons:commons-lang3",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-SNAPSHOT.jar":                  "com.acme:widget",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-20260926.101500-3.jar":         "com.acme:widget",
		"org/apache/commons/commons-lang3/maven-metadata.xml":                   "",
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha1":              "",
		"archetype-catalog.xml":                    "",
		"org/apache/commons/commons-lang3/3.17.0/": "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestTimestampLen(t *testing.T) {
	for s, want := range map[string]int{
		"20260926.101500-3.jar":   17,
		"20260926.101500-321.jar": 19,
		"20260926.101500-.jar":    0,
		"20260926.101500-":        0,
		"2026092.101500-3.jar":    0,
		"20260926-101500-3.jar":   0,
		"20260926.10150a-3.jar":   0,
		"":                        0,
	} {
		if got := timestampLen(s); got != want {
			t.Errorf("timestampLen(%q) = %d, want %d", s, got, want)
		}
	}
}
```

Create `internal/format/maven/checksum_test.go`:

```go
package maven

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadChecksum(t *testing.T) {
	sha1Hex := "b6dfe5a2ff7c4fea6cb8e1e3ee4e3bd2b1b2d8a1"
	sha256Hex := "6b4b2d6f5e4b3d1c9a8f7e6d5c4b3a2918f7e6d5c4b3a291807f6e5d4c3b2a19"
	for _, c := range []struct {
		name, body string
		digits     int
		want       string
	}{
		{"alone", sha1Hex, 40, sha1Hex},
		{"newline", sha1Hex + "\n", 40, sha1Hex},
		{"trailing file name", sha1Hex + "  commons-lang3-3.17.0.jar\n", 40, sha1Hex},
		{"upper case", strings.ToUpper(sha1Hex), 40, sha1Hex},
		{"CRLF", sha1Hex + "\r\n", 40, sha1Hex},
		{"leading space", "  \n" + sha1Hex, 40, sha1Hex},
		{"sha256", sha256Hex + " *file.jar", 64, sha256Hex},
		{"empty", "", 40, ""},
		{"blank", " \n\t", 40, ""},
		{"garbage", "<html>not found</html>", 40, ""},
		{"not hex", strings.Repeat("g", 40), 40, ""},
		{"too short", sha1Hex[:39], 40, ""},
		{"too long", sha1Hex + "0", 40, ""},
		{"a sha256 where a sha1 is asked", sha256Hex, 40, ""},
		{"a sha1 where a sha256 is asked", sha1Hex, 64, ""},
		{"the token of another form", "SHA1(file.jar)= " + sha1Hex, 40, ""},
		{"past 4 KiB", strings.Repeat(" ", maxChecksumRead) + sha1Hex, 40, ""},
		{"cut at 4 KiB", strings.Repeat(" ", maxChecksumRead-20) + sha1Hex, 40, ""},
		{"just within 4 KiB", strings.Repeat(" ", maxChecksumRead-40) + sha1Hex, 40, sha1Hex},
	} {
		if got := readChecksum(strings.NewReader(c.body), c.digits); got != c.want {
			t.Errorf("%s: readChecksum = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestComputeSum(t *testing.T) {
	// The digests of "abc", as every reference lists them.
	for algo, want := range map[string]string{
		"sha1":   "a9993e364706816aba3e25717850c26c9cd0d89d",
		"md5":    "900150983cd24fb0d6963f7d28e17f72",
		"sha256": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		"sha512": "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
		"sha384": "",
	} {
		if got := computeSum(algo, []byte("abc")); got != want {
			t.Errorf("computeSum(%s) = %q, want %q", algo, got, want)
		}
	}
}

// A computed checksum stops reading when the request's context ends (§4.2):
// a client that went away does not leave the mirror hashing a file for it.
func TestStreamSumStopsWithTheRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancelAfterRead{r: strings.NewReader(strings.Repeat("x", 1<<20)), cancel: cancel}
	if _, err := streamSum(ctx, "sha1", io.NopCloser(r)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if r.reads != 1 {
		t.Errorf("read %d times after the request ended, want 1 read before", r.reads)
	}
	sum, err := streamSum(context.Background(), "sha1", io.NopCloser(strings.NewReader("abc")))
	if err != nil || sum != computeSum("sha1", []byte("abc")) {
		t.Errorf("sum %q, %v", sum, err)
	}
}

// cancelAfterRead ends the context after its first read.
type cancelAfterRead struct {
	r      io.Reader
	cancel context.CancelFunc
	reads  int
}

func (c *cancelAfterRead) Read(p []byte) (int, error) {
	c.reads++
	n, err := c.r.Read(p[:min(len(p), 512)])
	c.cancel()
	return n, err
}
```

Create `internal/format/maven/absent_test.go`:

```go
package maven

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// A file the upstream does not have is asked once per not_found_ttl: a
// second build asks the upstream nothing (§8.2), whether its client asks
// with a GET or, as Gradle does for a plugin marker's .jar, with a HEAD.
func TestNotFoundIsRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	marker := "org/example/greeting/org.example.greeting.gradle.plugin/1.0/org.example.greeting.gradle.plugin-1.0.jar"
	module := lang3Dir + "commons-lang3-3.17.0.module"
	for i := 0; i < 2; i++ {
		resp, _ := g.do(http.MethodHead, marker)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("HEAD %d: %d", i, resp.StatusCode)
		}
		g.want(module, http.StatusNotFound, "", cache.NotFound)
		g.want(module+".sha1", http.StatusNotFound, "", cache.NotFound)
	}
	for _, p := range []string{marker, marker + ".sha256", marker + ".sha1", module, module + ".sha256", module + ".sha1"} {
		if n := g.up().hitsOf(p); n != 1 {
			t.Errorf("%s asked %d times, want 1", p, n)
		}
	}
	// Published since: it is found once the not_found_ttl (a minute in the
	// rig) is over, not before.
	g.up().publish(module, "{}", "sha1")
	g.want(module, http.StatusNotFound, "", cache.NotFound)
	g.clock.advance(2 * time.Minute)
	g.want(module, http.StatusOK, "{}", cache.Miss)
	g.want(module+".sha1", http.StatusOK, sha1Of("{}"), cache.Hit)
}

// With several upstreams, a 404 is remembered for the upstream that gave
// it: the next one is asked, and remembered in turn.
func TestNotFoundIsRememberedPerUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	g.up("second").publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	none := lang3Dir + "commons-lang3-3.17.0-none.jar"
	g.want(none, http.StatusNotFound, "", cache.NotFound)
	g.want(none, http.StatusNotFound, "", cache.NotFound)
	for _, u := range []string{"first", "second"} {
		if n := g.up(u).hitsOf(none); n != 1 {
			t.Errorf("%s asked %d times, want 1", u, n)
		}
	}
	// A path only the second has, asked while the first said 404 recently,
	// goes straight to the second.
	g.clock.advance(2 * time.Minute)
	g.up("second").publish(none, "late", "sha1")
	g.want(none, http.StatusOK, "late", cache.Miss)
}

// The memory is an LRU of maxAbsent entries: made-up paths cannot grow it.
func TestAbsentBounded(t *testing.T) {
	a := newAbsent()
	now := time.Now()
	for i := range maxAbsent + 100 {
		a.put(absentKey{"r", "u", strconv.Itoa(i)}, now)
	}
	if n := a.len(); n != maxAbsent {
		t.Errorf("%d entries, want %d", n, maxAbsent)
	}
	if a.fresh(absentKey{"r", "u", "0"}, time.Minute, now) {
		t.Error("the oldest entry was kept")
	}
	if !a.fresh(absentKey{"r", "u", strconv.Itoa(maxAbsent + 99)}, time.Minute, now) {
		t.Error("the newest entry was dropped")
	}
	if a.fresh(absentKey{"r", "u", strconv.Itoa(maxAbsent + 99)}, time.Minute, now.Add(time.Minute)) {
		t.Error("an entry outlived its ttl")
	}
	if n := a.len(); n != maxAbsent-1 {
		t.Errorf("%d entries after an expiry, want %d", n, maxAbsent-1)
	}
}

// The memory saves requests, and never decides that an artifact goes
// unverified (§4.3): a checksum file remembered as absent, published since,
// is asked again before the artifact is stored without a checksum. So a
// client that asks for the .sha1 of a version not yet released cannot turn
// off the check of that version's first fill.
func TestRememberedChecksum404IsAskedAgain(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Jar+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.up().publish(lang3Jar, jarBody, "sha1")
	tampered := []byte(jarBody)
	tampered[len(tampered)-1] ^= 1
	g.up().put(lang3Jar, string(tampered))
	if !g.refused(lang3Jar) {
		t.Fatal("a tampered artifact was served whole")
	}
	if g.held("up", lang3Jar) {
		t.Fatalf("a tampered artifact was stored: %+v", g.meta("up", lang3Jar))
	}
	if evs := g.eventsWith("no checksum"); len(evs) != 0 {
		t.Errorf("events %q, want none", evs)
	}
	// The good bytes are stored, verified through the .sha1 asked again.
	g.up().put(lang3Jar, jarBody)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
	// Central's .sha256, never published, is asked again only while no
	// checksum was found: once per fill here, not per checksum request.
	if n := g.up().hitsOf(lang3Jar + ".sha256"); n != 1 {
		t.Errorf("the .sha256 was asked %d times, want 1", n)
	}
}

// A checksum file the upstream does not publish beside an artifact the
// mirror holds is asked of the upstream once per not_found_ttl, not once
// per request (§4.3, §8.2): a client that asks for every algorithm, or a
// loop, must not reach the upstream through the held artifact. With two
// upstreams too, where the artifact's upstream answers for its files.
func TestMissingChecksumBesideAHeldArtifactIsRemembered(t *testing.T) {
	for _, ups := range [][]string{nil, {"first", "second"}} {
		g := newRig(t, rigOptions{upstreams: ups})
		name := "up"
		if ups != nil {
			name = "first"
		}
		g.up(name).publish(lang3Jar, jarBody, "sha1")
		g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
		for i := 0; i < 3; i++ {
			g.want(lang3Jar+".sha512", http.StatusNotFound, "", cache.NotFound)
			g.want(lang3Jar+".sha256", http.StatusNotFound, "", cache.NotFound)
		}
		for _, p := range []string{lang3Jar + ".sha512", lang3Jar + ".sha256"} {
			if n := g.up(name).hitsOf(p); n > 1 {
				t.Errorf("%v: %s was asked of the upstream %d times, want at most 1", ups, p, n)
			}
			if ups != nil && g.up("second").hitsOf(p) != 0 {
				t.Errorf("%s was asked of the second upstream", p)
			}
		}
		g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	}
}
```

Create `internal/format/maven/handler_test.go`:

```go
package maven

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// The resolve order of §4.3: .sha256 first; the artifact is verified with
// it, and the checksum file the mirror fetched is the one a client gets.
func TestArtifactVerifiedThroughItsSha256(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha256", "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha256" {
		t.Errorf("verified %q, want the sha256 of the .sha256 file", m.Verified)
	}
	if got := g.up().hitsOf(lang3Jar + ".sha1"); got != 0 {
		t.Errorf("the .sha1 was asked %d times; the .sha256 answered", got)
	}
	// The checksum file is served from the store, as the upstream wrote it.
	g.want(lang3Jar+".sha256", http.StatusOK, sha256Of(jarBody), cache.Hit)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
	if got := g.up().hitsOf(lang3Jar); got != 1 {
		t.Errorf("the artifact was asked %d times, want 1", got)
	}
	if got := g.up().hitsOf(lang3Jar + ".sha256"); got != 1 {
		t.Errorf("the .sha256 was asked %d times, want 1", got)
	}
}

// Central publishes no .sha256: its 404 moves on to the .sha1.
func TestArtifactVerifiedThroughItsSha1(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1", "md5")
	g.up().put(lang3Jar+".sha1", strings.ToUpper(sha1Of(jarBody))+"  commons-lang3-3.17.0.jar\r\n")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
	if m := g.meta("up", lang3Jar); m.Name != "org.apache.commons:commons-lang3" {
		t.Errorf("listed under %q, want groupId:artifactId", m.Name)
	}
	g.want(lang3Jar+".sha1", http.StatusOK, strings.ToUpper(sha1Of(jarBody))+"  commons-lang3-3.17.0.jar\r\n", cache.Hit)
	// The .md5 is a checksum file like the others: fetched once and kept.
	g.want(lang3Jar+".md5", http.StatusOK, computeSum("md5", []byte(jarBody)), cache.Miss)
	g.want(lang3Jar+".md5", http.StatusOK, "", cache.Hit)
	if got := g.up().hitsOf(lang3Jar + ".md5"); got != 1 {
		t.Errorf("the .md5 was asked %d times, want 1", got)
	}
	if n := len(g.eventsWith("no checksum")); n != 0 {
		t.Errorf("%d no-checksum events for a verified artifact", n)
	}
}

// An unreadable .sha256 is no checksum, never a check that passes: the
// .sha1 is asked next.
func TestUnreadableSha256FallsBackToSha1(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Jar+".sha256", "<html>oops</html>")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
}

// An upstream that publishes no checksum: the artifact is stored with no
// hash, and one info event per repo per start names the first such path.
func TestArtifactWithoutChecksum(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody)
	g.up().publish(lang3Pom, pomBody)
	g.up().put(lang3Dir+"commons-lang3-3.17.0-bad.jar", "x")
	g.up().put(lang3Dir+"commons-lang3-3.17.0-bad.jar.sha1", "garbage")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "" {
		t.Errorf("verified %q, want none", m.Verified)
	}
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Miss)
	g.want(lang3Dir+"commons-lang3-3.17.0-bad.jar", http.StatusOK, "x", cache.Miss)
	evs := g.eventsWith("no checksum")
	if len(evs) != 1 || !strings.Contains(evs[0], lang3Jar) {
		t.Fatalf("events %q, want one naming %s", evs, lang3Jar)
	}
	// Both files were asked before the artifact, each once.
	for _, p := range []string{lang3Jar + ".sha256", lang3Jar + ".sha1", lang3Jar} {
		if got := g.up().hitsOf(p); got != 1 {
			t.Errorf("%s asked %d times, want 1", p, got)
		}
	}
	// A path that does not exist raises nothing.
	g.restart()
	g.want(lang3Dir+"commons-lang3-3.17.0-none.jar", http.StatusNotFound, "", cache.NotFound)
	if evs := g.eventsWith("no checksum"); len(evs) != 1 {
		t.Errorf("events %q after a 404, want the first one alone", evs)
	}
	// After a restart the next such artifact raises one again.
	g.up().publish(lang3Dir+"commons-lang3-3.17.0-tests.jar", "tests")
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar", http.StatusOK, "tests", cache.Miss)
	if evs := g.eventsWith("no checksum"); len(evs) != 2 {
		t.Errorf("events %q after a restart, want two", evs)
	}
}

// A mismatch answers 502 (or a broken transfer), stores nothing, counts,
// and warns. The good copy, once stored, keeps serving whatever the
// upstream holds after (acceptance 2).
func TestArtifactMismatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	tampered := []byte(jarBody)
	tampered[len(tampered)-1] ^= 1
	g.up().put(lang3Jar, string(tampered))
	if !g.refused(lang3Jar) {
		t.Fatal("a tampered artifact was served whole")
	}
	if g.held("up", lang3Jar) {
		t.Fatal("a tampered artifact was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="maven",upstream="up"}`); len(got) != 1 || !strings.HasSuffix(got[0], " 1") {
		t.Errorf("hash mismatch metric %q", got)
	}
	if evs := g.eventsWith("hash mismatch"); len(evs) != 1 {
		t.Errorf("events %q, want one hash mismatch", evs)
	}
	g.up().put(lang3Jar, jarBody)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.up().put(lang3Jar, string(tampered))
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
}

func TestArtifactNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Jar, http.StatusNotFound, "", cache.NotFound)
	if keys := g.keys(); len(keys) != 0 {
		t.Errorf("stored %q for a 404", keys)
	}
}

func TestArtifactUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().setDown(true)
	g.want(lang3Jar, http.StatusBadGateway, "", cache.Failed)
	g.up().setDown(false)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.up().setDown(true)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
}

// A HEAD for an artifact not held is proxied; the checksum file is kept.
func TestArtifactHeadOnMiss(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	resp, _ := g.do(http.MethodHead, lang3Jar)
	g.settle()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD: %d", resp.StatusCode)
	}
	if g.held("up", lang3Jar) {
		t.Error("a HEAD stored the artifact")
	}
	if !g.held("up", lang3Jar+".sha1") {
		t.Error("the checksum file was not kept")
	}
}

// The Gradle Plugin Portal answers some artifacts and their .sha256 with a
// 303 to a host of its file_hosts (§4.3): the engine follows it.
func TestPluginPortalRedirect(t *testing.T) {
	files := newUpstream(t, "/")
	plugin := "org/example/greeting/org.example.greeting.gradle.plugin/1.0/org.example.greeting.gradle.plugin-1.0.pom"
	impl := "org/example/greeting-plugin/1.0/greeting-plugin-1.0.jar"
	implBody := "PK plugin"
	g := newRig(t, rigOptions{fileHosts: map[string][]string{"up": {"127.0.0.1"}}})
	g.up().publish(plugin, "<project/>", "sha1")
	hashed := "org/example/greeting-plugin/1.0/" + sha256Of(implBody) + "/greeting-plugin-1.0.jar"
	files.put(hashed, implBody)
	files.put(hashed+".sha256", sha256Of(implBody))
	g.up().redirect(impl, files.URL+"/"+hashed)
	g.up().redirect(impl+".sha256", files.URL+"/"+hashed+".sha256")
	g.up().put(impl+".sha1", sha1Of(implBody))
	g.want(plugin, http.StatusOK, "<project/>", cache.Miss)
	g.want(impl, http.StatusOK, implBody, cache.Miss)
	if m := g.meta("up", impl); m.Verified != "sha256" {
		t.Errorf("verified %q, want the redirected .sha256", m.Verified)
	}
	g.want(impl+".sha256", http.StatusOK, sha256Of(implBody), cache.Hit)
	if files.hitsOf(hashed) != 1 {
		t.Errorf("the redirected artifact was asked %d times", files.hitsOf(hashed))
	}
}

// Metadata is revalidated every ttl with a max-age of the ttl, and its
// checksum files are computed from the bytes held, never fetched (§4.2).
func TestMetadataAndItsComputedChecksums(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put(lang3Meta, metaG1)
	g.up().put(lang3Meta+".sha1", "0000000000000000000000000000000000000000")
	resp := g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("Cache-Control %q, want max-age=600", cc)
	}
	for _, algo := range sumAlgos {
		resp := g.want(lang3Meta+"."+algo, http.StatusOK, computeSum(algo, []byte(metaG1)), cache.Hit)
		if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
			t.Errorf("%s: Cache-Control %q", algo, cc)
		}
		if g.up().hitsOf(lang3Meta+"."+algo) != 0 {
			t.Errorf("the upstream was asked for the metadata's %s", algo)
		}
	}
	// The upstream publishes g2; within the ttl the pair is still g1's.
	g.up().put(lang3Meta, metaG2)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Hit)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG1)), cache.Hit)
	// Past the ttl, the checksum request revalidates the metadata, and the
	// metadata then served is the one the checksum was computed over.
	g.clock.advance(11 * time.Minute)
	g.want(lang3Meta+".sha256", http.StatusOK, computeSum("sha256", []byte(metaG2)), cache.Miss)
	g.want(lang3Meta, http.StatusOK, metaG2, cache.Hit)
	if n := g.up().hitsOf(lang3Meta); n != 2 {
		t.Errorf("the metadata was asked %d times, want 2", n)
	}
	// HEAD carries the length and no body.
	resp, body := g.do(http.MethodHead, lang3Meta+".md5")
	if resp.StatusCode != http.StatusOK || body != "" || resp.ContentLength != 32 {
		t.Errorf("HEAD: %d, %q, length %d", resp.StatusCode, body, resp.ContentLength)
	}
}

// A computed checksum is over the whole file the mirror holds, streamed
// rather than read into memory (§4.2), and only for a metadata-sized file:
// one of up to upstream.MaxPage bytes gets its digest, a larger one a 502,
// without being read, while the file itself is still served whole.
func TestMetadataChecksumOfALargeFile(t *testing.T) {
	g := newRig(t, rigOptions{})
	fits := strings.Repeat("x", upstream.MaxPage)
	g.up().put(lang3Meta, fits)
	g.want(lang3Meta, http.StatusOK, "", cache.Miss)
	g.want(lang3Meta+".sha256", http.StatusOK, computeSum("sha256", []byte(fits)), cache.Hit)
	fits = ""
	other := "org/other/lib/maven-metadata.xml"
	g.up().put(other, strings.Repeat("x", upstream.MaxPage+1))
	g.want(other, http.StatusOK, "", cache.Miss)
	if m := g.meta("up", other); m.Size != upstream.MaxPage+1 {
		t.Fatalf("stored %d bytes, want %d", m.Size, upstream.MaxPage+1)
	}
	for _, algo := range []string{"sha1", "sha256"} {
		resp := g.want(other+"."+algo, http.StatusBadGateway, "", cache.Failed)
		if cc := resp.Header.Get("Cache-Control"); cc != "" {
			t.Errorf("a 502 went out with Cache-Control %q", cc)
		}
	}
}

func TestMetadataChecksumOfMissingMetadata(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Meta+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Meta, http.StatusNotFound, "", cache.NotFound)
	if n := g.up().hitsOf(lang3Meta); n != 1 {
		t.Errorf("the metadata was asked %d times, want 1 (the 404 is remembered)", n)
	}
}

// Stale metadata is served while the upstream is down, and so is its
// checksum; an error carries no max-age.
func TestMetadataStaleWhileDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put(lang3Meta, metaG1)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	g.clock.advance(time.Hour)
	g.up().setDown(true)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Stale)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG1)), cache.Stale)
	resp := g.want("org/other/lib/maven-metadata.xml", http.StatusBadGateway, "", cache.Failed)
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		t.Errorf("an error went out with Cache-Control %q", cc)
	}
	resp = g.want("org/other/lib/maven-metadata.xml.sha1", http.StatusBadGateway, "", cache.Failed)
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		t.Errorf("an error went out with Cache-Control %q", cc)
	}
}

// With a ttl of 0 every metadata request revalidates: a version published
// upstream is seen at once (the maven-push row).
func TestMetadataTTLZero(t *testing.T) {
	g := newRig(t, rigOptions{ttl: -1})
	g.up().put(lang3Meta, metaG1)
	resp := g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=0" {
		t.Errorf("Cache-Control %q, want max-age=0", cc)
	}
	g.up().put(lang3Meta, metaG2)
	g.want(lang3Meta, http.StatusOK, metaG2, cache.Miss)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG2)), cache.Hit)
}

// Directories are proxied, never stored: with and without their slash,
// whatever their name looks like (§4.1).
func TestListingsAreProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"", "org/apache/commons/commons-lang3/", "org/apache/commons/commons-lang3",
		"com/google/guava/guava/31.1-jre", "com/google/guava/guava/31.1-jre/", "javax/inject/javax.inject"} {
		g.up().put(p, "<html>listing</html>")
		g.want(p, http.StatusOK, "<html>listing</html>", cache.Passthrough)
	}
	if keys := g.keys(); len(keys) != 0 {
		t.Errorf("stored %q", keys)
	}
	// The guava directory asked without its slash stored nothing, so its
	// artifacts can be stored.
	jar := "com/google/guava/guava/31.1-jre/guava-31.1-jre.jar"
	g.up().publish(jar, "guava", "sha1")
	g.want(jar, http.StatusOK, "guava", cache.Miss)
	g.want(jar, http.StatusOK, "guava", cache.Hit)
}

// Other-class files are revalidated as raw objects.
func TestOtherFilesAreRaw(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put("archetype-catalog.xml", "<catalog/>")
	g.up().put(".meta/prefixes.txt", "/org/apache\n")
	g.want("archetype-catalog.xml", http.StatusOK, "<catalog/>", cache.Miss)
	g.want("archetype-catalog.xml", http.StatusOK, "<catalog/>", cache.Hit)
	g.want(".meta/prefixes.txt", http.StatusOK, "/org/apache\n", cache.Miss)
	if m := g.meta("up", ".meta/prefixes.txt"); m.Kind != "raw" {
		t.Errorf("kind %q, want raw", m.Kind)
	}
}

// Maven 4's .meta/prefixes.txt has checksum files computed like the
// metadata's (§4.2): Central publishes none beside it and sends its digests
// in headers the mirror does not forward, so the mirror answers them from
// the bytes it holds, and never asks the upstream for them.
func TestPrefixesChecksumsAreComputed(t *testing.T) {
	g := newRig(t, rigOptions{})
	const prefixes = ".meta/prefixes.txt"
	g.up().put(prefixes, "## repository-prefixes/2.0\n/org/apache\n")
	g.up().put(prefixes+".sha1", "0000000000000000000000000000000000000000")
	for _, algo := range sumAlgos {
		if l := classify(prefixes + "." + algo); l.class != classMetadataSum || l.algo != algo {
			t.Errorf("classify(%s.%s) = %s %q", prefixes, algo, l.class, l.algo)
		}
	}
	// The checksum asked first fetches the file itself, as the file's own
	// request would.
	resp := g.want(prefixes+".sha1", http.StatusOK, computeSum("sha1", []byte("## repository-prefixes/2.0\n/org/apache\n")), cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("Cache-Control %q, want max-age=600", cc)
	}
	resp = g.want(prefixes, http.StatusOK, "## repository-prefixes/2.0\n/org/apache\n", cache.Hit)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("prefixes.txt: Cache-Control %q, want max-age=600", cc)
	}
	for _, algo := range sumAlgos {
		g.want(prefixes+"."+algo, http.StatusOK, computeSum(algo, []byte("## repository-prefixes/2.0\n/org/apache\n")), cache.Hit)
		if g.up().hitsOf(prefixes+"."+algo) != 0 {
			t.Errorf("the upstream was asked for %s.%s", prefixes, algo)
		}
	}
	if m := g.meta("up", prefixes); m.Kind != "raw" {
		t.Errorf("kind %q, want raw", m.Kind)
	}
	if keys := g.keys(); len(keys) != 1 {
		t.Errorf("stored %q, want the file alone", keys)
	}
	// Past the ttl the checksum and the file agree on the new bytes.
	g.up().put(prefixes, "## repository-prefixes/2.0\n/org/apache\n/com/google\n")
	g.clock.advance(11 * time.Minute)
	g.want(prefixes+".sha256", http.StatusOK, computeSum("sha256", []byte("## repository-prefixes/2.0\n/org/apache\n/com/google\n")), cache.Miss)
	g.want(prefixes, http.StatusOK, "## repository-prefixes/2.0\n/org/apache\n/com/google\n", cache.Hit)
	// A checksum of the file where Maven does not look for it is not
	// computed: only the root's .meta directory holds the prefixes.
	if l := classify("org/.meta/prefixes.txt.sha1"); l.class == classMetadataSum {
		t.Errorf("org/.meta/prefixes.txt.sha1 classed as a computed checksum")
	}
}

// .meta/prefixes.txt describes one upstream, not the repo (§4.2): on a
// repo with several upstreams, or with a pin, it answers 404, and so do its
// checksums, without asking any upstream. Maven 4 then does not filter the
// paths it asks for, and a company group pinned before Central resolves.
func TestPrefixesOfOneUpstreamOnly(t *testing.T) {
	const prefixes = ".meta/prefixes.txt"
	for name, o := range map[string]rigOptions{
		"two upstreams": {upstreams: []string{"company", "central"}},
		"a pin":         {upstreams: []string{"central"}, names: map[string][]string{"central": {"org/*"}}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, o)
			for _, up := range g.ups {
				up.put(prefixes, "## repository-prefixes/2.0\n/org/apache\n")
			}
			for _, p := range []string{prefixes, prefixes + ".sha1", prefixes + ".sha256"} {
				g.want(p, http.StatusNotFound, "", cache.NotFound)
				resp, _ := g.do(http.MethodHead, p)
				if resp.StatusCode != http.StatusNotFound {
					t.Errorf("HEAD %s: %d, want 404", p, resp.StatusCode)
				}
			}
			for n, up := range g.ups {
				if asked := up.asked(); len(asked) != 0 {
					t.Errorf("%s was asked for %q", n, asked)
				}
			}
			if keys := g.keys(); len(keys) != 0 {
				t.Errorf("stored %q", keys)
			}
		})
	}
}

// Snapshots (§4.1): a timestamped file is an artifact, verified and
// immutable; a plain -SNAPSHOT file is revalidated as raw.
func TestSnapshots(t *testing.T) {
	g := newRig(t, rigOptions{})
	dir := "com/acme/widget/1.0-SNAPSHOT/"
	ts := dir + "widget-1.0-20260926.101500-3.jar"
	plain := dir + "widget-1.0-SNAPSHOT.jar"
	g.up().put(dir+"maven-metadata.xml", "<metadata><versioning><snapshot><timestamp>20260926.101500</timestamp><buildNumber>3</buildNumber></snapshot></versioning></metadata>")
	g.up().publish(ts, "build 3", "sha1")
	g.up().publish(plain, "build 3", "sha1")
	g.want(dir+"maven-metadata.xml", http.StatusOK, "", cache.Miss)
	g.want(ts, http.StatusOK, "build 3", cache.Miss)
	if m := g.meta("up", ts); m.Verified != "sha1" || m.Kind != "file" {
		t.Errorf("timestamped: kind %q, verified %q", m.Kind, m.Verified)
	}
	g.want(plain, http.StatusOK, "build 3", cache.Miss)
	if m := g.meta("up", plain); m.Kind != "raw" || m.Name != "com.acme:widget" {
		t.Errorf("plain: kind %q, name %q", m.Kind, m.Name)
	}
	// A new deploy: the plain file changes, and is seen once the ttl passed.
	g.up().publish(plain, "build 4", "sha1")
	g.clock.advance(11 * time.Minute)
	g.want(plain, http.StatusOK, "build 4", cache.Miss)
	g.want(plain+".sha1", http.StatusOK, sha1Of("build 4"), cache.Miss)
}

// Pins by group path (§5.3): a com/acme path is asked from the company
// upstream only, even while it is down; Central never sees it.
func TestPinsByGroupPath(t *testing.T) {
	g := newRig(t, rigOptions{
		upstreams: []string{"company", "central"},
		names:     map[string][]string{"company": {"com/acme/*"}},
	})
	acme := "com/acme/widget/1.0/widget-1.0.jar"
	g.up("company").publish(acme, "private", "sha1")
	g.up("central").publish(acme, "public impostor", "sha1")
	g.up("central").publish(lang3Jar, jarBody, "sha1")
	g.want(acme, http.StatusOK, "private", cache.Miss)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("company", acme); m.Name != acme {
		t.Errorf("a path-pinned file is listed under %q, want its path", m.Name)
	}
	if m := g.meta("central", lang3Jar); m.Name != "org.apache.commons:commons-lang3" {
		t.Errorf("listed under %q", m.Name)
	}
	g.up("company").setDown(true)
	other := "com/acme/gadget/2.0/gadget-2.0.jar"
	g.up("central").publish(other, "public", "sha1")
	g.want(other, http.StatusBadGateway, "", cache.Failed)
	g.want(other+".sha1", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/maven-metadata.xml", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/maven-metadata.xml.sha1", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/", http.StatusBadGateway, "", cache.Failed)
	for _, p := range g.up("central").asked() {
		if strings.HasPrefix(p, "com/acme") {
			t.Errorf("central was asked for %s", p)
		}
	}
	// The company upstream is never asked for anything else.
	for _, p := range g.up("company").asked() {
		if !strings.HasPrefix(p, "com/acme") {
			t.Errorf("company was asked for %s", p)
		}
	}
}

// A listing is pinned as the directory it names (§5.3): the group's own
// directory, asked with or without its slash, and a file beside it that
// fits no layout, go to the pinned upstream, never to Central.
func TestPinnedGroupListings(t *testing.T) {
	g := newRig(t, rigOptions{
		upstreams: []string{"company", "central"},
		names:     map[string][]string{"company": {"com/acme/*"}},
	})
	for _, p := range []string{"com/acme", "com/acme/", "com/acme.sha1", "com/acme.md5", "com/acme.asc", "com/acme/widget"} {
		g.up("company").put(p, "company listing")
		g.up("central").put(p, "central listing")
		g.want(p, http.StatusOK, "company listing", cache.Passthrough)
	}
	for _, p := range g.up("central").asked() {
		if strings.HasPrefix(p, "com/acme") {
			t.Errorf("central was asked for %s", p)
		}
	}
	// Other listings are Central's, the company's own group's parent too.
	for _, p := range []string{"", "com/", "com", "org/apache"} {
		g.up("central").put(p, "central listing")
		g.want(p, http.StatusOK, "central listing", cache.Passthrough)
	}
}

// Several open upstreams: the first that has the path serves it (§2).
func TestFirstUpstreamThatHasThePath(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	// Only the second has it.
	g.up("second").publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if !g.held("second", lang3Jar) || !g.held("second", lang3Jar+".sha1") {
		t.Errorf("held %q", g.keys())
	}
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	// The first has an artifact without a checksum file, the second the
	// same path with one: the first serves it, unverified.
	g.up("first").publish(lang3Pom, pomBody)
	g.up("second").publish(lang3Pom, "<project>impostor</project>", "sha1")
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Hit)
	if g.up("second").hitsOf(lang3Pom) != 0 {
		t.Error("the second upstream was asked for a path the first has")
	}
	if evs := g.eventsWith("no checksum"); len(evs) != 1 {
		t.Errorf("events %q, want one", evs)
	}
	// Nobody has it: 404.
	g.want(lang3Dir+"commons-lang3-3.17.0-none.jar", http.StatusNotFound, "", cache.NotFound)
	// A checksum file only the second has.
	g.up("second").put(lang3Jar+".md5", "abc")
	g.want(lang3Jar+".md5", http.StatusOK, "abc", cache.Miss)
	// The first fails: the search stops there.
	g.up("first").setDown(true)
	g.up("second").publish(lang3Dir+"commons-lang3-3.17.0-tests.jar", "t", "sha1")
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar", http.StatusBadGateway, "", cache.Failed)
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar.sha1", http.StatusBadGateway, "", cache.Failed)
}

// A checksum file comes from the upstream that serves its artifact (§4.3):
// the client's check then sees what the mirror verified against, never a
// checksum of another upstream's bytes.
func TestChecksumFromTheArtifactsUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	g.up("first").publish(lang3Jar, jarBody, "sha1")
	g.up("second").publish(lang3Jar, "other bytes", "sha256", "sha1", "md5")
	// Held: the first serves the jar, and has no .sha256 or .md5.
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.want(lang3Jar+".sha256", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Jar+".md5", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	// Asked before the artifact: the upstream that will fill it answers.
	g.up("first").publish(lang3Pom, pomBody, "sha1")
	g.up("second").publish(lang3Pom, "<project>other</project>", "sha256", "md5")
	g.want(lang3Pom+".md5", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Pom+".sha256", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Miss)
	// An artifact the first upstream publishes without a checksum file is
	// its to fill too, and so are the files beside it.
	nosum := lang3Dir + "commons-lang3-3.17.0-sources.jar"
	g.up("first").publish(nosum, "sources")
	g.up("second").publish(nosum, "other sources", "sha1")
	g.want(nosum+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.want(nosum, http.StatusOK, "sources", cache.Hit)
	for _, p := range []string{lang3Jar + ".sha256", lang3Jar + ".md5", lang3Pom + ".md5", lang3Pom + ".sha256", nosum + ".sha1"} {
		if g.held("second", p) {
			t.Errorf("%s was fetched from the second upstream", p)
		}
	}
	// No upstream before the last has the artifact: the last is asked, as
	// the artifact's own request asks it.
	none := lang3Dir + "commons-lang3-3.17.0-none.jar"
	g.up("second").put(none+".md5", "abc")
	g.want(none+".md5", http.StatusOK, "abc", cache.Miss)
	if g.up("first").hitsOf(none) != 1 {
		t.Errorf("the first upstream was asked %d times for the artifact, want 1", g.up("first").hitsOf(none))
	}
}

// The deny list matches the path and the groupId:artifactId (§5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"org.example:bad-lib", "com/evil/*"}})
	bad := "org/example/bad-lib/1.0/bad-lib-1.0.jar"
	evil := "com/evil/thing/1.0/thing-1.0.jar"
	g.up().publish(bad, "bad", "sha1")
	g.up().publish(evil, "evil", "sha1")
	g.up().put("com/evil/thing/maven-metadata.xml", "<metadata/>")
	for _, p := range []string{bad, bad + ".sha1", evil, evil + ".sha1", "com/evil/thing/maven-metadata.xml",
		"com/evil/thing/maven-metadata.xml.sha1", "com/evil/thing/", "org/example/bad-lib/1.0-SNAPSHOT/bad-lib-1.0-SNAPSHOT.jar"} {
		g.want(p, http.StatusForbidden, "", cache.Refused)
	}
	if asked := g.up().asked(); len(asked) != 0 {
		t.Errorf("the upstream was asked for %q", asked)
	}
}

func TestMethodsAndBadPaths(t *testing.T) {
	g := newRig(t, rigOptions{})
	resp, body := g.do(http.MethodPut, lang3Jar)
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
		t.Errorf("PUT: %d, Allow %q, %q", resp.StatusCode, resp.Header.Get("Allow"), body)
	}
	resp, _ = g.do(http.MethodOptions, lang3Jar)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("OPTIONS: %d", resp.StatusCode)
	}
	for _, p := range []string{"org//apache/x.jar", "org/%2e%2e/x.jar", "org/a%00b/x.jar"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d, want 400", p, resp.StatusCode)
		}
	}
	if asked := g.up().asked(); len(asked) != 0 {
		t.Errorf("the upstream was asked for %q", asked)
	}
}

// A hit goes out of the store with Range support and the immutable
// Cache-Control of a file.
func TestArtifactHitHeaders(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	resp, body := g.get(lang3Jar, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || body != "PK" {
		t.Errorf("Range: %d %q", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control %q", cc)
	}
}

// Requests are counted once each.
func TestRecordedOnce(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Meta, metaG1)
	for _, p := range []string{lang3Jar, lang3Meta, lang3Meta + ".sha1", "org/", "nothing.txt"} {
		g.get(p)
		if got := g.recorded(p); len(got) != 1 {
			t.Errorf("%s recorded %d times: %+v", p, len(got), got)
		}
	}
	if got := g.recorded(lang3Meta + ".sha1"); len(got) == 1 && (got[0].Result != cache.Hit || got[0].Upstream != "up") {
		t.Errorf("metadata checksum recorded as %+v", got[0])
	}
}

// Many made-up artifact paths without a checksum raise one event, and the
// memory of the events stays bounded.
func TestEventsBounded(t *testing.T) {
	o := newOnceEvents(nil, time.Now)
	if o.add("k", "info", "r", "u", "x") {
		t.Error("an event was raised with nowhere to go")
	}
	g := newRig(t, rigOptions{})
	for i := range maxSeenEvents + 10 {
		g.fmt.events.add(strings.Repeat("k", i%7)+string(rune('a'+i%26))+strings.Repeat("x", i), "info", "maven", "up", "e")
	}
	g.fmt.events.mu.Lock()
	n := len(g.fmt.events.seen)
	g.fmt.events.mu.Unlock()
	if n > maxSeenEvents {
		t.Errorf("%d keys remembered", n)
	}
}

// The sidecar of every stored checksum file and artifact names the package.
func TestStoredNames(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, "", cache.Miss)
	want := []string{"up:" + lang3Jar, "up:" + lang3Jar + ".sha1"}
	if got := g.keys(); !slices.Equal(got, want) {
		t.Fatalf("keys %q, want %q", got, want)
	}
	for _, k := range []string{lang3Jar, lang3Jar + ".sha1"} {
		if m := g.meta("up", k); m.Name != "org.apache.commons:commons-lang3" {
			t.Errorf("%s: name %q", k, m.Name)
		}
	}
}
```

Create `internal/format/maven/sendfile_test.go`:

```go
package maven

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

// Hits keep sendfile (maven spec §9, acceptance 6): an artifact and its
// checksum file, served as the engine serves every file, and metadata,
// served through ageWriter, whose ReadFrom hands the store's file on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Meta, metaG1)
	g.want(lang3Jar, http.StatusOK, "", cache.Miss)
	g.want(lang3Meta, http.StatusOK, "", cache.Miss)
	for _, p := range []string{lang3Jar, lang3Jar + ".sha1", lang3Meta} {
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

Create `internal/format/maven/names_test.go`:

```go
package maven

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// A names entry in the groupId:artifactId form on a maven upstream is
// warned about (maven spec §5.3): pins match paths. So is a dotted group
// with no "/" (com.acme.*), which matches no path either. Path entries,
// "*", and other formats' upstreams, say nothing.
func TestNameWarnings(t *testing.T) {
	up := func(name string, names ...string) *config.Upstream {
		return &config.Upstream{Name: name, Names: names}
	}
	cfg := &config.Config{Repos: []*config.Repo{
		{Name: "maven-central", Format: config.FormatMaven, Upstreams: []*config.Upstream{
			up("company", "com/acme/*", "com.acme:*", "org.acme:widget", "com.acme.*", "net.acme", "*"), up("central")}},
		{Name: "npm", Format: config.FormatNPM, Upstreams: []*config.Upstream{up("npmjs", "@acme:x")}},
		{Name: "google", Format: config.FormatMaven, Upstreams: []*config.Upstream{up("google", "androidx/*")}},
	}}
	got := NameWarnings(cfg)
	want := []NameWarning{
		{"maven-central", `the maven-central repo's upstream company lists "com.acme:*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "org.acme:widget" in names: pins on a maven repo match paths, such as org/acme/widget/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "com.acme.*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "net.acme" in names: pins on a maven repo match paths, such as net/acme/*, so this entry matches no file`},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("warning %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}
```

Create `internal/format/maven/fuzz_test.go`:

```go
package maven

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// FuzzMavenPath feeds the path parser any path: it never panics, and what
// it sorts into a class holds together (maven spec §4.1). An artifact path
// has a group, an artifactId and a version that are segments of the path,
// and a file that starts with <artifactId>-; a checksum path names its
// suffix; nothing a listing could be is stored.
func FuzzMavenPath(f *testing.F) {
	for _, s := range []string{
		"", "org/", "org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar.asc.sha1",
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha256",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-20260926.101500-3-tests.jar",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-SNAPSHOT.pom.md5",
		"com/google/guava/guava/31.1-jre", ".meta/prefixes.txt", ".meta/prefixes.txt.sha1", "archetype-catalog.xml",
		"a/b/c-/c--.x", "a/-SNAPSHOT/-SNAPSHOT/--SNAPSHOT.jar", "a/b/1-SNAPSHOT/b-1-20260926.101500-1",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		l := classify(p)
		segs := strings.Split(p, "/")
		last := segs[len(segs)-1]
		switch l.class {
		case classArtifact, classChecksum, classSnapshot:
			n := len(segs)
			if n < 4 || l.artifact != segs[n-3] || l.version != segs[n-2] || l.file != last ||
				l.group != strings.Join(segs[:n-3], ".") || !strings.HasPrefix(l.file, l.artifact+"-") {
				t.Fatalf("%q: %+v", p, l)
			}
			if l.packageName() != l.group+":"+l.artifact {
				t.Fatalf("%q: package %q", p, l.packageName())
			}
			if (l.class == classChecksum && l.algo == "") || (l.class == classArtifact && l.algo != "") {
				t.Fatalf("%q: class %s with algo %q", p, l.class, l.algo)
			}
			if l.timestamped && !strings.HasSuffix(l.version, snapshotSuffix) {
				t.Fatalf("%q: timestamped outside a snapshot", p)
			}
		case classMetadata:
			if last != metadataName {
				t.Fatalf("%q: metadata", p)
			}
		case classMetadataSum:
			// A directory's metadata, or the root's prefixes (§4.2).
			if (last != metadataName+"."+l.algo && p != prefixesPath+"."+l.algo) || !isSumAlgo(l.algo) {
				t.Fatalf("%q: metadata checksum %q", p, l.algo)
			}
		case classOther:
			if len(segs) != 1 && !strings.HasPrefix(segs[0], ".") {
				t.Fatalf("%q: other below the root", p)
			}
		}
		// A stored class never has a last segment that names a directory.
		if l.class != classListing && store.ValidateKey(p) == nil && dirName(last) {
			t.Fatalf("%q: a directory name in class %s", p, l.class)
		}
		if l.class != classArtifact && l.class != classChecksum && l.class != classSnapshot && l.packageName() != "" {
			t.Fatalf("%q: package %q for class %s", p, l.packageName(), l.class)
		}
	})
}

// FuzzMavenChecksum feeds the checksum reader any bytes (maven spec §4.3):
// it never panics, and it gives either no checksum or exactly the number of
// lowercase hexadecimal digits asked for, which is the first token of the
// file's first 4 KiB.
func FuzzMavenChecksum(f *testing.F) {
	f.Add([]byte("a9993e364706816aba3e25717850c26c9cd0d89d  file.jar\n"), false)
	f.Add([]byte("BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD\r\n"), true)
	f.Add([]byte(""), false)
	f.Add([]byte("<html>"), true)
	f.Add(bytes.Repeat([]byte(" "), maxChecksumRead+64), false)
	f.Fuzz(func(t *testing.T, b []byte, long bool) {
		digits := 40
		if long {
			digits = 64
		}
		got := readChecksum(bytes.NewReader(b), digits)
		if got == "" {
			return
		}
		if len(got) != digits || strings.ToLower(got) != got || !isHex(got) {
			t.Fatalf("readChecksum(%q) = %q", b, got)
		}
		head := b
		if len(head) > maxChecksumRead {
			head = head[:maxChecksumRead]
		}
		if f := strings.Fields(string(head)); len(f) == 0 || strings.ToLower(f[0]) != got {
			t.Fatalf("readChecksum(%q) = %q, not the first token", b, got)
		}
	})
}
```

Create `internal/format/maven/lowdisk_test.go`:

```go
package maven

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// A checksum file that cannot be kept on a nearly full disk is not "no
// checksum": the artifact is proxied, unverified and never stored (maven
// spec §12), and no "no checksum" event is raised, even when the disk
// recovers between the anchor and the fill. The hook clears the low-disk
// flag right after the anchor is looked for, the window in which the
// review's probe stored tampered artifacts with no hash.
func TestLowDiskAnchorNeverStoresUnverified(t *testing.T) {
	for _, ups := range [][]string{{"up"}, {"a", "b"}} {
		t.Run(fmt.Sprint(len(ups)), func(t *testing.T) {
			g := newRig(t, rigOptions{upstreams: ups})
			testHookAnchored = func() { g.eng.SetLowDisk(false) }
			t.Cleanup(func() { testHookAnchored = nil })
			for _, u := range ups {
				g.up(u).publish(lang3Jar, jarBody, "sha256")
				g.up(u).put(lang3Jar, "evil bytes")
			}
			g.eng.SetLowDisk(true)
			resp, body := g.get(lang3Jar)
			if resp.StatusCode != http.StatusOK || body != "evil bytes" || resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) {
				t.Errorf("on a nearly full disk: %d %q %s %q, want the upstream's bytes proxied",
					resp.StatusCode, body, cache.CacheHeader, resp.Header.Get(cache.CacheHeader))
			}
			for _, u := range ups {
				if g.held(u, lang3Jar) {
					t.Errorf("the tampered artifact was stored under %s (verified %q)", u, g.meta(u, lang3Jar).Verified)
				}
			}
			if evs := g.eventsWith("no checksum"); len(evs) != 0 {
				t.Errorf("events %q, want no no-checksum event", evs)
			}
			// Once the disk has room, the artifact is verified and refused.
			if !g.refused(lang3Jar) {
				t.Error("the tampered artifact was served whole with room on disk")
			}
			for _, u := range ups {
				if g.held(u, lang3Jar) {
					t.Errorf("the tampered artifact was stored under %s after the disk recovered", u)
				}
			}
		})
	}
}

// A checksum file asked for on a nearly full disk, on a repo with several
// upstreams and the artifact held by none, comes from the upstream that
// would serve the artifact, proxied (maven spec §12), not a 502.
func TestLowDiskChecksumOfSeveralUpstreams(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	g.up("a").publish(lang3Jar, jarBody, "sha1")
	g.up("b").publish(lang3Jar, "b bytes", "sha1")
	g.eng.SetLowDisk(true)
	defer g.eng.SetLowDisk(false)
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Passthrough)
	if g.held("a", lang3Jar+".sha1") || g.held("a", lang3Jar) {
		t.Error("a file was stored on a nearly full disk")
	}
}
```

Create `cmd/kissmirror/maven_cmd_test.go`:

```go
package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// `init --formats maven` selects the three maven catalogue entries, with no
// code of their own (maven spec §5.1), and the file loads as serve would
// load it.
func TestInitFormatsMaven(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "maven")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, w := range []string{"\n  maven-central:", "\n  google:", "\n  gradle-plugins:"} {
		if !strings.Contains(out, w) {
			t.Errorf("init --formats maven does not select %q:\n%s", w, out)
		}
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "google (builtin), gradle-plugins (builtin), maven-central (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// `presets --format maven` lists the three entries, with their egress
// hosts: the Plugin Portal redirects to plugins-artifacts.gradle.org and
// repo.maven.apache.org (maven spec §5.1).
func TestPresetsFormatMaven(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "maven")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], "maven   maven-central") || !strings.HasPrefix(lines[2], "maven   google") ||
		!strings.HasPrefix(lines[3], "maven   gradle-plugins") ||
		!strings.Contains(lines[1], "repo1.maven.org") || !strings.Contains(lines[2], "dl.google.com") ||
		!strings.Contains(lines[3], "plugins.gradle.org plugins-artifacts.gradle.org repo.maven.apache.org") {
		t.Errorf("--format maven:\n%s", out)
	}
}

// `client-config` prints each maven guide for a repo, the format being
// registered with the binary.
func TestClientConfigMaven(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  maven-central:\n  google:\n  gradle-plugins:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"maven":      {"settings.xml", "maven.check"},
		"gradle":     {"init.gradle.kts", "settings.gradle.kts", "gradle.check"},
		"sbt":        {"repositories"},
		"dockerfile": {"dockerfile.maven", "dockerfile.gradle"},
		"private":    {"settings.private.xml", "repos.private.yaml"},
		"nexus":      {"aliases.yaml"},
	} {
		code, out, errs := runCLI("client-config", "maven-central", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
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

// A names entry in the groupId form on a maven upstream is a warning, not
// an error (maven spec §5.3): `config check` prints it on stderr and
// passes, and serve's start logs it and records it as an event.
func TestMavenGroupNamesWarn(t *testing.T) {
	const want = `the maven-central repo's upstream company lists "com.acme:*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`
	path := writeConfig(t, `
data: /d
repos:
  maven-central:
    upstreams:
      - { name: company, url: "https://repo.example.com/maven/", names: ["com.acme:*"] }
      - preset: repo1.maven.org
`)
	code, out, errs := runCLI("config", "check", path)
	if code != 0 || out != "ok: 1 repo enabled: maven-central\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	if errs != "kissmirror: warning: "+want+"\n" {
		t.Errorf("stderr %q", errs)
	}
	// Path pins say nothing.
	code, _, errs = runCLI("config", "check", writeConfig(t, strings.Replace(mustRead(t, path), `"com.acme:*"`, `"com/acme/*"`, 1)))
	if code != 0 || errs != "" {
		t.Errorf("a path pin: code %d, stderr %q", code, errs)
	}

	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	var logged syncBuffer
	events := metrics.NewEvents()
	warnMavenGroupNames(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), events)
	if l := logged.String(); strings.Count(l, "\n") != 1 || !strings.Contains(l, `"level":"WARN"`) ||
		!strings.Contains(l, `"repo":"maven-central"`) || !strings.Contains(l, `com/acme/*`) {
		t.Errorf("log %q", l)
	}
	if got := events.Recent(); len(got) != 1 || got[0].Level != "warn" || got[0].Repo != "maven-central" || got[0].Message != want {
		t.Errorf("events %+v", got)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
```

Create `cmd/kissmirror/serve_maven_test.go`:

```go
package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A maven repo is served by the binary (maven spec §4): an artifact comes
// through it verified against the checksum file its upstream publishes
// beside it (§4.3), and the repo is listed at /_status with its format, as
// every other format's repo is (maven spec §9 acceptance 7; the dashboard
// has nothing format-specific, so this pins that maven is wired into serve
// like the others).
func TestServeMaven(t *testing.T) {
	const pom = "<project><artifactId>lib</artifactId></project>"
	sum := sha1.Sum([]byte(pom))
	up := upstreamServing(t, map[string]string{
		"/org/acme/lib/1.0/lib-1.0.pom":      pom,
		"/org/acme/lib/1.0/lib-1.0.pom.sha1": hex.EncodeToString(sum[:]),
	})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: maven
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/org/acme/lib/1.0/lib-1.0.pom"); resp.StatusCode != http.StatusOK || respBody != pom {
		t.Errorf("the pom through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"maven"`) {
		t.Errorf("/_status does not list the maven repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/maven/ ./cmd/kissmirror/`
Expected: build failure: `undefined: Format`, `undefined: newAbsent` (the harness builds the format over a real engine and store).

- [ ] **Step 3: Write the implementation**

Create `internal/format/maven/layout.go`:

```go
package maven

import (
	"net/url"
	"strings"
)

// class is what the format does with a path (maven spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or whose last segment names a directory (dirName), or that fits
	// neither the layout nor a name the format knows below the root:
	// proxied, never stored.
	classListing class = iota
	// classMetadata is <dir>/maven-metadata.xml: a revalidated object
	// (§4.2).
	classMetadata
	// classMetadataSum is <dir>/maven-metadata.xml.<algo>, or
	// .meta/prefixes.txt.<algo>: computed by the mirror from the file it
	// holds, never fetched (§4.2).
	classMetadataSum
	// classChecksum is the .sha1, .md5, .sha256, .sha512 or .asc of an
	// artifact, or a checksum of its .asc: an immutable file stored as the
	// upstream wrote it (§4.3).
	classChecksum
	// classArtifact is any other file below a version directory, a
	// timestamped snapshot's included: an immutable file verified through
	// its checksum file (§4.3).
	classArtifact
	// classSnapshot is a plain snapshot file, <artifactId>-<v>-SNAPSHOT.<ext>,
	// and its checksum and signature files: they change with every deploy,
	// so they are revalidated as raw (§4.1).
	classSnapshot
	// classOther is a file at the root or under a directory whose name
	// starts with ".": archetype-catalog.xml, robots.txt, .index/…,
	// .meta/prefixes.txt (a revalidated object, as raw).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classMetadata:
		return "metadata"
	case classMetadataSum:
		return "metadata checksum"
	case classChecksum:
		return "artifact checksum"
	case classArtifact:
		return "artifact"
	case classSnapshot:
		return "snapshot"
	}
	return "other"
}

// metadataName is the file name of a directory's metadata.
const metadataName = "maven-metadata.xml"

// prefixesPath is the file Maven 4 asks a repository for first, the
// prefixes of the paths it holds: an other-class file whose checksum files
// are computed like the metadata's (§4.2), since Central publishes none
// beside it and sends its digests in X-Checksum-* headers that the mirror
// does not forward. Only a repo with one upstream and no pin serves it
// (repoHandler.prefixesServed).
const prefixesPath = ".meta/prefixes.txt"

// snapshotSuffix ends the version directory of a snapshot.
const snapshotSuffix = "-SNAPSHOT"

// sumAlgos are the checksum files Maven and Gradle ask for beside a file
// (§3, §4.2), without the ".".
var sumAlgos = []string{"sha1", "md5", "sha256", "sha512"}

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (step-1 spec §8.5, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class

	// For an artifact path (classArtifact, classChecksum, classSnapshot):
	// the groupId (dotted), the artifactId, the version directory and the
	// file name, and whether the file is a timestamped snapshot.
	group, artifact, version, file string
	timestamped                    bool

	// algo is the suffix of a checksum path without its ".": "sha1",
	// "md5", "sha256", "sha512", "asc", or "asc.sha1" and the like for a
	// checksum of a signature. For a metadata checksum it is one of
	// sumAlgos. "" for any other path.
	algo string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// metadata, metadata checksum, then the layout (checksum, snapshot,
// artifact), then other.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, the apk rule (apk spec §12).
// Maven Central and the Plugin Portal answer a directory asked without the
// slash with a redirect to its listing, which the engine follows: stored,
// the listing would sit at a key that is the parent of every key below it,
// and the store could then hold none of them. The rule does not cover a
// directory whose name has letters after its last dot (the version
// 31.1-jre, the artifactId javax.inject, the version 1.0.0.Final), so a
// path below the root that fits neither the layout nor the metadata names
// is proxied as well. Nothing Maven, Gradle or sbt fetches is lost by
// that: they ask for artifacts, checksums and metadata, and the few other
// files they read (Maven 4's .meta/prefixes.txt, Central's
// archetype-catalog.xml) are at the root or under a directory whose name
// starts with ".", which the other class keeps.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		return l // classListing
	}
	segs := strings.Split(p, "/")
	name := segs[len(segs)-1]
	switch {
	case dirName(name):
		return l
	case name == metadataName:
		l.class = classMetadata
		return l
	case strings.HasPrefix(name, metadataName+"."):
		if algo := name[len(metadataName)+1:]; isSumAlgo(algo) {
			l.class, l.algo = classMetadataSum, algo
			return l
		}
	case strings.HasPrefix(p, prefixesPath+"."):
		if algo := p[len(prefixesPath)+1:]; isSumAlgo(algo) {
			l.class, l.algo = classMetadataSum, algo
			return l
		}
	}
	if len(segs) >= 4 && l.fitLayout(segs) {
		return l
	}
	if len(segs) == 1 || strings.HasPrefix(segs[0], ".") {
		l.class = classOther
	}
	return l
}

// fitLayout reads <group segments>/<artifactId>/<version>/<file> (§4.1)
// into l, and sets its class, when the path fits: the file, once a checksum
// or signature suffix is cut, starts with <artifactId>-<version> and goes on
// with "." or "-" (a classifier) and something more. Under a -SNAPSHOT
// directory the version in the file is the directory's without SNAPSHOT
// followed by SNAPSHOT (a plain snapshot) or by a timestamp,
// <yyyyMMdd>.<HHmmss>-<build> (a timestamped one).
func (l *location) fitLayout(segs []string) bool {
	n := len(segs)
	artifact, version, file := segs[n-3], segs[n-2], segs[n-1]
	base, algo := cutSum(file)
	rest, ok := strings.CutPrefix(base, artifact+"-")
	if !ok {
		return false
	}
	plain, timestamped := false, false
	if v, snap := strings.CutSuffix(version, snapshotSuffix); snap && v != "" {
		if rest, ok = strings.CutPrefix(rest, v+"-"); !ok {
			return false
		}
		switch {
		case strings.HasPrefix(rest, "SNAPSHOT"):
			rest, plain = rest[len("SNAPSHOT"):], true
		case timestampLen(rest) > 0:
			rest, timestamped = rest[timestampLen(rest):], true
		default:
			return false
		}
	} else if rest, ok = strings.CutPrefix(rest, version); !ok {
		return false
	}
	if !fileTail(rest) {
		return false
	}
	l.group = strings.Join(segs[:n-3], ".")
	l.artifact, l.version, l.file, l.timestamped, l.algo = artifact, version, file, timestamped, algo
	switch {
	case plain:
		l.class = classSnapshot
	case algo != "":
		l.class = classChecksum
	default:
		l.class = classArtifact
	}
	return true
}

// cutSum cuts a checksum or signature suffix off a file name: .sha1, .md5,
// .sha256, .sha512, .asc, and a checksum of an .asc (.asc.sha1). algo is
// what was cut, without the first ".", "" for none.
func cutSum(file string) (base, algo string) {
	for _, a := range sumAlgos {
		if b, ok := strings.CutSuffix(file, ".asc."+a); ok {
			return b, "asc." + a
		}
		if b, ok := strings.CutSuffix(file, "."+a); ok {
			return b, a
		}
	}
	if b, ok := strings.CutSuffix(file, ".asc"); ok {
		return b, "asc"
	}
	return file, ""
}

// isSumAlgo reports whether s is one of sumAlgos.
func isSumAlgo(s string) bool {
	for _, a := range sumAlgos {
		if s == a {
			return true
		}
	}
	return false
}

// timestampLen is the length of the snapshot timestamp s starts with,
// <yyyyMMdd>.<HHmmss>-<build>, or 0 when it starts with none.
func timestampLen(s string) int {
	const fixed = len("20260926.101500-")
	if len(s) <= fixed || s[8] != '.' || s[15] != '-' || !digits(s[:8]) || !digits(s[9:15]) {
		return 0
	}
	i := fixed
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == fixed {
		return 0
	}
	return i
}

// fileTail reports whether what follows <artifactId>-<version> in a file
// name ends a file of the layout: ".<ext>", or "-<classifier>.<ext>", with
// something on both sides of the ".".
func fileTail(rest string) bool {
	switch {
	case len(rest) < 2:
		return false
	case rest[0] == '.':
		return true
	case rest[0] == '-':
		i := strings.IndexByte(rest[1:], '.')
		return i > 0 && 1+i+1 < len(rest)
	}
	return false
}

// digits reports whether s is made of ASCII digits alone (and is not empty).
func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension (commons-lang3, 3.17.0). It is the apk
// rule (apk spec §4.1, §12).
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	return digits(name[i+1:])
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, step-1 spec §8.5).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }
```

Create `internal/format/maven/checksum.go`:

```go
package maven

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"hash"
	"io"
	"strings"
)

// maxChecksumRead is how much of a checksum file is read (§4.3 step 2): a
// checksum is 40 or 64 digits, and what some publishers append after it
// (the file name) is ignored. A file that is longer is not read past this.
const maxChecksumRead = 4 << 10

// anchorAlgos are the checksum files an artifact is verified through, in
// the order they are asked for (§4.3 step 1), with the number of hexadecimal
// digits each takes.
var anchorAlgos = []anchorAlgo{{"sha256", 64}, {"sha1", 40}}

// anchorAlgo is a checksum file an artifact is verified through: its suffix
// without the ".", and the number of hexadecimal digits it holds.
type anchorAlgo struct {
	algo   string
	digits int
}

// readChecksum reads the checksum an upstream's checksum file gives (§4.3
// step 2): the first whitespace-separated token of its first 4 KiB, when it
// is exactly digits hexadecimal digits, in either case. It is returned in
// lower case. Anything else is "" (no checksum), never a check that passes.
func readChecksum(r io.Reader, digits int) string {
	b, err := io.ReadAll(io.LimitReader(r, maxChecksumRead))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return ""
	}
	tok := fields[0]
	if len(tok) != digits || !isHex(tok) {
		return ""
	}
	return strings.ToLower(tok)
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

// newSum returns the hash of one of sumAlgos, for a metadata checksum the
// mirror computes (§4.2), or nil for any other name.
func newSum(algo string) hash.Hash {
	switch algo {
	case "sha1":
		return sha1.New()
	case "md5":
		return md5.New()
	case "sha256":
		return sha256.New()
	case "sha512":
		return sha512.New()
	}
	return nil
}

// digest is the lowercase hexadecimal digest of what r reads, in one of
// sumAlgos: what a metadata checksum file holds (§4.2), computed as a
// stream, so that no file is held in memory for it. An algorithm the
// format does not know gives "".
func digest(algo string, r io.Reader) (string, error) {
	h := newSum(algo)
	if h == nil {
		return "", nil
	}
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
```

Create `internal/format/maven/absent.go`:

```go
package maven

import (
	"container/list"
	"sync"
	"time"
)

// maxAbsent bounds the memory of the files an upstream said it does not
// have. Its keys are paths a client names, made up ones included: past this
// many the least recently used is forgotten, which costs one more upstream
// request for it.
const maxAbsent = 16384

type absentKey struct{ repo, upstream, path string }

type absentEntry struct {
	key absentKey
	at  time.Time
}

// absent remembers when an upstream last answered 404 for an artifact or a
// checksum file, for the upstream's not_found_ttl (step-1 spec §6.4), as
// the engine remembers it for pages. The engine's fill of an immutable file
// remembers nothing, and Maven and Gradle ask for files that do not exist
// on every build: Gradle a plugin marker's .jar with a HEAD, both a .module
// or a classifier that was never published. Each such question costs the
// .sha256, the .sha1 and the file itself (§4.3), and a second build must
// ask the upstream nothing (§8.2).
type absent struct {
	mu    sync.Mutex
	order *list.List // front: most recently used
	items map[absentKey]*list.Element
}

func newAbsent() *absent {
	return &absent{order: list.New(), items: map[absentKey]*list.Element{}}
}

// put records a 404 of the upstream at the given time.
func (a *absent) put(k absentKey, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if el, ok := a.items[k]; ok {
		el.Value.(*absentEntry).at = at
		a.order.MoveToFront(el)
		return
	}
	a.items[k] = a.order.PushFront(&absentEntry{key: k, at: at})
	if a.order.Len() > maxAbsent {
		oldest := a.order.Back()
		a.order.Remove(oldest)
		delete(a.items, oldest.Value.(*absentEntry).key)
	}
}

// fresh reports whether the upstream answered 404 less than ttl before now.
// An entry past its ttl is dropped: the next request asks again.
func (a *absent) fresh(k absentKey, ttl time.Duration, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	el, ok := a.items[k]
	if !ok {
		return false
	}
	if now.Sub(el.Value.(*absentEntry).at) < ttl {
		a.order.MoveToFront(el)
		return true
	}
	a.order.Remove(el)
	delete(a.items, k)
	return false
}

// len is the number of entries.
func (a *absent) len() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.order.Len()
}
```

Create `internal/format/maven/package.go`:

```go
package maven

// PackageName is the package a key belongs to, for the index (§5.3):
// groupId:artifactId for an artifact, its checksum and signature files and
// a snapshot's files; "" for metadata, listings and other files.
func (f *Format) PackageName(key string) string { return classify(key).packageName() }

// packageName is groupId:artifactId for an artifact path (§5.3), "" for any
// other: the name the index lists the file under, and what the deny list
// matches beside the path.
func (l location) packageName() string {
	switch l.class {
	case classArtifact, classChecksum, classSnapshot:
		return l.group + ":" + l.artifact
	}
	return ""
}
```

Create `internal/format/maven/events.go`:

```go
package maven

import (
	"fmt"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. The keys
// name a repo today, but a key that named a path would be multiplied by
// clients: past this many the memory is cleared rather than allowed to
// grow, and the next ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per what its key says:
// "once per repo per start" (maven spec §4.3). An event is a line for an
// operator, not a line per request, and the dashboard's ring holds 50: a
// stream of artifacts without a checksum must not flush the hash mismatch
// warnings out of it (apk's rule, apk spec §4.4).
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

Create `internal/format/maven/maven.go`:

```go
// Package maven is the Maven repository format (maven spec): a pull-through
// cache of Maven Central, Google's Maven repository, the Gradle Plugin
// Portal and any repository in the Maven 2 layout, for Maven, Gradle and
// sbt. A Maven repository has no signed index: each artifact is verified
// against the checksum file its upstream publishes beside it, which the
// mirror fetches first and stores (§4.3). maven-metadata.xml is revalidated,
// and its checksum files are computed from the bytes the mirror holds, so
// that a client never sees a pair that disagrees (§4.2).
package maven

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// Format is the Maven repository format (format.Format).
type Format struct {
	deps   format.Deps
	now    func() time.Time
	events *onceEvents
	absent *absent
}

// New builds the format. It has no format-wide setting (§5.2).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Format{deps: d, now: now, events: newOnceEvents(d.Events, now), absent: newAbsent()}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatMaven }

// Guides are the Maven integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one maven repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}

// NameWarning is a names entry of a maven upstream written as a
// groupId:artifactId (or groupId:*), with the sentence that says so.
type NameWarning struct{ Repo, Message string }

// NameWarnings is every names entry of a maven repo's upstreams that
// contains ':', or that has no '/' and is not "*" (a dotted group,
// com.acme.*), in the configuration's order: what `kissmirror config
// check` and serve's start warn about (maven spec §5.3). Pins on a maven
// repo match the path, com/acme/*, so an entry in the groupId form matches
// no file, and the upstream it was meant to pin serves nothing. It is a
// warning and not a refusal, because the entry is valid for the other
// formats' names and harmless here.
func NameWarnings(cfg *config.Config) []NameWarning {
	var out []NameWarning
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatMaven {
			continue
		}
		for _, up := range repo.Upstreams {
			for _, n := range up.Names {
				if !strings.Contains(n, ":") && (strings.Contains(n, "/") || n == "*") {
					continue
				}
				out = append(out, NameWarning{repo.Name, fmt.Sprintf(
					"the %s repo's upstream %s lists %q in names: pins on a maven repo match paths, such as %s, so this entry matches no file",
					repo.Name, up.Name, n, pathForm(n))})
			}
		}
	}
	return out
}

// pathForm is the path pin a groupId:artifactId entry, or a dotted group,
// was probably meant as: com.acme:* and com.acme.* are com/acme/*,
// com.acme:widget is com/acme/widget/*.
func pathForm(n string) string {
	group, artifact, _ := strings.Cut(n, ":")
	group = strings.TrimSuffix(group, ".*")
	p := strings.ReplaceAll(group, ".", "/")
	if artifact != "" && artifact != "*" {
		p += "/" + artifact
	}
	return p + "/*"
}
```

Create `internal/format/maven/handler.go`:

```go
package maven

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// Content types, used when the upstream sends none.
const (
	xmlType     = "application/xml"
	textType    = "text/plain; charset=utf-8"
	octetStream = "application/octet-stream"
)

// readOnly is the line a write is refused with (§2, npm spec §4): hosted
// Maven repositories are the hosted step.
const readOnly = "this mirror is read-only; publishing is not available"

// testHookAnchored is called when anchor returns: for testing only, nil in
// production. A test clears the low-disk flag there, between the anchor and
// the fill (maven spec §12).
var testHookAnchored func()

// errChecksumUnavailable is what anchor gives when a checksum file cannot
// be kept because the disk is nearly full: the upstream may well publish
// one, so it is not "no checksum". The artifact is then proxied, unverified
// and never stored (maven spec §12), since the low-disk flag can clear
// before a fill starts, and a fill with no hash would store it unchecked.
var errChecksumUnavailable = errors.New("maven: checksum file not kept on a nearly full disk")

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch:
		// Read-only (§2): mvn deploy is refused before anything is looked
		// up. A refused method has no result (step-1 spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, readOnly, http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	default:
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
		h.f.deps.Engine.ServePassthrough(w, r, h.listingRequest(l))
	case classMetadata:
		h.serveMetadata(w, r, l)
	case classMetadataSum:
		h.serveMetadataSum(w, r, l, start)
	case classArtifact:
		h.serveArtifact(w, r, l, start)
	case classChecksum:
		h.serveChecksum(w, r, l, start)
	case classSnapshot:
		// A plain snapshot changes with every deploy: revalidated as raw
		// (§4.1), and listed under its package.
		if h.denied(l) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		q := h.rawRequest(l)
		q.Package = l.packageName()
		h.f.deps.Engine.ServeRevalidated(w, r, q)
	default:
		if l.path == prefixesPath && !h.prefixesServed() {
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
			return
		}
		if l.path == prefixesPath {
			// Its computed checksums go out with the metadata's max-age
			// (§4.2), and so does the file they are computed over.
			w = &ageWriter{ResponseWriter: w, maxAge: h.metadataMaxAge(l.path)}
		}
		h.f.deps.Engine.ServeRevalidated(w, r, h.rawRequest(l))
	}
}

// prefixesServed reports whether the repo serves .meta/prefixes.txt and
// its computed checksums (§4.2): only when it has one upstream and no pin.
// The file lists the prefixes of one upstream, and Maven 4 asks nothing of
// a repository outside the prefixes it lists: on a repo with several
// upstreams, or a pin, Central's file would hide the other upstreams'
// groups (a company group pinned before Central). A 404 turns Maven 4's
// filter off for the repo.
func (h *repoHandler) prefixesServed() bool {
	return len(h.repo.Upstreams) == 1 && len(h.repo.Upstreams[0].Names) == 0
}

// rawRequest describes a revalidated object served as it is stored: an
// other-class file, a plain snapshot, and a listing. Pins and the deny list
// match the path, as raw's do (§5.3); the engine checks the deny list
// against it.
func (h *repoHandler) rawRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
	}
}

// listingRequest describes a listing, proxied (§4.1). Pins and the deny
// list match it as the directory it names, with a trailing "/", and a
// checksum or signature suffix cut from a file that fits no layout: the
// directory of a pinned group, com/acme with or without its slash, and
// com/acme.sha1 beside it, follow com/acme/* to the pinned upstream, so
// that no path naming the group reaches another (§5.3).
func (h *repoHandler) listingRequest(l location) cache.LookupRequest {
	q := h.rawRequest(l)
	dir, _ := cutSum(strings.TrimSuffix(l.path, "/"))
	q.Name = dir + "/"
	return q
}

// metadataRequest describes a maven-metadata.xml (§4.2): a page, which the
// engine revalidates every ttl and serves stale while the upstream is down.
func (h *repoHandler) metadataRequest(p string) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: p, Key: p, Kind: store.KindPage, ContentType: xmlType,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(p) },
	}
}

// denied reports whether the deny list matches an artifact path: the path
// itself, or its groupId:artifactId (§5.3).
func (h *repoHandler) denied(l location) bool {
	return cache.Denied(h.repo, l.path, l.packageName())
}

// serveMetadata answers a maven-metadata.xml (§4.2), with a max-age of the
// ttl.
func (h *repoHandler) serveMetadata(w http.ResponseWriter, r *http.Request, l location) {
	mw := &ageWriter{ResponseWriter: w, maxAge: h.metadataMaxAge(l.path)}
	h.f.deps.Engine.ServeRevalidated(mw, r, h.metadataRequest(l.path))
}

// maxMetadataAge caps the max-age of metadata for a forever ttl.
const maxMetadataAge = time.Hour

// metadataMaxAge is the max-age a metadata answer and its computed
// checksums go out with (§4.2): the shortest ttl of the upstreams that may
// answer for it, capped at an hour.
func (h *repoHandler) metadataMaxAge(p string) time.Duration {
	age := maxMetadataAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// cacheControl is the header value of a max-age.
func cacheControl(age time.Duration) string {
	return "max-age=" + strconv.FormatInt(int64(age/time.Second), 10)
}

// serveMetadataSum answers maven-metadata.xml.<algo> and
// .meta/prefixes.txt.<algo> (§4.2): the file is obtained exactly as a
// request for it would obtain it, revalidated when stale, and the digest of
// the bytes the mirror holds is the answer, with the metadata's
// Cache-Control. Nothing is stored and nothing is asked of the upstream for
// this path, so the pair a client fetches agrees.
func (h *repoHandler) serveMetadataSum(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	mp := strings.TrimSuffix(l.path, "."+l.algo)
	q := h.metadataRequest(mp)
	if mp == prefixesPath && !h.prefixesServed() {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	if mp == prefixesPath {
		q = h.rawRequest(location{path: mp})
	}
	for round := 0; round < 3; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), q, nil)
		if err != nil {
			h.lookupError(w, r, err, "", start)
			return
		}
		// The digest is of the whole copy, streamed from the store, as the
		// file itself is served whole: never of its first MaxPage bytes,
		// and without the file in memory for each request. The files it
		// is computed for are metadata, which are small: one larger than
		// upstream.MaxPage (an upstream's doing) gets a 502 without being
		// read, so that a 40-byte answer never costs a read of a file of
		// any size.
		if pg.Meta != nil && pg.Meta.Size > upstream.MaxPage {
			h.f.deps.Logger.Warn("maven: metadata too large for a computed checksum", "repo", h.repo.Name, "path", mp, "size", pg.Meta.Size)
			h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata is too large for a checksum", start)
			return
		}
		rc, err := pg.Open()
		var sum string
		if err == nil {
			sum, err = streamSum(r.Context(), l.algo, rc)
		}
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case r.Context().Err() != nil:
			h.record(r, cache.Outcome{Status: 499, Upstream: pg.Upstream.Name}, start)
			return
		case err != nil:
			h.f.deps.Logger.Error("maven: metadata not read", "repo", h.repo.Name, "path", mp, "err", err)
			h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata could not be read", start)
			return
		}
		hd := w.Header()
		hd.Set("Content-Type", textType)
		hd.Set("Content-Length", strconv.Itoa(len(sum)))
		hd.Set("Cache-Control", cacheControl(h.metadataMaxAge(mp)))
		hd.Set(cache.CacheHeader, string(pg.Result))
		w.WriteHeader(http.StatusOK)
		n := 0
		if r.Method != http.MethodHead {
			n, _ = io.WriteString(w, sum)
		}
		h.record(r, cache.Outcome{Result: pg.Result, Status: http.StatusOK, Upstream: pg.Upstream.Name, Bytes: int64(n)}, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata could not be read", start)
}

// streamSum is the digest of a page's stream, which it closes. It stops
// reading when the request's context ends: a client that went away does
// not leave the mirror hashing the file for nobody.
func streamSum(ctx context.Context, algo string, rc io.ReadCloser) (string, error) {
	defer rc.Close()
	return digest(algo, ctxReader{ctx, rc})
}

// ctxReader reads until its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// serveArtifact answers an artifact (§4.3). A file held under one of the
// candidates is served from the store with no upstream request. On a miss
// the checksum file beside it on the upstream is the anchor: fetched first
// and stored, and the artifact is verified against it by the fill.
func (h *repoHandler) serveArtifact(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if h.denied(l) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	if len(cache.Candidates(h.repo, l.path)) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	up, hash, err := h.artifactUpstream(r.Context(), l)
	switch {
	case errors.Is(err, errChecksumUnavailable):
		h.passthrough(w, r, l, up)
	case err != nil:
		h.resolveError(w, r, err, up.Name, start)
	case up == nil:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	default:
		h.serveVerified(w, r, l, up, hash, start)
	}
}

// passthrough proxies an artifact from one upstream without storing it
// (maven spec §12): its checksum file could not be kept on a nearly full
// disk, so nothing can verify a fill, and the client's own check of the
// upstream's checksum file is the only one. The engine is handed the repo
// with that upstream alone, so that the bytes come from the upstream whose
// checksum file the client checks them against (§4.3).
func (h *repoHandler) passthrough(w http.ResponseWriter, r *http.Request, l location, up *config.Upstream) {
	one := *h.repo
	one.Upstreams = []*config.Upstream{up}
	q := h.rawRequest(l)
	q.Repo = &one
	out := h.f.deps.Engine.ServePassthrough(w, r, q)
	h.noteOutcome(up, l.path, out)
}

// artifactUpstream is the candidate that serves an artifact, and the
// anchor when choosing it took learning it (nil otherwise: serveVerified
// learns it on a miss). A candidate that holds the file is it. A repo with
// several candidates serves the first that has the path (§2): the first
// whose checksum file is there, or, for one that publishes none, whose
// artifact is; the order is a security decision, so a candidate that fails
// stops the search rather than handing the path to the next (npm spec
// §4.3, §5.3), and the error names it. None, and no error, is a 404.
func (h *repoHandler) artifactUpstream(ctx context.Context, l location) (*config.Upstream, *string, error) {
	cands := cache.Candidates(h.repo, l.path)
	for _, up := range cands {
		if h.held(ctx, up, l.path) {
			return up, nil, nil
		}
	}
	if cands = h.notAbsent(cands, l.path); len(cands) == 0 {
		return nil, nil, nil
	}
	if len(cands) == 1 {
		return cands[0], nil, nil
	}
	for i, up := range cands {
		hash, err := h.anchor(ctx, up, l)
		if err != nil {
			return up, nil, err
		}
		if hash != "" || i == len(cands)-1 {
			return up, &hash, nil
		}
		// No checksum here: does this upstream have the artifact at all?
		// It is fetched to the store to know, and then served from there.
		obj, _, err := h.f.deps.Engine.OpenFile(ctx, h.fileRequest(up, l.path, l.packageName(), octetStream, ""))
		switch {
		case err == nil:
			obj.Close()
			h.noChecksum(up, l)
			return up, &hash, nil
		case errors.Is(err, cache.ErrNotFound):
			h.noteAbsent(up, l.path)
			continue
		case errors.Is(err, cache.ErrUnavailable):
			// Not kept now (a nearly full disk): this upstream answers,
			// proxied.
			return up, &hash, nil
		}
		return up, nil, err
	}
	return nil, nil, nil
}

// serveVerified serves an artifact of an upstream through the engine, which
// answers and counts the request. On a miss the hash is the one given, or,
// when none is, the one the checksum file gives (anchor), learned before
// the engine is asked: a checksum file that cannot be kept on a nearly full
// disk proxies the artifact instead (passthrough, §12). An artifact stored
// without a checksum raises the event of §4.3.
func (h *repoHandler) serveVerified(w http.ResponseWriter, r *http.Request, l location, up *config.Upstream, given *string, start time.Time) {
	if given == nil && !h.held(r.Context(), up, l.path) {
		hash, err := h.anchor(r.Context(), up, l)
		switch {
		case errors.Is(err, errChecksumUnavailable):
			h.passthrough(w, r, l, up)
			return
		case err != nil:
			h.resolveError(w, r, err, up.Name, start)
			return
		}
		given = &hash
	}
	unverified := false
	q := h.fileRequest(up, l.path, l.packageName(), octetStream, "")
	q.Resolve = func(ctx context.Context) (string, string, error) {
		hash := ""
		if given != nil {
			hash = *given
		} else {
			// The artifact was held when serveVerified looked and has gone
			// since (a cleanup): the anchor is learned here. A checksum
			// file that cannot be kept then fails the request (502) rather
			// than let a fill store the artifact unchecked (§12).
			var err error
			if hash, err = h.anchor(ctx, up, l); err != nil {
				return "", "", err
			}
		}
		unverified = hash == ""
		return up.URL + escapePath(l.path), hash, nil
	}
	out := h.f.deps.Engine.ServeFile(w, r, q)
	if unverified && out.Result == cache.Miss && out.Status == http.StatusOK {
		h.noChecksum(up, l)
	}
	h.noteOutcome(up, l.path, out)
}

// noChecksum raises the event of §4.3 for an artifact stored with no
// checksum to verify it: one per repo per start, naming the first such
// path, since an event is a line for an operator (events.go).
func (h *repoHandler) noChecksum(up *config.Upstream, l location) {
	h.f.events.add("nochecksum\x00"+h.repo.Name, "info", h.repo.Name, up.Name,
		"%s has no checksum file upstream (.sha256 or .sha1): stored unverified; so is every other such artifact of this repo", l.path)
}

// anchor is the checksum the upstream publishes beside an artifact (§4.3):
// <file>.sha256, else <file>.sha1, each obtained as an artifact-checksum
// file through the engine, from the store when held, otherwise fetched once
// and stored, so that the client's own check later sees the same file. It
// is "<algo>:<hex>" for the fill, or "" when the upstream publishes neither
// file or only ones that do not read; errChecksumUnavailable when a file
// could not be kept on a nearly full disk, which is not "neither" (§12).
//
// A file the upstream answered 404 for within its not_found_ttl (absent.go),
// and that the store does not hold since, is skipped, which saves Central's
// .sha256 on every fill. The memory never decides that an artifact goes
// unverified, though: when nothing else gave a checksum, the files it
// skipped are asked again, since any client can have asked for the
// checksum of a version before it was published.
func (h *repoHandler) anchor(ctx context.Context, up *config.Upstream, l location) (string, error) {
	if testHookAnchored != nil {
		defer testHookAnchored()
	}
	var skipped []anchorAlgo
	for _, a := range anchorAlgos {
		key := l.path + "." + a.algo
		if len(h.notAbsent([]*config.Upstream{up}, key)) == 0 && !h.held(ctx, up, key) {
			skipped = append(skipped, a)
			continue
		}
		if sum, err := h.anchorSum(ctx, up, l, a); sum != "" || err != nil {
			return sum, err
		}
	}
	for _, a := range skipped {
		if sum, err := h.anchorSum(ctx, up, l, a); sum != "" || err != nil {
			return sum, err
		}
	}
	return "", nil
}

// anchorSum obtains one checksum file of an artifact for anchor: "<algo>:<hex>",
// or "" when the upstream has no such file or one that does not read, or
// errChecksumUnavailable when it cannot be kept on a nearly full disk.
func (h *repoHandler) anchorSum(ctx context.Context, up *config.Upstream, l location, a anchorAlgo) (string, error) {
	key := l.path + "." + a.algo
	obj, _, err := h.f.deps.Engine.OpenFile(ctx, h.fileRequest(up, key, l.packageName(), textType, ""))
	switch {
	case errors.Is(err, cache.ErrNotFound):
		h.noteAbsent(up, key)
		return "", nil
	case errors.Is(err, cache.ErrUnavailable):
		// A nearly full disk keeps nothing: the artifact is proxied too,
		// never stored, and a proxied file is checked by its client alone
		// (step-1 spec §10, maven spec §12). The flag can clear before the
		// fill starts, so this is a distinct answer and not "no checksum",
		// which would let the fill store the artifact with no hash. Any
		// other reason not to keep a checksum file must not let the
		// artifact be stored unchecked either.
		if h.f.deps.Engine.Status().LowDisk {
			return "", errChecksumUnavailable
		}
		return "", err
	case err != nil:
		return "", err
	}
	defer obj.Close()
	if sum := readChecksum(obj, a.digits); sum != "" {
		return a.algo + ":" + sum, nil
	}
	return "", nil
}

// serveChecksum answers a checksum or signature file of an artifact
// (§4.3): an immutable file, stored as the upstream wrote it and checked by
// nobody but the client. It comes from the upstream that serves the
// artifact (artifactUpstream), so that the client's check sees what the
// mirror verified against and never a checksum of another upstream's
// bytes; with several candidates and the artifact held by none, finding
// that upstream may fetch the artifact's checksum files, or the artifact,
// as the artifact's own request would. A checksum file the store holds
// already, fetched as the anchor of a fill, is served from there.
func (h *repoHandler) serveChecksum(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if h.denied(l) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	cands := cache.Candidates(h.repo, l.path)
	if len(cands) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	serve := func(up *config.Upstream) {
		out := h.f.deps.Engine.ServeFile(w, r, h.fileRequest(up, l.path, l.packageName(), textType, up.URL+escapePath(l.path)))
		h.noteOutcome(up, l.path, out)
	}
	// The artifact the file is beside: a checksum of a signature
	// (.asc.sha1) is beside the artifact too.
	art := l
	art.path, art.class, art.algo = strings.TrimSuffix(l.path, "."+l.algo), classArtifact, ""
	for _, up := range cands {
		if h.held(r.Context(), up, art.path) {
			// A file the upstream did not publish beside the artifact
			// is remembered (absent.go): asked again once its
			// not_found_ttl is over, not on each request (§8.2).
			if !h.held(r.Context(), up, l.path) && len(h.notAbsent([]*config.Upstream{up}, l.path)) == 0 {
				h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
				return
			}
			serve(up)
			return
		}
	}
	for _, up := range cands {
		if h.held(r.Context(), up, l.path) {
			serve(up)
			return
		}
	}
	if len(cands) == 1 {
		if len(h.notAbsent(cands, l.path)) == 0 {
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
			return
		}
		serve(cands[0])
		return
	}
	up, _, err := h.artifactUpstream(r.Context(), art)
	if errors.Is(err, errChecksumUnavailable) {
		// The upstream is known, only its checksum file could not be kept
		// on a nearly full disk: the file is served from it, proxied while
		// the disk is full, as the artifact is (§12).
		err = nil
	}
	switch {
	case err != nil:
		h.resolveError(w, r, err, up.Name, start)
	case up == nil || len(h.notAbsent([]*config.Upstream{up}, l.path)) == 0:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	default:
		serve(up)
	}
}

// notAbsent is the candidates that did not answer 404 for the path within
// their not_found_ttl (absent.go), in order.
func (h *repoHandler) notAbsent(cands []*config.Upstream, p string) []*config.Upstream {
	var out []*config.Upstream
	for _, up := range cands {
		if !h.f.absent.fresh(absentKey{h.repo.Name, up.Name, p}, time.Duration(up.NotFoundTTL), h.f.now()) {
			out = append(out, up)
		}
	}
	return out
}

// noteAbsent remembers that an upstream answered 404 for a path.
func (h *repoHandler) noteAbsent(up *config.Upstream, p string) {
	h.f.absent.put(absentKey{h.repo.Name, up.Name, p}, h.f.now())
}

// noteOutcome remembers the 404 of an answer the engine gave from an
// upstream's own 404.
func (h *repoHandler) noteOutcome(up *config.Upstream, p string, out cache.Outcome) {
	if out.Status == http.StatusNotFound && out.Result == cache.NotFound && out.Upstream == up.Name {
		h.noteAbsent(up, p)
	}
}

// fileRequest describes an immutable file of an upstream. url, when set,
// is what Resolve returns, with no hash: a checksum file, or an artifact
// fetched to learn whether the upstream has it; otherwise the caller sets
// Resolve.
func (h *repoHandler) fileRequest(up *config.Upstream, key, pkg, ctype, url string) cache.FileRequest {
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: store.KindFile,
		Package: h.pinName(up, pkg, key), ContentType: ctype,
	}
	q.Resolve = func(context.Context) (string, string, error) {
		if url == "" {
			return up.URL + escapePath(key), "", nil
		}
		return url, "", nil
	}
	return q
}

// pinName is the name the engine's pin check matches for a file of an
// upstream (cache.Candidate), which is also what the sidecar records for
// the index. Pins match the path (§5.3), and the format chose the upstream
// among the path's candidates: the groupId:artifactId is given when the
// upstream is a candidate for it too, as every upstream without names is,
// and the path otherwise, which the upstream's names match. A path-pinned
// upstream's files are then listed under their path (apk's rule).
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if pkg != "" && cache.Candidate(h.repo, up.Name, pkg) != nil {
		return pkg
	}
	return path
}

// held reports whether the store holds an object under an upstream, without
// fetching anything or recording an access stamp: the serve that follows
// records the hit's one stamp.
func (h *repoHandler) held(ctx context.Context, up *config.Upstream, key string) bool {
	return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: key})
}

// resolveError answers a file whose checksum, or whose presence, could not
// be learned from an upstream.
func (h *repoHandler) resolveError(w http.ResponseWriter, r *http.Request, err error, up string, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499, Upstream: up}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.record(r, cache.Fail(w, http.StatusNotFound, cache.NotFound, up, "not found upstream"), start)
	case errors.Is(err, cache.ErrDenied):
		h.record(r, cache.Fail(w, http.StatusForbidden, cache.Refused, up, "blocked by the deny list"), start)
	case errors.Is(err, cache.ErrClosed):
		h.record(r, cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, up, "shutting down"), start)
	default:
		h.f.deps.Logger.Warn("maven: file not located", "repo", h.repo.Name, "upstream", up, "path", r.URL.Path, "err", err)
		h.record(r, cache.Fail(w, http.StatusBadGateway, cache.Failed, up, "the file could not be located upstream"), start)
	}
}

// lookupError answers a metadata lookup that found nothing to serve.
func (h *repoHandler) lookupError(w http.ResponseWriter, r *http.Request, err error, up string, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499, Upstream: up}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.record(r, cache.Fail(w, http.StatusNotFound, cache.NotFound, up, "not found"), start)
	case errors.Is(err, cache.ErrDenied):
		h.record(r, cache.Fail(w, http.StatusForbidden, cache.Refused, up, "blocked by the deny list"), start)
	case errors.Is(err, cache.ErrClosed):
		h.record(r, cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, up, "shutting down"), start)
	default:
		h.record(r, cache.Fail(w, http.StatusBadGateway, cache.Failed, up, "the upstream failed and nothing is held"), start)
	}
}

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// ageWriter sets the Cache-Control of a metadata answer that carries it (a
// 200, a 206 or a 304) and of no error: a 502 must not be kept by a cache
// in front of the mirror (apk's indexWriter). It keeps the engine's
// sendfile path.
type ageWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *ageWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", cacheControl(w.maxAge))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *ageWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *ageWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *ageWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *ageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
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
	"github.com/jonhicks/kissmirror/internal/format/maven"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/format/rpm"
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
		rpm.New(deps),
		maven.New(deps),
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

Replace `cmd/kissmirror/config_cmd.go`:

```go
package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/maven"
)

func init() {
	register("config", "check or show the configuration", runConfig)
}

func runConfig(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror config check|show [--data dir] [file]"
	if len(args) == 0 || (args[0] != "check" && args[0] != "show") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: fs.Arg(0), Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if args[0] == "show" {
		if err := cfg.Show(stdout); err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 1
		}
		return 0
	}
	// Warnings go to stderr and leave the check passing, as serve's start
	// logs them and starts.
	for _, w := range maven.NameWarnings(cfg) {
		fmt.Fprintln(stderr, "kissmirror: warning:", w.Message)
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	switch len(names) {
	case 0:
		fmt.Fprintln(stdout, "ok: no repo enabled")
	case 1:
		fmt.Fprintln(stdout, "ok: 1 repo enabled:", names[0])
	default:
		fmt.Fprintf(stdout, "ok: %d repos enabled: %s\n", len(names), strings.Join(names, ", "))
	}
	return 0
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
	"github.com/jonhicks/kissmirror/internal/admin/authapi"
	"github.com/jonhicks/kissmirror/internal/adminui"
	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/apt"
	"github.com/jonhicks/kissmirror/internal/format/maven"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/limiter"
	"github.com/jonhicks/kissmirror/internal/mcp"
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

// credentialsWait is the limiter's wait after five failures from one
// address: ten seconds (step-3 spec §6, auth spec §6.2), or adminLimiterWait
// when a test has shortened it.
func credentialsWait() time.Duration {
	if adminLimiterWait > 0 {
		return adminLimiterWait
	}
	return 10 * time.Second
}

// passwordIterations replaces the cost of the password hashes authz makes
// when it is not zero. The tests of this package lower it, as adminLimiterWait
// is lowered; a real run always hashes at auth.DefaultIterations.
var passwordIterations int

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
	// events, when set, is handed the event ring before anything is served,
	// so that a test can raise an event no request can provoke (an audit
	// log that fails) and read it back through /, /_status and /_mcp.
	events func(*metrics.Events)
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
	// The repos this instance serves, each built-in or own (defaults
	// first-run spec §5.4): after an upgrade, this line is what shows that
	// nothing new was switched on.
	log.Info("repos", "active", cfg.ReposLine())
	st, err := store.OpenFS(cfg.Data, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()

	reg, tallies, events := metrics.NewRegistry(), metrics.NewTallies(), metrics.NewEvents()
	registerBuildInfo(reg)
	if hooks.events != nil {
		hooks.events(events)
	}

	// The identities and the audit log (auth spec §5, §8), opened after the
	// store so that the data directory is marked before auth/ is created in
	// it, and closed after everything that writes to them: the audit log's
	// deferred Close runs after the server has drained and the workers have
	// stopped, since defers run in the reverse order.
	az, authStore, auditLog, err := openAuth(cfg, st.Root(), log, reg, events)
	if err != nil {
		return err
	}
	defer auditLog.Close()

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
		TokenUses: authStore, Tokens: az, Audit: auditLog,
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
		// The built-in repos not listed, which the page offers with the line
		// to add (defaults first-run spec §5.3).
		Catalogue: config.Catalogue(),
		// The repos each viewer can read (auth spec §6.5).
		Authz: az,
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

	// Failed credentials are counted by address, whatever they were offered
	// to (auth spec §6.2): the repos' tokens in the server, the admin UI's
	// sign-in form, one limiter for both.
	failures := limiter.New(time.Now, credentialsWait())

	// The admin UI is always there since the auth step (auth spec §10): users
	// sign in with their own passwords, so "no password, no UI" became "no
	// root and no user, no sign-in", which the UI's own sign-in page says.
	// A non-nil Operator is what makes the signed-out dashboard offer "Sign
	// in".
	var ui *adminui.UI
	{
		// The UI reads the dashboard's document for the events and the
		// upstreams' health, built from the same Deps as / and /_status so
		// that the three always agree. The closure reads deps when a page is
		// rendered, after the Operator below has been set.
		ui = adminui.New(adminui.Deps{
			Config:   cfg,
			Authz:    az,
			Audit:    auditLog,
			AuditDir: filepath.Join(st.Root(), "audit"),
			Service:  svc,
			Status:   func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Guides:   guideReg,
			Trusted:  cfg.TrustsProxy,
			// The limiter counts failures by the address the request log
			// writes, `trusted_proxies` honoured (§6).
			ClientAddr: func(r *http.Request) string { return server.ClientAddr(r, cfg.TrustsProxy) },
			// A sign-in that sent the password in clear is recorded in the
			// ring /_status and the events pages read (§4).
			Events:  events,
			Logger:  log,
			Limiter: failures,
		})
		deps.Operator = ui
	}

	statusHandler := dashboard.StatusHandler(deps)
	// `dashboard: false` replaces the page with the server's one-line text
	// page; /_status is not a page and stays either way, because it is what
	// `admin status` and any monitoring read (spec §11.1, §11.3).
	var pageHandler http.Handler
	if cfg.Dashboard {
		pageHandler = dashboard.Handler(deps)
	}
	// The admin socket acts as root (auth spec §6.6): the identity
	// endpoints, and the step-1 ones through authz, so that a purge from the
	// CLI is audited like one from the UI.
	adminHandler := authapi.Handler(authapi.Options{
		Authz: az, Audit: auditLog, Store: authStore, Admin: svc, Config: cfg, Status: statusHandler, Data: st.Root(),
	})

	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: guideReg,
		Registry: reg, Logger: log,
		Health:    func() bool { return writable(st) },
		Now:       time.Now,
		Dashboard: pageHandler,
		Status:    statusHandler,
		Admin:     adminHandler,
		AdminUI:   ui.Handler(),
		Authz:     az,
		Limiter:   failures,
		// /_guides/ shows a signed-in person the repos they can read, like
		// the dashboard (auth spec §6.5).
		Session: ui.Caller,
		// The read-only MCP endpoint (auth spec §9), on the main listener
		// only. MCP is given the unguarded service and wraps it per request
		// with authz.Admin; the full status document, which it filters; and
		// it answers its own 401s.
		MCP: mcp.New(mcp.Deps{
			Authz: az, Admin: svc, Status: func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Events: events, Guides: guideReg, Config: cfg, Audit: auditLog, Logger: log,
		}),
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
	warnPlainHTTP(cfg, len(az.Snapshot().Tokens()) > 0, len(az.Snapshot().Users()) > 0, log)
	warnNPMWithoutServices(cfg, log, events)
	warnAPTWithoutCompanions(cfg, log, events)
	warnMavenGroupNames(cfg, log, events)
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

// plainHTTPStart is the start-up warning of step-3 spec §4, which since the
// auth step covers the tokens too (auth spec §15).
const plainHTTPStart = "the listener is plain HTTP: every sign-in to the admin UI and every token a client sends will cross the network in clear; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// warnPlainHTTP logs the start-up warning of step-3 spec §4 when a
// credential can reach this instance, the admin UI being enabled, tokens
// existing, or users existing, who sign in with passwords whether or not
// root has one (final review), with neither TLS on the listener nor a trusted proxy: no
// credential can then arrive protected, and the trusted network is the only
// protection it has (§9). With a trusted proxy the instance may well sit
// behind one that terminates TLS, which the configuration cannot tell, so it
// says nothing; the UI itself records the event when a sign-in does arrive
// in clear, which is the finding, rather than at every start. The log line
// names neither a password, nor its file, nor a token.
func warnPlainHTTP(cfg *config.Config, tokens, users bool, log *slog.Logger) {
	if !(cfg.AdminUI.Enabled() || tokens || users) || cfg.TLS.Enabled() || len(cfg.TrustedProxies) > 0 {
		return
	}
	log.Warn(plainHTTPStart)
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

// warnAPTWithoutCompanions logs one warning line and records one event for
// each companion a distribution's archive repo is listed without: debian's
// debian-security, ubuntu's ubuntu-security and ubuntu-ports (apt spec
// §5.1). They exist only when listed (defaults spec §8), and the repo's
// guide then leaves that line of a sources file on the upstream (§9.1):
// the machines still take their security updates, but not from the mirror,
// which the operator learns at start rather than from a firewall log. It is
// a warning and not a refusal, because mirroring the archive alone is a
// legitimate choice.
func warnAPTWithoutCompanions(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, u := range apt.UnlistedCompanions(cfg) {
		msg := "the " + u.Repo + " repo is listed without " + u.Companion + ": its guide sends " + u.Carries + " straight to the upstream"
		log.Warn(msg, "repo", u.Repo)
		events.Add(metrics.Event{Level: "warn", Repo: u.Repo, Message: msg})
	}
}

// warnMavenGroupNames logs one warning line and records one event for each
// names entry of a maven upstream written as a groupId:artifactId (maven
// spec §5.3): pins on a maven repo match paths, so the entry pins nothing,
// which the operator learns at start rather than from a build that never
// reaches the company repository. `kissmirror config check` says the same.
func warnMavenGroupNames(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, w := range maven.NameWarnings(cfg) {
		log.Warn(w.Message, "repo", w.Repo)
		events.Add(metrics.Event{Level: "warn", Repo: w.Repo, Message: w.Message})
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

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/maven/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/config_cmd.go cmd/kissmirror/formats.go cmd/kissmirror/maven_cmd_test.go cmd/kissmirror/serve_cmd.go cmd/kissmirror/serve_maven_test.go internal/format/maven/absent.go internal/format/maven/absent_test.go internal/format/maven/checksum.go internal/format/maven/checksum_test.go internal/format/maven/events.go internal/format/maven/fuzz_test.go internal/format/maven/handler.go internal/format/maven/handler_test.go internal/format/maven/harness_test.go internal/format/maven/layout.go internal/format/maven/layout_test.go internal/format/maven/lowdisk_test.go internal/format/maven/maven.go internal/format/maven/names_test.go internal/format/maven/package.go internal/format/maven/sendfile_test.go
git commit -m "feat(maven): the format: metadata revalidated with computed checksums, artifacts verified against their upstream's checksum file, a bounded 404 memory, pins by group path, Maven 4 prefixes; registered, with names warnings (maven spec §4, §6, §12)"
```

---

### Task 5: Fixture repository, matrix rows, live case

The fixture repository (`gen.sh`, the Java sources of its stand-in plugins, and its committed output: `km-hello` in two generations with `km-data` and its `.module`, `km-nosum` with no checksum, `km-core` under an `androidx` group, `km-private` and a timestamped snapshot under `com.acme`, stand-ins for `maven-dependency-plugin`, `commons-lang3`, a Maven plugin, two Gradle plugins and a settings plugin, `.sha1` everywhere and `.sha256` on some, a tampered jar) and the `Maven` fixture server that serves it in four layouts (Central's with a `.meta/prefixes.txt`, Google's, the Plugin Portal's with its 303s, a company repository behind Basic auth), with per-family counters and in-process switches. Rows share the catalogue repos; a row's family is a segment of its artifacts' group. Sixteen rows cover Maven 3.9 (JDK 17 and 21) and 4, Gradle 8 and 9 with plugins and settings plugins, Google, both Dockerfiles, a push, a company group (Maven 3.9 and 4), a snapshot, the Nexus aliases and sbt (edge); the checks cover the tamper case, the no-checksum artifact, the computed checksums, 405, and Central never asked for `com/acme`. The live case resolves through the three catalogue repos against the real upstreams. The Makefile fuzzes the two maven targets.

**Files:**
- Create: `test/e2e/fixture/maven/gen.sh`
- Create: `test/e2e/fixture/maven/src/gradle-settings/SettingsPlugin.java`
- Create: `test/e2e/fixture/maven/src/gradle/HelloPlugin.java`
- Create: `test/e2e/fixture/maven/src/maven/GetMojo.java`
- Create: `test/e2e/fixture/maven/src/maven/RunMojo.java`
- Create: `test/e2e/fixture/maven.go`
- Create: `test/e2e/maven_test.go`
- Replace: `test/e2e/auth_test.go`
- Replace: `test/e2e/e2e_test.go`
- Replace: `test/e2e/instance_test.go`
- Replace: `test/e2e/matrix.yaml`
- Replace: `test/e2e/matrix_test.go`
- Replace: `test/e2e/oci_test.go`
- Replace: `test/e2e/rows_test.go`
- Create: `test/live/maven_test.go`
- Replace: `Makefile`
- Create: `test/e2e/fixture/maven/g1/`, `g2/`, `tampered/` (the repository trees, unpacked from the block in the implementation step)
- Test: `test/e2e/fixture/maven_test.go`

**Interfaces:**
- Consumes: the whole format (Tasks 1–4); the `fixture` package conventions; the `matrix.yaml` row schema.
- Produces: `fixture.Maven`, `NewMaven`, `StartMaven`, `MavenOptions`, `UpstreamURL(preset)`, `SetGeneration`, `TamperJar`, `MavenExpect` (assertion keys `maven_artifacts_min`, `maven_artifacts_last`, `maven_artifact_repeats_max`, `maven_metadata_min`), `MavenCentralPrefixes`; row keys `maven_generation`, `maven_project`; `TestLiveMaven`; `FUZZ_TARGETS` += `FuzzMavenPath`, `FuzzMavenChecksum`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/maven_test.go`:

```go
package fixture_test

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The maven fixture is what every maven row believes: a checksum file that
// disagrees with the file beside it, or metadata that names a version the
// tree lacks, would read as a mirror failure. These tests hold the committed
// tree with the standard library alone (every checksum file against its
// file, the Gradle module file against its jar, the metadata against the
// version directories, the tampered jar against the good one), and then the
// server's layouts, families, generations and counters. Maven and Gradle
// themselves are the manual check of gen.sh and every row.

// mavenTree walks one generation's committed files, by path below it.
func mavenTree(t *testing.T, gen string) map[string][]byte {
	t.Helper()
	root := filepath.Join("maven", gen)
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s is empty: run gen.sh", root)
	}
	return out
}

// mavenOverlay is the tree a family at g2 sees: g1 with g2's files over it.
func mavenOverlay(t *testing.T) map[string][]byte {
	t.Helper()
	out := mavenTree(t, fixture.MavenGen1)
	for k, v := range mavenTree(t, fixture.MavenGen2) {
		out[k] = v
	}
	return out
}

var mavenHashes = map[string]func() hash.Hash{".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New}

func hexOf(h func() hash.Hash, b []byte) string {
	d := h()
	d.Write(b)
	return hex.EncodeToString(d.Sum(nil))
}

func TestMavenTreeChecksumsAgree(t *testing.T) {
	for name, tree := range map[string]map[string][]byte{"g1": mavenTree(t, fixture.MavenGen1), "g2": mavenOverlay(t)} {
		sums := 0
		for p, b := range tree {
			for suffix, h := range mavenHashes {
				base, ok := strings.CutSuffix(p, suffix)
				if !ok {
					continue
				}
				file, ok := tree[base]
				if !ok {
					t.Errorf("%s: %s has no file beside it", name, p)
					continue
				}
				if got := strings.TrimSpace(string(b)); got != hexOf(h, file) {
					t.Errorf("%s: %s says %s, the file's is %s", name, p, got, hexOf(h, file))
				}
				sums++
			}
		}
		if sums < 50 {
			t.Errorf("%s: %d checksum files, which is not the tree gen.sh writes", name, sums)
		}
	}
}

// TestMavenTreeShape is the list of maven spec §8.1: .sha1 beside every file
// but the no-checksum artifact's, .sha256 beside some, a Gradle module
// file, a plugin marker, a timestamped snapshot, g2 adding a version.
func TestMavenTreeShape(t *testing.T) {
	g1 := mavenTree(t, fixture.MavenGen1)
	fam := "org/kissmirror/e2e/KMFAMILY/"
	withSHA256, withoutSHA256 := 0, 0
	for p := range g1 {
		if strings.Contains(p, "km-nosum") {
			if mavenIsChecksum(p) {
				t.Errorf("%s: km-nosum must have no checksum file", p)
			}
			continue
		}
		if mavenIsChecksum(p) {
			continue
		}
		if _, ok := g1[p+".sha1"]; !ok {
			t.Errorf("%s has no .sha1", p)
		}
		if _, ok := g1[p+".sha256"]; ok {
			withSHA256++
		} else {
			withoutSHA256++
		}
	}
	if withSHA256 == 0 || withoutSHA256 == 0 {
		t.Errorf("%d files with a .sha256 and %d without: both resolve paths must run", withSHA256, withoutSHA256)
	}
	for _, p := range []string{
		fam + "km-hello/1.0/km-hello-1.0.jar.sha256",
		fam + "km-data/1.0/km-data-1.0.module",
		fam + "km-nosum/1.0/km-nosum-1.0.jar",
		"androidx/kissmirror/KMFAMILY/km-core/1.0/km-core-1.0.jar.sha256",
		"com/acme/KMFAMILY/km-private/1.0/km-private-1.0.jar",
		"com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT/maven-metadata.xml",
		"org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom",
		"org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar",
		"org/kissmirror/plugins/km-maven-plugin/1.0/km-maven-plugin-1.0.jar",
		"org/gradle/toolchains/foojay-resolver-convention/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin/1.0.0/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin-1.0.0.pom",
		"org/gradle/toolchains/foojay-resolver/1.0.0/foojay-resolver-1.0.0.jar",
		"org/apache/maven/plugins/maven-metadata.xml",
		"org/apache/maven/plugins/maven-dependency-plugin/3.7.0/maven-dependency-plugin-3.7.0.jar",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar",
	} {
		if _, ok := g1[p]; !ok {
			t.Errorf("g1 has no %s", p)
		}
	}
	// Gradle reads the marker as a comment inside the project, as Gradle's
	// own publications put it: before it, the marker is not seen.
	if pom := string(g1[fam+"km-data/1.0/km-data-1.0.pom"]); !strings.Contains(pom, "<!-- do_not_remove: published-with-gradle-metadata -->") ||
		strings.Index(pom, "published-with-gradle-metadata") < strings.Index(pom, "<project") {
		t.Errorf("km-data's POM does not announce its module file inside the project, so Gradle would never fetch it:\n%s", pom)
	}
	g2 := mavenTree(t, fixture.MavenGen2)
	if _, ok := g2[fam+"km-hello/1.1/km-hello-1.1.jar"]; !ok {
		t.Error("g2 does not add km-hello 1.1")
	}
	if _, ok := g1[fam+"km-hello/1.1/km-hello-1.1.jar"]; ok {
		t.Error("g1 already has km-hello 1.1")
	}
}

func mavenIsChecksum(p string) bool {
	for suffix := range mavenHashes {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// mavenMetadata is the part of maven-metadata.xml the tests read.
type mavenMetadata struct {
	GroupID    string `xml:"groupId"`
	ArtifactID string `xml:"artifactId"`
	Versioning struct {
		Release  string   `xml:"release"`
		Versions []string `xml:"versions>version"`
		Snapshot []struct {
			Extension string `xml:"extension"`
			Value     string `xml:"value"`
		} `xml:"snapshotVersions>snapshotVersion"`
	} `xml:"versioning"`
	Plugins []struct {
		Prefix     string `xml:"prefix"`
		ArtifactID string `xml:"artifactId"`
	} `xml:"plugins>plugin"`
}

func parseMetadata(t *testing.T, name string, b []byte) mavenMetadata {
	t.Helper()
	var md mavenMetadata
	if err := xml.Unmarshal(b, &md); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return md
}

// TestMavenTreeMetadataAgrees holds every artifact-level maven-metadata.xml
// against the version directories beside it, and the snapshot's
// version-level one against its timestamped files.
func TestMavenTreeMetadataAgrees(t *testing.T) {
	for name, tree := range map[string]map[string][]byte{"g1": mavenTree(t, fixture.MavenGen1), "g2": mavenOverlay(t)} {
		for p, b := range tree {
			if path.Base(p) != "maven-metadata.xml" {
				continue
			}
			md := parseMetadata(t, p, b)
			dir := path.Dir(p)
			switch {
			case len(md.Plugins) > 0:
				for _, pl := range md.Plugins {
					if !hasPrefix(tree, dir+"/"+pl.ArtifactID+"/") {
						t.Errorf("%s: %s names plugin %s, which the tree lacks", name, p, pl.ArtifactID)
					}
				}
			case len(md.Versioning.Snapshot) > 0:
				for _, sv := range md.Versioning.Snapshot {
					f := dir + "/" + md.ArtifactID + "-" + sv.Value + "." + sv.Extension
					if _, ok := tree[f]; !ok {
						t.Errorf("%s: %s names %s, which the tree lacks", name, p, f)
					}
				}
			default:
				if len(md.Versioning.Versions) == 0 {
					t.Errorf("%s: %s lists no version", name, p)
				}
				for _, v := range md.Versioning.Versions {
					if !hasPrefix(tree, dir+"/"+v+"/") {
						t.Errorf("%s: %s lists %s, which the tree lacks", name, p, v)
					}
				}
				if md.Versioning.Release != "" && !slices.Contains(md.Versioning.Versions, md.Versioning.Release) {
					t.Errorf("%s: %s names release %s outside its versions", name, p, md.Versioning.Release)
				}
			}
		}
	}
	md := parseMetadata(t, "g2 km-hello", mavenOverlay(t)["org/kissmirror/e2e/KMFAMILY/km-hello/maven-metadata.xml"])
	if md.Versioning.Release != "1.1" || !slices.Equal(md.Versioning.Versions, []string{"1.0", "1.1"}) {
		t.Errorf("g2's km-hello metadata is %+v, want release 1.1 of 1.0 and 1.1", md.Versioning)
	}
}

func hasPrefix(tree map[string][]byte, prefix string) bool {
	for p := range tree {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// TestMavenTreeModuleFile holds km-data's Gradle module file against its
// jar: Gradle reads the files of a variant from it.
func TestMavenTreeModuleFile(t *testing.T) {
	g1 := mavenTree(t, fixture.MavenGen1)
	dir := "org/kissmirror/e2e/KMFAMILY/km-data/1.0/"
	var module struct {
		Component struct{ Group, Module, Version string }
		Variants  []struct {
			Files []struct {
				Name, URL, SHA256, SHA1, MD5 string
				Size                         int
			}
		}
	}
	if err := json.Unmarshal(g1[dir+"km-data-1.0.module"], &module); err != nil {
		t.Fatal(err)
	}
	if module.Component.Group != "org.kissmirror.e2e.KMFAMILY" || module.Component.Module != "km-data" || module.Component.Version != "1.0" {
		t.Errorf("the module file is of %+v", module.Component)
	}
	if len(module.Variants) != 2 {
		t.Fatalf("the module file has %d variants, want apiElements and runtimeElements", len(module.Variants))
	}
	jar := g1[dir+"km-data-1.0.jar"]
	for _, v := range module.Variants {
		for _, f := range v.Files {
			if f.Name != "km-data-1.0.jar" || f.Size != len(jar) || f.SHA256 != hexOf(sha256.New, jar) ||
				f.SHA1 != hexOf(sha1.New, jar) || f.MD5 != hexOf(md5.New, jar) {
				t.Errorf("the module file names %+v, the jar is %d bytes, sha256 %s", f, len(jar), hexOf(sha256.New, jar))
			}
		}
	}
}

// mavenJarFile reads one entry of a jar.
func mavenJarFile(t *testing.T, jar []byte, name string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(jar), int64(len(jar)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open(name)
	if err != nil {
		t.Fatalf("the jar has no %s: %v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestMavenTreeJars holds what a row prints to what the jars hold, the
// plugins' descriptors to their coordinates, and the tampered jar to the
// good one.
func TestMavenTreeJars(t *testing.T) {
	g1, g2 := mavenTree(t, fixture.MavenGen1), mavenTree(t, fixture.MavenGen2)
	for _, c := range []struct {
		tree              map[string][]byte
		dir, artifact, v  string
		resource, version string
	}{
		{g1, "org/kissmirror/e2e/KMFAMILY/", "km-hello", "1.0", "hello", "1.0"},
		{g2, "org/kissmirror/e2e/KMFAMILY/", "km-hello", "1.1", "hello", "1.1"},
		{g1, "org/kissmirror/e2e/KMFAMILY/", "km-data", "1.0", "data", "1.0"},
		{g1, "androidx/kissmirror/KMFAMILY/", "km-core", "1.0", "core", "1.0"},
		{g1, "com/acme/KMFAMILY/", "km-private", "1.0", "private", "1.0"},
	} {
		jar := c.tree[c.dir+c.artifact+"/"+c.v+"/"+c.artifact+"-"+c.v+".jar"]
		got := strings.TrimSpace(string(mavenJarFile(t, jar, "km/"+c.resource+".txt")))
		if want := fixture.MavenOutput(c.artifact, c.version); got != want {
			t.Errorf("%s %s prints %q, want %q", c.artifact, c.v, got, want)
		}
	}
	plugin := mavenJarFile(t, g1["org/kissmirror/plugins/km-maven-plugin/1.0/km-maven-plugin-1.0.jar"], "META-INF/maven/plugin.xml")
	for _, want := range []string{"<groupId>org.kissmirror.plugins</groupId>", "<goal>run</goal>", "<phase>package</phase>"} {
		if !bytes.Contains(plugin, []byte(want)) {
			t.Errorf("km-maven-plugin's plugin.xml lacks %s", want)
		}
	}
	dep := mavenJarFile(t, g1["org/apache/maven/plugins/maven-dependency-plugin/3.7.0/maven-dependency-plugin-3.7.0.jar"], "META-INF/maven/plugin.xml")
	for _, want := range []string{"<goalPrefix>dependency</goalPrefix>", "<goal>get</goal>", "<version>3.7.0</version>"} {
		if !bytes.Contains(dep, []byte(want)) {
			t.Errorf("the dependency plugin stand-in's plugin.xml lacks %s", want)
		}
	}
	props := mavenJarFile(t, g1["org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar"],
		"META-INF/gradle-plugins/"+fixture.MavenPluginID+".properties")
	if !bytes.Contains(props, []byte("implementation-class=org.kissmirror.fixture.gradle.HelloPlugin")) {
		t.Errorf("the Gradle plugin's properties are %q", props)
	}
	check := mavenJarFile(t, g1["com/github/ben-manes/gradle-versions-plugin/0.51.0/gradle-versions-plugin-0.51.0.jar"],
		"META-INF/gradle-plugins/"+fixture.MavenCheckPluginID+".properties")
	if !bytes.Contains(check, []byte("implementation-class=org.kissmirror.fixture.gradle.HelloPlugin")) {
		t.Errorf("the check plugin's properties are %q", check)
	}
	if _, ok := g1["com/github/ben-manes/versions/com.github.ben-manes.versions.gradle.plugin/"+fixture.MavenCheckPluginVersion+
		"/com.github.ben-manes.versions.gradle.plugin-"+fixture.MavenCheckPluginVersion+".pom"]; !ok {
		t.Error("the check plugin has no marker")
	}
	marker := g1["org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom"]
	if !bytes.Contains(marker, []byte("<artifactId>km-gradle-plugin</artifactId>")) {
		t.Error("the plugin marker does not depend on the plugin")
	}

	good := g1["org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar"]
	bad, err := os.ReadFile("maven/tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar")
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Errorf("the tampered jar is %d bytes, equal %v; want %d bytes and different", len(bad), bytes.Equal(bad, good), len(good))
	}
	diff := 0
	for i := range good {
		if good[i] != bad[i] {
			diff++
		}
	}
	if diff != 1 {
		t.Errorf("the tampered jar differs in %d bytes, want 1", diff)
	}
}

// mavenReq sends one request to the fixture's handler.
func mavenReq(t *testing.T, h http.Handler, method, p string, hdr ...string) *http.Response {
	t.Helper()
	rec := aptGet(t, h, method, p, hdr...)
	return rec.Result()
}

func mavenBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mavenFetch GETs a path as the mirror's upstream client would: redirects
// followed, at most three.
func mavenFetch(t *testing.T, h http.Handler, p string) (int, []byte) {
	t.Helper()
	for range 3 {
		resp := mavenReq(t, h, http.MethodGet, p)
		if resp.StatusCode != http.StatusSeeOther {
			return resp.StatusCode, mavenBody(t, resp)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		p = loc.RequestURI()
	}
	t.Fatalf("%s redirects more than three times", p)
	return 0, nil
}

const (
	mavenCentral = "/maven2/"
	mavenGoogle  = "/dl/android/maven2/"
	mavenPortal  = "/m2/"
	mavenCompany = "/repository/company/"
)

func TestMavenServesFamilies(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	dir := "org/kissmirror/e2e/fam-a/km-hello/1.0/"
	code, pom := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.pom")
	if code != http.StatusOK {
		t.Fatalf("the family's POM answered %d", code)
	}
	if !bytes.Contains(pom, []byte("<groupId>"+fixture.MavenGroup("fam-a")+"</groupId>")) || bytes.Contains(pom, []byte("KMFAMILY")) {
		t.Errorf("the family's POM is not of its group:\n%s", pom)
	}
	_, sum := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.pom.sha1")
	if string(sum) != hexOf(sha1.New, pom) {
		t.Errorf("the POM's .sha1 is %s, the POM served is %s", sum, hexOf(sha1.New, pom))
	}
	_, jar := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.jar")
	_, jarSum := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.jar.sha1")
	if string(jarSum) != hexOf(sha1.New, jar) {
		t.Error("the jar's .sha1 does not match the jar")
	}
	for _, p := range []string{
		mavenCentral + "org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.pom", // the placeholder itself
		mavenCentral + "org/kissmirror/e2e/fam-c/km-hello/1.0/km-hello-1.0.pom",    // no such family
		mavenCentral + dir + "km-hello-1.0.jar.sha256",                             // Central has none
		mavenCentral + "org/kissmirror/e2e/fam-a/km-nosum/1.0/km-nosum-1.0.jar.sha1",
		mavenCentral + "com/acme/fam-a/km-private/1.0/km-private-1.0.jar", // the company's
		mavenCentral + "androidx/kissmirror/fam-a/km-core/1.0/km-core-1.0.jar",
		mavenCentral + dir,
		mavenCentral + "org/kissmirror/e2e/fam-a/../fam-b/km-hello/1.0/km-hello-1.0.pom",
		mavenGoogle + dir + "km-hello-1.0.jar", // Google's has androidx only
		mavenCompany + dir + "km-hello-1.0.jar",
		"/elsewhere/" + dir + "km-hello-1.0.jar",
	} {
		if code, _ := mavenFetch(t, h, p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
	if code, _ := mavenFetch(t, h, mavenCentral+"org/kissmirror/e2e/fam-a/km-nosum/1.0/km-nosum-1.0.jar"); code != http.StatusOK {
		t.Errorf("km-nosum answered %d", code)
	}
	core := mavenGoogle + "androidx/kissmirror/fam-b/km-core/1.0/km-core-1.0.jar"
	_, coreJar := mavenFetch(t, h, core)
	if code, s := mavenFetch(t, h, core+".sha256"); code != http.StatusOK || string(s) != hexOf(sha256.New, coreJar) {
		t.Errorf("Google's .sha256 answered %d %s", code, s)
	}
	if resp := mavenReq(t, h, http.MethodPut, mavenCentral+dir+"km-hello-1.0.jar"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT answered %d", resp.StatusCode)
	}
}

func TestMavenCompanyNeedsCredentials(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}, Username: "ci", Password: "secret"})
	h := m.Handler()
	p := mavenCompany + "com/acme/fam-a/km-private/1.0/km-private-1.0.jar"
	if resp := mavenReq(t, h, http.MethodGet, p); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without credentials: %d", resp.StatusCode)
	}
	req := func(user, pass string) int {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		r.SetBasicAuth(user, pass)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := req("ci", "wrong"); code != http.StatusUnauthorized {
		t.Errorf("with a wrong password: %d", code)
	}
	if code := req("ci", "secret"); code != http.StatusOK {
		t.Errorf("with the credentials: %d", code)
	}
	// The central layout never asks for credentials.
	if code, _ := mavenFetch(t, h, mavenCentral+"org/kissmirror/e2e/fam-a/km-hello/1.0/km-hello-1.0.jar"); code != http.StatusOK {
		t.Errorf("Central's layout answered %d", code)
	}
}

func TestMavenSnapshot(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}})
	h := m.Handler()
	dir := mavenCompany + "com/acme/fam-a/km-snap/1.0-SNAPSHOT/"
	code, b := mavenFetch(t, h, dir+"maven-metadata.xml")
	if code != http.StatusOK {
		t.Fatalf("the snapshot's metadata answered %d", code)
	}
	md := parseMetadata(t, "snapshot", b)
	if md.GroupID != fixture.MavenCompanyGroup("fam-a") || len(md.Versioning.Snapshot) == 0 {
		t.Fatalf("the snapshot's metadata is %+v", md)
	}
	for _, sv := range md.Versioning.Snapshot {
		if code, _ := mavenFetch(t, h, dir+"km-snap-"+sv.Value+"."+sv.Extension); code != http.StatusOK {
			t.Errorf("%s of the snapshot answered %d", sv.Value, code)
		}
	}
}

func TestMavenPortalRedirects(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{})
	h := m.Handler()
	marker := "org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+marker); resp.StatusCode != http.StatusOK {
		t.Errorf("the marker answered %d, want it served directly", resp.StatusCode)
	}
	jar := "org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar"
	resp := mavenReq(t, h, http.MethodGet, mavenPortal+jar)
	loc := resp.Header.Get("Location")
	_, want := mavenFetch(t, h, mavenCentral+jar)
	if resp.StatusCode != http.StatusSeeOther ||
		loc != "/plugins-artifacts/org.kissmirror.plugins/km-gradle-plugin/1.0/"+hexOf(sha256.New, want)+"/km-gradle-plugin-1.0.jar" {
		t.Errorf("the plugin jar answered %d to %q", resp.StatusCode, loc)
	}
	if code, got := mavenFetch(t, h, mavenPortal+jar); code != http.StatusOK || !bytes.Equal(got, want) {
		t.Errorf("the redirected jar answered %d, same bytes %v", code, bytes.Equal(got, want))
	}
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+jar+".sha1"); resp.StatusCode != http.StatusOK {
		t.Errorf("the plugin's .sha1 answered %d, want it served directly", resp.StatusCode)
	}
	// The settings plugin's marker is the Portal's own, and so is its jar.
	settings := "org/gradle/toolchains/foojay-resolver-convention/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin/1.0.0/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin-1.0.0.pom"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+settings); resp.StatusCode != http.StatusOK {
		t.Errorf("the settings plugin's marker answered %d, want it served directly", resp.StatusCode)
	}
	settingsJar := "org/gradle/toolchains/foojay-resolver/1.0.0/foojay-resolver-1.0.0.jar"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+settingsJar); resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/plugins-artifacts/org.gradle.toolchains/foojay-resolver/1.0.0/") {
		t.Errorf("the settings plugin's jar answered %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// The .sha256 goes to Central, which has none, and so does any path of
	// another artifact.
	for _, p := range []string{jar + ".sha256", "org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar"} {
		resp := mavenReq(t, h, http.MethodGet, mavenPortal+p)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != mavenCentral+p {
			t.Errorf("%s answered %d to %q, want 303 to Central", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if code, _ := mavenFetch(t, h, mavenPortal+jar+".sha256"); code != http.StatusNotFound {
		t.Errorf("the plugin's .sha256, followed, answered %d", code)
	}
	if resp := mavenReq(t, h, http.MethodGet, "/plugins-artifacts/org.kissmirror.plugins/km-gradle-plugin/1.0/"+
		strings.Repeat("0", 64)+"/km-gradle-plugin-1.0.jar"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a file host path with the wrong sha256 answered %d", resp.StatusCode)
	}
}

func TestMavenGenerations(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	md := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/maven-metadata.xml"
	v11 := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/1.1/km-hello-1.1.jar"
	resp := mavenReq(t, h, http.MethodGet, md)
	etag := resp.Header.Get("ETag")
	if got := parseMetadata(t, "g1", mavenBody(t, resp)); got.Versioning.Release != "1.0" || got.GroupID != fixture.MavenGroup("fam-a") {
		t.Errorf("g1's metadata is %+v", got)
	}
	if resp := mavenReq(t, h, http.MethodGet, md, "If-None-Match", etag); resp.StatusCode != http.StatusNotModified {
		t.Errorf("a revalidation before the push answered %d", resp.StatusCode)
	}
	if code, _ := mavenFetch(t, h, v11); code != http.StatusNotFound {
		t.Errorf("1.1 before the push answered %d", code)
	}
	if err := m.SetGeneration("fam-a", fixture.MavenGen2); err != nil {
		t.Fatal(err)
	}
	resp = mavenReq(t, h, http.MethodGet, md, "If-None-Match", etag)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a revalidation after the push answered %d", resp.StatusCode)
	}
	body := mavenBody(t, resp)
	if got := parseMetadata(t, "g2", body); got.Versioning.Release != "1.1" {
		t.Errorf("g2's metadata is %+v", got)
	}
	if _, sum := mavenFetch(t, h, md+".sha1"); string(sum) != hexOf(sha1.New, body) {
		t.Error("g2's metadata .sha1 does not match it")
	}
	if code, jar := mavenFetch(t, h, v11); code != http.StatusOK ||
		strings.TrimSpace(string(mavenJarFile(t, jar, "km/hello.txt"))) != fixture.MavenOutput("km-hello", "1.1") {
		t.Errorf("1.1 after the push answered %d", code)
	}
	if code, _ := mavenFetch(t, h, strings.Replace(v11, "fam-a", "fam-b", 1)); code != http.StatusNotFound {
		t.Errorf("the other family saw the push: %d", code)
	}
	if m.Generation("fam-a") != fixture.MavenGen2 || m.SetGeneration("fam-a", "g3") == nil || m.SetGeneration("nope", fixture.MavenGen2) == nil {
		t.Error("SetGeneration and Generation disagree")
	}
}

func TestMavenTamper(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	jar := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/1.0/km-hello-1.0.jar"
	_, good := mavenFetch(t, h, jar)
	m.TamperJar("fam-a", true)
	_, bad := mavenFetch(t, h, jar)
	_, sum := mavenFetch(t, h, jar+".sha1")
	if bytes.Equal(bad, good) || len(bad) != len(good) {
		t.Errorf("the tampered family serves the good jar, or another size")
	}
	if string(sum) != hexOf(sha1.New, good) {
		t.Error("the tampered family's .sha1 is not the good jar's")
	}
	if _, other := mavenFetch(t, h, strings.Replace(jar, "fam-a", "fam-b", 1)); !bytes.Equal(other, good) {
		t.Error("the other family is tampered too")
	}
	m.TamperJar("fam-a", false)
	if _, again := mavenFetch(t, h, jar); !bytes.Equal(again, good) {
		t.Error("the family serves the tampered jar after TamperJar(false)")
	}
}

func TestMavenCounts(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	dir := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/"
	for _, p := range []string{dir + "1.0/km-hello-1.0.jar", dir + "1.0/km-hello-1.0.jar", dir + "1.0/km-hello-1.0.jar.sha1",
		dir + "1.0/km-hello-1.0.pom", dir + "maven-metadata.xml", mavenCentral + "org/kissmirror/e2e/fam-b/km-data/1.0/km-data-1.0.jar"} {
		mavenReq(t, h, http.MethodGet, p)
	}
	mavenReq(t, h, http.MethodHead, dir+"1.0/km-hello-1.0.pom")
	c := m.Snapshot()
	if n := c.MavenArtifacts("fam-a"); n != 3 {
		t.Errorf("fam-a's artifacts: %d, want 3 (%v)", n, c.Paths())
	}
	if n := c.MavenArtifactRepeats("fam-a"); n != 2 {
		t.Errorf("fam-a's repeats: %d, want 2", n)
	}
	if n := c.MavenMetadata("fam-a"); n != 1 {
		t.Errorf("fam-a's metadata: %d, want 1", n)
	}
	if n := c[fixture.HeadKey(dir+"1.0/km-hello-1.0.pom")]; n != 1 {
		t.Errorf("the HEAD was counted %d times", n)
	}
	if n := c.MavenArtifacts("fam-b"); n != 1 {
		t.Errorf("fam-b's artifacts: %d, want 1", n)
	}
	zero, one := 0, 1
	e := fixture.MavenExpect{ArtifactsFirstMin: 3, ArtifactsLast: &zero, ArtifactRepeatsMax: &one, MetadataMin: 2}
	if got := e.Check("fam-a", c, fixture.Counts{}, c); len(got) != 2 {
		t.Errorf("Check found %d failures, want the repeat and the metadata: %v", len(got), got)
	}
	for p, want := range map[string]string{
		"/maven2/a/b/maven-metadata.xml":       fixture.MavenClassMetadata,
		"/maven2/a/b/maven-metadata.xml.sha1":  fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.jar.asc":            fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.jar.sha256":         fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.module":             fixture.MavenClassArtifact,
		"/plugins-artifacts/a/b/1/abc/b-1.jar": fixture.MavenClassArtifact,
	} {
		if got := fixture.MavenClass(p); got != want {
			t.Errorf("MavenClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestMavenUpstreamURLs(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{})
	if got := fixture.MavenPresets(); !slices.Equal(got, []string{"company", "dl.google.com-maven", "plugins.gradle.org", "repo1.maven.org"}) {
		t.Errorf("MavenPresets() = %v", got)
	}
	for preset, want := range map[string]string{
		"repo1.maven.org": "/maven2/", "dl.google.com-maven": "/dl/android/maven2/",
		"plugins.gradle.org": "/m2/", fixture.MavenCompany: "/repository/company/",
	} {
		if got := m.UpstreamURL(preset); got != want {
			t.Errorf("UpstreamURL(%s) = %s, want %s (no listener: an empty base)", preset, got, want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("NewMaven accepted a family that is no group segment")
		}
	}()
	fixture.NewMaven(fixture.MavenOptions{Families: []string{"Bad_Family"}})
}

// Central's layout serves a .meta/prefixes.txt, as Central does, which
// lists no com/ prefix; the other layouts serve none.
func TestMavenCentralPrefixes(t *testing.T) {
	h := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}}).Handler()
	code, body := mavenFetch(t, h, mavenCentral+".meta/prefixes.txt")
	if code != http.StatusOK || string(body) != fixture.MavenCentralPrefixes {
		t.Fatalf("Central's prefixes answered %d %q", code, body)
	}
	if !strings.HasPrefix(string(body), "## repository-prefixes/2.0\n") || strings.Contains(string(body), "\n/com") {
		t.Errorf("the prefixes are not Maven 4's format without com/: %q", body)
	}
	for _, p := range []string{mavenGoogle + ".meta/prefixes.txt", mavenCompany + ".meta/prefixes.txt", mavenCentral + ".meta/prefixes.txt.sha1"} {
		if code, _ := mavenFetch(t, h, p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: build failure: `undefined: fixture.MavenGen1` (the fixture's names).

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/maven/gen.sh`:

```bash
#!/usr/bin/env bash
# Regenerates the Maven repository tree of the offline client matrix (maven
# spec §8.1). It is run by hand, with Docker and the network, and its output
# is committed next to it, so that the test suite needs neither: `bash
# gen.sh` here, then `git add -A .`.
#
# The tree is what `mvn deploy:deploy-file` writes into a local directory:
# the Maven 2 layout, artifact- and version-level maven-metadata.xml, and the
# checksum files beside every file. Two pinned containers make it: Gradle's,
# where the Gradle plugin is compiled against the Gradle API, and Maven's,
# where the Maven plugins are compiled against the Maven API, every jar is
# built (stored, with fixed dates) and every artifact deployed.
#
# The artifacts are tiny jars that hold one text resource each, km/<name>.txt,
# which a row's Main prints, and the three plugins the rows need so that no
# plugin of Maven Central's or the Portal's is: the matrix's Maven plugin
# (km:run compiles and runs a row's project with the JDK alone), a stand-in
# for maven-dependency-plugin (the maven guide's check runs dependency:get),
# a Gradle plugin behind its plugin marker, published under the matrix's
# own plugin id and under the id the gradle guide's check applies, and a
# settings plugin under the id `gradle init` applies in settings.gradle.kts.
# Every group a row resolves its
# own artifacts under ends in the segment KMFAMILY, which the fixture server
# replaces with the row's family in paths and in the text of POMs, metadata
# and Gradle module files, so that rows running at the same time through the
# same repos fetch paths of their own (fixture/maven.go).
#
# What it writes, beside this script:
#
#   g1/   the repository before a push:
#     org/kissmirror/e2e/KMFAMILY/km-hello/1.0/     jar + pom, .sha256 .sha1 .md5;
#                                                    depends on km-data
#     org/kissmirror/e2e/KMFAMILY/km-data/1.0/      jar + pom + Gradle .module,
#                                                    .sha1 .md5 (no .sha256)
#     org/kissmirror/e2e/KMFAMILY/km-nosum/1.0/     jar + pom, no checksum file
#     androidx/kissmirror/KMFAMILY/km-core/1.0/     jar + pom, .sha256 .sha1 .md5
#                                                    (Google's layout)
#     com/acme/KMFAMILY/km-private/1.0/             jar + pom, .sha256 .sha1 .md5
#                                                    (the company repository)
#     com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT/       a timestamped snapshot with its
#                                                    version-level metadata
#     org/kissmirror/plugins/km-maven-plugin/1.0/   the matrix's Maven plugin
#     org/kissmirror/plugins/km-gradle-plugin/1.0/  the Gradle plugin, .sha256 too
#     org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/
#                                                    its plugin marker
#     com/github/ben-manes/...                       the plugin the gradle guide's
#                                                    check applies, a stand-in (the
#                                                    same class) behind its marker
#     org/gradle/toolchains/...                      the settings plugin gradle init
#                                                    applies (foojay-resolver-convention
#                                                    1.0.0), a stand-in behind its marker
#     org/apache/maven/plugins/maven-dependency-plugin/3.7.0/
#                                                    the dependency:get stand-in, at
#                                                    the version Maven 3.9 pins, and
#                                                    listed as the release for Maven
#                                                    4, which pins none
#     org/apache/maven/plugins/maven-metadata.xml    the group's plugin prefixes
#     org/apache/commons/commons-lang3/3.17.0/       what the check asks for, a
#                                                    stand-in as well
#   g2/   what a push changes: km-hello 1.1 and km-hello's maven-metadata.xml
#   tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar
#         that jar with one byte of its resource flipped, the size kept
#
# The output is deterministic: the jars are stored with fixed dates, and the
# dates deploy-file writes into maven-metadata.xml and the snapshot's
# timestamp are set to 2026-01-01 afterwards, their checksum files computed
# again.
set -euo pipefail

# The manifest-list digests, taken on 2026-09-26 with
#   docker buildx imagetools inspect <image>:<tag> --format '{{.Manifest.Digest}}'
# maven:3.9.16-eclipse-temurin-17 is the matrix's Maven 3.9 on JDK 17 row,
# and gradle:8.14.5-jdk17 its Gradle 8 row: the classes are compiled for
# Java 17, the oldest JDK of the matrix.
MAVEN_IMAGE="maven@sha256:f1ab639371711ac150c8e344bff7d39d8161c17a531b5dd653d3fa03af554807"
GRADLE_IMAGE="gradle@sha256:2f244ddbe9757a6468dc35b42bd2ce0fd8e235ed9dfb96c13058436881f4f2e9"

# The version of maven-deploy-plugin that deploys the tree (from Central, at
# generation time only).
DEPLOY_PLUGIN="org.apache.maven.plugins:maven-deploy-plugin:3.1.4"

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

case "${1:-}" in
"")
  rm -rf "$HERE/.build"
  mkdir -p "$HERE/.build"
  docker run --rm -v "$HERE:/fixture" "$GRADLE_IMAGE" bash /fixture/gen.sh --gradle
  docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$MAVEN_IMAGE" bash /fixture/gen.sh --maven
  rm -rf "$HERE/.build"
  exit 0
  ;;
--gradle)
  # ------------------------------------------------ in the Gradle container
  mkdir -p /fixture/.build/gradle-classes /fixture/.build/gradle-settings-classes
  javac -encoding UTF-8 --release 17 -cp '/opt/gradle/lib/*' -d /fixture/.build/gradle-classes \
    /fixture/src/gradle/HelloPlugin.java
  javac -encoding UTF-8 --release 17 -cp '/opt/gradle/lib/*' -d /fixture/.build/gradle-settings-classes \
    /fixture/src/gradle-settings/SettingsPlugin.java
  exit 0
  ;;
--maven) ;;
*)
  echo "usage: gen.sh" >&2
  exit 2
  ;;
esac

# ---------------------------------------------------------------- in the Maven container

export LC_ALL=C TZ=UTC
DATE=2026-01-01T00:00:00Z
WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT/g1" "$WORK/jars" "$WORK/poms"

# The Maven plugins, compiled against the API of the Maven that runs them.
mkdir -p "$WORK/maven-classes"
javac -encoding UTF-8 --release 17 -cp "$MAVEN_HOME/lib/*" -d "$WORK/maven-classes" /fixture/src/maven/*.java

# jar_of NAME DIR: a stored jar of DIR's files, every date fixed.
jar_of() {
  (cd "$2" && find . -exec touch -d "$DATE" {} +)
  jar --create --no-manifest -0 --date="$DATE" --file "$WORK/jars/$1" -C "$2" .
}

# resource_jar NAME TEXT: a jar holding km/<resource>.txt with TEXT, the
# resource named after the artifact without its km- prefix.
resource_jar() {
  local name=$1 resource=$2 text=$3 dir
  dir="$WORK/src-$name"
  mkdir -p "$dir/km"
  printf '%s\n' "$text" >"$dir/km/$resource.txt"
  jar_of "$name" "$dir"
}

# pom GROUP ARTIFACT VERSION PACKAGING [DEPENDENCIES] [HEAD]: a POM with no
# parent. DEPENDENCIES is XML, HEAD is a comment line put first in the
# project, where Gradle looks for its module metadata marker.
pom() {
  local file="$WORK/poms/$2-$3.pom"
  {
    echo '<?xml version="1.0" encoding="UTF-8"?>'
    echo '<project xmlns="http://maven.apache.org/POM/4.0.0" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 https://maven.apache.org/xsd/maven-4.0.0.xsd">'
    [ -n "${6:-}" ] && echo "  $6"
    cat <<EOF
  <modelVersion>4.0.0</modelVersion>
  <groupId>$1</groupId>
  <artifactId>$2</artifactId>
  <version>$3</version>
  <packaging>$4</packaging>
  <description>KissMirror's offline client matrix: a fixture artifact, not the real one.</description>
EOF
    [ -n "${5:-}" ] && printf '  <dependencies>\n%s\n  </dependencies>\n' "$5"
    echo '</project>'
  } >"$file"
  echo "$file"
}

dep() {
  printf '    <dependency>\n      <groupId>%s</groupId>\n      <artifactId>%s</artifactId>\n      <version>%s</version>\n    </dependency>' "$1" "$2" "$3"
}

# deploy REPO ALGORITHMS FILE POM PACKAGING: mvn deploy:deploy-file into the
# directory REPO, with checksum files of ALGORITHMS beside every file.
deploy() {
  mvn -B -q "$DEPLOY_PLUGIN:deploy-file" -Durl="file://$1" -DrepositoryId=fixture \
    -Dfile="$3" -DpomFile="$4" -Dpackaging="$5" -DgeneratePom=false \
    -Daether.layout.maven2.checksumAlgorithms="$2" -Daether.checksums.algorithms="$2"
}

WITH_SHA256="SHA-256,SHA-1,MD5"
WITHOUT_SHA256="SHA-1,MD5"
G1="$OUT/g1"
FAMILY="org.kissmirror.e2e.KMFAMILY"

# km-data: the dependency of km-hello, with Gradle module metadata, which
# its POM announces as Gradle's publications do.
resource_jar km-data-1.0.jar data "KM-MAVEN-OK km-data 1.0"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-data-1.0.jar" \
  "$(pom "$FAMILY" km-data 1.0 jar "" '<!-- do_not_remove: published-with-gradle-metadata -->')" jar

# km-hello 1.0, and 1.1 for the push (below).
resource_jar km-hello-1.0.jar hello "KM-MAVEN-OK km-hello 1.0"
resource_jar km-hello-1.1.jar hello "KM-MAVEN-OK km-hello 1.1"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-hello-1.0.jar" \
  "$(pom "$FAMILY" km-hello 1.0 jar "$(dep "$FAMILY" km-data 1.0)")" jar

# km-nosum: an artifact whose upstream publishes no checksum at all.
resource_jar km-nosum-1.0.jar nosum "KM-MAVEN-OK km-nosum 1.0"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-nosum-1.0.jar" "$(pom "$FAMILY" km-nosum 1.0 jar)" jar
find "$G1/org/kissmirror/e2e/KMFAMILY/km-nosum" -type f \( -name '*.sha1' -o -name '*.md5' -o -name '*.sha256' \) -delete

# km-core: an androidx-style artifact of Google's repository.
resource_jar km-core-1.0.jar core "KM-GOOGLE-OK km-core 1.0"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-core-1.0.jar" \
  "$(pom androidx.kissmirror.KMFAMILY km-core 1.0 jar)" jar

# The company's own artifacts: a release and a timestamped snapshot.
resource_jar km-private-1.0.jar private "KM-ACME-OK km-private 1.0"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-private-1.0.jar" \
  "$(pom com.acme.KMFAMILY km-private 1.0 jar)" jar
resource_jar km-snap-1.0-SNAPSHOT.jar snap "KM-SNAPSHOT-OK km-snap 1.0-SNAPSHOT"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-snap-1.0-SNAPSHOT.jar" \
  "$(pom com.acme.KMFAMILY km-snap 1.0-SNAPSHOT jar)" jar

# The stand-in for commons-lang3, which the maven guide's check fetches.
resource_jar commons-lang3-3.17.0.jar commons-lang3 "KM-MAVEN-OK commons-lang3 3.17.0 (a fixture stand-in)"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/commons-lang3-3.17.0.jar" \
  "$(pom org.apache.commons commons-lang3 3.17.0 jar)" jar

# plugin_xml GROUP ARTIFACT VERSION PREFIX MOJOS: META-INF/maven/plugin.xml.
plugin_xml() {
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<plugin>
  <name>$2</name>
  <description>KissMirror's offline client matrix: a fixture plugin.</description>
  <groupId>$1</groupId>
  <artifactId>$2</artifactId>
  <version>$3</version>
  <goalPrefix>$4</goalPrefix>
  <isolatedRealm>false</isolatedRealm>
  <inheritedByDefault>true</inheritedByDefault>
  <mojos>
$5
  </mojos>
  <dependencies/>
</plugin>
EOF
}

# param NAME TYPE: one <parameter> of a mojo.
param() {
  printf '        <parameter><name>%s</name><type>%s</type><required>false</required><editable>true</editable><description/></parameter>\n' "$1" "$2"
}

RUN_MOJO="    <mojo>
      <goal>run</goal>
      <description>Compiles src/main/java against the runtime classpath and runs the main class.</description>
      <requiresDependencyResolution>runtime</requiresDependencyResolution>
      <requiresProject>true</requiresProject>
      <phase>package</phase>
      <implementation>org.kissmirror.fixture.maven.RunMojo</implementation>
      <language>java</language>
      <instantiationStrategy>per-lookup</instantiationStrategy>
      <executionStrategy>once-per-session</executionStrategy>
      <threadSafe>true</threadSafe>
      <parameters>
$(param classpath java.util.List)$(param sourceDirectory java.io.File)$(param outputDirectory java.io.File)$(param buildDirectory java.io.File)$(param mainClass java.lang.String)$(param args java.lang.String)      </parameters>
      <configuration>
        <classpath implementation=\"java.util.List\" default-value=\"\${project.runtimeClasspathElements}\"/>
        <sourceDirectory implementation=\"java.io.File\" default-value=\"\${project.build.sourceDirectory}\"/>
        <outputDirectory implementation=\"java.io.File\" default-value=\"\${project.build.outputDirectory}\"/>
        <buildDirectory implementation=\"java.io.File\" default-value=\"\${project.build.directory}\"/>
        <mainClass implementation=\"java.lang.String\" default-value=\"Main\">\${km.mainClass}</mainClass>
        <args implementation=\"java.lang.String\">\${km.args}</args>
      </configuration>
    </mojo>"

GET_MOJO="    <mojo>
      <goal>get</goal>
      <description>Resolves one artifact and its POM through the configured repositories.</description>
      <requiresProject>false</requiresProject>
      <implementation>org.kissmirror.fixture.maven.GetMojo</implementation>
      <language>java</language>
      <instantiationStrategy>per-lookup</instantiationStrategy>
      <executionStrategy>once-per-session</executionStrategy>
      <threadSafe>true</threadSafe>
      <parameters>
$(param repoSession org.eclipse.aether.RepositorySystemSession)$(param remoteRepositories java.util.List)$(param artifact java.lang.String)      </parameters>
      <configuration>
        <repoSession implementation=\"org.eclipse.aether.RepositorySystemSession\" default-value=\"\${repositorySystemSession}\"/>
        <remoteRepositories implementation=\"java.util.List\" default-value=\"\${project.remoteProjectRepositories}\"/>
        <artifact implementation=\"java.lang.String\">\${artifact}</artifact>
      </configuration>
      <requirements>
        <requirement>
          <role>org.eclipse.aether.RepositorySystem</role>
          <field-name>repoSystem</field-name>
        </requirement>
      </requirements>
    </mojo>"

# maven_plugin JAR GROUP ARTIFACT VERSION PREFIX MOJOS CLASSES...
maven_plugin() {
  local jar=$1 group=$2 artifact=$3 version=$4 prefix=$5 mojos=$6 dir
  shift 6
  dir="$WORK/src-$jar"
  mkdir -p "$dir/META-INF/maven" "$dir/org/kissmirror/fixture/maven"
  plugin_xml "$group" "$artifact" "$version" "$prefix" "$mojos" >"$dir/META-INF/maven/plugin.xml"
  for c in "$@"; do
    # The class and its nested ones (RunMojo$1, the stream it tees to).
    cp "$WORK/maven-classes/org/kissmirror/fixture/maven/$c.class" \
      "$WORK/maven-classes/org/kissmirror/fixture/maven/$c"'$'*.class "$dir/org/kissmirror/fixture/maven/" 2>/dev/null ||
      cp "$WORK/maven-classes/org/kissmirror/fixture/maven/$c.class" "$dir/org/kissmirror/fixture/maven/"
  done
  jar_of "$jar" "$dir"
}

maven_plugin km-maven-plugin-1.0.jar org.kissmirror.plugins km-maven-plugin 1.0 km "$RUN_MOJO" RunMojo
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/km-maven-plugin-1.0.jar" \
  "$(pom org.kissmirror.plugins km-maven-plugin 1.0 maven-plugin)" maven-plugin

maven_plugin maven-dependency-plugin-3.7.0.jar org.apache.maven.plugins maven-dependency-plugin 3.7.0 dependency "$GET_MOJO" GetMojo
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/maven-dependency-plugin-3.7.0.jar" \
  "$(pom org.apache.maven.plugins maven-dependency-plugin 3.7.0 maven-plugin)" maven-plugin

# The Gradle plugin and its marker, as a plugin publication writes them:
# the marker is a POM whose one dependency is the plugin's jar.
dir="$WORK/src-km-gradle-plugin"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.HelloPlugin" >"$dir/META-INF/gradle-plugins/org.kissmirror.hello.properties"
jar_of km-gradle-plugin-1.0.jar "$dir"
deploy "$G1" "$WITH_SHA256" "$WORK/jars/km-gradle-plugin-1.0.jar" \
  "$(pom org.kissmirror.plugins km-gradle-plugin 1.0 jar)" jar
marker="$(pom org.kissmirror.hello org.kissmirror.hello.gradle.plugin 1.0 pom "$(dep org.kissmirror.plugins km-gradle-plugin 1.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# The stand-in for the plugin the gradle guide's check applies,
# com.github.ben-manes.versions 0.51.0: the same class under that plugin id,
# behind its marker, as the Portal publishes it.
dir="$WORK/src-gradle-versions-plugin"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.HelloPlugin" >"$dir/META-INF/gradle-plugins/com.github.ben-manes.versions.properties"
jar_of gradle-versions-plugin-0.51.0.jar "$dir"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/gradle-versions-plugin-0.51.0.jar" \
  "$(pom com.github.ben-manes gradle-versions-plugin 0.51.0 jar)" jar
marker="$(pom com.github.ben-manes.versions com.github.ben-manes.versions.gradle.plugin 0.51.0 pom "$(dep com.github.ben-manes gradle-versions-plugin 0.51.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# The stand-in for the settings plugin `gradle init` applies in
# settings.gradle.kts, org.gradle.toolchains.foojay-resolver-convention
# 1.0.0 (Gradle 9's; Gradle 8's init writes 0.10.0): a settings plugin of
# its own class, behind its marker, as the Portal publishes it.
dir="$WORK/src-foojay-resolver"
mkdir -p "$dir/META-INF/gradle-plugins"
cp -r /fixture/.build/gradle-settings-classes/. "$dir/"
echo "implementation-class=org.kissmirror.fixture.gradle.SettingsPlugin" >"$dir/META-INF/gradle-plugins/org.gradle.toolchains.foojay-resolver-convention.properties"
jar_of foojay-resolver-1.0.0.jar "$dir"
deploy "$G1" "$WITHOUT_SHA256" "$WORK/jars/foojay-resolver-1.0.0.jar" \
  "$(pom org.gradle.toolchains foojay-resolver 1.0.0 jar)" jar
marker="$(pom org.gradle.toolchains.foojay-resolver-convention org.gradle.toolchains.foojay-resolver-convention.gradle.plugin 1.0.0 pom "$(dep org.gradle.toolchains foojay-resolver 1.0.0)")"
deploy "$G1" "$WITHOUT_SHA256" "$marker" "$marker" pom

# km-data's Gradle module metadata, with the hashes of its jar, and the
# checksum files the other files have.
module_file() {
  local dir="$G1/org/kissmirror/e2e/KMFAMILY/km-data/1.0" jar=km-data-1.0.jar f
  f="$dir/km-data-1.0.module"
  local size sha512 sha256 sha1 md5
  size=$(stat -c %s "$dir/$jar")
  sha512=$(sha512sum "$dir/$jar" | cut -d' ' -f1)
  sha256=$(sha256sum "$dir/$jar" | cut -d' ' -f1)
  sha1=$(sha1sum "$dir/$jar" | cut -d' ' -f1)
  md5=$(md5sum "$dir/$jar" | cut -d' ' -f1)
  local file="{ \"name\": \"$jar\", \"url\": \"$jar\", \"size\": $size, \"sha512\": \"$sha512\", \"sha256\": \"$sha256\", \"sha1\": \"$sha1\", \"md5\": \"$md5\" }"
  cat >"$f" <<EOF
{
  "formatVersion": "1.1",
  "component": {
    "group": "$FAMILY",
    "module": "km-data",
    "version": "1.0",
    "attributes": { "org.gradle.status": "release" }
  },
  "createdBy": { "gradle": { "version": "8.14.5" } },
  "variants": [
    {
      "name": "apiElements",
      "attributes": {
        "org.gradle.category": "library",
        "org.gradle.dependency.bundling": "external",
        "org.gradle.libraryelements": "jar",
        "org.gradle.usage": "java-api"
      },
      "files": [ $file ]
    },
    {
      "name": "runtimeElements",
      "attributes": {
        "org.gradle.category": "library",
        "org.gradle.dependency.bundling": "external",
        "org.gradle.libraryelements": "jar",
        "org.gradle.usage": "java-runtime"
      },
      "files": [ $file ]
    }
  ]
}
EOF
  sha1sum "$f" | cut -d' ' -f1 | tr -d '\n' >"$f.sha1"
  md5sum "$f" | cut -d' ' -f1 | tr -d '\n' >"$f.md5"
}
module_file

# The group-level metadata of org.apache.maven.plugins, which Maven reads to
# turn the prefix of `mvn dependency:get` into a plugin, if deploy-file did
# not write it.
group_md="$G1/org/apache/maven/plugins/maven-metadata.xml"
if [ ! -f "$group_md" ]; then
  cat >"$group_md" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<metadata>
  <plugins>
    <plugin>
      <name>maven-dependency-plugin</name>
      <prefix>dependency</prefix>
      <artifactId>maven-dependency-plugin</artifactId>
    </plugin>
  </plugins>
</metadata>
EOF
  sha1sum "$group_md" | cut -d' ' -f1 | tr -d '\n' >"$group_md.sha1"
  md5sum "$group_md" | cut -d' ' -f1 | tr -d '\n' >"$group_md.md5"
fi

# g2: km-hello 1.1 deployed on a copy of g1; g2/ keeps what changed.
cp -a "$G1" "$WORK/g2-full"
deploy "$WORK/g2-full" "$WITH_SHA256" "$WORK/jars/km-hello-1.1.jar" \
  "$(pom "$FAMILY" km-hello 1.1 jar "$(dep "$FAMILY" km-data 1.0)")" jar
(cd "$WORK/g2-full" && find . -type f | sort) | while read -r f; do
  if ! cmp -s "$WORK/g2-full/$f" "$G1/$f"; then
    mkdir -p "$OUT/g2/$(dirname "$f")"
    cp "$WORK/g2-full/$f" "$OUT/g2/$f"
  fi
done

# The tampered jar: the "K" of "OK" in its stored resource made an "X".
t="$OUT/tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0"
mkdir -p "$t"
cp "$G1/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar" "$t/"
offset=$(grep -abo "KM-MAVEN-OK" "$t/km-hello-1.0.jar" | head -1 | cut -d: -f1)
printf 'X' | dd of="$t/km-hello-1.0.jar" bs=1 seek=$((offset + 10)) conv=notrunc status=none

# The resolver's own bookkeeping is not part of a repository.
find "$OUT" -name '_remote.repositories' -delete -o -name '*.lastUpdated' -delete

# Fixed dates in place of the time of the run, so that a run changes
# nothing that did not change: the metadata's lastUpdated and updated, and
# the snapshot's timestamp, in its metadata and its file names; then every
# checksum file computed again over its file.
find "$OUT" -name maven-metadata.xml -exec sed -i -E \
  -e 's#<lastUpdated>[0-9]{14}</lastUpdated>#<lastUpdated>20260101000000</lastUpdated>#' \
  -e 's#<updated>[0-9]{14}</updated>#<updated>20260101000000</updated>#' {} +
snap="$G1/com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT"
ts=$(sed -n 's#.*<timestamp>\(.*\)</timestamp>.*#\1#p' "$snap/maven-metadata.xml")
for f in "$snap"/km-snap-1.0-"$ts"-1.*; do
  mv "$f" "${f/$ts/20260101.000000}"
done
sed -i "s#$ts#20260101.000000#g" "$snap/maven-metadata.xml"
find "$OUT/g1" "$OUT/g2" -type f \( -name '*.sha1' -o -name '*.md5' -o -name '*.sha256' \) | while read -r c; do
  case "$c" in
  *.sha1) sha1sum "${c%.sha1}" ;;
  *.md5) md5sum "${c%.md5}" ;;
  *.sha256) sha256sum "${c%.sha256}" ;;
  esac | cut -d' ' -f1 | tr -d '\n' >"$c"
done

rm -rf /fixture/g1 /fixture/g2 /fixture/tampered
cp -r "$OUT/g1" "$OUT/g2" "$OUT/tampered" /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/g1 /fixture/g2 /fixture/tampered
```

Create `test/e2e/fixture/maven/src/gradle-settings/SettingsPlugin.java`:

```java
package org.kissmirror.fixture.gradle;

import org.gradle.api.Plugin;
import org.gradle.api.initialization.Settings;

/**
 * A settings plugin of the matrix (maven spec §8.1), published under the id
 * and version of the one `gradle init` writes into settings.gradle.kts,
 * org.gradle.toolchains.foojay-resolver-convention 1.0.0: Gradle resolves it
 * while the settings script runs, before settingsEvaluated, which is where
 * the init script must already route the Plugin Portal to the mirror. It
 * prints a line a row asserts, which the real plugin never would, so that a
 * row sees the stand-in loaded through the mirror.
 */
public class SettingsPlugin implements Plugin<Settings> {
    @Override
    public void apply(Settings settings) {
        System.out.println("KM-SETTINGS-PLUGIN-OK " + settings.getRootProject().getName());
    }
}
```

Create `test/e2e/fixture/maven/src/gradle/HelloPlugin.java`:

```java
package org.kissmirror.fixture.gradle;

import org.gradle.api.Plugin;
import org.gradle.api.Project;

/**
 * The Gradle plugin of the matrix (maven spec §8.1): what a row's
 * `plugins { id("org.kissmirror.hello") version "1.0" }` resolves through
 * the gradle-plugins repo, its marker first, then this jar. It adds the task
 * kmHello, which prints a line a row asserts, so that a row sees the plugin
 * loaded and applied, not only downloaded.
 */
public class HelloPlugin implements Plugin<Project> {
    @Override
    public void apply(Project project) {
        String name = project.getName();
        project.getTasks().register("kmHello", task -> task.doLast(t -> System.out.println("KM-GRADLE-PLUGIN-OK " + name)));
    }
}
```

Create `test/e2e/fixture/maven/src/maven/GetMojo.java`:

```java
package org.kissmirror.fixture.maven;

import java.util.List;

import org.apache.maven.plugin.Mojo;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.logging.Log;
import org.eclipse.aether.RepositorySystem;
import org.eclipse.aether.RepositorySystemSession;
import org.eclipse.aether.artifact.DefaultArtifact;
import org.eclipse.aether.repository.RemoteRepository;
import org.eclipse.aether.resolution.ArtifactRequest;
import org.eclipse.aether.resolution.ArtifactResolutionException;
import org.eclipse.aether.resolution.ArtifactResult;

/**
 * The fixture's stand-in for maven-dependency-plugin's dependency:get (maven
 * spec §8.1): the maven guide's check runs `mvn dependency:get`, and the real
 * plugin and its dependencies are some twenty megabytes of Maven Central
 * that the offline matrix does not carry. It resolves the POM and the file
 * of -Dartifact=<groupId>:<artifactId>:<version>[:<extension>] with Maven's
 * own resolver, through the repositories Maven was configured with (the
 * mirror of settings.xml), as the real goal does; it does not follow
 * dependencies, which the fixture's stand-in artifacts have none of.
 */
public class GetMojo implements Mojo {
    private Log log;

    private RepositorySystem repoSystem;
    private RepositorySystemSession repoSession;
    private List<RemoteRepository> remoteRepositories;
    private String artifact;

    @Override
    public void setLog(Log log) {
        this.log = log;
    }

    @Override
    public Log getLog() {
        return log;
    }

    @Override
    public void execute() throws MojoExecutionException {
        if (artifact == null || artifact.isBlank()) {
            throw new MojoExecutionException("km: -Dartifact=<groupId>:<artifactId>:<version> is required");
        }
        String[] parts = artifact.split(":");
        if (parts.length < 3 || parts.length > 4) {
            throw new MojoExecutionException("km: -Dartifact is <groupId>:<artifactId>:<version>[:<extension>], not " + artifact);
        }
        String extension = parts.length == 4 ? parts[3] : "jar";
        log.info("Resolving " + parts[0] + ":" + parts[1] + ":" + extension + ":" + parts[2]);
        for (String ext : new String[] {"pom", extension}) {
            ArtifactRequest request = new ArtifactRequest(
                    new DefaultArtifact(parts[0], parts[1], ext, parts[2]), remoteRepositories, null);
            try {
                ArtifactResult result = repoSystem.resolveArtifact(repoSession, request);
                log.info("km: resolved " + result.getArtifact() + " from " + result.getRepository());
            } catch (ArtifactResolutionException e) {
                throw new MojoExecutionException("km: " + e.getMessage(), e);
            }
        }
    }
}
```

Create `test/e2e/fixture/maven/src/maven/RunMojo.java`:

```java
package org.kissmirror.fixture.maven;

import java.io.File;
import java.io.IOException;
import java.io.PrintStream;
import java.lang.reflect.Method;
import java.net.URL;
import java.net.URLClassLoader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.stream.Stream;
import javax.tools.JavaCompiler;
import javax.tools.ToolProvider;

import org.apache.maven.plugin.Mojo;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.logging.Log;

/**
 * The goal km:run of the matrix's own Maven plugin (maven spec §8.1): it
 * builds the row's project with nothing but the JDK, so that a Maven row
 * needs no plugin of Maven Central's. It compiles src/main/java against the
 * runtime classpath Maven resolved through the mirror, then runs the main
 * class with the arguments configured, and writes what it printed to
 * target/km-run.txt as well, where a Dockerfile row reads it back.
 *
 * Its fields are set by Maven from META-INF/maven/plugin.xml, which gen.sh
 * writes: the plugin has no dependency of its own, and Maven provides the
 * API it is compiled against.
 */
public class RunMojo implements Mojo {
    private Log log;

    private List<String> classpath;
    private File sourceDirectory;
    private File outputDirectory;
    private File buildDirectory;
    private String mainClass;
    private String args;

    @Override
    public void setLog(Log log) {
        this.log = log;
    }

    @Override
    public Log getLog() {
        return log;
    }

    @Override
    public void execute() throws MojoExecutionException {
        try {
            List<String> sources = new ArrayList<>();
            if (sourceDirectory.isDirectory()) {
                try (Stream<Path> walk = Files.walk(sourceDirectory.toPath())) {
                    walk.filter(p -> p.toString().endsWith(".java")).forEach(p -> sources.add(p.toString()));
                }
            }
            Files.createDirectories(outputDirectory.toPath());
            List<URL> urls = new ArrayList<>();
            StringBuilder cp = new StringBuilder();
            for (String element : classpath) {
                urls.add(new File(element).toURI().toURL());
                if (cp.length() > 0) {
                    cp.append(File.pathSeparator);
                }
                cp.append(element);
                log.info("km: classpath " + new File(element).getName());
            }
            if (!sources.isEmpty()) {
                JavaCompiler javac = ToolProvider.getSystemJavaCompiler();
                if (javac == null) {
                    throw new MojoExecutionException("km: no Java compiler: run Maven on a JDK");
                }
                List<String> javacArgs = new ArrayList<>(List.of("-d", outputDirectory.getPath(), "-cp", cp.toString()));
                javacArgs.addAll(sources);
                if (javac.run(null, null, null, javacArgs.toArray(new String[0])) != 0) {
                    throw new MojoExecutionException("km: compilation failed");
                }
            }
            PrintStream stdout = System.out;
            java.io.ByteArrayOutputStream captured = new java.io.ByteArrayOutputStream();
            PrintStream tee = new PrintStream(new java.io.OutputStream() {
                @Override
                public void write(int b) {
                    stdout.write(b);
                    captured.write(b);
                }

                @Override
                public void write(byte[] b, int off, int len) {
                    stdout.write(b, off, len);
                    captured.write(b, off, len);
                }
            }, true, StandardCharsets.UTF_8);
            try (URLClassLoader loader = new URLClassLoader(urls.toArray(new URL[0]), ClassLoader.getPlatformClassLoader())) {
                Method main = loader.loadClass(mainClass).getMethod("main", String[].class);
                String[] argv = args == null || args.isBlank() ? new String[0] : args.trim().split("\\s+");
                System.setOut(tee);
                try {
                    main.invoke(null, (Object) argv);
                } finally {
                    System.setOut(stdout);
                }
            }
            Files.createDirectories(buildDirectory.toPath());
            Files.write(buildDirectory.toPath().resolve("km-run.txt"), captured.toByteArray());
        } catch (IOException | ReflectiveOperationException e) {
            throw new MojoExecutionException("km: " + e, e);
        }
    }
}
```

Create `test/e2e/fixture/maven.go`:

```go
package fixture

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"fmt"
	"hash"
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

// Maven is the fixture of the maven rows (maven spec §8.1): the repository
// tree committed under maven/, which gen.sh regenerates with `mvn
// deploy:deploy-file`, served in the layouts of the three maven presets
// (spec §5.1) and of a company repository. It never reaches the network, and
// it counts every request so that a row can assert what a client made
// KissMirror ask for.
//
// A request path is /<root><path>, <path> being the Maven 2 layout below the
// root, exactly as the real host has it:
//
//	maven2/              Maven Central: repo1.maven.org/maven2/. Every
//	                     artifact but Google's and the company's; .sha1 and
//	                     .md5 beside each file, never a .sha256 (as Central),
//	                     and the .meta/prefixes.txt Maven 4 reads, which
//	                     lists no com/ prefix (MavenCentralPrefixes)
//	dl/android/maven2/   Google: dl.google.com/dl/android/maven2/. The
//	                     androidx/ artifacts only, with every checksum file
//	                     the tree has, .sha256 among them
//	m2/                  the Gradle Plugin Portal: plugins.gradle.org/m2/.
//	                     Its own artifacts (the plugin marker and the plugin)
//	                     answer their metadata, markers, .sha1 and .md5
//	                     directly; their other files answer 303 to
//	                     plugins-artifacts/, and their .sha256 and every
//	                     other path answer 303 to maven2/, as the Portal
//	                     answers to plugins-artifacts.gradle.org and
//	                     repo.maven.apache.org (checked on 2026-09-26)
//	plugins-artifacts/   the Portal's file host: <group>/<artifact>/
//	                     <version>/<sha256>/<file>, the group dotted, the
//	                     file named by the sha256 of its content
//	repository/company/  a company repository (spec §5.3): the com/acme/
//	                     artifacts only, a release and a timestamped
//	                     snapshot, behind Basic authentication when
//	                     MavenOptions sets a user
//
// The rows share the catalogue's repos (maven-central, google,
// gradle-plugins), since the guides route Maven's and Gradle's repository ids
// to them by name. A row's family is therefore not a prefix of the URL but a
// segment of the group its artifacts are under: the tree's groups end in the
// placeholder segment KMFAMILY (org.kissmirror.e2e.KMFAMILY,
// androidx.kissmirror.KMFAMILY, com.acme.KMFAMILY), which the fixture
// serves as every family of MavenOptions.Families, replacing the placeholder
// in the text of POMs, metadata and Gradle module files as well. Two rows
// running at the same time through the same repo thus fetch paths of their
// own, and each family has its own generation and its own tampered jar. The
// checksum files of a file are served where the tree has them, computed
// over the bytes the fixture serves for it (the good ones when the family
// is tampered); the placeholder itself is never served.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt and apk fixtures' are.
type Maven struct {
	Headers // what it was sent: the matrix greps it for client tokens

	opts MavenOptions

	mu     sync.Mutex
	gen    map[string]string // family -> MavenGen1 or MavenGen2
	tamper map[string]bool   // family -> the tampered jar served
	counts map[string]int

	srv *httptest.Server
}

// MavenOptions configures a maven fixture.
type MavenOptions struct {
	// Families are the values the KMFAMILY segment of a group takes, each a
	// run of lowercase letters and digits with single dashes between (a row
	// id). Every family starts at MavenGen1.
	Families []string
	// Username and Password, when set, are the Basic credentials the
	// company layout demands on every request.
	Username, Password string
}

// The repository's generations and artifacts as gen.sh writes them.
const (
	// MavenGen1 is the repository before a push: km-hello 1.0.
	MavenGen1 = "g1"
	// MavenGen2 is the repository after a push: km-hello 1.1 added, and
	// km-hello's maven-metadata.xml listing it as the release; 1.0 stays,
	// as it does on a real Maven repository.
	MavenGen2 = "g2"

	// MavenFamilyPlaceholder is the group segment the tree names every
	// family's artifacts under.
	MavenFamilyPlaceholder = "KMFAMILY"

	// MavenCompany is the pseudo-preset of a company repository, which has
	// no preset: its URL is the fixture's repository/company/ root.
	MavenCompany = "company"

	// MavenPluginID is the Gradle plugin a row applies through the
	// gradle-plugins repo, at MavenPluginVersion; its task kmHello prints
	// MavenPluginOutput and the project's name.
	MavenPluginID      = "org.kissmirror.hello"
	MavenPluginVersion = "1.0"
	MavenPluginOutput  = "KM-GRADLE-PLUGIN-OK"

	// MavenSettingsPluginID is the settings plugin `gradle init` applies
	// in settings.gradle.kts, at MavenSettingsPluginVersion (Gradle 9's):
	// the fixture publishes a stand-in under that id, a settings plugin
	// that prints MavenSettingsPluginOutput and the root project's name
	// as it stands when the plugin is applied (the directory's).
	MavenSettingsPluginID      = "org.gradle.toolchains.foojay-resolver-convention"
	MavenSettingsPluginVersion = "1.0.0"
	MavenSettingsPluginOutput  = "KM-SETTINGS-PLUGIN-OK"

	// MavenCheckPluginID is the plugin the gradle guide's check applies, at
	// MavenCheckPluginVersion: the fixture publishes the same plugin class
	// under that id, behind its marker, so that the check runs offline.
	MavenCheckPluginID      = "com.github.ben-manes.versions"
	MavenCheckPluginVersion = "0.51.0"

	// MavenRunPlugin is the matrix's own Maven plugin: its goal run, bound
	// to package by a row's POM, compiles the project with the JDK and runs
	// its main class, writing what it printed to target/km-run.txt.
	MavenRunPlugin = "org.kissmirror.plugins:km-maven-plugin:1.0"
)

// MavenGroup, MavenGoogleGroup and MavenCompanyGroup are the groups of a
// family's artifacts: km-hello, km-data and km-nosum in the first, km-core
// (Google's layout) in the second, km-private and the snapshot km-snap
// (the company's) in the third. Each jar holds km/<name>.txt, the artifact's
// name without its km- prefix, whose one line MavenOutput spells.
func MavenGroup(family string) string        { return "org.kissmirror.e2e." + family }
func MavenGoogleGroup(family string) string  { return "androidx.kissmirror." + family }
func MavenCompanyGroup(family string) string { return "com.acme." + family }

// MavenOutput is the line a jar's resource holds: "KM-MAVEN-OK km-hello 1.1"
// for km-hello 1.1, KM-GOOGLE-OK for km-core, KM-ACME-OK for km-private,
// KM-SNAPSHOT-OK for km-snap.
func MavenOutput(artifact, version string) string {
	switch artifact {
	case "km-core":
		return "KM-GOOGLE-OK " + artifact + " " + version
	case "km-private":
		return "KM-ACME-OK " + artifact + " " + version
	case "km-snap":
		return "KM-SNAPSHOT-OK " + artifact + " " + version
	}
	return "KM-MAVEN-OK " + artifact + " " + version
}

// mavenDates are the generations' Last-Modified: g2 is a day after g1.
var mavenDates = map[string]time.Time{
	MavenGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	MavenGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed maven/g1 maven/g2 maven/tampered
var mavenFS embed.FS

// The layouts' roots below the fixture's URL.
const (
	mavenCentralRoot = "maven2/"
	mavenGoogleRoot  = "dl/android/maven2/"
	mavenPortalRoot  = "m2/"
	mavenStorageRoot = "plugins-artifacts/"
	mavenCompanyRoot = "repository/company/"
)

// MavenCentralPrefixes is the .meta/prefixes.txt the Central layout
// serves: Maven 4 asks a repository for nothing outside the prefixes it
// lists, and Central's own lists no com/acme. A mirror that passed it on
// for a repo whose pinned company upstream serves com/acme would hide the
// company's artifacts from Maven 4 (maven spec §4.2).
const MavenCentralPrefixes = "## repository-prefixes/2.0\n#\n# KissMirror's offline client matrix: Central's layout.\n/org\n"

// mavenPrefixesPath is where Maven 4 looks for a repository's prefixes.
const mavenPrefixesPath = ".meta/prefixes.txt"

// mavenPresetRoots is where each maven preset's URL points: what the real
// host's URL has after the host.
var mavenPresetRoots = map[string]string{
	"repo1.maven.org":     mavenCentralRoot,
	"dl.google.com-maven": mavenGoogleRoot,
	"plugins.gradle.org":  mavenPortalRoot,
	MavenCompany:          mavenCompanyRoot,
}

// MavenPresets are the maven presets the fixture stands in for, sorted, with
// MavenCompany.
func MavenPresets() []string { return slices.Sorted(maps.Keys(mavenPresetRoots)) }

// mavenFamilyRE is what a family may be: a group segment and a row id.
var mavenFamilyRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// NewMaven builds a maven fixture without starting a listener. It panics on
// a family that cannot be a group segment, which is a mistake of the
// caller's.
func NewMaven(o MavenOptions) *Maven {
	m := &Maven{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		if !mavenFamilyRE.MatchString(f) {
			panic(fmt.Sprintf("fixture: maven family %q is not lowercase letters and digits with dashes", f))
		}
		m.gen[f] = MavenGen1
	}
	return m
}

// StartMaven runs a maven fixture on a loopback listener for the duration of
// the test. Only KissMirror talks to it, so loopback is enough.
func StartMaven(t testing.TB, o MavenOptions) *Maven {
	t.Helper()
	m := NewMaven(o)
	m.srv = httptest.NewServer(m.wrap(m.Handler()))
	t.Cleanup(m.Stop)
	return m
}

// URL is the fixture's base URL.
func (m *Maven) URL() string {
	if m.srv == nil {
		return ""
	}
	return m.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (m *Maven) Stop() {
	if m.srv != nil {
		m.srv.Close()
		m.srv = nil
	}
}

// UpstreamURL is what a maven upstream of the harness sets as its url: the
// fixture's base, then the path the real preset URL has.
func (m *Maven) UpstreamURL(preset string) string {
	root, ok := mavenPresetRoots[preset]
	if !ok {
		panic("fixture: no maven preset " + preset)
	}
	return m.URL() + "/" + root
}

// SetGeneration moves a family's artifacts to another generation: a push
// (the maven-push row of spec §8.2).
func (m *Maven) SetGeneration(family, gen string) error {
	if gen != MavenGen1 && gen != MavenGen2 {
		return fmt.Errorf("fixture: no maven generation %q", gen)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.gen[family]; !ok {
		return fmt.Errorf("fixture: no maven family %q", family)
	}
	m.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (m *Maven) Generation(family string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen[family]
}

// TamperJar makes a family serve the committed tampered copy of km-hello
// 1.0's jar (one byte of its resource flipped, the size kept) behind the
// checksum files of the good one, or the good one again: an artifact altered
// upstream (acceptance criterion 2), which the mirror must refuse.
func (m *Maven) TamperJar(family string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (m *Maven) Snapshot() Counts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Counts(maps.Clone(m.counts))
}

// Handler is the fixture as an http.Handler.
func (m *Maven) Handler() http.Handler { return http.HandlerFunc(m.serve) }

// mavenChecksums are the checksum files the tree may have beside a file, by
// suffix, with their hash.
var mavenChecksums = map[string]func() hash.Hash{
	".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New, ".sha512": sha512.New,
}

// mavenChecksumSuffix is the checksum suffix of a path, "" for none.
func mavenChecksumSuffix(p string) string {
	for suffix := range mavenChecksums {
		if strings.HasSuffix(p, suffix) {
			return suffix
		}
	}
	return ""
}

func (m *Maven) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	if r.Method == http.MethodHead {
		m.counts[HeadKey(r.URL.Path)]++
	} else {
		m.counts[r.URL.Path]++
	}
	m.mu.Unlock()

	p := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case strings.HasPrefix(p, mavenStorageRoot):
		m.serveStorage(w, r, strings.TrimPrefix(p, mavenStorageRoot))
	case strings.HasPrefix(p, mavenCentralRoot):
		rel := strings.TrimPrefix(p, mavenCentralRoot)
		if rel == mavenPrefixesPath {
			m.write(w, r, rel, MavenGen1, []byte(MavenCentralPrefixes))
			return
		}
		if strings.HasPrefix(rel, "com/acme/") || strings.HasPrefix(rel, "androidx/") ||
			strings.HasSuffix(rel, ".sha256") || strings.HasSuffix(rel, ".sha512") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenGoogleRoot):
		rel := strings.TrimPrefix(p, mavenGoogleRoot)
		if !strings.HasPrefix(rel, "androidx/") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenCompanyRoot):
		if !m.authorised(w, r) {
			return
		}
		rel := strings.TrimPrefix(p, mavenCompanyRoot)
		if !strings.HasPrefix(rel, "com/acme/") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenPortalRoot):
		m.servePortal(w, r, strings.TrimPrefix(p, mavenPortalRoot))
	default:
		http.NotFound(w, r)
	}
}

// authorised is the Basic authentication of the company layout.
func (m *Maven) authorised(w http.ResponseWriter, r *http.Request) bool {
	if m.opts.Username == "" {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if ok && subtle.ConstantTimeCompare([]byte(user), []byte(m.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(m.opts.Password)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

// mavenPortalHosted reports whether a path is one of the Portal's own
// artifacts: the plugin markers and the plugins the markers name, the
// settings plugin's among them.
func mavenPortalHosted(rel string) bool {
	for _, p := range []string{"org/kissmirror/hello/", "org/kissmirror/plugins/km-gradle-plugin/", "com/github/ben-manes/", "org/gradle/toolchains/"} {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}

// servePortal answers a path of the Plugin Portal's layout the way
// plugins.gradle.org does.
func (m *Maven) servePortal(w http.ResponseWriter, r *http.Request, rel string) {
	central := "/" + mavenCentralRoot + rel
	if !mavenPortalHosted(rel) || strings.HasSuffix(rel, ".sha256") || strings.HasSuffix(rel, ".sha512") {
		http.Redirect(w, r, central, http.StatusSeeOther)
		return
	}
	base := path.Base(rel)
	if strings.HasSuffix(rel, ".sha1") || strings.HasSuffix(rel, ".md5") ||
		base == "maven-metadata.xml" || strings.Contains(base, ".gradle.plugin-") {
		m.serveFile(w, r, rel)
		return
	}
	body, _, ok := m.lookup(rel, false)
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/"+mavenStorageRoot+MavenStoragePath(rel, body), http.StatusSeeOther)
}

// MavenStoragePath is where the Portal layout redirects a file of its own
// whose content is body, below plugins-artifacts/: the group dotted, the
// artifact, the version, the sha256 of the content, then the file, as
// plugins-artifacts.gradle.org names it.
func MavenStoragePath(rel string, body []byte) string {
	dir, file := path.Split(rel)
	segs := strings.Split(strings.TrimSuffix(dir, "/"), "/")
	if len(segs) < 3 {
		return ""
	}
	n := len(segs)
	group := strings.Join(segs[:n-2], ".")
	return group + "/" + segs[n-2] + "/" + segs[n-1] + "/" + hexSum(body) + "/" + file
}

// serveStorage answers a request for a file of the Portal's file host: the
// Portal's own file whose sha256 names it.
func (m *Maven) serveStorage(w http.ResponseWriter, r *http.Request, rest string) {
	segs := strings.Split(rest, "/")
	if len(segs) != 5 {
		http.NotFound(w, r)
		return
	}
	group, artifact, version, sum, file := segs[0], segs[1], segs[2], segs[3], segs[4]
	rel := strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + file
	if !mavenPortalHosted(rel) {
		http.NotFound(w, r)
		return
	}
	body, gen, ok := m.lookup(rel, false)
	if !ok || hexSum(body) != sum {
		http.NotFound(w, r)
		return
	}
	m.write(w, r, file, gen, body)
}

// serveFile answers a file of the tree, or one of its checksum files.
func (m *Maven) serveFile(w http.ResponseWriter, r *http.Request, rel string) {
	if suffix := mavenChecksumSuffix(rel); suffix != "" {
		base := strings.TrimSuffix(rel, suffix)
		// The checksum file exists where the tree has one; its content is
		// computed over what the fixture serves for the file, so that a
		// family's placeholder replaced in a POM keeps its checksum right.
		if _, _, ok := m.lookup(rel, false); !ok {
			http.NotFound(w, r)
			return
		}
		good, gen, ok := m.lookup(base, false)
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := mavenChecksums[suffix]()
		h.Write(good)
		m.write(w, r, rel, gen, []byte(hex.EncodeToString(h.Sum(nil))))
		return
	}
	body, gen, ok := m.lookup(rel, true)
	if !ok {
		http.NotFound(w, r)
		return
	}
	m.write(w, r, rel, gen, body)
}

// write answers a body with the headers of a static file host: the type by
// extension, an ETag and a Last-Modified that make a revalidation a 304 until
// the family moves to the other generation, and ranges.
func (m *Maven) write(w http.ResponseWriter, r *http.Request, name, gen string, body []byte) {
	switch {
	case mavenChecksumSuffix(name) != "":
		w.Header().Set("Content-Type", "text/plain")
	case strings.HasSuffix(name, ".xml"), strings.HasSuffix(name, ".pom"):
		w.Header().Set("Content-Type", "application/xml")
	case strings.HasSuffix(name, ".module"):
		w.Header().Set("Content-Type", "application/json")
	case strings.HasSuffix(name, ".jar"):
		w.Header().Set("Content-Type", "application/java-archive")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", mavenDates[gen], bytes.NewReader(body))
}

// mavenFamilyGroups are the groups, as paths, whose next segment is a
// family: the placeholder in the tree.
var mavenFamilyGroups = []string{"org/kissmirror/e2e/", "androidx/kissmirror/", "com/acme/"}

// mavenSplitFamily splits a path of the Maven layout into the family its
// group names, "" for none, and the rest after the family segment.
func mavenSplitFamily(rel string) (group, family, rest string) {
	for _, g := range mavenFamilyGroups {
		if after, ok := strings.CutPrefix(rel, g); ok {
			family, rest, _ = strings.Cut(after, "/")
			return g, family, rest
		}
	}
	return "", "", rel
}

// lookup finds a path of the Maven layout in the tree: the family segment
// replaced by the placeholder, the family's generation first, then g1, and
// the family's name put back in the text of the file. With tampered, a
// tampered family gets the tampered copy where there is one. It answers the
// bytes and the generation they come from.
func (m *Maven) lookup(rel string, tampered bool) ([]byte, string, bool) {
	if rel == "" || strings.HasSuffix(rel, "/") {
		return nil, "", false
	}
	for _, s := range strings.Split(rel, "/") {
		if s == "" || s == "." || s == ".." || s == MavenFamilyPlaceholder {
			return nil, "", false
		}
	}
	tree := rel
	gen, tamper := MavenGen1, false
	group, family, rest := mavenSplitFamily(rel)
	if group != "" {
		m.mu.Lock()
		g, known := m.gen[family]
		gen, tamper = g, m.tamper[family]
		m.mu.Unlock()
		if !known {
			return nil, "", false
		}
		tree = group + MavenFamilyPlaceholder + "/" + rest
	}
	read := func(dir string) []byte {
		b, err := fs.ReadFile(mavenFS, "maven/"+dir+"/"+tree)
		if err != nil {
			return nil
		}
		return b
	}
	var body []byte
	from := MavenGen1
	if tampered && tamper {
		body = read("tampered")
	}
	if body == nil && gen == MavenGen2 {
		if body = read(MavenGen2); body != nil {
			from = MavenGen2
		}
	}
	if body == nil {
		if body = read(MavenGen1); body == nil {
			return nil, "", false
		}
	}
	if family != "" && mavenText(tree) {
		body = bytes.ReplaceAll(body, []byte(MavenFamilyPlaceholder), []byte(family))
	}
	return body, from, true
}

// mavenText reports whether a file of the tree is text the family's name is
// put back in: POMs, metadata, Gradle module files.
func mavenText(name string) bool {
	return strings.HasSuffix(name, ".pom") || strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".module")
}

// The classes of maven spec §4.1, as the fixture counts them.
const (
	MavenClassMetadata = "metadata" // maven-metadata.xml
	MavenClassChecksum = "checksum" // .sha1, .md5, .sha256, .sha512, .asc, of anything
	MavenClassArtifact = "artifact" // any other file: .jar, .pom, .module, ...
)

// MavenClass sorts a request path (or a HeadKey) into the class of maven
// spec §4.1 it belongs to. A redirect of the Portal and the file it leads to
// are both artifacts: a count of artifacts is of requests, and the Portal's
// take two.
func MavenClass(p string) string {
	switch {
	case path.Base(p) == "maven-metadata.xml":
		return MavenClassMetadata
	case mavenChecksumSuffix(p) != "" || strings.HasSuffix(p, ".asc"):
		return MavenClassChecksum
	}
	return MavenClassArtifact
}

// mavenOfFamily reports whether a GET's key names a path of the family: a
// path under one of the family's groups, in any layout.
func mavenOfFamily(p, family string) bool {
	if strings.HasPrefix(p, "HEAD ") {
		return false
	}
	for _, g := range mavenFamilyGroups {
		if strings.Contains(p, "/"+g+family+"/") {
			return true
		}
	}
	return false
}

func (c Counts) mavenFamilyClass(family, class string) int {
	return c.Matching(func(p string) bool { return mavenOfFamily(p, family) && MavenClass(p) == class })
}

// MavenArtifacts is how many artifact files of a family were asked for.
func (c Counts) MavenArtifacts(family string) int {
	return c.mavenFamilyClass(family, MavenClassArtifact)
}

// MavenMetadata is how many maven-metadata.xml requests of a family the
// fixture answered, revalidations included.
func (c Counts) MavenMetadata(family string) int {
	return c.mavenFamilyClass(family, MavenClassMetadata)
}

// MavenArtifactRepeats is the most times one artifact file of a family was
// asked for: 1 is "every artifact fetched from the upstream once".
func (c Counts) MavenArtifactRepeats(family string) int {
	most := 0
	for p, n := range c {
		if mavenOfFamily(p, family) && MavenClass(p) == MavenClassArtifact && n > most {
			most = n
		}
	}
	return most
}

// MavenExpect is what a maven row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the other formats'.
type MavenExpect struct {
	// ArtifactsFirstMin is the least number of artifact files the first run
	// made the fixture serve: a cold build really went upstream.
	ArtifactsFirstMin int `yaml:"maven_artifacts_min"`
	// ArtifactsLast is how many the last run may make it serve. Zero is the
	// second container's build of acceptance criterion 1.
	ArtifactsLast *int `yaml:"maven_artifacts_last"`
	// ArtifactRepeatsMax is the most times any one artifact file may have
	// been fetched over the whole row: 1 is "fetched once, served from disk
	// after".
	ArtifactRepeatsMax *int `yaml:"maven_artifact_repeats_max"`
	// MetadataMin is the least number of maven-metadata.xml requests of the
	// family the row made the fixture answer: a version range, a push or a
	// snapshot went through the metadata.
	MetadataMin int `yaml:"maven_metadata_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e MavenExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.MavenArtifacts(family); n < e.ArtifactsFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d artifact files, want at least %d (%v)",
			n, e.ArtifactsFirstMin, first.Paths()))
	}
	if e.ArtifactsLast != nil {
		if n := last.MavenArtifacts(family); n != *e.ArtifactsLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d artifact files, want %d (%v)",
				n, *e.ArtifactsLast, last.Paths()))
		}
	}
	if e.ArtifactRepeatsMax != nil {
		if n := total.MavenArtifactRepeats(family); n > *e.ArtifactRepeatsMax {
			out = append(out, fmt.Sprintf("an artifact file was fetched %d times, want at most %d (%v)",
				n, *e.ArtifactRepeatsMax, total.Paths()))
		}
	}
	if n := total.MavenMetadata(family); n < e.MetadataMin {
		out = append(out, fmt.Sprintf("the fixture answered %d maven-metadata.xml requests, want at least %d (%v)",
			n, e.MetadataMin, total.Paths()))
	}
	return out
}
```

Create `test/e2e/maven_test.go`:

```go
//go:build e2e

package e2e

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The maven rows of maven spec §8.2. The guides route Maven's and Gradle's
// repository ids to the catalogue's repos by name (central to maven-central,
// google to google, the plugin portal to gradle-plugins: spec §7), so the
// rows share those repos, each pointed at its layout on the maven fixture,
// and a row's family is a segment of the groups its own artifacts are under
// (fixture.MavenGroup): rows running at the same time fetch paths of their
// own and count only them. maven-central has the company repository as its
// first upstream, pinned to com/acme/* (spec §5.3), and the Nexus-shaped
// alias of the nexus guide; the company repository is also a repo of its
// own, company, for the snapshot row.
//
// A row's project is written by the harness (mavenProject): a POM whose
// packaging is pom and which binds the fixture's own Maven plugin to
// package, so that `mvn package` needs no plugin of Maven Central's, and a
// Gradle build that applies the fixture's Gradle plugin through
// pluginManagement and makes `gradle build` run the main class. Both print
// the resources of the artifacts the row resolved (fixture.MavenOutput).

// The maven repos of the instance, by the catalogue's names, and the
// company repository's own repo.
const (
	mavenCentralRepo = "maven-central"
	mavenGoogleRepo  = "google"
	mavenPluginsRepo = "gradle-plugins"
	mavenCompanyRepo = "company"
)

var mavenRepos = []string{mavenCentralRepo, mavenGoogleRepo, mavenPluginsRepo, mavenCompanyRepo}

// mavenAlias is the Nexus-shaped URL of maven-central (maven spec §5.3).
const mavenAlias = "/repository/maven-central"

// The company repository's credentials reach the binary through the
// environment, like the other fixtures'.
const (
	mavenUser        = "kissmirror"
	mavenPassword    = "e2e-maven-not-a-real-secret"
	mavenPasswordEnv = "KM_E2E_MAVEN_PASSWORD"
)

// mavenTamperFamily is the family of assertMavenChecks, which no row owns.
const mavenTamperFamily = "maven-tamper"

// mavenProjectDir is where the prelude of a maven run row writes the
// project, and a build row's context holds it at its root.
const mavenProjectDir = workDir + "/project"

// MavenProject is what a maven row's project resolves and prints. Every
// field is optional: the default is km-hello 1.0 of the row's family, which
// depends on km-data, both printed, through mavenCentral() and with the
// fixture's Gradle plugin applied.
type MavenProject struct {
	// Dependencies are <groupId>:<artifactId>:<version>, templated (the
	// family's groups are {{.MavenGroup}}, {{.MavenGoogleGroup}} and
	// {{.MavenCompanyGroup}}); a version may be a range.
	Dependencies []string `yaml:"dependencies"`
	// Print are the resources the main class prints, km/<name>.txt: the
	// artifact's name without its km- prefix.
	Print []string `yaml:"print"`
	// GradleRepositories are the lines of the build's repositories block,
	// mavenCentral() by default; an empty list leaves the block out, for a
	// settings file that declares the repositories itself.
	GradleRepositories []string `yaml:"gradle_repositories"`
	// NoPlugin leaves the fixture's Gradle plugin out of the build.
	NoPlugin bool `yaml:"no_plugin"`
}

func (r *Row) normaliseMaven() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if r.Repo == "" {
		r.Repo = mavenCentralRepo
	}
	if !slices.Contains(mavenRepos, r.Repo) {
		return fmt.Errorf("repo %q is not one of the maven repos %v", r.Repo, mavenRepos)
	}
	if r.Family == mavenTamperFamily {
		return fmt.Errorf("%s is the tamper check's own family", mavenTamperFamily)
	}
	if !mavenFamilyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not a group segment: lowercase letters and digits with dashes", r.Family)
	}
	switch r.MavenGeneration {
	case "", fixture.MavenGen1, fixture.MavenGen2:
	default:
		return fmt.Errorf("maven_generation %q is not %s or %s", r.MavenGeneration, fixture.MavenGen1, fixture.MavenGen2)
	}
	if r.MavenGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("maven_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	if r.MavenProject == nil {
		r.MavenProject = &MavenProject{}
	}
	p := r.MavenProject
	if len(p.Dependencies) == 0 {
		p.Dependencies = []string{"{{.MavenGroup}}:km-hello:1.0"}
	}
	for _, d := range p.Dependencies {
		if strings.Count(d, ":") != 2 {
			return fmt.Errorf("maven_project dependency %q is not <groupId>:<artifactId>:<version>", d)
		}
	}
	if len(p.Print) == 0 {
		p.Print = []string{"hello", "data"}
	}
	if p.GradleRepositories == nil {
		p.GradleRepositories = []string{"mavenCentral()"}
	}
	return nil
}

// mavenFamilyRE is what fixture.NewMaven accepts as a family: a group
// segment.
var mavenFamilyRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// mavenRows are the maven rows of the matrix, and mavenFamilies their
// families with the tamper check's.
func mavenRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "maven" {
			out = append(out, r)
		}
	}
	return out
}

func mavenFamilies(rows []*Row) []string {
	out := []string{mavenTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// mavenConfig is the maven repos of the instance, appended to its
// configuration. Central's upstream has a ttl of 0s, so that the push row's
// second build sees the new version through maven-metadata.xml at once;
// every other row resolves exact versions, which never read the metadata.
func (in *instance) mavenConfig() string {
	company := func(extra string) string {
		return fmt.Sprintf(`      - name: company
        url: %q
%s        auth:
          username: %q
          password_env: %s
`, in.maven.UpstreamURL(fixture.MavenCompany), extra, mavenUser, mavenPasswordEnv)
	}
	return fmt.Sprintf(`  %s:
    format: maven
    # The URL an existing Nexus client configuration points at (spec §5.3).
    aliases: [%q]
    upstreams:
      # The company repository first, pinned to its group path, so that no
      # com/acme path ever reaches Central (spec §5.3).
%s      - preset: repo1.maven.org
        url: %q
        ttl: 0s
  %s:
    format: maven
    upstreams:
      - preset: dl.google.com-maven
        url: %q
        ttl: 10m
  %s:
    format: maven
    upstreams:
      - preset: plugins.gradle.org
        url: %q
        ttl: 10m
  %s:
    format: maven
    upstreams:
%s`, mavenCentralRepo, mavenAlias, company(`        names: ["com/acme/*"]
`), in.maven.UpstreamURL("repo1.maven.org"),
		mavenGoogleRepo, in.maven.UpstreamURL("dl.google.com-maven"),
		mavenPluginsRepo, in.maven.UpstreamURL("plugins.gradle.org"),
		mavenCompanyRepo, company(`        ttl: 0s
`))
}

// mavenPush is the push of the maven-push row: the family moves to the
// row's generation, a new version of km-hello published.
func (in *instance) mavenPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.maven.SetGeneration(r.Family, r.MavenGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the maven fixture moved %s to %s: a push", r.Family, r.MavenGeneration)
}

// mavenProjectFiles are a maven row's project, by path below the project
// directory: the POM, the Gradle build and settings, and the main class.
func mavenProjectFiles(t *testing.T, r *Row, v vars) map[string]string {
	t.Helper()
	p := r.MavenProject
	deps := make([][3]string, 0, len(p.Dependencies))
	for i, d := range p.Dependencies {
		parts := strings.Split(render(t, fmt.Sprintf("%s.maven_project.dependencies[%d]", r.ID, i), d, v), ":")
		deps = append(deps, [3]string{parts[0], parts[1], parts[2]})
	}
	args := strings.Join(p.Print, " ")

	var pom strings.Builder
	pom.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.kissmirror.row</groupId>
  <artifactId>app</artifactId>
  <version>1.0</version>
  <!-- pom: the fixture's plugin below is the whole build, so that no
       plugin of Maven Central's is needed. -->
  <packaging>pom</packaging>
  <dependencies>
`)
	for _, d := range deps {
		fmt.Fprintf(&pom, "    <dependency><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></dependency>\n", d[0], d[1], d[2])
	}
	pom.WriteString("  </dependencies>\n")
	group, artifact, version := splitCoordinates(fixture.MavenRunPlugin)
	fmt.Fprintf(&pom, `  <build>
    <plugins>
      <plugin>
        <groupId>%s</groupId>
        <artifactId>%s</artifactId>
        <version>%s</version>
        <executions>
          <execution>
            <goals><goal>run</goal></goals>
            <configuration><mainClass>Main</mainClass><args>%s</args></configuration>
          </execution>
        </executions>
      </plugin>
    </plugins>
  </build>
</project>
`, group, artifact, version, args)

	var gradle strings.Builder
	gradle.WriteString("plugins {\n    application\n")
	if !p.NoPlugin {
		fmt.Fprintf(&gradle, "    id(%q) version %q\n", fixture.MavenPluginID, fixture.MavenPluginVersion)
	}
	gradle.WriteString("}\n\n")
	if len(p.GradleRepositories) > 0 {
		gradle.WriteString("repositories {\n")
		for _, repo := range p.GradleRepositories {
			fmt.Fprintf(&gradle, "    %s\n", repo)
		}
		gradle.WriteString("}\n\n")
	}
	gradle.WriteString("dependencies {\n")
	for _, d := range deps {
		fmt.Fprintf(&gradle, "    implementation(%q)\n", d[0]+":"+d[1]+":"+d[2])
	}
	gradle.WriteString("}\n\napplication {\n    mainClass.set(\"Main\")\n}\n\n")
	fmt.Fprintf(&gradle, "tasks.named<JavaExec>(\"run\") {\n    args(%s)\n}\n\n", quotedList(p.Print))
	// `gradle build`, which the Dockerfile guide runs, runs the main class
	// and the plugin's task too, so that its output shows what resolved.
	build := `"run"`
	if !p.NoPlugin {
		build += `, "kmHello"`
	}
	fmt.Fprintf(&gradle, "tasks.named(\"build\") {\n    dependsOn(%s)\n}\n", build)

	var main strings.Builder
	main.WriteString(`public class Main {
    public static void main(String[] args) throws Exception {
        for (String name : args) {
            try (java.io.InputStream in = Main.class.getClassLoader().getResourceAsStream("km/" + name + ".txt")) {
                System.out.println(in == null ? "KM-MISSING " + name : new String(in.readAllBytes(), "UTF-8").trim());
            }
        }
    }
}
`)
	return map[string]string{
		"pom.xml":                 pom.String(),
		"build.gradle.kts":        gradle.String(),
		"settings.gradle.kts":     "rootProject.name = \"app\"\n",
		"src/main/java/Main.java": main.String(),
	}
}

func splitCoordinates(c string) (group, artifact, version string) {
	parts := strings.SplitN(c, ":", 3)
	return parts[0], parts[1], parts[2]
}

func quotedList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}

// mavenPrelude writes a run row's project under mavenProjectDir.
func mavenPrelude(t *testing.T, b *strings.Builder, r *Row, v vars) {
	t.Helper()
	files := mavenProjectFiles(t, r, v)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		p := mavenProjectDir + "/" + name
		fmt.Fprintf(b, "mkdir -p %s\n", p[:strings.LastIndexByte(p, '/')])
		heredoc(b, p, files[name])
	}
}

// assertMaven checks what a maven row made the fixture serve (acceptance
// criterion 1: the second build fetched no artifact).
func assertMaven(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.MavenExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// assertMavenChecks is what the maven rows cannot show from a client, with
// the harness's own requests on the tamper check's family:
//
//   - acceptance criterion 2: km-hello's jar altered on the upstream behind
//     the checksum file it publishes is refused and not stored, however
//     often it is asked for, with a 502 when the verifier failed before the
//     answer started, and otherwise with a transfer broken before its end
//     (spec §4.3); the good jar, once the upstream has it again, is stored
//     and keeps being served while the upstream is altered once more;
//   - an artifact whose upstream publishes no checksum is stored after the
//     length check alone, and served from the store after (spec §4.3);
//   - the checksums of maven-metadata.xml are computed by the mirror over
//     the metadata it serves, for the four algorithms (spec §4.2);
//   - a write answers 405 (spec §2);
//   - maven-central's .meta/prefixes.txt answers 404, and Central's was
//     never asked for (spec §4.2);
//   - criterion 4: the Central layout was never asked for a com/acme path,
//     which only the company upstream may serve (spec §5.3). It runs after
//     every row, so the maven-private row's requests are counted.
//
// Its client keeps no connection alive, so that a transfer the mirror broke
// is never followed by a request on the same connection, which a Get would
// report as an error of its own: an error of the Get itself is a broken
// transfer, as a 502 is.
func assertMavenChecks(t *testing.T, in *instance) {
	t.Run(mavenTamperFamily, func(t *testing.T) {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		mirror := "http://" + in.addr + "/" + mavenCentralRepo + "/"
		dir := "org/kissmirror/e2e/" + mavenTamperFamily + "/"
		jar := dir + "km-hello/1.0/km-hello-1.0.jar"
		upstream := "/maven2/" + jar
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := client.Get(mirror + p)
			if err != nil {
				return 0, nil
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.maven.TamperJar(mavenTamperFamily, false)

		in.maven.TamperJar(mavenTamperFamily, true)
		before := in.maven.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(jar); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered jar answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.maven.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered jar, want 2: a refused fill stores nothing", n)
		}

		in.maven.TamperJar(mavenTamperFamily, false)
		code, good := get(jar)
		if code != http.StatusOK {
			t.Fatalf("the good jar answered %d", code)
		}
		in.maven.TamperJar(mavenTamperFamily, true)
		before = in.maven.Snapshot()
		if code, again := get(jar); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.maven.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		// The checksum file the mirror verified against is the one a
		// client gets (spec §4.3).
		if code, sum := get(jar + ".sha1"); code != http.StatusOK || string(bytes.TrimSpace(sum)) != hexDigest(sha1.New, good) {
			t.Errorf("the jar's .sha1 answered %d %q, the stored jar's is %s", code, sum, hexDigest(sha1.New, good))
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + mavenCentralRepo + `"`}, Value: 2,
		}}}})

		nosum := dir + "km-nosum/1.0/km-nosum-1.0.jar"
		code, first := get(nosum)
		if code != http.StatusOK {
			t.Errorf("the artifact with no checksum answered %d", code)
		}
		before = in.maven.Snapshot()
		if code, again := get(nosum); code != http.StatusOK || !bytes.Equal(again, first) {
			t.Errorf("the artifact with no checksum answered %d the second time, same bytes %v", code, bytes.Equal(again, first))
		}
		if n := in.maven.Snapshot().Since(before)["/maven2/"+nosum]; n != 0 {
			t.Errorf("the stored artifact with no checksum went to the upstream %d times", n)
		}

		md := dir + "km-hello/maven-metadata.xml"
		code, metadata := get(md)
		if code != http.StatusOK {
			t.Fatalf("the metadata answered %d", code)
		}
		for suffix, h := range map[string]func() hash.Hash{".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New, ".sha512": sha512.New} {
			if code, sum := get(md + suffix); code != http.StatusOK || string(bytes.TrimSpace(sum)) != hexDigest(h, metadata) {
				t.Errorf("maven-metadata.xml%s answered %d %q, the metadata's is %s", suffix, code, sum, hexDigest(h, metadata))
			}
		}
		if code, _ := get(dir + "km-nothing/maven-metadata.xml.sha1"); code != http.StatusNotFound {
			t.Errorf("the checksum of metadata the upstream lacks answered %d, want 404", code)
		}

		req, _ := http.NewRequest(http.MethodPut, mirror+jar, strings.NewReader("x"))
		if resp, err := client.Do(req); err != nil {
			t.Error(err)
		} else {
			resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("a PUT answered %d, want 405", resp.StatusCode)
			}
		}

		// maven-central has two upstreams and a pin: its
		// .meta/prefixes.txt answers 404 without asking Central for its own,
		// which lists no com/ (spec §4.2), so the maven-4-private row's
		// Maven 4 asked the repo for its com/acme artifact.
		if n := in.maven.Snapshot()["/maven2/.meta/prefixes.txt"]; n != 0 {
			t.Errorf("the Central layout was asked %d times for .meta/prefixes.txt, which maven-central does not serve", n)
		}
		if code, _ := get(".meta/prefixes.txt"); code != http.StatusNotFound {
			t.Errorf("maven-central's .meta/prefixes.txt answered %d, want 404", code)
		}

		if seen := in.maven.Snapshot(); seen.WithPrefix("/maven2/com/acme") != 0 {
			var offending []string
			for _, p := range seen.Paths() {
				if strings.HasPrefix(p, "/maven2/com/acme") {
					offending = append(offending, p)
				}
			}
			t.Errorf("the Central layout was asked for a com/acme path, which the company upstream pins: %v", offending)
		}
	})
}

func hexDigest(h func() hash.Hash, b []byte) string {
	d := h()
	d.Write(b)
	return hex.EncodeToString(d.Sum(nil))
}

// TestMavenRowsProjects needs no docker: every maven row's project is
// written from the matrix as the harness writes it, and must be a POM Maven
// parses, bind the fixture's plugin, and ask for the row's own artifacts.
func TestMavenRowsProjects(t *testing.T) {
	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	rows := mavenRows(m)
	if len(rows) == 0 {
		t.Fatal("the matrix has no maven row")
	}
	for _, r := range rows {
		v := vars{
			Host: "http://mirror.example:8080", Mirror: "http://mirror.example:8080/" + r.Repo,
			MavenGroup: fixture.MavenGroup(r.Family), MavenGoogleGroup: fixture.MavenGoogleGroup(r.Family),
			MavenCompanyGroup: fixture.MavenCompanyGroup(r.Family),
		}
		files := mavenProjectFiles(t, r, v)
		var pom struct {
			Packaging    string `xml:"packaging"`
			Dependencies []struct {
				GroupID string `xml:"groupId"`
			} `xml:"dependencies>dependency"`
			Plugins []struct {
				ArtifactID string `xml:"artifactId"`
			} `xml:"build>plugins>plugin"`
		}
		if err := xml.Unmarshal([]byte(files["pom.xml"]), &pom); err != nil {
			t.Errorf("%s: the POM does not parse: %v", r.ID, err)
			continue
		}
		if pom.Packaging != "pom" || len(pom.Plugins) != 1 || pom.Plugins[0].ArtifactID != "km-maven-plugin" {
			t.Errorf("%s: the POM is %+v, not a pom packaging built by km-maven-plugin", r.ID, pom)
		}
		for _, d := range pom.Dependencies {
			if !strings.HasSuffix(d.GroupID, "."+r.Family) {
				t.Errorf("%s: a dependency of group %s is not of the row's family", r.ID, d.GroupID)
			}
		}
		gradle := files["build.gradle.kts"]
		if strings.Contains(gradle, "repositories {") != (len(r.MavenProject.GradleRepositories) > 0) {
			t.Errorf("%s: gradle_repositories %v, and the build's repositories block is present %v",
				r.ID, r.MavenProject.GradleRepositories, strings.Contains(gradle, "repositories {"))
		}
		if strings.Contains(gradle, fixture.MavenPluginID) == r.MavenProject.NoPlugin {
			t.Errorf("%s: no_plugin %v, and the build applies the plugin %v", r.ID, r.MavenProject.NoPlugin, !r.MavenProject.NoPlugin)
		}
	}
	for _, r := range rows {
		if r.ID == "gradle-settings" && r.MavenProject.GradleRepositories == nil {
			t.Error("gradle_repositories: [] decoded as absent, which puts mavenCentral() back")
		}
	}
}
```

Replace `test/e2e/auth_test.go`:

```go
//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
)

// The rows of auth spec §12.1. The closed instance is the open one's
// configuration in a data directory of its own, in front of the same
// fixtures, closed the way an operator closes one: with the CLI, through
// the admin socket (§7.3). A service account in a group that reads every
// repo holds the token the `auth: token` rows use; each `auth: revoked` row
// has a token of its own, revoked before the matrix starts, so that the
// 401 and the audit record the row caused are told apart from every
// other's.

const (
	// tokenEnv is where a row's container finds its token, and where the
	// guides' shell snippets and Dockerfiles read it (auth spec §11).
	tokenEnv = "KISSMIRROR_TOKEN"
	// matrixAccount and matrixGroup are the closed instance's identities.
	matrixAccount = "e2e-matrix"
	matrixGroup   = "e2e-matrix-readers"
)

// close takes the anonymous group's `*: read` away, which is what closes an
// upgraded instance (§4.2), and makes the matrix's tokens.
func (in *instance) close(t *testing.T, m *Matrix) {
	t.Helper()
	for _, args := range [][]string{
		{"group", "revoke", auth.AnonymousGroup, auth.AllRepos},
		{"group", "create", matrixGroup, "--description", "the client matrix: read on every repo"},
		{"group", "grant", matrixGroup, auth.AllRepos, "read"},
		{"sa", "create", matrixAccount, "--description", "the client matrix"},
		{"sa", "groups", matrixAccount, matrixGroup},
	} {
		in.cli(t, args...)
	}
	in.token = in.cli(t, "token", "create", matrixAccount, "--name", "client matrix")
	in.revoked = map[string]string{}
	for _, r := range m.Rows {
		if r.Auth != "revoked" {
			continue
		}
		secret := in.cli(t, "token", "create", matrixAccount, "--name", "revoked for "+r.ID)
		in.cli(t, "token", "revoke", auth.TokenID(secret))
		in.revoked[r.ID] = secret
	}

	// The instance is closed now, and the token opens it: checked here,
	// once, so that a row failing later is about its client.
	for _, c := range []struct {
		secret string
		want   int
	}{{"", http.StatusUnauthorized}, {in.token, http.StatusOK}} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/v2/", nil)
		if c.secret != "" {
			req.SetBasicAuth("token", c.secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Fatalf("the closed instance's /v2/ answered %d with a token %v, want %d", resp.StatusCode, c.secret != "", c.want)
		}
	}
	t.Logf("closed %s: anonymous reads nothing, %s reads every repo with token %s", in.addr, matrixAccount, auth.TokenID(in.token))
}

// openProbeRepo is the oci repo anonymous may read while a `probe: mixed`
// row runs: another repo than the docker one the rows pull from with their
// login, on the same listener (auth spec §6.3).
const openProbeRepo = "ghcr"

// mixProbe lets anonymous read openProbeRepo until the row ends. The main
// listener then serves one oci repo open and one closed, and its probe
// answers 200 without credentials, since anonymous reads an oci repo there:
// a client with no login must be able to pull the open repo, and the probe
// is the first thing it asks.
func (in *instance) mixProbe(t *testing.T) {
	t.Helper()
	in.cli(t, "group", "grant", auth.AnonymousGroup, openProbeRepo, "read")
	t.Cleanup(func() { in.cli(t, "group", "revoke", auth.AnonymousGroup, openProbeRepo) })
	resp, err := http.Get("http://" + in.addr + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with anonymous reading %s, the probe answered %d", openProbeRepo, resp.StatusCode)
	}
}

// cli runs one identity command against this instance's admin socket and
// returns its standard output, trimmed: `token create` prints the secret
// alone there. The output is never logged, for that reason.
func (in *instance) cli(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary(t), append(args, "--admin", "http://"+in.admin)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kissmirror %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

// forRow is the instance a row runs against.
func (in *instance) forRow(r *Row) *instance {
	if r.Auth != "" {
		return in.closed
	}
	return in
}

// secretFor is the token a row runs with on this instance, "" for an
// anonymous row.
func (in *instance) secretFor(r *Row) string {
	switch r.Auth {
	case "token":
		return in.token
	case "revoked":
		return in.revoked[r.ID]
	}
	return ""
}

// tokenEnv is what a row's docker command adds to its environment: the
// token, which `docker run -e KISSMIRROR_TOKEN` and the builds' secrets read
// by name.
func (in *instance) tokenEnv(r *Row) []string {
	if s := in.secretFor(r); s != "" {
		return []string{tokenEnv + "=" + s}
	}
	return nil
}

// logLines are the instance's JSON log lines that keep returns true for.
func (in *instance) logLines(keep func(map[string]any) bool) []map[string]any {
	in.logMu.Lock()
	text := in.log.String()
	in.logMu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var line map[string]any
		if json.Unmarshal(sc.Bytes(), &line) == nil && keep(line) {
			out = append(out, line)
		}
	}
	return out
}

// assertRevokedRefused is what a row with a revoked token must have caused
// besides its client's failure (auth spec §6.2, acceptance criterion 3): a
// 401 in the request log, naming the token, and an auth.failed record
// saying it was revoked. The log line is written once the answer is sent,
// so it is waited for.
func (in *instance) assertRevokedRefused(t *testing.T, r *Row) {
	t.Helper()
	id := auth.TokenID(in.revoked[r.ID])
	deadline := time.Now().Add(10 * time.Second)
	for {
		lines := in.logLines(func(l map[string]any) bool {
			return l["token"] == id && l["status"] == float64(http.StatusUnauthorized)
		})
		if len(lines) > 0 {
			t.Logf("the mirror refused the revoked token %s %d times, first on %v", id, len(lines), lines[0]["path"])
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("no request line with status 401 names the revoked token %s", id)
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	n := 0
	for cursor := ""; ; {
		recs, next, err := audit.ReadDir(context.Background(), filepath.Join(in.data, "audit"),
			audit.Query{Action: audit.ActionAuthFailed, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range recs {
			if rec.Detail["token"] == id && rec.Detail["reason"] == "token revoked" {
				return
			}
		}
		n += len(recs)
		if next == "" {
			break
		}
		cursor = next
	}
	t.Errorf("no auth.failed record names the revoked token %s (%d auth.failed records)", id, n)
}

// assertCredentialsKept is acceptance criterion 9 over the whole matrix: no
// token a row sent reached any fixture upstream, in any header, decoded
// Basic credential or query (§6.4), and none is in the closed instance's
// log or its audit files. The last 43 characters are the secret part of a
// token, which any copy of it contains.
func (in *instance) assertCredentialsKept(t *testing.T) {
	t.Helper()
	c := in.closed
	secrets := map[string]string{"the matrix token": c.token}
	for id, s := range c.revoked {
		secrets["the revoked token of "+id] = s
	}
	type sent interface{ Containing(string) []string }
	fixtures := map[string]sent{
		"the public index": in.public, "the internal index": in.internal,
		"the public npm registry": in.npmPublic, "the internal npm registry": in.npmInternal,
		"registry 1": in.registries["1"], "registry 2": in.registries["2"], "the apt archive": in.apt,
		"the maven repositories": in.maven,
	}
	var audits []byte
	files, _ := filepath.Glob(filepath.Join(c.data, "audit", "*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		audits = append(audits, b...)
	}
	if len(audits) == 0 {
		t.Error("the closed instance's audit log is empty")
	}
	c.logMu.Lock()
	logText := c.log.String()
	c.logMu.Unlock()
	for what, s := range secrets {
		tail := s[len(s)-43:]
		for name, f := range fixtures {
			if got := f.Containing(tail); len(got) > 0 {
				t.Errorf("%s reached %s: %d values", what, name, len(got))
			}
		}
		if strings.Contains(logText, tail) {
			t.Errorf("%s is in the closed instance's log", what)
		}
		if bytes.Contains(audits, []byte(tail)) {
			t.Errorf("%s is in the closed instance's audit log", what)
		}
	}
}

// assertNotInImage is the promise of every Dockerfile "with a token"
// snippet: the token is a BuildKit secret, in no layer's history, no build
// argument and no configuration of the image that ships.
func assertNotInImage(t *testing.T, tag, image, token string) {
	t.Helper()
	for _, args := range [][]string{
		{"history", "--no-trunc", "--format", "{{.CreatedBy}}", image},
		{"image", "inspect", image},
	} {
		out, code := dockerQuiet(t, args...)
		if code != 0 {
			t.Errorf("[%s] docker %s exited %d", tag, args[0], code)
			continue
		}
		if strings.Contains(out, token) {
			t.Errorf("[%s] the token is in the output of docker %s", tag, strings.Join(args[:len(args)-1], " "))
		}
	}
}

// dockerQuiet runs a docker command whose output is only searched, never
// logged: it may hold what a failure must not print.
func dockerQuiet(t *testing.T, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatalf("docker %s: %v", args[0], err)
	}
	return string(out), 0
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
// nightly build), which is skipped otherwise. KISSMIRROR_E2E_UPGRADE=1 has
// the open instance's data directory made by the binary of the step before
// the auth step first (auth spec acceptance criterion 1): the anonymous rows
// then run against an upgraded instance.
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
	"github.com/jonhicks/kissmirror/internal/format/maven"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/format/rpm"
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
		"rpm": {Name: "rocky", Format: "rpm", Upstreams: []*config.Upstream{
			{Name: "dl.rockylinux.org", Preset: "dl.rockylinux.org", URL: "https://dl.rockylinux.org/pub/rocky/"},
		}},
		// maven-central as the matrix has it: the company repository
		// pinned first, Central's preset second (maven spec §5.3).
		"maven": {Name: "maven-central", Format: "maven", Upstreams: []*config.Upstream{
			{Name: "company", Names: []string{"com/acme/*"}},
			{Name: "repo1.maven.org", Preset: "repo1.maven.org", URL: "https://repo1.maven.org/maven2/"},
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
	for _, tpl := range rpm.Templates() {
		reg.Add("rpm", tpl)
	}
	for _, tpl := range maven.Templates() {
		reg.Add("maven", tpl)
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

	// Rows that take a fixture down run last and on their own, and so do the
	// rows with a revoked token: their failures from one address are what
	// the limiter slows (auth spec §6.2), and a queue of them would turn
	// their 401 into a 429. Everything else runs at the same time, which is
	// what makes the matrix bearable. A row with `auth:` runs against the
	// closed instance.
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
			if r.StopInternal || r.Auth == "revoked" || r.Probe != "" {
				last = append(last, r)
				continue
			}
			t.Run(r.ID, func(t *testing.T) {
				t.Parallel()
				runRow(t, in.forRow(r), r)
			})
		}
	})
	for _, r := range last {
		t.Run(r.ID, func(t *testing.T) {
			if r.Probe == "mixed" {
				in.closed.mixProbe(t)
			}
			runRow(t, in.forRow(r), r)
		})
	}

	assertPinsHeld(t, in)
	assertNPMPinsHeld(t, in)
	assertAPKTamper(t, in)
	assertRPMTamper(t, in)
	assertMavenChecks(t, in)
	in.assertCredentialsKept(t)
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
	if r.Auth == "revoked" {
		in.assertRevokedRefused(t, r)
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
		if i == 1 && r.RPMGeneration != "" {
			in.rpmPush(t, r)
		}
		if i == 1 && r.MavenGeneration != "" {
			in.mavenPush(t, r)
		}
		before := u.Snapshot()
		out, code := dockerEnv(t, fmt.Sprintf("%s#%d", r.ID, i+1), script, in.tokenEnv(r), in.runArgs(r)...)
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
	case "rpm":
		assertRPM(t, r, first, last, total)
	case "maven":
		assertMaven(t, r, first, last, total)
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
	c := parseCI(t, r.CI, v.Token, snips[r.Snippets[0]].Body)
	// A token row's index carries the token as the password of the URL:
	// pip's index-url is the one place a guide puts it there (auth spec
	// §11). Jenkins sets it in the sh step itself, so that Groovy never
	// interpolates the credential.
	want := v.Index
	if v.Token != "" {
		want = strings.Replace(v.Index, "://", "://token:"+v.Token+"@", 1)
	}
	if got := c.indexURL(); got != want {
		t.Errorf("the snippet sets PIP_INDEX_URL=%q, the instance is at %q", redact(got, v.Token), redact(want, v.Token))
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
	checkBuildSecrets(t, r, dockerfile.Body)
	secrets := secretArgs(t, r, v, t.TempDir())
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
	if r.Format == "maven" {
		// The row's project is the context, as a team's repository is.
		for name, body := range mavenProjectFiles(t, r, v) {
			files[name] = body
		}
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
		out, code := dockerEnv(t, tag, "", in.tokenEnv(r), buildCommand(r, args, secrets, dir, image)...)
		if code == 0 && v.Token != "" {
			assertNotInImage(t, tag, image, v.Token)
		}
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
	case "rpm":
		assertRPM(t, r, first, last, total)
		return
	case "maven":
		assertMaven(t, r, first, last, total)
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

	// rpm is the signed repositories of the rpm rows, one family per row,
	// and rpmRows the rows it serves, each with a repo of its own.
	rpm     *fixture.RPM
	rpmRows []*Row

	// maven is the repository tree of the maven rows, which share the
	// catalogue's maven repos, one family per row, and mavenRows the rows it
	// serves.
	maven     *fixture.Maven
	mavenRows []*Row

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

	// closed is the second instance of auth spec §12.1, nil on itself: the
	// same configuration in a data directory of its own, in front of the
	// same fixtures, with the anonymous group's grants taken away. The rows
	// with `auth:` run against it.
	closed *instance
	// token is the closed instance's matrix service account token, which
	// reads every repo; revoked are the tokens of the rows with a revoked
	// one, by row id, each revoked before its row runs.
	token   string
	revoked map[string]string

	logMu sync.Mutex
	log   strings.Builder // the binary's standard error, one JSON line each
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
	in.rpmRows = rpmRows(m)
	in.rpm = fixture.StartRPM(t, fixture.RPMOptions{Families: rpmFamilies(in.rpmRows)})
	in.mavenRows = mavenRows(m)
	in.maven = fixture.StartMaven(t, fixture.MavenOptions{
		Families: mavenFamilies(in.mavenRows), Username: mavenUser, Password: mavenPassword,
	})
	in.reg = newGuides()
	in.launch(t, os.Getenv(upgradeEnv) == "1")

	// The closed instance shares every fixture: each row owns its family
	// whichever instance it runs against, so the counters stay the row's.
	in.closed = &instance{
		public: in.public, internal: in.internal, npmPublic: in.npmPublic, npmInternal: in.npmInternal,
		registries: in.registries, apt: in.apt, aptRows: in.aptRows, apk: in.apk, apkRows: in.apkRows, reg: in.reg,
		rpm: in.rpm, rpmRows: in.rpmRows,
		maven: in.maven, mavenRows: in.mavenRows,
		repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{},
	}
	in.closed.launch(t, false)
	in.closed.close(t, m)
	return in
}

// launch writes this instance's configuration, runs the binary on it and
// waits until it answers. With upgrade, the data directory is first made by
// the binary of the step before the auth step (upgrade_test.go).
func (in *instance) launch(t *testing.T, upgrade bool) {
	t.Helper()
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
		case mavenPasswordEnv:
			return mavenPassword, true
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

	if upgrade {
		// The format-2 binary predates the apk, rpm and maven formats and
		// refuses a repo of them: it is given the same file without the apk,
		// rpm and maven repos, which this build then adds to the upgraded
		// data directory.
		oldPath := filepath.Join(dir, "kissmirror-format2.yaml")
		old := strings.TrimSuffix(in.configFile(in.data), in.apkConfig()+in.rpmConfig()+in.mavenConfig())
		if err := os.WriteFile(oldPath, []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		in.prepareWithOldBinary(t, oldPath)
	}
	in.serve(t, cfgPath)
	if upgrade {
		in.assertUpgraded(t)
	}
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
// Each apk row does the same on the apk fixture (apk_test.go), and each rpm
// row on the rpm fixture (rpm_test.go).
//
// The maven repos follow (maven_test.go): the catalogue's three, each
// pointed at its layout on the maven fixture, and a company repo.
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
		in.apkConfig() + in.rpmConfig() + in.mavenConfig()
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
	cmd.Env = append(cmd.Env, mavenPasswordEnv+"="+mavenPassword)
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
			in.logMu.Lock()
			in.log.WriteString(line)
			in.log.WriteByte('\n')
			in.logMu.Unlock()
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
		in.logMu.Lock()
		defer in.logMu.Unlock()
		t.Logf("kissmirror serve log (%s):\n%s", in.data, in.log.String())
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

  # ---------------------------------------------------------------- with a token (auth spec §12.1)
  #
  # The rows with `auth:` run against the closed instance: the same
  # configuration in front of the same fixtures, the anonymous group
  # reading nothing, and a service account whose token reads every repo,
  # all made with the CLI (auth_test.go). They run the guides' "with a
  # token" snippets, rendered with the token as the token creation page
  # renders them; the container has it in KISSMIRROR_TOKEN, as a CI job has
  # its masked variable; a build is given the BuildKit secrets its
  # snippet's build command names (`build.secrets`), and the harness checks
  # that the token is in no layer's history and no image configuration. A
  # CI row's secret store is the harness (`ci.secrets`).
  #
  # A row with `auth: revoked` has a token of its own, revoked before the
  # matrix starts: its script asserts that the client fails, and the harness
  # that the mirror answered 401 naming that token and wrote auth.failed
  # (acceptance criterion 3). They run last, one at a time: the limiter
  # slows an address's failures (auth spec §6.2). At the end, no token is in
  # any fixture's requests, the closed instance's log or its audit files
  # (criterion 9). Template value, besides the others: .Token.

  - id: pip-token
    title: "latest pip with a token: pip.conf's index-url with the token, then pip.conf without it and ~/.netrc"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    auth: token
    format: pypi
    guide: pip
    snippets: [pip.conf.token, pip.conf, pip.netrc]
    place:
      pip.conf.token: /etc/pip.conf
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # The token out of pip.conf and in ~/.netrc: the same index answers.
      cp {{.Work}}/snippets/pip.conf /etc/pip.conf
      sh -e {{.Work}}/snippets/pip.netrc
      test "$(stat -c %a ~/.netrc)" = 600 && echo KM-NETRC-PRIVATE
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-NETRC-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-NETRC-PRIVATE", "KM-NETRC-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel8-token
    title: "RHEL 8 pip 9.0.3 with a token: ~/.netrc beside the anonymous pip.conf, then the index-url form"
    image: registry.access.redhat.com/ubi8/ubi
    tag: "8.10"
    digest: sha256:e73df389c1e6d3fd591e31e46cb8d23c070fd7c6703b1f6f552ffca9ed2dcaa9
    tier: full
    network: "dnf install python3-pip needs the RHEL 8 repositories"
    auth: token
    format: pypi
    guide: pip
    snippets: [pip.conf, pip.netrc, pip.conf.token]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      sh -e {{.Work}}/snippets/pip.netrc
      # pip 9 reads ~/.netrc: requests does it for pip (the pip guide's
      # pitfall said otherwise until this row ran).
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-NETRC-OK
      cp {{.Work}}/snippets/pip.conf.token /etc/pip.conf
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-NETRC-OK", "KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: uv-token
    title: "uv 0.9.30 with a token: the uv.toml index and its UV_INDEX_KISSMIRROR_ credentials"
    image: ghcr.io/astral-sh/uv
    tag: python3.13-bookworm-slim
    digest: sha256:531f855bda2c73cd6ef67d56b733b357cea384185b3022bd09f05e002cd144ca
    tier: full
    auth: token
    format: pypi
    guide: uv
    snippets: [uv.toml, uv.token]
    place:
      uv.toml: /tmp/km/uv.toml
    env:
      - UV_NO_PROGRESS=1
    script: |
      uv --version
      . {{.Work}}/snippets/uv.token
      uv venv --python "$(command -v python3)" {{.Work}}/venv
      uv pip install --python {{.Work}}/venv/bin/python -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: poetry-token
    title: "Poetry with a token: the primary source and its http-basic credentials, then poetry add"
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    network: "poetry itself is installed from the real PyPI before the guide is applied"
    auth: token
    format: pypi
    guide: poetry
    snippets: [poetry.token]
    env:
      - POETRY_NO_INTERACTION=1
      - PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring
      - POETRY_VIRTUALENVS_IN_PROJECT=true
    setup: |
      python3 -m pip install --quiet --no-cache-dir poetry
      poetry --version
    script: |
      mkdir -p {{.Work}}/proj
      cd {{.Work}}/proj
      poetry init -n --name km-e2e --python ">=3.9"
      sh -e {{.Work}}/snippets/poetry.token
      poetry add {{.App}}
      poetry run python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: docker-python-token
    title: "the Dockerfile guide with a token: ~/.netrc as a BuildKit secret, in no layer and no build argument"
    kind: build
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: docker
    snippets: [dockerfile.python.token]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    build:
      dockerfile: dockerfile.python.token
      args:
        PIP_INDEX_URL: "{{.Index}}"
        PIP_TRUSTED_HOST: "{{.Hostname}}"
      secrets:
        # What the pip guide's .netrc snippet writes.
        netrc: "machine {{.Hostname}} login token password {{.Token}}\n"
      context:
        requirements.txt: "{{.App}}\n"
      run_after: |
        python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
        if grep -rqsF "{{.Token}}" /root /app /etc /usr/local; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]
      fixture:
        wheels_first_min: 3

  - id: gitlab-ci-token
    title: "the GitLab CI guide with a token: KISSMIRROR_TOKEN a masked variable, expanded into PIP_INDEX_URL"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: gitlab-ci
    snippets: [gitlab-ci.token]
    ci:
      flavour: gitlab
      image: python:3.13-slim
      secrets: [KISSMIRROR_TOKEN]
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

  - id: github-actions-token
    title: "the GitHub Actions guide with a token: secrets.KISSMIRROR_TOKEN in the job's env"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: github-actions
    snippets: [github-actions.token]
    ci:
      flavour: github
      secrets: [KISSMIRROR_TOKEN]
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: jenkins-token
    title: "the Jenkins guide with a token: a Secret text credential bound by credentials(), expanded by the sh step"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: jenkins
    snippets: [jenkins.token]
    ci:
      flavour: jenkins
      image: python:3.13-slim
      secrets: [kissmirror-token]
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

  - id: pip-revoked
    title: "latest pip with a revoked token in pip.conf: the install fails, and the mirror says 401"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    auth: revoked
    format: pypi
    guide: pip
    snippets: [pip.conf.token]
    place:
      pip.conf.token: /etc/pip.conf
    script: |
      # --no-input: pip would otherwise ask for a user name on standard
      # input, which is this script.
      if python3 -m pip install --no-input --no-cache-dir -r requirements.txt; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: raw-curl-token
    title: "curl with a token: -u token:<token>, then the same token as a Bearer header"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: full
    auth: token
    format: raw
    guide: curl
    snippets: [curl.token]
    script: |
      sh -e {{.Work}}/snippets/curl.token
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      cmp example-1.0.tar.gz example-bearer.tar.gz && echo KM-SAME-BYTES
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-SAME-BYTES", "KM-OK"]

  - id: raw-wget-token
    title: "BusyBox wget with a token: the Bearer header"
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    auth: token
    format: raw
    guide: wget
    snippets: [wget.token]
    script: |
      sh -e {{.Work}}/snippets/wget.token
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-OK"]

  - id: raw-dockerfile-token
    title: "the raw Dockerfile download step with a token: KISSMIRROR_TOKEN a BuildKit secret, never a build argument"
    kind: build
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    auth: token
    format: raw
    guide: dockerfile
    snippets: [dockerfile.download.token]
    bases:
      - ref: alpine:3 # 2026-09-23
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.download.token
      args:
        MIRROR: "{{.RawBase}}"
      secrets:
        kissmirror_token: env
      run_after: |
        tar tzf /opt/example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
        if grep -rqsF "{{.Token}}" /opt /etc /tmp /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]

  - id: raw-revoked
    title: "curl with a revoked token: -f fails the download, and the mirror says 401"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: full
    auth: revoked
    format: raw
    guide: curl
    snippets: [curl.token]
    script: |
      if sh -e {{.Work}}/snippets/curl.token; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: dockerd-token
    title: "Docker Engine 27.5.1 with a token: docker login on both ports, a pull by a reference that names the instance"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.login]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/docker.login
      docker pull {{.HostPort}}/{{.Image}}
      docker image inspect {{.HostPort}}/{{.Image}} >/dev/null && echo KM-INSPECT-OK
      # The guide's pitfall: dockerd sends no login to a registry mirror,
      # so registry-mirrors meets the closed repo without the token.
      if docker pull {{.BaseImage}}; then echo KM-MIRROR-PULLED; else echo KM-MIRROR-REFUSED; fi
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-INSPECT-OK", "KM-MIRROR-REFUSED", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerd-port-token
    title: "Docker Engine 27.5.1 with a token on the docker repo's own port: daemon.json.port, its login, a pull by reference"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: dockerd
    snippets: [daemon.json.port, docker.login.port]
    place:
      daemon.json.port: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/docker.login.port
      docker pull {{.PortHostPort}}/{{.Image}}
      docker image inspect {{.PortHostPort}}/{{.Image}} >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: containerd-token
    title: "containerd 1.7.25 and ctr with a token: hosts.toml with the Authorization header for the mirror alone"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: containerd
    snippets: [hosts.toml.token]
    place:
      hosts.toml.token: /etc/containerd/certs.d/docker.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
      ctr version | grep -m1 Version
    script: |
      ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest
      ctr image ls -q | grep -qx docker.io/{{.Image}}:latest && echo KM-HUB-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-HUB-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: podman-token
    title: "podman 5.8.7 with a token: podman login to the mirror, registries.conf's mirror for docker.io"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: token
    format: oci
    guide: podman
    snippets: [registries.conf, podman.login]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      sh -e {{.Work}}/snippets/podman.login
      podman pull docker.io/{{.Image}}:latest
      podman image exists docker.io/{{.Image}}:latest && echo KM-IMAGE-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-IMAGE-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: buildx-token
    title: "docker buildx with a token: the builder pulls a docker.io base through the mirror with the host's docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    auth: token
    format: oci
    guide: buildkit
    # The login is dockerd's: over plain HTTP it needs the Docker Engine
    # guide's daemon.json, which the BuildKit guide's pitfall names.
    snippets: [buildkitd.toml, buildx.create, buildkit.login, dockerd/daemon.json]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
      dockerd/daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/buildkit.login
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      docker buildx build --output type=local,dest={{.Work}}/out {{.Work}}/ctx
      test -s {{.Work}}/out/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-BASE-LAYERS-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: kaniko-token
    title: "kaniko 1.28.5 with a token: /kaniko/.docker/config.json for the mirror, then --registry-map"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    auth: token
    format: oci
    guide: kaniko
    snippets: [kaniko.config, kaniko.args]
    script: |
      sh -e {{.Work}}/snippets/kaniko.config
      mkdir -p /workspace
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > /workspace/Dockerfile
      echo hello > /workspace/hello.txt
      cd /workspace
      sh -e {{.Work}}/snippets/kaniko.args
      test -s /km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s /hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: podman-revoked
    title: "podman login with a revoked token: the login fails, and the mirror says 401"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: revoked
    format: oci
    guide: podman
    snippets: [podman.login]
    script: |
      if sh -e {{.Work}}/snippets/podman.login; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: npm-token
    title: "npm 11.19 with a token: ~/.npmrc's _authToken, the npmjs lockfile, npm view and npm audit through the mirror"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: token
    format: npm
    guide: npm
    snippets: [npmrc.token]
    place:
      npmrc.token: /root/.npmrc
    lockfile: true
    script: |
      npm --version
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMApp}} version --cache {{.Work}}/npm-cache --prefer-online)"
      npm audit --cache {{.Work}}/npm-cache && echo KM-AUDIT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-VIEW={{.NPMAppVersion}}", "KM-AUDIT-OK", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: yarn-classic-token
    title: "Yarn 1.22.22 with a token: ~/.npmrc with the registry, the token and always-auth"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: *corepack-env
    auth: token
    format: npm
    guide: yarn
    snippets: [yarn.token]
    setup: |
      corepack enable
      corepack prepare yarn@1.22.22 --activate >/dev/null
    script: |
      yarn --version
      # After corepack has fetched Yarn: the file points every registry
      # request at the mirror.
      cp {{.Work}}/snippets/yarn.token /root/.npmrc
      yarn install --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: yarn-berry-token
    title: "Yarn 4.18.1 with a token: the project's .yarnrc.yml, and npmRegistries with the token in ~/.yarnrc.yml"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0", "YARN_ENABLE_GLOBAL_CACHE=false", "YARN_ENABLE_TELEMETRY=0"]
    auth: token
    format: npm
    guide: yarn-berry
    snippets: [yarnrc.yml, yarnrc.yml.token]
    place:
      yarnrc.yml: /tmp/km/.yarnrc.yml
    setup: |
      corepack enable
      corepack prepare yarn@4.18.1 --activate >/dev/null
    script: |
      yarn --version
      cp {{.Work}}/snippets/yarnrc.yml.token /root/.yarnrc.yml
      yarn install
      yarn node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: pnpm-token
    title: "pnpm 12.6.0 with a token: ~/.npmrc's registry and _authToken"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads pnpm itself from registry.npmjs.org"
    env: *corepack-env
    auth: token
    format: npm
    guide: pnpm
    snippets: [pnpm.npmrc.token]
    setup: |
      corepack enable
      corepack prepare pnpm@12.6.0 --activate >/dev/null
    script: |
      pnpm --version
      cp {{.Work}}/snippets/pnpm.npmrc.token /root/.npmrc
      pnpm install --reporter=append-only --store-dir {{.Work}}/store
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: bun-token
    title: "bun canary with a token, the edge column: ~/.bunfig.toml's registry with its token; never blocking"
    image: oven/bun
    tag: canary
    digest: sha256:dc9c512cd22ab5ff20ff7db32c7b3d19ce212873442d176ef7f43352993d310a
    tier: full
    edge: true
    auth: token
    format: npm
    guide: bun
    snippets: [bunfig.toml.token]
    place:
      bunfig.toml.token: /root/.bunfig.toml
    script: |
      bun --version
      bun install --cache-dir {{.Work}}/bun-cache
      bun -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4

  - id: npm-dockerfile-token
    title: "the npm Dockerfile guide with a token: ~/.npmrc as a BuildKit secret, npm ci from the npmjs lockfile"
    kind: build
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: token
    format: npm
    guide: docker
    snippets: [dockerfile.node.token]
    bases:
      - ref: node:24-slim # 2026-09-25
        digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    build:
      dockerfile: dockerfile.node.token
      args:
        NPM_CONFIG_REGISTRY: "{{.Registry}}"
      secrets:
        # What the npm guide's ~/.npmrc snippet holds.
        npmrc: |
          registry={{.Registry}}
          //{{.HostPort}}/npm/:_authToken={{.Token}}
      context:
        package.json: "{{.PackageJSON}}"
        package-lock.json: "{{.Lockfile}}"
      run_after: |
        node -e "console.log('KM-REQUIRE-OK ' + require('/app/node_modules/{{.NPMApp}}').version)"
        if grep -rqsF "{{.Token}}" /root /app /etc; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]
      fixture:
        tarballs_first_min: 4

  - id: npm-revoked
    title: "npm ci with a revoked token in ~/.npmrc: E401, and the mirror says 401"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: revoked
    format: npm
    guide: npm
    snippets: [npmrc.token]
    place:
      npmrc.token: /root/.npmrc
    lockfile: true
    script: |
      if npm ci --no-fund --cache {{.Work}}/npm-cache; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: apt-debian-token
    title: "Debian 13 with a token: auth.conf.d before the guide's debian.sources rewrite"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: token
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [apt.auth, debian.sources, apt.check]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: &apt-debian-sources |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/apt.auth
      test "$(stat -c %a /etc/apt/auth.conf.d/kissmirror.conf)" = 600 && echo KM-AUTH-PRIVATE
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-AUTH-PRIVATE", "KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-ubuntu-token
    title: "Ubuntu 24.04 with a token: auth.conf.d before the guide's ubuntu.sources rewrite"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    auth: token
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [apt.auth, ubuntu.sources, apt.check]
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
      sh -e snippets/apt.auth
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-dockerfile-debian-token
    title: "docker build with the Dockerfile guide's token variant on Debian 13: the token a BuildKit secret, its auth.conf.d file removed"
    kind: build
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: token
    format: apt
    apt_preset: deb.debian.org
    guide: dockerfile
    snippets: [dockerfile.debian.token]
    bases:
      - ref: debian:13 # 2026-09-25
        digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    build:
      dockerfile: dockerfile.debian.token
      own_args:
        PACKAGES: km-hello
      secrets:
        kissmirror_token: env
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
        test -e /etc/apt/auth.conf.d/kissmirror.conf && echo KM-AUTH-LEFT || echo KM-AUTH-GONE
        if grep -rqsF "{{.Token}}" /etc /var/lib/apt /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-AUTH-GONE", "KM-NO-TOKEN"]
      stdout_absent: ["KM-AUTH-LEFT", "KM-TOKEN-SHIPPED", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-dockerfile-ubuntu-token
    title: "docker build with the Dockerfile guide's token variant on Ubuntu 24.04"
    kind: build
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    auth: token
    format: apt
    apt_preset: archive.ubuntu.com
    guide: dockerfile
    snippets: [dockerfile.ubuntu.token]
    bases:
      - ref: ubuntu:24.04 # 2026-09-25
        digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    build:
      dockerfile: dockerfile.ubuntu.token
      own_args:
        PACKAGES: km-hello
      secrets:
        kissmirror_token: env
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
        test -e /etc/apt/auth.conf.d/kissmirror.conf && echo KM-AUTH-LEFT || echo KM-AUTH-GONE
        if grep -rqsF "{{.Token}}" /etc /var/lib/apt /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-AUTH-GONE", "KM-NO-TOKEN"]
      stdout_absent: ["KM-AUTH-LEFT", "KM-TOKEN-SHIPPED", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-docker-ce-token
    title: "Docker's repository on Debian 13 with a token: the credentials, then the key through the mirror with curl -u"
    image: buildpack-deps
    tag: trixie-curl
    digest: sha256:1fc77c1cf7efed94e9a8311321dd7c3c4e7294d1d2ddabb4f63b8ffbebb79ccf
    auth: token
    format: apt
    apt_preset: download.docker.com
    guide: docker-ce
    snippets: [docker-ce.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/docker-ce.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/docker.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-microsoft-token
    title: "Microsoft's repository on Ubuntu 24.04 with a token"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: packages.microsoft.com
    guide: microsoft
    snippets: [microsoft.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/microsoft.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/microsoft-prod.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/ubuntu/24.04/prod kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-postgresql-token
    title: "PostgreSQL's repository on Debian 12 with a token"
    image: buildpack-deps
    tag: bookworm-curl
    digest: sha256:5135e67ffae6dc97b3d17d6d5b2b64bff157327afb8c8c3a19d0bbb44ee1899d
    auth: token
    format: apt
    apt_preset: apt.postgresql.org
    guide: postgresql
    snippets: [postgresql.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/postgresql.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/pgdg.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-nodesource-token
    title: "NodeSource on Ubuntu 24.04 with a token"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: deb.nodesource.com
    guide: nodesource
    snippets: [nodesource.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/nodesource.sources.token
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/node_22.x nodistro"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-ppa-token
    title: "a Launchpad PPA on Ubuntu 24.04 with a token, the key already in place"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: ppa.launchpadcontent.net
    guide: ppa
    snippets: [ppa.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive, PPA=kmtest/hello, FINGERPRINT=the-row-places-the-key]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
      cp {{.APTKeyFile}} /etc/apt/keyrings/ppa-kmtest-hello.asc
    script: |
      sh -e snippets/ppa.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/ppa-kmtest-hello.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/kmtest/hello/ubuntu kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-revoked
    title: "Debian 13 with a revoked token in auth.conf.d: apt-get fails, and the mirror says 401"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: revoked
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [apt.auth, debian.sources]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: *apt-debian-sources
    script: |
      sh -e snippets/apt.auth
      if sh -e snippets/debian.sources && apt-get install -y --no-install-recommends km-hello; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  # The listener of the /v2/ probe (auth spec §6.3) that serves one oci repo
  # open and one closed: anonymous reads the ghcr repo for the length of
  # each of these rows, and the docker repo stays closed, so the main
  # listener's probe answers 200 without credentials. Each row pulls the
  # open repo first, with no login at all, then logs in and pulls the closed
  # repo. Every client pulls the open repo. dockerd and podman send a login
  # only after a challenge at the probe, so they cannot pull the closed
  # repo here: their guides say to give it a port of its own or to close
  # every oci repo of the listener. The other way round, a probe closed
  # while any oci repo of the listener is, lets them log in but stops them
  # pulling an open repo with no login: dockerd refuses the probe's
  # challenge with "no basic auth credentials", podman answers it with an
  # empty Basic credential, which is an invalid one (§6.1). A client with no
  # credentials must keep pulling what anonymous may read, so the probe
  # stays open while anonymous reads an oci repo of the listener (the fix
  # wave's matrix run, recorded in the plan).

  - id: probe-dockerd
    title: "a mixed listener: Docker Engine 27.5.1 pulls the open repo with no login, not the closed one after docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.login]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      if docker pull {{.HostPort}}/ghcr/{{.Image}}; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/docker.login
      if docker pull {{.HostPort}}/{{.Image}}; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "Login Succeeded", "unauthorized", "KM-NOT-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-PULLED"]

  - id: probe-containerd
    title: "a mixed listener: containerd 1.7.25 pulls the open repo with no header, the closed one with hosts.toml's header"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: containerd
    snippets: [hosts.toml.token]
    place:
      hosts.toml.token: /etc/containerd/certs.d/docker.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
    script: |
      if ctr image pull --plain-http {{.HostPort}}/ghcr/{{.Image}}:latest; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      if ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  - id: probe-podman
    title: "a mixed listener: podman 5.8.7 pulls the open repo with no login, not the closed one after podman login"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: podman
    snippets: [registries.conf, podman.login]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      if podman pull --tls-verify=false {{.HostPort}}/ghcr/{{.Image}}:latest; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/podman.login
      if podman pull docker.io/{{.Image}}:latest; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "Login Succeeded", "unauthorized", "KM-NOT-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-PULLED"]

  - id: probe-buildx
    title: "a mixed listener: docker buildx builds FROM the open repo with no login, FROM the closed one after the builder's docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    auth: token
    probe: mixed
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml, buildx.create, buildkit.login, dockerd/daemon.json]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
      dockerd/daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/open {{.Work}}/ctx
      printf 'FROM {{.HostPort}}/ghcr/{{.BaseImage}}:latest\n' > {{.Work}}/open/Dockerfile
      if docker buildx build --output type=local,dest={{.Work}}/open-out {{.Work}}/open; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/buildkit.login
      printf 'FROM {{.BaseImage}}:latest\n' > {{.Work}}/ctx/Dockerfile
      if docker buildx build --output type=local,dest={{.Work}}/out {{.Work}}/ctx; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  - id: probe-kaniko
    title: "a mixed listener: kaniko 1.28.5 builds FROM the open repo with no config.json, FROM the closed one with it"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    auth: token
    probe: mixed
    format: oci
    guide: kaniko
    snippets: [kaniko.config, kaniko.args]
    script: |
      mkdir -p /open /workspace
      printf 'FROM {{.HostPort}}/ghcr/{{.BaseImage}}:latest\n' > /open/Dockerfile
      if /kaniko/executor --context /open --dockerfile Dockerfile --no-push --insecure-pull; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/kaniko.config
      printf 'FROM {{.BaseImage}}:latest\n' > /workspace/Dockerfile
      cd /workspace
      if sh -e {{.Work}}/snippets/kaniko.args; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  # ---------------------------------------------------------------- rpm (rpm spec §8.2)
  #
  # The rpm rows install from the signed repositories of
  # test/e2e/fixture/rpm/ (gen.sh): km-hello, arch-specific, which prints
  # "KM-RPM-OK <gen> <arch> data=1.0-1" and requires km-data (noarch). Each
  # row has a repo of its own, `repo:` (the row's id by default; the
  # catalogue's names for one row each), whose `rpm_preset:` URL points at the
  # row's family on the rpm fixture, which serves every preset's layout. The
  # guides are therefore rendered for the real host, and a row keeps the
  # image's own repository files (every enabled section: BaseOS, AppStream,
  # extras, updates, CRB), which the guide's snippets rewrite verbatim, so the
  # rewrite itself is under test; the sections the fixture does not install
  # from answer with a repository with no package. A distribution row
  # imports the fixture's key (.RPMKeyFile, which the harness writes) with
  # rpm --import, since the image's files name the distribution's key; a
  # third-party, EPEL or company row removes the image's repository files and
  # imports nothing: dnf fetches the key the guide names, through the
  # mirror. Every row runs twice, in two containers (a build row builds twice
  # with --no-cache): the second must fetch no package file and no
  # repomd.xml from the fixture (rpm_packages_last, rpm_repomd_last), and no
  # index file is fetched twice (rpm_index_repeats_max: spec §4.3). The last
  # line of a run row prints the enabled baseurl=, mirrorlist= and metalink=
  # lines: the real host in them is a section the rewrite left upstream.
  #
  # Template values of the rpm rows, besides .Host, .HostPort and .Work:
  #   .RPMKey .RPMKeyFile .Mirror
  # The digests were taken on 2026-09-26 (fedora:43's is the one gen.sh runs
  # in). rockylinux/rockylinux is the Rocky Enterprise Software
  # Foundation's own image: the library image rockylinux stopped at 9.3. No
  # row needs the network: the Fedora and EPEL images' openh264 sections
  # name Fedora's metalink and are skip_if_unavailable.

  - id: rpm-rocky9
    title: "Rocky Linux 9 — dnf 4, through the catalogue's rocky repo"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    tier: quick
    format: rpm
    rpm_preset: dl.rockylinux.org
    repo: rocky
    guide: rocky
    snippets: [repos.rocky, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-rocky10
    title: "Rocky Linux 10 — dnf 4.20"
    image: rockylinux/rockylinux
    tag: "10"
    digest: sha256:827d37bc128288ccf160ee318bb3cb92d591164cb217e92f8bc61e3982ae1834
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-almalinux9
    title: "AlmaLinux 9 — the commented-out baseurl on repo.almalinux.org"
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: repo.almalinux.org
    repo: almalinux
    guide: almalinux
    snippets: [repos.almalinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.almalinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["repo.almalinux.org", "mirrors.almalinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-almalinux10
    title: "AlmaLinux 10 — CRB enabled beside BaseOS, AppStream and extras"
    image: almalinux
    tag: "10"
    digest: sha256:957738702313e6ee452cdb17bc1431542c467be9a4e2f4da3b8e551b0ebb9677
    format: rpm
    rpm_preset: repo.almalinux.org
    guide: almalinux
    snippets: [repos.almalinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.almalinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["repo.almalinux.org", "mirrors.almalinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 4
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-centos-stream9
    title: "CentOS Stream 9 — metalink only, $stream in the path"
    image: quay.io/centos/centos
    tag: "stream9"
    digest: sha256:0996d37c69b3a8c33042932d415ad7bf5a8122270264e835e5c0153615aef0e4
    format: rpm
    rpm_preset: mirror.stream.centos.org
    repo: centos-stream
    guide: centos-stream
    snippets: [repos.centos-stream, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.centos-stream
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["mirrors.centos.org", "mirror.stream.centos.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-centos-stream10
    title: "CentOS Stream 10"
    image: quay.io/centos/centos
    tag: "stream10"
    digest: sha256:fd6b1e14d330489aac4624aeb6269428163b6fd557cfb572fd1098c73109e84b
    format: rpm
    rpm_preset: mirror.stream.centos.org
    guide: centos-stream
    snippets: [repos.centos-stream, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.centos-stream
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["mirrors.centos.org", "mirror.stream.centos.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-fedora43
    title: "Fedora 43 — dnf5, zstd metadata"
    image: fedora
    tag: "43"
    digest: sha256:a651ddf48ea28a06ed4e1e6519f51c9f47e7a5a138722ade87369b8fbb7e5b42
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1).
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["metalink?repo=fedora-$releasever", "metalink?repo=fedora-43&", "metalink?repo=fedora-debug-", "metalink?repo=fedora-source-", "metalink?repo=updates-", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-fedora44
    title: "Fedora 44 — dnf5 5.4, zstd metadata, through the catalogue's fedora repo"
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    tier: quick
    format: rpm
    rpm_preset: dl.fedoraproject.org
    repo: fedora
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1).
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["metalink?repo=fedora-$releasever", "metalink?repo=fedora-44&", "metalink?repo=fedora-debug-", "metalink?repo=fedora-source-", "metalink?repo=updates-", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-oracle9
    title: "Oracle Linux 9 — the yum$ociregion.$ocidomain baseurl rewritten"
    image: oraclelinux
    tag: "9"
    digest: sha256:b14adaf5e90e551efe477483f8766d662057f4b3e8c12283f25375641223ed53
    format: rpm
    rpm_preset: yum.oracle.com
    repo: oracle
    guide: oracle
    snippets: [repos.oracle, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.oracle
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["yum$ociregion", "yum.oracle.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-ubi9
    title: "Red Hat UBI 9 — cdn-ubi.redhat.com's baseurl, spaces around its ="
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    repo: ubi
    guide: ubi
    snippets: [repos.ubi, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.ubi
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["cdn-ubi.redhat.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-ubi10
    title: "Red Hat UBI 10"
    image: registry.access.redhat.com/ubi10/ubi
    tag: "latest"
    digest: sha256:223f8b83bcaa1159416724627ff2fadbfd2444653756b0c00d9dae1eacccbfbc
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    guide: ubi
    snippets: [repos.ubi, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.ubi
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["cdn-ubi.redhat.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # The image's section names cdn.amazonlinux.com's mirror.list for its
  # release; the guide fetches it through the mirror (rpm_others_min) and
  # writes the guids/<guid>/ path it names. The fixture's primary.xml locates
  # every package at ../../../../blobstore/<sha256>/, as Amazon Linux's does.
  - id: rpm-amazonlinux2023
    title: "Amazon Linux 2023 — mirror.list resolved through the mirror, packages from the blobstore above the repository"
    image: amazonlinux
    tag: "2023"
    digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    format: rpm
    rpm_preset: cdn.amazonlinux.com
    repo: amazonlinux
    guide: amazonlinux
    snippets: [repos.amazonlinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.amazonlinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["https://cdn.amazonlinux.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-arm64
    title: "Rocky Linux 9 on arm64 — the aarch64 repositories, through the same rewrite"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    arch: arm64
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1 aarch64", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # EPEL on Rocky Linux 9: the image's own sections go through the row's
  # repo of Rocky Linux (the rocky guide's snippet), from whose extras the
  # EPEL guide installs epel-release (the fixture's stand-in, signed with the
  # test key, which installs EPEL 9's own repository files and the test key
  # as RPM-GPG-KEY-EPEL-9), then rewrites epel.repo. km-hello is installed
  # from EPEL alone (Rocky Linux's BaseOS lists it too), as dnf's list of
  # installed packages shows; epel-release is stored like any package of
  # Rocky Linux's, and is not counted.
  - id: rpm-epel
    title: "EPEL 9 on Rocky Linux 9 — epel-release from Rocky Linux's extras through the mirror, then the metalink rewritten"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.fedoraproject.org-epel
    repo: epel
    rpm_repos: {epel-rocky: dl.rockylinux.org}
    guide: epel
    snippets: [rocky/repos.rocky, repos.epel]
    snippet_repos: {rocky/repos.rocky: epel-rocky}
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      sh -e snippets/repos.epel
      dnf -y --repo epel install km-hello
      km-hello
      dnf list --installed km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/", "@epel"]
      stdout_absent: ["repo=epel-9&", "dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # The Dockerfile guide, built twice with --no-cache (acceptance criterion
  # 4): the second build fetches no package file from the fixture, and the
  # image names the mirror nowhere, in its repository files or dnf's cache.
  # The key is put in the image, and imported, after the FROM line
  # (after_from), where a user's image has its distribution's own.
  - id: rpm-dockerfile-rocky
    title: "docker build with the Dockerfile guide on Rocky Linux 9, twice with --no-cache (acceptance criterion 4): nothing of the mirror in the image"
    kind: build
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: dockerfile
    snippets: [dockerfile.rocky]
    runs: 2
    bases:
      - ref: rockylinux/rockylinux:9 # 2026-09-26
        digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    build:
      dockerfile: dockerfile.rocky
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-almalinux
    title: "docker build with the Dockerfile guide on AlmaLinux 9, twice with --no-cache"
    kind: build
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: repo.almalinux.org
    guide: dockerfile
    snippets: [dockerfile.almalinux]
    runs: 2
    bases:
      - ref: almalinux:9 # 2026-09-26
        digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    build:
      dockerfile: dockerfile.almalinux
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-fedora
    title: "docker build with the Dockerfile guide on Fedora 44 (dnf5), twice with --no-cache"
    kind: build
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: dockerfile
    snippets: [dockerfile.fedora]
    runs: 2
    bases:
      - ref: fedora:44 # 2026-09-26
        digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    build:
      dockerfile: dockerfile.fedora
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
        # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
        # guide (spec §7, §12): disabled here, before the snippet's own RUN,
        # not in the guide under test, so this build needs no egress to
        # Fedora's infrastructure (step-1 spec §2, §11, final review I1).
        RUN dnf config-manager setopt fedora-cisco-openh264.enabled=0
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-ubi
    title: "docker build with the Dockerfile guide on UBI 9, twice with --no-cache"
    kind: build
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    guide: dockerfile
    snippets: [dockerfile.ubi]
    runs: 2
    bases:
      - ref: registry.access.redhat.com/ubi9/ubi:latest # 2026-09-26
        digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    build:
      dockerfile: dockerfile.ubi
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-amazonlinux
    title: "docker build with the Dockerfile guide on Amazon Linux 2023, twice with --no-cache"
    kind: build
    image: amazonlinux
    tag: "2023"
    digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    format: rpm
    rpm_preset: cdn.amazonlinux.com
    guide: dockerfile
    snippets: [dockerfile.amazonlinux]
    runs: 2
    bases:
      - ref: amazonlinux:2023 # 2026-09-26
        digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    build:
      dockerfile: dockerfile.amazonlinux
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  # The fixture moves to g2 after the first container: km-hello 1.0-2
  # replaces 1.0-1, whose file (and source package) the fixture no longer
  # serves, and repomd.xml names new index files. The second container
  # installs 1.0-2 through a revalidated repomd.xml (ttl 0s), the third
  # installs it again from the store, and every container fetches 1.0-1 and
  # its .src.rpm from the mirror, which only its store can answer after the
  # push.
  - id: rpm-push
    title: "a push between two makecaches (repo ttl 0s): the new release installed and stored, the old one still served"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    rpm_ttl: 0s
    rpm_generation: g2
    guide: rocky
    snippets: [repos.rocky]
    runs: 3
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      arch=$(uname -m)
      curl -fsS -o /tmp/old.rpm "{{.Mirror}}/9/BaseOS/$arch/os/Packages/k/km-hello-1.0-1.$arch.rpm" && rpm -K /tmp/old.rpm && echo KM-OLD-SERVED
      curl -fsS -o /tmp/old.src.rpm "{{.Mirror}}/9/BaseOS/$arch/os/Packages/k/km-hello-1.0-1.src.rpm" && rpm -K /tmp/old.src.rpm && echo KM-SRC-SERVED
    assert:
      stdout_contains: ["KM-RPM-OK", "KM-OLD-SERVED", "KM-SRC-SERVED"]
      last_stdout_contains: ["KM-RPM-OK g2", "data=1.0-1"]
      stdout_absent: ["dl.rockylinux.org", "GPG check FAILED", "Curl error", "NOT OK"]
      fixture:
        rpm_packages_min: 3
        # The third container's install: 1.0-2 was stored by the second.
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 6
        rpm_index_repeats_max: 1

  # repo_gpgcheck=1 (rpm spec §4.2): the rewritten sections verify each
  # repomd.xml against its repomd.xml.asc, fetched through the mirror, with
  # the fixture's key.
  - id: rpm-repo-gpgcheck
    title: "repo_gpgcheck=1 on Rocky Linux 9 — repomd.xml.asc through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      sed -i -e 's/^gpgcheck=1$/gpgcheck=1\nrepo_gpgcheck=1/' -e 's|^gpgkey=.*|gpgkey=file://{{.RPMKeyFile}}|' /etc/yum.repos.d/rocky*.repo
      grep -c '^repo_gpgcheck=1' /etc/yum.repos.d/rocky.repo
      dnf -y install km-hello
      km-hello
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1"]
      stdout_absent: ["GPG signature verification error", "Bad GPG signature", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_signatures_min: 3

  # The five third-party repositories (rpm spec §5.1), one row each, through
  # the catalogue's names: the guide's repository file names the mirror for
  # its baseurl= and its gpgkey=, and dnf fetches the key through the mirror
  # (rpm_others_min) before it verifies the first package. The image's own
  # sections are removed, so that km-hello can only come from the
  # third-party repository. PGDG's file sets repo_gpgcheck=1.
  - id: rpm-docker-ce
    title: "Docker's repository on Fedora 44 (dnf5) — download.docker.com's zstd metadata, the key through the mirror"
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    format: rpm
    rpm_preset: download.docker.com-rpm
    repo: docker-ce-rpm
    guide: docker-ce-rpm
    snippets: [docker-ce-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/docker-ce-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["download.docker.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-microsoft
    title: "Microsoft's repository on UBI 9 — both architectures in one repository, <mirror>/microsoft-rpm/rhel/9/prod"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: packages.microsoft.com-rpm
    repo: microsoft-rpm
    guide: microsoft-rpm
    snippets: [microsoft-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/microsoft-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["packages.microsoft.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-postgresql
    title: "PostgreSQL's repository (PGDG) on Rocky Linux 9 — repo_gpgcheck=1, the key through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: download.postgresql.org
    repo: postgresql-rpm
    guide: postgresql-rpm
    snippets: [postgresql-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/postgresql-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["download.postgresql.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1
        rpm_signatures_min: 1

  - id: rpm-nodesource
    title: "NodeSource's repository on AlmaLinux 9 — pub_<major>.x/nodistro"
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: rpm.nodesource.com
    repo: nodesource-rpm
    guide: nodesource-rpm
    snippets: [nodesource-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/nodesource-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["rpm.nodesource.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-hashicorp
    title: "HashiCorp's repository on Rocky Linux 9"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: rpm.releases.hashicorp.com
    repo: hashicorp
    guide: hashicorp
    snippets: [hashicorp.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/hashicorp.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["rpm.releases.hashicorp.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  # A company repository as its own repo (rpm spec §5.3): no preset, the
  # upstream the fixture's private/ root, with the repository at
  # el9/<arch>/ below it and the key at its root, which the guide fetches
  # through the mirror with curl or wget. The image's own sections are
  # removed, so that the company's is the only one.
  - id: rpm-private
    title: "a company RPM repository as its own repo on Rocky Linux 9 — its section and its key through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: private
    guide: private
    snippets: [repos.private]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      REPO_PATH='el9/$basearch' KEY=RPM-GPG-KEY-kissmirror-test sh -e snippets/repos.private
      cat /etc/yum.repos.d/*.repo
      dnf -y install km-hello
      km-hello
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  # The development release: nightly, never blocking (`tier: edge`). Its tag
  # moves; the digest is bumped with the others. It is Fedora's own image on
  # quay.io. Fedora 45 and later keep the distribution's repository files in
  # /usr/share/dnf5/repos.d/, not /etc/yum.repos.d/ (checked on 2026-09-26),
  # and name development/rawhide//Everything, with two slashes, in the
  # commented-out baseurl.
  - id: rpm-fedora-rawhide
    title: "Fedora Rawhide — the next dnf5"
    image: quay.io/fedora/fedora
    tag: "rawhide"
    digest: sha256:d298ed1458caaa2c32e1070972e1f4c309359e509799c7fa7a54c1469fd4f771
    tier: edge
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1). config-manager writes an
      # override that applies regardless of where the repository file
      # itself lives, so it works before the guide's own copy step too.
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1"]
      stdout_absent: ["metalink?repo=rawhide", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # ---------------------------------------------------------------- maven (maven spec §8.2)
  #
  # The maven rows resolve from the repository tree of
  # test/e2e/fixture/maven/ (gen.sh) through the catalogue's repos, which
  # every row shares, since the guides route Maven's and Gradle's repository
  # ids to them by name: maven-central (the company repository first, pinned
  # to com/acme/*, then Central's layout, ttl 0s), google and gradle-plugins,
  # plus company, the company repository as a repo of its own. A row's
  # artifacts are under groups that end in its family (.MavenGroup,
  # .MavenGoogleGroup, .MavenCompanyGroup), so rows running at the same time
  # still fetch, and count, paths of their own; the fixture's plugins and the
  # stand-ins the checks fetch are shared.
  #
  # The harness writes each row's project in .MavenProject (a build row's
  # context holds it): a POM of packaging pom that binds the fixture's own
  # Maven plugin to package, which compiles and runs the main class with the
  # JDK alone, so that `mvn package` needs no plugin of Maven Central's; and
  # a Gradle build that applies the fixture's Gradle plugin through
  # pluginManagement and whose `build` runs the main class and the plugin's
  # task. The main class prints one line per artifact (KM-MAVEN-OK km-hello
  # 1.0, KM-MAVEN-OK km-data 1.0, ...), the plugin KM-GRADLE-PLUGIN-OK. The
  # rows then run the guide's snippets verbatim: settings.xml in ~/.m2, the
  # init script in ~/.gradle/init.d, the checks as shell. Every row runs
  # twice, in two containers (a build row builds twice with --no-cache): the
  # second must fetch no artifact of the row's family from the fixture.
  # repo.maven.apache.org or plugins.gradle.org in the output is a client
  # that went around the mirror.
  #
  # Template values of the maven rows, besides .Host, .HostPort and .Work:
  #   .Mirror .MavenGroup .MavenGoogleGroup .MavenCompanyGroup .MavenProject
  # The digests were taken on 2026-09-26, the same way as above; Maven 3.9
  # on JDK 17 and Gradle 8 on JDK 17 are the images gen.sh runs in. No row
  # needs the network.

  - id: maven-39-jdk17
    title: "Maven 3.9.16 on JDK 17 — the settings.xml mirrors, mvn package and the guide's check"
    image: maven
    tag: 3.9.16-eclipse-temurin-17
    digest: sha256:f1ab639371711ac150c8e344bff7d39d8161c17a531b5dd653d3fa03af554807
    format: maven
    guide: maven
    snippets: [settings.xml, maven.check]
    place:
      settings.xml: /root/.m2/settings.xml
    runs: 2
    script: &maven-script |
      cd {{.MavenProject}}
      mvn -B package
      cd {{.Work}}
      sh -e snippets/maven.check
    assert: &maven-assert
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "Checksum validation failed", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 4
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  - id: maven-39-jdk21
    title: "Maven 3.9.16 on JDK 21 — the settings.xml mirrors, mvn package and the guide's check"
    image: maven
    tag: 3.9.16-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    tier: quick
    format: maven
    guide: maven
    snippets: [settings.xml, maven.check]
    place:
      settings.xml: /root/.m2/settings.xml
    runs: 2
    script: *maven-script
    assert: *maven-assert

  - id: maven-4
    title: "Maven 4.0.0-rc-5 on JDK 21 — the same settings.xml, and the check's plugin resolved through the group metadata"
    image: maven
    tag: 4.0.0-rc-5-eclipse-temurin-21
    digest: sha256:f37de24d5ee90469bca59ef4b8f35bbc0df5e751e0d850bb375e327d747d5072
    format: maven
    guide: maven
    snippets: [settings.xml, maven.check]
    place:
      settings.xml: /root/.m2/settings.xml
    runs: 2
    script: *maven-script
    assert: *maven-assert

  - id: gradle-8-jdk17
    title: "Gradle 8.14.5 on JDK 17 — the init script, a plugins {} block through gradle-plugins, and the guide's check"
    image: gradle
    tag: 8.14.5-jdk17
    digest: sha256:2f244ddbe9757a6468dc35b42bd2ce0fd8e235ed9dfb96c13058436881f4f2e9
    format: maven
    guide: gradle
    snippets: [init.gradle.kts, gradle.check]
    place:
      init.gradle.kts: /root/.gradle/init.d/kissmirror.init.gradle.kts
    runs: 2
    script: &gradle-script |
      cd {{.MavenProject}}
      gradle -q --no-daemon build
      cd {{.Work}}
      sh -e snippets/gradle.check
    assert: &gradle-assert
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0", "KM-GRADLE-PLUGIN-OK app"]
      stdout_absent: ["FAILURE", "KM-MISSING", "repo.maven.apache.org", "plugins.gradle.org"]
      fixture:
        # km-hello's jar and POM, km-data's jar, POM and Gradle module file.
        maven_artifacts_min: 5
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  - id: gradle-9-jdk21
    title: "Gradle 9.8.0 on JDK 21 — the init script, a plugins {} block through gradle-plugins, and the guide's check"
    image: gradle
    tag: 9.8.0-jdk21
    digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    tier: quick
    format: maven
    guide: gradle
    snippets: [init.gradle.kts, gradle.check]
    place:
      init.gradle.kts: /root/.gradle/init.d/kissmirror.init.gradle.kts
    runs: 2
    script: *gradle-script
    assert: *gradle-assert

  # The settings.gradle.kts form, for teams that keep the configuration in
  # the repository: the snippet is the project's settings file, with the
  # project's name after it, and the build declares no repository of its
  # own.
  - id: gradle-settings
    title: "Gradle 9.8.0 — the guide's settings.gradle.kts in the project, no init script"
    image: gradle
    tag: 9.8.0-jdk21
    digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    format: maven
    guide: gradle
    snippets: [settings.gradle.kts]
    maven_project:
      gradle_repositories: []
    runs: 2
    script: |
      cd {{.MavenProject}}
      { cat {{.Work}}/snippets/settings.gradle.kts; echo 'rootProject.name = "app"'; } > settings.gradle.kts
      gradle -q --no-daemon build
    assert: *gradle-assert

  # A settings plugin, as `gradle init` writes one into settings.gradle.kts
  # (the fixture's stand-in for foojay-resolver-convention 1.0.0): Gradle
  # resolves it while the settings script runs, before settingsEvaluated,
  # so the init script must have routed the Plugin Portal to the mirror in
  # beforeSettings. The stand-in prints a line the real plugin never would.
  - id: gradle-settings-plugin
    title: "Gradle 9.8.0 — a settings plugins {} block as gradle init writes it, through gradle-plugins with the init script"
    image: gradle
    tag: 9.8.0-jdk21
    digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    format: maven
    guide: gradle
    snippets: [init.gradle.kts]
    place:
      init.gradle.kts: /root/.gradle/init.d/kissmirror.init.gradle.kts
    runs: 2
    script: |
      cd {{.MavenProject}}
      cat > settings.gradle.kts <<'KM_SETTINGS'
      plugins {
          // Apply the foojay-resolver plugin to allow automatic download of JDKs
          id("org.gradle.toolchains.foojay-resolver-convention") version "1.0.0"
      }
      rootProject.name = "app"
      KM_SETTINGS
      gradle -q --no-daemon build
    assert:
      stdout_contains: ["KM-SETTINGS-PLUGIN-OK", "KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0", "KM-GRADLE-PLUGIN-OK app"]
      stdout_absent: ["FAILURE", "KM-MISSING", "repo.maven.apache.org", "plugins.gradle.org"]
      fixture:
        maven_artifacts_min: 5
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  - id: maven-google
    title: "Gradle 9.8.0 — a plain build resolving an androidx-style artifact through google(), no Android SDK"
    image: gradle
    tag: 9.8.0-jdk21
    digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    format: maven
    repo: google
    guide: gradle
    snippets: [init.gradle.kts]
    place:
      init.gradle.kts: /root/.gradle/init.d/kissmirror.init.gradle.kts
    maven_project:
      dependencies: ["{{.MavenGoogleGroup}}:km-core:1.0"]
      print: [core]
      gradle_repositories: ["google()"]
      no_plugin: true
    runs: 2
    script: |
      cd {{.MavenProject}}
      gradle -q --no-daemon build
    assert:
      stdout_contains: ["KM-GOOGLE-OK km-core 1.0"]
      stdout_absent: ["FAILURE", "KM-MISSING", "dl.google.com", "maven.google.com"]
      fixture:
        maven_artifacts_min: 2
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  - id: maven-dockerfile
    title: "docker build with the Maven Dockerfile guide, twice with --no-cache (acceptance criterion 5)"
    kind: build
    image: maven
    tag: 3.9-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    format: maven
    guide: dockerfile
    snippets: [dockerfile.maven]
    runs: 2
    bases:
      - ref: maven:3.9-eclipse-temurin-21 # 2026-09-26
        digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    build:
      dockerfile: dockerfile.maven
    assert:
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 4
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  - id: gradle-dockerfile
    title: "docker build with the Gradle Dockerfile guide, twice with --no-cache"
    kind: build
    image: gradle
    tag: jdk21
    digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    format: maven
    guide: dockerfile
    snippets: [dockerfile.gradle]
    runs: 2
    bases:
      - ref: gradle:jdk21 # 2026-09-26, Gradle 9.8.0
        digest: sha256:3bad8c6f194befc7a1a9d4a6452aed83bdbb5a6d6f6752e5b0acbfeec52961b9
    build:
      dockerfile: dockerfile.gradle
    assert:
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0", "KM-GRADLE-PLUGIN-OK"]
      stdout_absent: ["FAILURE", "KM-MISSING", "repo.maven.apache.org", "plugins.gradle.org"]
      fixture:
        maven_artifacts_min: 5
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  # A version published between two builds (acceptance criterion 3): the
  # project asks for km-hello [1.0,), which Maven resolves through
  # maven-metadata.xml. The fixture moves to g2 after the first container,
  # adding 1.1; Central's upstream has a ttl of 0s, so the second container's
  # metadata is revalidated and names 1.1, and the third fetches nothing new.
  - id: maven-push
    title: "a version published between two builds (Central's ttl 0s): the new version resolved through maven-metadata.xml"
    image: maven
    tag: 3.9.16-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    format: maven
    guide: maven
    snippets: [settings.xml]
    place:
      settings.xml: /root/.m2/settings.xml
    maven_generation: g2
    maven_project:
      dependencies: ["{{.MavenGroup}}:km-hello:[1.0,)"]
    runs: 3
    script: |
      cd {{.MavenProject}}
      mvn -B package
    assert:
      stdout_contains: ["KM-MAVEN-OK km-data 1.0", "BUILD SUCCESS"]
      last_stdout_contains: ["KM-MAVEN-OK km-hello 1.1"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 4
        # The third container's build: 1.1 was stored by the second.
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1
        maven_metadata_min: 2

  # The company repository as maven-central's first upstream, pinned to
  # com/acme/* (acceptance criterion 4): the build asks maven-central for a
  # com/acme artifact and a public one, and the harness checks afterwards
  # that Central's layout was never asked for a com/acme path
  # (assertMavenChecks). The private guide's configuration lines are
  # printed, as a reader copies them.
  - id: maven-private
    title: "a com/acme artifact through maven-central's pinned company upstream, and a public one through Central"
    image: maven
    tag: 3.9.16-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    format: maven
    guide: maven
    snippets: [settings.xml, private/repos.private.yaml]
    place:
      settings.xml: /root/.m2/settings.xml
    maven_project:
      dependencies: ["{{.MavenGroup}}:km-hello:1.0", "{{.MavenCompanyGroup}}:km-private:1.0"]
      print: [hello, data, private]
    runs: 2
    script: |
      grep -F "com/acme" snippets/repos.private.yaml && echo KM-PIN-DOCUMENTED
      cd {{.MavenProject}}
      mvn -B package
    assert:
      stdout_contains: ["KM-PIN-DOCUMENTED", "KM-MAVEN-OK km-hello 1.0", "KM-ACME-OK km-private 1.0", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 6
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  # The same through Maven 4, which reads a repository's
  # .meta/prefixes.txt and asks it for no path outside the prefixes listed
  # there. The fixture's Central layout serves one without com/, as Central
  # does: maven-central, with two upstreams and a pin, answers 404 for it
  # (spec §4.2), so Maven 4 asks the repo for the com/acme artifact.
  - id: maven-4-private
    title: "Maven 4.0.0-rc-5 — a com/acme artifact through maven-central's pinned company upstream, past Central's prefixes.txt"
    image: maven
    tag: 4.0.0-rc-5-eclipse-temurin-21
    digest: sha256:f37de24d5ee90469bca59ef4b8f35bbc0df5e751e0d850bb375e327d747d5072
    format: maven
    guide: maven
    snippets: [settings.xml]
    place:
      settings.xml: /root/.m2/settings.xml
    maven_project:
      dependencies: ["{{.MavenGroup}}:km-hello:1.0", "{{.MavenCompanyGroup}}:km-private:1.0"]
      print: [hello, data, private]
    runs: 2
    script: |
      cd {{.MavenProject}}
      mvn -B package
    assert:
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-ACME-OK km-private 1.0", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org", "NOT allowed"]
      fixture:
        maven_artifacts_min: 6
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  # The company repository as a repo of its own (spec §5.3), with a
  # timestamped snapshot: the private guide's settings file adds the repo to
  # every build, snapshots enabled, beside the mirrors of the maven guide's.
  # The snapshot's maven-metadata.xml is revalidated on every build (the
  # repo's ttl is 0s); its timestamped jar is stored once.
  - id: maven-snapshot
    title: "a timestamped snapshot through the company repo, with the private guide's settings.xml"
    image: maven
    tag: 3.9.16-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    format: maven
    repo: company
    guide: private
    snippets: [settings.private.xml]
    place:
      settings.private.xml: /root/.m2/settings.xml
    maven_project:
      dependencies: ["{{.MavenCompanyGroup}}:km-snap:1.0-SNAPSHOT"]
      print: [snap]
    runs: 2
    script: |
      cd {{.MavenProject}}
      mvn -B package
    assert:
      stdout_contains: ["KM-SNAPSHOT-OK km-snap 1.0-SNAPSHOT", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 2
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1
        maven_metadata_min: 2

  # A machine configured for Nexus keeps its settings.xml (spec §5.3): the
  # mirror answers /repository/maven-central/ through maven-central's
  # alias, which the nexus guide's lines configure.
  - id: maven-nexus-alias
    title: "Maven through the Nexus-shaped URL /repository/maven-central/: an existing settings.xml, unchanged"
    image: maven
    tag: 3.9.16-eclipse-temurin-21
    digest: sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320
    format: maven
    guide: nexus
    snippets: [aliases.yaml]
    runs: 2
    setup: |
      mkdir -p /root/.m2
      cat > /root/.m2/settings.xml <<'KM_SETTINGS'
      <settings>
        <mirrors>
          <mirror>
            <id>nexus</id>
            <mirrorOf>*</mirrorOf>
            <url>{{.Host}}/repository/maven-central/</url>
          </mirror>
        </mirrors>
      </settings>
      KM_SETTINGS
    script: |
      grep -F "repository/maven-central" snippets/aliases.yaml && echo KM-ALIAS-DOCUMENTED
      cd {{.MavenProject}}
      mvn -B package
    assert:
      stdout_contains: ["KM-ALIAS-DOCUMENTED", "KM-MAVEN-OK km-hello 1.0", "{{.Host}}/repository/maven-central/", "BUILD SUCCESS"]
      stdout_absent: ["[ERROR]", "BUILD FAILURE", "KM-MISSING", "repo.maven.apache.org"]
      fixture:
        maven_artifacts_min: 4
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1

  # sbt, nightly and never blocking (`tier: edge`). The row runs as the
  # image's default user, root, whose $HOME is /home/sbtuser, where the
  # guide writes ~/.sbt/repositories, while Java's user.home, where sbt
  # looks for it, is /root: the guide's -Dsbt.repository.config is what
  # makes sbt read the file, and this row is what shows it does.
  # With sbt.override.build.repos, sbt resolves Scala and its own build
  # through that file too, and the offline fixture does not carry them: a
  # line naming Maven Central directly follows the guide's lines, after
  # them, so that the row's own artifacts still come from the mirror.
  - id: sbt
    title: "sbt 1.13.0 on JDK 21 — the guide's repositories file with sbt.override.build.repos"
    image: sbtscala/scala-sbt
    tag: eclipse-temurin-21.0.12_8_1.13.0_3.3.8
    digest: sha256:0d5a1d7020da2cfac0b714c54fc6725e2296bdaddea135a1c165d44f8754e2e4
    tier: edge
    network: "sbt resolves Scala and its own build from Maven Central, which the fixture does not carry"
    format: maven
    guide: sbt
    snippets: [repositories]
    runs: 2
    script: |
      . ./snippets/repositories
      echo "  scala-direct: https://repo1.maven.org/maven2/" >> ~/.sbt/repositories
      cd {{.MavenProject}}
      cat > build.sbt <<'KM_SBT'
      scalaVersion := "3.3.8"
      libraryDependencies += "{{.MavenGroup}}" % "km-hello" % "1.0"
      KM_SBT
      sbt -batch "run hello data"
    assert:
      stdout_contains: ["KM-MAVEN-OK km-hello 1.0", "KM-MAVEN-OK km-data 1.0"]
      stdout_absent: ["[error]", "KM-MISSING"]
      fixture:
        maven_artifacts_min: 4
        maven_artifacts_last: 0
        maven_artifact_repeats_max: 1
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

	// Auth is how the row authenticates (auth spec §12.1): "" is the
	// anonymous row of the open instance, as every row was before the auth
	// step; "token" runs against the closed instance, where anonymous reads
	// nothing, with the matrix service account's token; "revoked" runs
	// there with a token of its own, revoked before the row starts, and
	// must fail clearly: its script asserts the client's failure, and the
	// harness the 401 and the auth.failed record the mirror wrote for it.
	// The row's snippets are rendered with the token, as the token creation
	// page renders them, and its container has it in KISSMIRROR_TOKEN, as a
	// CI job has its masked variable.
	Auth string `yaml:"auth"`
	// Probe "mixed" is the listener of auth spec §6.3 that serves some oci
	// repos open and others closed: for the row's run, anonymous may read
	// the ghcr repo while the docker repo stays closed, so the main
	// listener's probe answers 200 without credentials. The row pulls the
	// open repo with no login first, then the closed one with its login,
	// and records what the client does with each. Such a row runs last, on
	// its own.
	Probe string `yaml:"probe"`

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

	// RPMPreset, RPMTTL and RPMGeneration are the rpm rows' counterparts
	// (rpm spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the rpm fixture (fixture.RPMPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	RPMPreset     string `yaml:"rpm_preset"`
	RPMTTL        string `yaml:"rpm_ttl"`
	RPMGeneration string `yaml:"rpm_generation"`
	// RPMRepos are more repos of an rpm row, by name, each with the preset
	// it names, pointed at the row's family like the row's own: a row whose
	// guide installs from a distribution's repositories as well (the EPEL
	// row, whose epel-release comes from Rocky Linux's extras). snippet_repos
	// names the one a snippet is rendered for.
	RPMRepos map[string]string `yaml:"rpm_repos"`
	// MavenGeneration moves the row's family on the maven fixture to that
	// generation after the first run: a new version published (maven spec
	// §8.2, the maven-push row). MavenProject is what the row's project
	// resolves and prints (maven_test.go); a maven row's Repo is the repo
	// its snippets are rendered for, maven-central by default.
	MavenGeneration string        `yaml:"maven_generation"`
	MavenProject    *MavenProject `yaml:"maven_project"`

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
	// Secrets are the BuildKit secrets a token row's build is given, by id,
	// as the snippet's build command names them: "env" is the token itself,
	// --secret id=<id>,env=KISSMIRROR_TOKEN; anything else is a file's body,
	// templated, which the harness writes outside the context and passes as
	// --secret id=<id>,src=<file>.
	Secrets map[string]string `yaml:"secrets"`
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
	// Secrets are the names under which the CI system holds the row's
	// token: a masked variable of GitLab, a secret of GitHub Actions, a
	// Secret text credential's id in Jenkins. The harness expands them
	// where the CI system would.
	Secrets []string `yaml:"secrets"`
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

	// The rpm rows' keys, counted over the row's family on the rpm fixture:
	// rpm_packages_min, rpm_packages_last, rpm_package_repeats_max,
	// rpm_repomd_min, rpm_repomd_last, rpm_index_repeats_max,
	// rpm_signatures_min and rpm_others_min.
	fixture.RPMExpect `yaml:",inline"`

	// The maven rows' keys, counted over the row's family on the maven
	// fixture: maven_artifacts_min, maven_artifacts_last,
	// maven_artifact_repeats_max and maven_metadata_min.
	fixture.MavenExpect `yaml:",inline"`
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
	switch r.Auth {
	case "", "token", "revoked":
	default:
		return fmt.Errorf("auth %q is not token or revoked", r.Auth)
	}
	if r.Auth == "" && (len(r.Build.Secrets) > 0 || len(r.CI.Secrets) > 0) {
		return fmt.Errorf("build.secrets and ci.secrets hold a token: the row needs auth")
	}
	if r.Auth == "revoked" && (r.Runs > 1 || r.StopInternal) {
		return fmt.Errorf("a row with a revoked token runs once, on its own")
	}
	switch {
	case r.Probe == "":
	case r.Probe != "mixed":
		return fmt.Errorf("probe %q is not mixed", r.Probe)
	case r.Auth != "token" || r.Format != "oci":
		return fmt.Errorf("probe: mixed is for oci rows with auth: token")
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
	if r.Format != "rpm" && (r.RPMPreset != "" || r.RPMTTL != "" || r.RPMGeneration != "") {
		return fmt.Errorf("rpm_preset, rpm_ttl and rpm_generation are for rpm rows")
	}
	if r.Format != "rpm" && len(r.RPMRepos) > 0 {
		return fmt.Errorf("rpm_repos is for rpm rows")
	}
	if r.Format == "rpm" {
		return r.normaliseRPM()
	}
	if r.Format != "maven" && (r.MavenGeneration != "" || r.MavenProject != nil) {
		return fmt.Errorf("maven_generation and maven_project are for maven rows")
	}
	if r.Format == "maven" {
		return r.normaliseMaven()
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
	case "rpm":
		return in.rpm
	case "maven":
		return in.maven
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
	req, err := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.token != "" {
		// The closed instance's metrics need a token that reads `*` (auth
		// spec §6.5), which the matrix's is.
		req.Header.Set("Authorization", "Bearer "+in.token)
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
	// PortHostPort is the docker repo's own listener (OCI spec §4.4) as
	// the container reaches it, host:port.
	PortHostPort string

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

	// The rpm rows': the fixture's public key, ASCII-armored (a build row
	// puts it in its context), and where the prelude of a run row puts it;
	// Mirror is the row's repo as for an apt row.
	RPMKey, RPMKeyFile string

	// The maven rows': the groups of the row's family on the maven fixture
	// (fixture.MavenGroup and its Google and company counterparts), and
	// the project's directory in a run row's container; Mirror is the row's
	// repo, as for an apt row.
	MavenGroup, MavenGoogleGroup, MavenCompanyGroup string
	MavenProject                                    string

	// Token is the secret of a row with `auth:` (auth spec §12.1), "" for
	// the others: what a build row's secret file holds.
	Token string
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
		Work:  workDir,
		Token: in.secretFor(r),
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
	if r.Format == "rpm" {
		v.RPMKey, v.RPMKeyFile, v.Mirror = string(fixture.RPMKey()), rpmKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "maven" {
		v.MavenGroup, v.MavenGoogleGroup = fixture.MavenGroup(r.Family), fixture.MavenGoogleGroup(r.Family)
		v.MavenCompanyGroup, v.MavenProject, v.Mirror = fixture.MavenCompanyGroup(r.Family), mavenProjectDir, host+"/"+r.Repo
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
		v.PortHostPort = net.JoinHostPort(hostname, in.repoPort)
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
		snip, err := in.reg.Snippet(env, id, in.dataFor(r, host, in.repoFor(t, r, s)))
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", env, id, err)
		}
		out[s] = snip
	}
	return out
}

// dataFor is what a row's guides are rendered with: the instance as the
// container reaches it and, for a row with `auth:`, its token, as the token
// creation page renders the "with a token" snippets (auth spec §11). The
// anonymous snippets never read it.
func (in *instance) dataFor(r *Row, host string, repo *config.Repo) guides.Data {
	d := guides.DataForHost(host, repo, "docker")
	d.Token = in.secretFor(r)
	return d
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
	case "rpm":
		repo = in.byName[r.snippetRepo(snippet)]
	case "maven":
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
	g, err := in.reg.Render(r.Format, r.GuideEnv, in.dataFor(r, host, in.repoFor(t, r, "")))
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
	if r.Format == "rpm" {
		rpmPrelude(&b)
	}
	if r.Format == "maven" {
		mavenPrelude(t, &b, r, v)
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

Create `test/live/maven_test.go`:

```go
//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The maven case of the live suite (maven spec §9): `mvn dependency:get`
// through maven-central and google, then a fresh container doing it again
// with nothing fetched from the upstreams, and a Gradle build that applies
// a real plugin through gradle-plugins and resolves a dependency from each
// of maven-central and google; and no stored file whose upstream answers
// with a redirect to a host its preset does not list in file_hosts (§5.1:
// Central and Google redirect nothing, the Plugin Portal redirects its
// artifacts to plugins-artifacts.gradle.org and everything else to
// repo.maven.apache.org, and this is where a host that starts redirecting
// elsewhere shows).
//
// The repos are catalogue entries that exist only when a configuration
// lists them, so this case runs the binary with a configuration of its own,
// all listed by their bare names, on ports of its own. The clients are the
// matrix's Maven 3.9 on JDK 21 and Gradle 9 images, configured by the
// guides' own snippets as the instance serves them at /_guides/<repo>/<env>:
// settings.xml in ~/.m2, the init script in ~/.gradle/init.d.

// mavenLiveRepos are the repos of maven spec §5.1, each with its preset.
var mavenLiveRepos = []struct{ repo, preset string }{
	{"maven-central", "repo1.maven.org"},
	{"google", "dl.google.com-maven"},
	{"gradle-plugins", "plugins.gradle.org"},
}

// What the case resolves: a small artifact of Central's (the one the maven
// guide's check fetches), a small jar of Google's, and a Gradle plugin of
// the Portal's whose own dependencies the Portal redirects to Central.
const (
	mavenLiveArtifact = "org.apache.commons:commons-lang3:3.17.0"
	mavenLiveGoogle   = "androidx.annotation:annotation:1.3.0"
	mavenLivePlugin   = "com.github.ben-manes.versions"
	mavenLivePluginV  = "0.52.0"
)

func TestLiveMaven(t *testing.T) {
	requireDocker(t)
	requireMavenHosts(t)
	cfgPath, cfg := mavenConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}

	t.Run("maven", func(t *testing.T) {
		settings := in.servedSnippet(t, "maven-central", "maven", "settings.xml")
		ref := matrixImage(t, "maven-39-jdk21")
		pull(t, "maven", ref)
		// Google's repository is asked for by its usual id, google, which
		// the settings file mirrors to the google repo.
		script := "set -e\nmkdir -p /root/.m2\n" +
			"cat > /root/.m2/settings.xml <<'KM_SETTINGS'\n" + settings + "\nKM_SETTINGS\n" +
			"cd /tmp\n" +
			"mvn -B dependency:get -Dartifact=" + mavenLiveArtifact + "\n" +
			"mvn -B dependency:get -Dartifact=" + mavenLiveGoogle +
			" -DremoteRepositories=google::default::https://maven.google.com/\n" +
			"echo KM-OK\n"
		cold := in.metrics(t)
		out := in.mavenRun(t, ref, script)
		t.Logf("%s", tail(out, 15))
		if fetched := upstreamBytes(in.metrics(t)) - upstreamBytes(cold); fetched == 0 {
			t.Errorf("the cold run fetched nothing from the upstreams: it did not go through the mirror")
		}
		// Warm: a fresh container asks for the same, and every file is in
		// the store; nothing but metadata may come from the upstreams.
		before := in.metrics(t)
		in.mavenRun(t, ref, script)
		after := in.metrics(t)
		if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
			t.Errorf("the warm run pulled %s from the upstreams, and every file was in the store.\nbefore: %v\nafter: %v",
				humanBytes(got), byClass(before), byClass(after))
		}
		if got := hits(after) - hits(before); got < 10 {
			t.Errorf("the warm run produced %.0f hits: it did not go through the mirror", got)
		}
	})

	t.Run("gradle", func(t *testing.T) {
		initScript := in.servedSnippet(t, "maven-central", "gradle", "init.gradle.kts")
		ref := matrixImage(t, "gradle-9-jdk21")
		pull(t, "gradle", ref)
		build := fmt.Sprintf(`plugins {
    java
    id(%q) version %q
}

repositories {
    mavenCentral()
    google()
}

dependencies {
    implementation(%q)
    implementation(%q)
}

tasks.register("kmResolve") {
    val files = configurations.runtimeClasspath
    doLast { files.get().forEach { println("KM-RESOLVED " + it.name) } }
}
`, mavenLivePlugin, mavenLivePluginV, mavenLiveArtifact, mavenLiveGoogle)
		script := "set -e\nmkdir -p /root/.gradle/init.d /tmp/proj\n" +
			"cat > /root/.gradle/init.d/kissmirror.init.gradle.kts <<'KM_INIT'\n" + initScript + "\nKM_INIT\n" +
			"cd /tmp/proj\n" +
			"echo 'rootProject.name = \"live\"' > settings.gradle.kts\n" +
			"cat > build.gradle.kts <<'KM_BUILD'\n" + build + "KM_BUILD\n" +
			"gradle -q --no-daemon kmResolve\n" +
			// The plugin applied adds its task: the plugin resolved.
			"gradle -q --no-daemon tasks --all | grep -q '^dependencyUpdates' && echo KM-PLUGIN-APPLIED\n" +
			"echo KM-OK\n"
		out := in.mavenRun(t, ref, script)
		t.Logf("%s", tail(out, 15))
		for _, want := range []string{"KM-RESOLVED commons-lang3-3.17.0.jar", "KM-RESOLVED annotation-1.3.0.jar", "KM-PLUGIN-APPLIED"} {
			if !strings.Contains(out, want) {
				t.Errorf("the build did not print %q", want)
			}
		}
		for _, bad := range []string{"plugins.gradle.org", "repo.maven.apache.org", "dl.google.com"} {
			if strings.Contains(out, bad) {
				t.Errorf("Gradle named %s: a request went around the mirror", bad)
			}
		}
	})

	for _, r := range mavenLiveRepos {
		t.Run("redirects/"+r.repo, func(t *testing.T) { in.assertMavenRepo(t, cfg.Repo(r.repo)) })
	}
}

// mavenConfig writes the configuration of the maven case: the three
// catalogue repos listed by their bare names (defaults first-run spec
// §2.1), so that the catalogue's definitions are what runs.
func mavenConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range mavenLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	p := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: p})
	if err != nil {
		t.Fatalf("the maven case's configuration: %v", err)
	}
	for _, r := range mavenLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatMaven || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in maven repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return p, cfg
}

// mavenRun runs one script in a fresh container of the image.
func (in *instance) mavenRun(t *testing.T, ref, script string) string {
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
	for _, bad := range []string{"[ERROR]", "Checksum validation failed", "BUILD FAILURE"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("the client said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertMavenRepo checks what the mirror holds for a repo after the cases:
// a file at least, and for every file it stored but maven-metadata.xml, the
// upstream's own answer to that path, asked with redirects not followed. A
// redirect must go to one of the preset's file_hosts (spec §5.1), which
// `kissmirror presets` prints for the egress firewall.
func (in *instance) assertMavenRepo(t *testing.T, repo *config.Repo) {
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
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	up := repo.Upstreams[0]
	var files, redirected int
	for _, o := range res.Objects {
		if path.Base(o.Key) == "maven-metadata.xml" {
			continue
		}
		files++
		u := up.URL + o.Key
		resp, err := noRedirect.Head(u)
		if err != nil {
			t.Errorf("HEAD %s: %v", u, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			continue
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || !slices.Contains(up.FileHosts, loc.Hostname()) {
			t.Errorf("%s redirects (%d to %s) to a host not in the preset's file_hosts %v",
				u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), up.FileHosts)
			continue
		}
		redirected++
	}
	if files == 0 {
		t.Errorf("%s holds no file: nothing went through it (%d objects)", repo.Name, len(res.Objects))
	}
	if len(up.FileHosts) > 0 && redirected == 0 {
		t.Errorf("%s's upstream redirected none of %d files, and its preset lists file_hosts %v", repo.Name, files, up.FileHosts)
	}
	t.Logf("%s: %d objects, %d files, %d redirected to its file_hosts", repo.Name, len(res.Objects), files, redirected)
}

// requireMavenHosts skips the case when the upstreams cannot be reached.
func requireMavenHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.pom",
		"https://dl.google.com/dl/android/maven2/androidx/annotation/annotation/1.3.0/annotation-1.3.0.pom",
		"https://plugins.gradle.org/m2/com/github/ben-manes/versions/com.github.ben-manes.versions.gradle.plugin/0.52.0/com.github.ben-manes.versions.gradle.plugin-0.52.0.pom",
	} {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Maven Central answers 429 to Go's default User-Agent (checked on
		// 2026-09-26); the mirror sends its own, and so does the probe.
		req.Header.Set("User-Agent", "kissmirror-live-test")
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

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-edge e2e-upgrade e2e-live demo e2e-demo crash bench loadgen \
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
	./internal/format/apt:FuzzParseInRelease ./internal/format/apt:FuzzParseIndex \
	./internal/auth:FuzzParseToken ./internal/auth:FuzzValidGrantRepo ./internal/authz:FuzzParseAuthorization
FUZZ_TARGETS += ./internal/format/apk:FuzzAPKIndex ./internal/format/apk:FuzzAPKVerify
FUZZ_TARGETS += ./internal/format/rpm:FuzzRPMRepomd ./internal/format/rpm:FuzzRPMPrimary
FUZZ_TARGETS += ./internal/format/maven:FuzzMavenPath ./internal/format/maven:FuzzMavenChecksum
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

# e2e-upgrade runs the whole matrix against an upgraded instance (auth spec
# acceptance criterion 1): the open instance's data directory is made by the
# format-2 binary first, and every anonymous row must still pass.
e2e-upgrade: build
	KISSMIRROR_E2E_UPGRADE=1 $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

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
# profile to overflow the format's render cache twice over. TOKEN=1 closes
# the anonymous group and sends a service account's Bearer token on every
# request (auth spec §12.1): run it beside a run without, whose figure it must
# stay within 5 % of.
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
SCENARIO ?= raw
WORKING_SET ?= fit
TOKEN ?= 0
bench: build loadgen
	SCENARIO=$(SCENARIO) WORKING_SET=$(WORKING_SET) TOKEN=$(TOKEN) DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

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

Unpack `test/e2e/fixture/maven/` (157 files, the output of `gen.sh` that the tests were run against; run the block, not the script: the committed bytes are what the tests were run against):

```bash
base64 -d <<'ARCHIVE' | tar -xzf - -C test/e2e/fixture/maven/
H4sIAAAAAAAC/+29C4AcR3oe9jdes1gMSBB8gq9b7gHk4rE7XdVd1d27iz0CIEiC2AVwWBAkSN4d
q7urF0PM7uzNzILE0fRDPsmyz5JlW5Z1tuP4IZtO5CS6yx1IkLqHbUXnu0hREitRLMdSIltWHEdy
FMexTlKO/qun5z2zM7OPOTzqB2a7u7peXVVf1f9X1f/XAsmIpbCQz4ZvZa5ki8XFbKGQL2ROzz17
bO7U7KXMlcXxIF+QGTJhVu7H8X7iDVGAXslE4rYdX5Gar6bFrOp97E4czm0YMWEAtFIs4aeYA0nr
JqRzp7duGwYYUvdPvFb/ZitsgyuLme99p9nT2N9LP7AP79RvF/7Qk2oWE6W3Sqfnxp87e/a52ZPj
Z0+PJM1lBJvL8LnTxpZh6JxQI1WTbQzUnHCNDjRm49zp7TuU8xb8t4TXBdDUgRbWjv+JxZBtCP5N
22zEPzUtm2j8D4J8k0Q09CPTlJLbnu2HjEtCqcMChzE70AjR+O+E/+JlQTYE/6wF/4xo/A+EHC6j
SPjUYmYUktAxacSZxXzHsXyXyNByI2Ez7mikaPy3wT9lfP34J2YL/jnX+B8IcSGDiDqeEzm2Q3we
STO0uRtFkem5UWjbpo+1EfHA8UQYSMK467mBCK2A+i73NX9wh+J/Ob+4UfI/ManTLP/jOKTxPwia
/sRbi7mRq7JQzOaXjo5i1Y6OyKUgH2aXFo6Ovnjh2XF39BMzw9PLhfwbMiiNoO+l4tHRy6XS8mQm
syiuyqUJsSyCy3IiX1jInDs7l7GxeWAssc/Jt4rZqu8333xz4k0r9kex2jMvz83OY8BFMZ5dwlpY
CiSGKmYni7HjbD4QpThTXRMbUT6K7by8VQzLjuOxxwl8Hp0ZHhmZXsyHMnex/Nkz8bvpTIOb8rRQ
yK8snwpnKgiZqCFkooKQ6UzFlwohCqVsJIISPiZomc7UuSkvSVnPEJXk1brUMNdXxAKW+wwOrtOZ
2qN6GcpiUMguqwKZOY25mItz8VRxJB9FueySHAlyWblUGlkUpUL2rckRMRJl3yqtFORIJfkjI0v5
0kjpshwpSJEbyS/JielMfbTDmGa5lmeGdceo+/9u/f+mzv9wU/f/g6CQBrZrcW45AVaRbyPnJwJf
WB4zgzC0qUaIxn8n/G/m/I+l8T8QEo5wbUmJIB7xPek7VmQzi8pIhB4+2pHnMNfnoUaKxn8b/G/W
/I9javwPhCzLkxELvFA4liNsISSzfC/waeh6ASGO6VKbB1YoGXVkFGEfwQIZcC8KosD1Iksj6M7A
f1mIXpQlEYqSmEDhvvc0uuHf5k4z/nEM0vi/meZ/KjW/6fMiyYQHOhRkToqiLE+UVB7KrxK/xfLj
KpMq+CrT6Hk6J4qlF5fxW2Q4Q03Kcfgh5YY3nal/N1wXNs7UdKZWCBr/uZ7F/zXI/4RQPf87EIps
E4f3wHdDJoXgTmA7liUC5vg+dwNi6xFSj/8d8N+r+L8G+Z9QR+N/MPJ/IHkopOlEtow8ixBXMjMi
HucyND0ZRmZkCeHpdV6N/zb470n8X4P8T2xb438gFIbc42bAQssMPRTymRe40rYZ5S6XJAxtxzcj
6vg8VBtDI0kpt6JImJI7pud5Wv6/9fEf5BczIliUDaBfLmSvohhUmfdLHvtW/egJ/xanTfs/OHMc
jf9B0Br0P35ty+f+zcN4p353Qax4kTSPRAXk2Im5igJI8mLjdECaE6/RgZas1KuBfFa91XDfIPz3
LvuvSf4nDmVa/2sg5ImQMmEJywtdTkzbdR1XrQn6nmDUYnrft8Z/O/z3LPuvSf4njk01/gdCRFq2
FCGK/2HgMc7xIpCvdzgPhRDUlo4VutTW6/8a/0347032X5P8TxzmaPwPhExpWQGloUf8kBEvDH0s
fItFrqVumRsI3wq4GzHbtH3TdrjLhUsDKiJThJGr9wfeefjvR/WjF/wTxHuz/M+Jxv9ASOt/9KD/
gQiZUAjpaXNDAhWt96Hptu3/N3/+x9H7vwYz/0McNwykDEI/IKFtUZvZMpR2ELgysEw9/6Px3w7/
mz7/Y2v8D4Qc6UvCncgTphuJiIcOc4WMbGlFkYliYRRRl7FAaqRo/Jf6V/1Y6/wPJxr/AyEe+CYl
ZiQY5Q5zgghrKnAp8X2HKsk8sNElYpZwOeEBDX0eep4XuRZxAhro9aHbHf/r0fvoFf82a53/0eP/
zTX/01b/YyPnRbTexy2C//5k/zXK/5Ye/wdDZhRiZ2tyEgnXJWHkh5JyP7BZYPpO4Gv9Dz3+r1nv
Yz3yP9f4HwhZrjAdJfwTadoWRfxTpX4bsMiXpu86ZiiIWhbWSNH471fvYz3yv6XxPxByhac0Pknk
OpEMpXCl7diM+cy3XC49JizqKp1Q6lMe+r4XicgRVHiM+NTjRGgE3Z74Ly6JZTX5Nz5/5ti5+efP
Xqg4qinA8Yr8NFFGLLqtphTSXf+Dt9p/0/gfCK1B/+Nrn/+Np/fjnfol53+ohpEof1TaS6IAot6M
1LejjVEDac5DjQ405qj5KJCChvxm4b/jxMAa7D+Ylt7/NRBCMd/zIuqTKKKx4UeLhWHke7YbmLYX
6vl9jf+e8d9pYmAt9h9Mjf/B4D8SZshCwX3TQt6emq7D3SByA+qG3DE58aVlhg7RSNH4Xw3/q20K
727/n7Xw/3r/32BI7//e6P3fCiSrbf6uIkrvAtd0O/X/Gyr/afufgyHbdnxXmp5FhetGoS8IMW3f
CiPbtELhc40Qjf9e8b+R8h/V+B8IMdf1XEq9iKO85xKXW56gnNg0IlJS6TNi0SC0mEbKnY7/te8E
7Sb/2W3Wf5m2/3dTyX+Veh+pF5KUfxVic4Sl2o7QPrZuom8VZ/FyvlTdJFrKLkqs5cXlmaZxazpT
e1Xx7K9kc+GZlUVfFmbIdKb+MdlX2hh/NbmLzXtTm15U3PGNfKskl2K3WNarPda8XBW5lXgLbOtY
i3Jj/LLmeaVD2azUl0t91puy1FNWcYT/vme1xbnYul23u7R9W2/oHWD/3+tO4LWc/4Ych+7/BzH/
70jHCgR3Hc+Ugek6xJGuY1rEdVyPMj3vr/HfGf897gRey/lvpsb/QIiHEWO+Z1MWUMk8HwdkW0qX
Oi6hEaMOlXYYCqn3+d2J+N8I5b8e8G9bLfafiZ7/uTnlv80W9VbT8Gu/cqZV/QaI//6V/9bC/xPO
TT3/MxCyaSQYZxFTK0CeZXkoCyD3JUyLRjykvh4hNf7Xpfy3Fv6fcEfP/w6GGLFMn5muzS3XdU3i
EDugxA28KLIsW/DQCUNp2nof8O2N/4Vs6fKKn/EV3MWSLCIfJ8KcHK8wVuPLuZWF7FLGnGDKIlD7
t+Plty26QF3wz5Wxv0b5nxGqz38ZCHXW/9kJ22Du5IVj46fOPNtGC6je60P4q3pN2ka5SRQzjaHe
cJ4a/QTeqd/Tq4RSkkW5TU5U2+REpblNLBfyyxIFCVnMLi7n5KJcKsVbBccD5O6LR/OFhfoTaZOt
cBPlJCael7lc/lycznDnT1J6SPEew44+7k581J2a1tnzg62ek2ytEujxzoHK39IU9t5ffK10Bu/V
L9M1bF05TMTl9p3vffB1DHUU5DBsga0p2JaG7bDDgD1viKsCBaelhcxZX+0QNGDHdHYpW5oxYOvY
wYu7MAM7UzCchl2QNuABlW6SiFjOZs6VtxUakFqQpTNiURpw39jB2Vqk86UCSl9TKpq70liuewwY
Qq8XRPFK0YAn0W9TjCX1JqPen8hj1WeXZGFqCPZiClcW48/ai99xXxruhwfQTb4lg5USpnp4rDXR
lriPBaolYWYegn0peDgNj8CjBox2zwFmuiAXssWSuj3TJqkOKa3ydVhyV7MhftwwtoWPpWAkDU/A
qAEHe65ZA7aL5eXcNQMeGZttXy9TBy/uBaySXXAAnkzBU2kYg4MG3NvkW+UH6z3Mz6IAbcDEWK+f
owJO7YTDcCQF42mYgExDi5q/hiW2iA0pv4LR3l8utmwec5ddKmHJSbE4tRfbI0kDBcuABxfFFYmF
HojSS9hB4J3aOlyKG0q76m1xGgYGPAVOGlzw8DvbJIiNZlk95bD87m8X68UUTOGr5gJNinzbiXyI
ze3uWWwW5aXjC8LPyaa4ylDCuAy4KycW/VDsj6tqPzHgUA/NJy7X1tCmATvnswtLQrUIA060pjjb
NtvTnZrHDH7p8Hx+pRDIZ7PqK/bU9xwqdnQ6ns+XiqWCWJ6Tpcv5sHj3Dnh+GE7BCyk4nYZZmEMI
1TKSXbqavyIzs3G+MYRQM0L5ArbSXYv1T79QXwxJoHICz4slzGdx/2w+f2VleapNaXUIeOHaslzb
y3KSq4c92Pr2hMjl5rMlObUHZrBUzikofzKNA+DTe2DegIfGOtQr+n1R+b2YhmPwND69PAyX4JUU
vKqA8JoB+1uSKn96GRvPVsrwJze/DBPvr7Zp3KuUxxB8GhFxem78ufPHnpk9OX5u9sXnTp1RasOG
AelTS9ilnlDDkiymAJvYgZ6+IgWBAY+v7hV7sbJn7Ewfx57FgEkcLrbjFUc7/DuNT4/h1VCuh94D
40t4Y+C4CPFrgN34F/vhxOs0bMV/AI8evgEpA+bwstuAvfcc+QDuBbgBD26Fl2ox3BX73QMpuAdH
lr17jmFMM0lMT8Raysh5HTr8TRi6Do+1JLxnWDWcxPuTife7Dh/6AD6uktq/pT6pcph7MMyxapgD
SZjdX4ZDGAq53utgtwRB7uc4KJ3pE/BMfD0Jz6ovxLw/h78zcBbOJ3cX8O4lDPUp+Az6GMa718GH
EPatpua9s0XNu4nR7Bz0oYZgh1dlPBtjaWY9ayQ2gBFdLc+NH/u9KmfZOcTdDSFGjDacZufADzaW
rLEK59k5kscbIvkBozsn2hhXMy9ao68bfXOmFSX+Ifw3i833ktZQucnl/4Z1gv73/zDm6PX/gZDj
2p7koSltlwvmhJbrOkx6YSgD4VlUn/uu8b8m/NevE/S//4c5tsb/QMijthfYnIYOJ54XceLywA1Y
4DhRqEyA+HZo+SzQ+380/nvGf7MtgK76/zZpmf+39PrfQEjr//eo/98sBHbc6tQeGx0tApQxo20B
aLqd+v/1yn/6/M9B8X+miIgnSOB4pu3SUB0C44mIRZYdudTXfJ/G/5rwv175j2v8D4SCiJkkpL5r
Rr4lHcsOrEhKiU9CRkIG1LHtQNra/rvGv8L/mjRCuuGfmXYT/inhXOP/ZpL/Oup/bJJc1HocVEVQ
6vFEqDZyldYU2QT896AR0j//T7me/x0MYVfr+KbnST+wQmb6vkVDwZVNIOk6odB2f/T43wX/3TVC
+uf/LZNo/A+EbBp4puOyePk38DmVFhG+aVIRWsyKiO8L2/c8vQ58m1Ii0K++zSnZOb/6Ks+a8U9s
0rT+Y3F2y5//0KljrRRqP0V+E/D/ev2nU1V1FHj6qOA1rg7FJrkGvzoUJ7Msl0JsKFlZEaWqTteq
sljPcmLsu29ZsRd5rzFXdc9xxvU617r6/x6tAfQt/1kOveX5v1uk/xeeUAd+etRitkcj6UQ+lWbo
RC4Lo8h1NYek8d8Z/71ZA+hb/rMc5AA1/geB/9ClLo+kb8ogcC0uI8Elin0kFB5xmDoY3DU916Ya
KXfW/M9ammmn1aGu6z92k/0v6ji2Xv8dCG34+s9A5CK9OnSL4D+WEPrn/02bEo3/QVBgydAMQixv
GXmmG0nTDAPKLHUCK9fn/unxf534VxJC//y/yRyN/4GQ54aR5UvhR9x2RCA8GnjCJcxzsd68yHZI
4JiMaPtfty/+1Tx5ecpcgX0xAb26jisbClbGmiBOeY6g5jhedmyx9bUW+b/F/i8liiXQ+B8AdbY+
tRW2wZXFNpa/Tv7a6JQ6F0797sMfempoGhOlt0qn58bnjl08GZvzaHg5Um43I2O1hQe19BOOZ5cO
Dq9mkGBri82IauYaAzVnr0YHOmS2Yl5AmcZ4E68/ovHfD/67rgKs4fxHNeJo/A+AiG97NsMemPqW
cC3iUxr4IvB8X5AoIHrfh8Z/V/x3WwVYw/mPnGv8D4RCblrU5sLzHEkiz1Fnv1JOPCvgzA+IaxLu
kkjqfkDjvy3+e9kF1lX/n/LW8581/gdCev9XD/u/lEHhJNIEBKstbtRA0nFbVxk8Wulf023Q/2+K
/Gdp/b+BkOMIPwoDN6BMSN9jPpXEDRwiI+F4hOr9Xxr/XfG/CfKfY2r8D4S8gEkaEF+YIQ0dJsIg
8jwZ+kLtAPNs3/ZNl1lM9wN3MP7Xewxk1/Ufp9n+m2lSvf/rppL/2u7/2mi5qHVbV0VQ6nFbVxu5
Siv9bwL++zsGcg3nvzNTr/8OhIIoCAmLIkkIjYTEG1cyzwlkwJkwOdcjpB7/13sM5BrOf+dM438g
JLjroMTv2MJ1aCgs3wpZaAeu7eJ/2yWUyci1ubYDeEfgP0Z6pnL2SRn3NQ3aihEQa0JNB3R4Ox6/
bdgXtjr+ia2UvRrxzwnV8v9AaEPOf1TH1VS9lttQo+d/9ts/ePSfpADUb1+r53LLUQNLz8tRcYiY
Q18Si3KmQ2OczsRv17eCkuSuVQm+jRhUXoBKANRRGOqY247LRS2rRQt5kTtXkJjHmVo8mGDNWfnK
FvM5JcqclyK3OBOJXFFOZxodY29Ll2Uhi07Hrz0jI7GSK82UCivKa+uL8uLZG/mKMKXuawr/mPzM
giyVM1J1ri+48xKTvyqLagWqujg1IpbCkWypOHLu7NxI6TKW2sLleK0qyC9F2QWshXCkIJfzxWwp
X8jKYmtlJFLjZ1eyBVlMjq6rfHCzc8V74+GhMx2ODS1X6XOyNIdfikXSGKgSl+KUVsSCnFFnj01n
qo/VtMrHFGbjUPOlAlbAwrWZZVkYz8VnkamybuejEr58iGX9m/xSIMdVBEVZVM1iOtPqpxIai1SK
cF5EMqnYOoeKn2VRQKyUsI1VnOodZ8o4U5UwX0kvdpkuXVuWcdlJRNByUU4IiTVXmDhfqa9r5SMe
q8HiAJW6CpsqKZyZlmG2pM5LTLJafaxvRpkZtUJaydsq2V3Ml+T5upbTkGtVVxNYYrmJ2WyxNNCc
VVp+a35U05koH6m3eTmqc6nNolTA1tCyY1hVK32ksfkfHe294kdHwnIXMn5V5Fbk0dH9bxfa+3xn
NNOQenMdtmSisR7bJJQsbE+U40r6gfooG5OsdkttE6qroNGZ/W9XPL9T676rJZppW6SV+lQRFxu+
tOpcc1Xu+VxPCMOGoXzWB42yMheO16Cb+KtzriWfaZN+g2Oly89U+vzyXbHFIkwm3kyQDNE39xnL
j3UO1I6R+YVvvflPX98NoH6HugVNxoym05X/Qp+nK+9sPF15fy9JYshcfsGAA7MdmPsMvlabSzKz
+YWpnfUHL1fasAF7252duxfuTVWPVt7T7MGAVLZ4HB2uxHl/JQUPGTDRKQ8qpycrY9bJtwIZd1dD
8LABU1cWJ0fGn6lk5miV15qs56MmqxzSSLY4UukVh7ElPKoK97FOp/cOwccMMCbV1zyRhlH4uAHb
i8u5LH70U+0CvNrqpk6YPpCGJ+GpDTiSeEgduLwVRSZ1EPNhFesRA14bW/VE1j5c2p61PQGZFJhp
IEAN+HgPzcSAbdmlKB+fJF2L78RlUZjHgkfgy7hkbfyS5fxiCrgB4yrapNPKlDst7E+Q/4trPHMs
qcnzKnyxlAIXv75NkEqNZxIetBJuGByYVBU9ZcDpjSutGHFH0zADn0AQtA4/2O7LodSIk1EjTnym
9DGVk+NxTlb7hkrmp5rj6JSTZ9Lq+FUDhmsdeAXYTWk0jwcxsJ9Pq2OYDdhVN4obcKSX8IlvbCyz
MJeCM2k4C+eSxtIlqAF3F8qM/rFqf/KFsX4Sne2r7STHjvfiv4gtCCvsPMyn4EIaXoSLWBz9BMay
RBGn9l1jYwd7q3HV37ycVqc4Yz8Z8yZno6Y+os25ydWu9zy8loZPqVOTd2P6tXIzwB7r8PkVL3Vf
UHGKD1V/XfU1wgB3bI39SHzestdz6SVO1b5+GHyQaYgAe5dh/Kg5rHyUmgy4b+xguz53KxxQvfsb
CmpXOhyTXnOpJhMf2I5t8tHVRqLGc9OPN8FzuksBn2/sJq7Fx6Z3PAh+R1GW4i51bKynEVod875j
IQnzVFLb3QJhIytLhJjg7vmSCK7MieU4AynARnNvm1ENa6FaaMWmY9/TFXam85Hvf2wY/jj8iRT8
gGpWf/J2OKL8Bw14rpEVUZxGN27k1UmU10tyKX74VHnnrTEEf8qAe8rTH5iXEWMy/jcEfxrZFJVG
0mGGI8ZIVMgvqhBfQMZEvWo9Ef1Hez8R/cf6OhF9KD4RPYcA26IYTqgd/71FDSTxFUdG9LMU3+fx
h5xjzM5XTlBfhrYnqH8WKieMP4x/C1BMvI4mh5LvOHT4q5Cq+R2OXfdjpAfQpQQrLVF/BVI/0xT1
Qfx7Fe+3KK/G34Gd+A/g99Hr7p+H3epyHe75Iuz+EB68tHffe/DIN5Tb3sevw8js4a/v+Juw8/DX
Uz8F96n36s0HmAFQ3tD5b+DLHfRd2L53bE6lfXgrPbyNHjm8nX6gpIEbML4Ftn8N9l7auteav7Tt
yPyZ8a/zbVv59vu337/tb8Gb4/dvp5M7PgR26UNwLpVD79uBwd8DD+ObNt6DpydTeHcCf8/tS92A
01thckgltW/oOnzyfXhJXV/F6wfqvPU4wXdh3+SQyq16FX4AlwH2Db0H2W98frvx7kc//CUsj5+G
X4V/jl3tlricjse1NQH3QAYeQf7vAFD8a6E7g08ChyyyVV8AF0NNwc/CNIb9BIY+Cr+O9f7v8N13
4VisJnsKhu/Z+Ydwfwre2rPrWAr2fgTjsCMFQ+iAT/gXmy18BJ9WLvWO8ZUBXv3vwv2/h/X7uaT5
PIg9/Ntxs/oj8E7cTrbBH0X3z8d/fyj++8Px3z8DfxbK583/CPw5+PObdt5840nsh9tNdDcGbp7q
rtHLq018935+vD/U7/nxnx9ax/nxXxpa0/nxjzVE8q+GukrZjVE1y9k1emJnP1J3/cnxD2Bv8u0H
9JLfoNb/qpuE+t//w5lj6fW/QRAlIiSu6USBbfuW7/gRpcwMiW9xn7uh3ver8b9m/Fc2CfW//4c7
tsb/QMjihDPPJMyyaSAsXzIrYtThLIpsj0tbWA7xvCDSSNH47wf/9XrhXfW/GW/Z/6P1/wZDWv+7
P/3vgW3wqel/lyOrxKD1wjXdGv3/euQ/Tqju/wdBHvGR75Oubbvc5hb1XcocP7Q8z/IDR2j7vxr/
a8b/euQ/rvE/EGLUlNwRQWgHInRcy2TE9RzKXTNAcTBgrmCBZ1N9/ofG/7W1HgLf/fx3p/n8V2pq
+983lfzXTf97U+Sidvrg/amDa23wgeB/dX3w/vl/izN9/vNAKPSR5zdD3wwsZpmR6TIiXMvilFkC
uQLN/+vxvxf8r6oP3j//b5tU438w8r8bUFsSysPI9h2HeZa0Ik6CyI64IIFNrSCIqKPtQNyx+F+7
3ade8W/xpvUfwm2u139uXv4/aSAJA13TxY4fe9PHLodsVWBeriovN58J3qPsEOs21rTDM9W83obG
mwaO//7sPq2Z/ycOsbT974GQFXnUDjwSeS7hkjMvwsIn0nJpyIRHQ40Qjf+12n1aM/9PHMvU+B8M
/+8Ii1u2JX3uU9N0UfbyiBk5VuiZIvIIIYETUuFrpNyeRNTWF9UFVI7yLOXzueCyQPxPRPn8G+La
eKKXVBgP8kvYIahNIY3nfo7HkXQ+CqTb/i/bbpr/Z5SwW53/TzrWckFlaqWa6Vyq66yGTeX/7/j9
X/3US8f1j/VVcMftY6Sc//bbxxCW349dY00mQRLRrCa+1WxGrVbIDSXZLBE2lVurJLhqESnhsDE7
dc9xju+EjW8b2/+3lw/7lv8Y5VT3/wPp/10vcn3P9AnzPde3hUnN0BXIgSutIM49zSFp/q8P/LeV
D/uW/xh1HI3/geA/tJgfMtMLPIe5lHhWyEUkQuwAPM8npusJTiPb0ec/3qa0vibX2xJRN/xzs2n9
x3KYZd55+P9+1P+693/dxHJR6/axRArocftYe5nh9to+tuH4byMC9M3/28iF2hr/gyDf4zxgoeua
lETC5ZKQgJluYAruEsvT+7/0+N8n/ltFgL75f9u0mMb/QMg2iQyYHTgWFcwjZkgcahNLMmnbFud2
4HHmE73/63alXptppjxR0Nx4y5J//WEf/fP/DBmmpv2fVJ//NSDakPM/HoI6y2blpjRe2UTQGOqr
0W/9+HFQNugA5lcJ1fewtFzIL0uUAmSx0Wb7eGwG7GiHsx2SJOZlqYQ8efFcnPpNbrH88c6BEhQ3
hrV/+/Uv5LYDqB/tGraxKJpMlx9bn+nyenPhiZXgrfkVDHR/2QZnNp85V8guleZLBSkWp3bBXXB3
Cvak4R7Ya8CTdf2UWM5mVDpZkct+Lq7nasYNuEtZx83nS4mZfwOsxGBq58CJ12eSBax8ARO/T1k2
fCCNlfSQAZk+wxuQwlycEYudbdkCPJyGR+DRDbAfPoyN4mMpGEnDEzBqwL1tShMztKyeckudjKIP
w344kIIn0/AUjCUmkXttJwZsF8vLuWsGHB6b7a2eYpu8hzAzTd4rEXa0nXt/O3vJFxut9863eplt
m850r7lV5nwbzOHe24SUzlZxbWUdnKfAUdXt3g5WcSexzZ6eG58/eeHCqTPPzY+fm33xuVNnxs+e
bmOo9mjvhmo/0Zeh2v2xodqDiKOtVcOzyj5nG8OzR6BiHfZu/IvNO/FqJYZnH/wypA7fgN0G3IB7
DfhAGe68Do/VApct0e6FB+DePccwgvEkgieSCHYeOvxNuOs6fLw1vW0wAcqgaQbM+EriTngI31r4
82AKymZMp2EGnt40M6YPNQQ7vOp43RhL84hdI7E543fvllDvM/q1hMqNdVhCDYw1WUJ9vCGSnzS6
j96NcTWP3zX6ZWMto3m9SVQfG++PpbQUpOW/9cp/q2kGrEH/l2j7H4MhV2Dd+IKaxLUdyUOT0ZC6
Ng8CYnLH0fs/NP57w/8qmgH96/9alqXxPxByuOUw3xfSoZI4NrFMlzFbmrbrceqF1GZmwB1XaqRo
/HfEf8ed/z3hn5gI9ub5X6L1fwZCev//Wvf/d9zM0mVbem+79nFI1bZeNd0y/f8Gy3/a/tuASNiE
B5Z0iYh8K3K5TWRIHBYwYgdEcG33UeO/N/xvsPzHNP4HM/8jPSLtyHZMR5qmH0qHc9txOfNDL+Qu
8QNhSxZo+e9Ox/86jEF1w7/t2E34J9TU9t9uKvmv9/3/65WL9K79WwT/PRuD6p//J5xp+28DIRYJ
rJuQSN/HYpc47gehLwNmOrblWlTv+9Xjf0f892oMqn/+X3XJGv+DIMdiKG4xh0cuDV2Tu5S7UvUD
IgwkY1HoWT7jQvP/tzf+67YQSSozp+eePTZ3avZS5sriuIK7kv4r97HM32XHf3/4txhttv9GmV7/
GQh13me+FbbBlcU2O/9/dObvCrWfUP124Q89xUNC6a3S6bnxuWMXT8ZbQZPmMoLNZXi1/XFbW3Y1
VlNtDNScbo0ONOaissNN7c1USlX68NLNwH/vtmDXYP8VhyWN/0EQMvyuLxknzLFN33cty7E5k7YZ
EB5Q6miEaPx3wH/PtmD75//VmcAa/wPBv5QydNzIM5kVmcK1mSOZOgjOt9UeDc+xIioYNzVSNP7r
8L+YD1dyvQqFXfBvmZy1jP+OrfE/CHp7eGRkNMoXFkUp2fk0OjkySibI6BH1JsgvLueX5FIJXd+O
p85H49l95alJpxbbzUSl3cSB0W+5mSjPSeOpvLhan5ZZcRWlUiHrr5RkUSVXTiFZX8BaKq0o59Fk
GWB05B0M9E45lwWpZuuPXysHKwcp39cl5E4Qe4JhuCTUVVHIKjVLfPdqnP7byVLCqDqkQoUQy9mT
ZV3iYpLFlkwmriMNmQ0wNwv5gsrOaC7rFwTeHmnrs2aAdMJfWQpz2aUFFUi+VZKFJZHrECqJU1by
hiFwQO7geaUoFmTZy1Uxjp80mnh7p/pJUTYXf82rqsQqH9803I8eGRldKeQ6vClmP6cCUctWD5cF
I1T5NLmMfCcMQ1+GJHIcLuzAD0yH0MDjru3ZkeswHHi8iFFXEN90pe+akRcIEXIzdPGfE/keFyyi
OCYpk5RuJKhPwsCOfE7DwEe+1XZ8P3I9JpnDQ+b4Lg8sX0Smx0fLuaGMq9xYrmOGghBpc99lPAhN
xe8SQl1uCWXwQjpcuj73LMklt3yK+ZLcF54VSGYxmsRGVFy9jpsqDApKcZAurLZqmZ8arquZlvZY
WFkqZRfl7dYmk8/S7fKmb5f491PD7+itoZr/iwf2HqeA+l//NW1br/8MhCKX+owi1FlIHcvyTM/0
pRlSM3Q8abla/0/jfxX89zYFtIb5H040/gdCnlr8JdQxPeoS6Xg+J4EnKHYKwmdh5Joe425A9Pqv
xn89/rto/PWFf0KI07L+62j8D4TuVP2/J8bHR8L8Z5bypc8U5GL+qpwcWV7xc9niZRmOv5ktXR5P
LNpUdjyNjI+vTXGwwxRZx22yCcxWUxvUSoOavu/9/+au/zM9/z8QslzTtGzmRIz7to9MoBc6lFjE
tB0rcj2t/6fx3wn/m7r+TzX+B0KMC8dybZs7IWNuKCzimFKaLMQuIDADxw0l8TxLzwPd2fhfh/Zf
D/p/nDfjX20J0Pi/ieS/jvp/GyzetNX+60f3T2v+DQb/vbP/a1n/YXr/72DIpdwPgjCKmOP4boAj
v0cZweqSphsGlt7/q8f/Dvjvmf1fC//v6P2/gyHuExpSj3FiUVfaYei50o98Pwy5EL5wiGfagvj6
/M87Fv+XZS6Xr0wAxA/9agB21/9r2f/L9f6PwdAa9P8e/M3hg/vwTv3SEGvexc2ijQJg7L5xGoDN
KdfoQFM+6lUA83i9rJG+8fjvVQRYA/9vUW3/ayBkup7nmj73I+oEdsh9F8vexlGfSRERYmuEaPx3
xH+PIsAa+H/b0fgfCDHTI5yb3KGWF9jc55wKVxAhbdt1Q8+jIaFWQHU/oPHfFv+U8XXjn5it+z9t
jf+BkEe58CMRWZZl2rYVOLaqD8Yjzw4sE/HvR17EIyuwTdtyXGL5gWBR4Ac8sq2QaL3gOxX/fewA
7bb/U5mZa5b/uV7/Hwjp8x82bxtnDJZbaB9nnEyi+5mVlQXTmjpodbm133KJA3VfA+66lNuYlbrn
OLd6G+qA+//NnP+x9fnvg+H/GHeCMHAojyLH96yI0ihkJGSebSPn52qEaPx3xP/mzf8wovE/ECKm
44V2aLu273vUtqnj+5xLlzCLeJ4pQyEsIkMt52n8t8X/Zs3/cI3/weCf09DxLTuISECoY/muYwsi
LSJMwoVpWb5jucR3fId6RERW6NrUsqQrXDOirmQaQXcG/tezAbz7/m+nGf9U4//mmv/ZyP3fq86L
6A3gtwj+N1H/k5oO1fbfB0KWE5gRce2AcM7wP3EIt1Ai4wEPHWZrvl+P/53wv4n6nyiVavwPhPzA
l1zQgIXUFWbEGBfctKMwIJ5JItviFo+Ea+kjFDT+2+C/F+l/LfI/obbG/0DI5sznNPACFPm540Yu
NT0ShE7oWp5DTYlCv4d9QEgJj+xQEoebFg9cKd1QcFuvD9z++F/KF1cWK/N/8cMA9D8cm2r8D4LW
oP/xmWcyP92k/xE3izb6H7H7xul/NKdcowNN+dD6H5uN/w3c/2VSp9X+k9b/uqnm//T+r/7nOWOw
aDt+mm6D/n/A6z+Wtv98c/X/G7n+s2q/qNd/Bkp1wC9P9DTVaVmjOjm2ZTm3ggNSzAt291bjErvu
/2+W/yxC+a0u/5U7Vs3/3Yb8X7J+3aGD646MtbCECKRbUSWg/MHFbtoAia3t9sWj1QI2kTap02/Y
HND3+r9FHMu+Lfr/Osb65qz/wBO2ZXNGPDs0HRn50rcDFnoOZZHtW/rcD43/NeG/fnNA3+v/FiWm
xv9AyCJBEHgWD0LiMOZz17GCiAem50e2FI7HBedCuNr+wx0z/9Nzj9DzlFA3/DNCm+Z/bG5q/e9b
bv5ns+QiPSV0i+C/w5bg/vf/MqrtPwyGHOITYUW+5fomo8zioWk5xCUBd2VILKFHSD3+947/9luC
+9//y2xL438g5HPqMyalJUlELSuSjDlhYAUusQij6nBgznxCtR34Owb/yZRtpnlatrIFqMGxp62A
XfDPKSNN+EcGQO//Gwh13v+3E7bB3MkLx8ZPnXm2zS7Aeq8P4a/qtaF9FDONod5wnhr9BN6pn7NK
qLbDz3IhvyxRQpDF7OJyTi7KpVK8QjQeIJNePNoUJlnsqAxaz6sozsXRD3f+ErURMV5a6ujj7sRH
HWI6e36w1XOSrVUCPd45UPlbmsLe+4uvlc7gvfpluoatK4eJuNy+870Pvo6hjoIchi2wNQXb0rAd
dhiw5w1xVaD8s7SQOeurBRQDdkxnl7KlGQO2jh28uAszsDMFw2nYBWkDHlDpJomI5WzmXHnVxYDU
giydEYvSgPvGDs7WIp0vFVCImlLR3JXGct1jwBB6vSCKV4oGPIl+m2IsqTcZ9f5EHqs+uyQLU0Ow
F1O4shh/1l78jvvScD88gG7yLRmslDDVw2OtibbEfSxQLQkz8xDsS8HDaXgEHjVgtHsOMNMFuZAt
ltTtmTZJdUhpla/DkruaDfHjhrEtfCwFI2l4AkYNONhzzRqwXSwv564Z8MjYbPt6mTp4cS9gleyC
A/BkCp5KwxgcNODeJt8qP1jvYX4W5WADJsZ6/RwVcGonHIYjKRhPwwRkGlrU/DUssUVsSPkVjPb+
crFl85i77FIJS06Kxam92B5JGihYBjy4KK5ILPRAlF7Kli7jnVoxLsUNpV31tjgNAwOeAicNLnj4
nW0SxEazrJ5yWH73t4v1Ygqm8FVzgSZFvu1EPsTmdvcsNoszK4u+LFwQfk42xVWGEsZlwF05seiH
Yn9cVfuJAYd6aD5xubaGNg3YOZ9dWBKqRRhwojXF2bbZnu7UPGbwS4fn8yuFQD6bVV+xp77nULGj
0/F8vlQsFcTynCxdzofFu3fA88NwCl5Iwek0zMIcQqiWkezS1fwVmZmN840hhJrqyRewle5arH/6
hfpiSAKVE3heLGE+i/tn8/krK8tTbUqrQ8AL15bl2l6Wk1w97MHWtydELjefLcmpPTCDpXJOQfmT
aRz3nt4D8wY8NNahXtHvi8rvxTQcg6fx6eVhuASvpOBVBYTXDNjfklT508vYeLZShj+5+WWYeH+1
TeNepTyG4NOIiNNz48+dP/bM7Mnxc7MvPncq1hcwDEifWsIu9YQalmQxBdjEDvT0FSkIDHh8da/Y
i5U9Y2f6OPYsBkzicLEdrzja4d9pfHoMr4ZyPfQeGF/CGwPHRYhfA+zGv9gPJ16nYSv+A3j08A1I
GTCHl90G7L3nyAdwL8ANeHArvFSL4a7Y7x5IwT04suzdcwxjmklieiLWUkCG69Dhb8LQdXisJeE9
w6rhJN6fTLzfdfjQB/BxldT+LfVJlcPcg2GOVcMcSMLs/jIcwlDI7F4HuyUIcj/HQelMnIBn4utJ
eFZ9Ieb9OfydgbNwPrm7gHcvYahPwWfQxzDevQ4+hLBvNT2PnS16Hk38ZeegDzUEO7wqv9kYSzPH
WSOxdv5ztaw2fuO/rzKUnUPc3RDiQaMNg9k58IMNgZ8xVmE4O0fyeEMk14zuDGhjXM0saI2+avTN
kFZ0d4bw3wlstef0vp2bXv5f1RhI//P/FnH0/N9g5v8j7nteQEPHpLENUE68UFn8cz2HeJJohGj8
94L/1YyB9D//b1m2xv9ASEpms0AGxLNNEZm2bdOQ225oE8fjTAgZOML0qD7/UeO/G/47GgPp3/6H
xYjG/2DGf5NZJAil4wSR7ZiSu6Ztmb7wPAvvXUYdyqRJmSep9H1mhmbkWhH3BAu46VpUI0jjv5sp
gK76/xZtWf+z9PlPAyGt/9W//lc7paZ+FJq0CQBNt1n/v9HzP5RYuv8fBHHPI5YMbCZdETBCWegR
wiUnLnP9ILI0QjT+e8H/Rs//cI3/gZAvGfXVcZ7CjIS0TeL72AlIwULXjfAa0AAFvUDrgWr8d8P/
hs7/WBr/AyEv8n0r8BmO9tQ3GRcydKnFRUiYiBzTtS3fNCX38W3IuGRuFJk0UjY7fc4tV9t/vXPw
v2YTYF3tfznN8z+Emfr8l5tq/qcX/c+NmhfR+p63CP57PAKmf/kfOwA9/g+ErIiYtms7nHt+FFJm
hbZFImkK06WO5Wn5X4//4/3qe65f/qcW1fgfCLmhSwThjFEZMcdB6d90bE49GYYmR3nAFJwJ7ms9
cI3/NR8B07/8T21H438gxEzBJCFWYPHIi2yTCuYIGzkB2+IyCIkVBo70hY01QqkThJ7pRYQE3CIe
9tG27hduZ/yXEd84/Vfv1uNBMKvjn3LKmu1/KwVwjf9B0IbofysFlqrXuIE0qShfH/vqd7bjo/rt
a/Vcbk1qROl5O0ocIhbQl8SinGlqmNOZ2HV9uyaSXLVaxF379EdjHnvdFbKQF7lzBYn5wjgw+tqj
epst5nNqtuK8FLnFmUjkinI60+gYe1u6LAtZdDp+7RkZiZVcaaZUWFFeW1+UN8i8ka/Ml6j7mqVf
TH6msLJUzkjVub6QTuQXl7M5WRwpFgKsYuw8lGreiFgQaqNPeQPKylIpu6hKXxSLy6J0eUQshcq1
GL9WgcrvWss/mRn67Eq2IIvPVG3/npf4zSuxpyRyNWW0iq/mqBLN16RYml0rvpcvqzmo8s4c9FZ+
rLxstEsw08EiQXmX0vmVpTksV6yAxkCVuJQi4wqmMaPKbjpTfaymVdaAzsah5ksFrO6FazPLsjCe
i9UcVc2281EJX9aPr3+TXwqQ2cMIirKoGt90ptVPJXTpckGKcF5EMimvOodqUYkCorCELbniVO84
U0ZutQEkmJ0uXVsuf/MEppybmM0WSxi7cqzUVFhp5dXnaRlmS0rZOslM9bG+WWZm1I6qSuodM1SM
dZ6fwXhjVdrWbGXzE0ojeqCZyq+UlldKN1mm/JVsLrzJ8qQ6jlh/uDU7CkETZaXlgWZJFBa+X7mp
c6lNlAf5pSi7sFJo6G6Ue7UrbuyRjo42onF0JCyPE+NXRW5FHh3d/3ayaXAi6XhPVGI6WY6m+M5o
pi6hJoS1Ty5pPKskFje/iabIGlNqgs36UmqKrDGlRiysL6GwfRLVpt0+9roG1ZLCHAYdndn/9pXF
iWos70xnqvd1qajW2j2BclzK7zuKj1mota5Mm+alttaWOYjyXbHlYIFMvPU0YepubvM8j3UO1I71
vS/zqz/0w1sB1O9It6AJT7CfNJnmmdjZaJrnyd5iMWBH6XK2qIyDPDnbS5Aplc5QGnn/YQOGsfHs
L5bCVSy0KO/pNOyGuwxIK++BWFaxhgZ8rBrg+LWSPFYoiGtnYwAlQYdhD9yTgr1puBfuM+C+iu96
T00Gh4bhAXgwBQ+lUYZ4uJMJl+1vKmbWgG1jp1SIR1WIxwx4bNXcqJg/pqIdMSA19urxU0nYjxnw
qbHeSq5t+XQpA2XGpaPVmAbjK+kkmcTwyt0nl4JcvohILJu4SCnTPft7yWcaDqvirllHGjoji6Xn
88q4T4P1DRjBut2DrW/rnj2qPQDgFSs6viqLGRCbtLg3NojxcVCNe0uMz/sOHf4qGIeOfBVSh8a/
CrsOvQd3l01N7IeKqQllOgLrMAlJEusU9xz6CqQeuQ7343UXXh+pBSvbz3gFQfUqZuq1OPhIEpxh
siphFSx1+NHHrsPjKoL47onmKF7HLxFwH/gYRB0augWehKfinmUMDsUA3YJ341A2arGlnZD8u39w
8Wd+9mEA9TvUI6Ib8Wx8tk9TWzsbTW31VNMYMpdfMOBA3H7LOhEN8nYGXyvlgsxsfmEqpSBcRpQa
6DNxY1Wj/TBW+laV/j1p2Av3YttrGnENuKvazFVjRWTfDw+k4MG0sqWFrar+pQG7ssW6oPhxryj/
j6QRbY+p/ip/DvkGAx6omApbwpBRVtmcQHfM5scqWK6+UPFezBazpbMxHzSsjLSk4ONprPUDlW9q
8FxE1L0pclcMODvWLpFXZ1dNoGLeJi6nYozkTNViFVQtaW0rSQWqkbF679HKUmwvC3sJZOIClKmm
djXayHqwQ9xYNpiZ2MqYN7Z6jKvlz6ha1NohgkAuYw4z9dGpKp9qm2NlcmtlURbiDLM0cHCwH4ny
hZPYstR3rhpImYs7DF4aJlV73656L5mC6Ur9xE3/wuVC/k3V+Q3DFMzExpIM2C3CcH5leRlF8aIa
Vx6qN2xUDTFVxsjxNJyI22gTr5aCkxVTQtVaFSVkZXzsA+P6PVZ5Us3nuTQ8D6cMuCfAUitVm3pW
tZzzPTWZDpFPdWjUpyv1XmdY6bjiBWVhGF4o4+9MGs7COQN2Vvl07Deaa24XnIf5FFxIw4ugbIQ1
vsbeHsdG5MzyhTqExa9PJe4Yw8twKQWvpLGnRfTubfWCtX5ZFM/It0rK76fS8Gn4DDb3JXRoNvGX
2IOKLTntaf5AhftAdYBhJ3NrykeUhgXAT91eyr94HutkT7VjkKUMumB38wZcSUEuDYuwVOlukpdJ
sNmWYLNxSS2n4bOA37MV21gHM22vqPIvpWEFriJkcnJpQZU7dlundmLm3krDNfgcNlJVHfNSCVtx
Ae1tZ3/uBfgjaXgH/qiC3rJifQ0Y78l2XdIS4o71j6fhT8APdDWqqEznfT4NPwg/tAGm83bBD8Of
TsGfScMX4M/imNvDeILtIbsU5WP7g7X4TlwWhXkUapHnl3GPcB5+NA1/TrWzVLZ4cnG5dG0Y/jz8
hRT8xTT8OPwlRLsK/FamlM/nipkL+LdiGxGrC0ugbEXwBfSTTDmi+6NJeVRC1b/FlviXDZjo9AFq
2DxZmfI6+ZbqHvFmCL5owNiVxcmRpfyIim0kSKKbVBOWI3MqipH80ogYeeGZ08PwExAMwV9D5mE8
VDX219Pwn1ZqTMF9CP4mNqDxYFm1iL+dhp9SL4dK+XJhqzL5u2l4F/4eRpCPDHilTatcm8vB5s5C
De3/uQLgTyM7Vd99n8jncjKx6xjX0n+Rhv8S/ivVcMPwWC63ivdXlPcvpeHL8F/jJ5fyMR+BxTfW
zkzcq+26iq/imPBqu0b4Hryfghtp+AA+bGoYjQ1gK1aKAS+NVbmSU0s1lnu2nZzRwbVNLg6eGoKv
Yd+pWkO5FcRi7kgkMO1wJ3wDvpmCf5CGfwj/qG9zlyn4b7rLKT+n2MZ/3F74ScF3ehYNh+Hb8Auq
7n9xs0WcnfBL8N+n4H9Iw/8I/8SAJ6oDYIC9QRF743nsjUJRCE+Un7Ff2v7ihWc/4xrw8GyL58QT
tt1vwf+k8v8/G2CPta+/VzoHV6Y8/5fKoJsMCbHgM5sX2Luk4FcbR5LZFPyvyFa82jiGDMOvwa+n
4H9Lw/8Ov4HVWtfT1eLC1qKQjw0FeaXFhhf7GrruulcY86/Av1Sf95sGHBxrSrZDmDIL9Ftp+D/U
kLSzOrmj4vo/0/Bv4P9C1xz6jV2RH+rS+8fepobgd7AzV5Gl4P/GImh6Pwz/Fv6fNPw7+H8xcvzO
sjxqwNNjq1uKLEden1xBRqoXSYw2Tqlv+f/S8B/Ut2xTM0zDKLt9Nw2/n4wWxzHQFeX2h2n4/1UX
ug0TWRyCjxBkrxUP4xvDSBtbjK3YnIrLuSzC7ql2H/xqu6H6G8b2tLHDSGGPh63lrMLsQ2Ntmz8y
KcZOYzhl7EpjcruTjqndF2FcZbOUNQa+vuPrYkYzcVJ16WHRGHvSxj2K072rceJxyEC34SuL49gH
TpSQQzPuNx5IGQ+mjYeMKjfXwH1iYRbUmthVqXrpji2ikWPFfsh4JG08aqDItquUr0JfTbscfPV4
yvhYpSCq4c4ix1MV0Iwn0sao8fHabM1z7bnq4818dS2WDqy0caCubzx1tjqIp4ynsG+sfd35ct1k
r0qMsjxXWfWr2s7BtHHIOIyFE8+gno2amKU2NVTlvLbC55EJMCYQvkamg1Hfmks1VTXUGvfD3x4y
KJZLPNGjMmKnDWZw5BCQYSwq/q0Ds/xKysAe89HVWJtGE8H7m9iB6dZIlQ3gjvNTChkxpzc21tMM
g5rs2rGQhHkqse7dLVD9TNVuHCiCK3NiOc5AynimQXisliO2/+o99nJ7EjPJSTRqUvSpFoG3XVNS
+W0ObOKQ0balHnxl9Qm7XWqWbU6q4iu2tZtsnB02zhmfTBnn08a8cUHbTd4DBSyVl4axr3s5bTxv
nNqj/r/ayZo2+v2U8vvptPGs8dwe4/WONaW8+sNGYIQpQ6KIZES3gVFlA7uFu2OmtLqIZwwZb2BH
ohxbLCsbiz1bVjbyfVlWHlKWlQ0HUnjdBel4PvUsnEM3T90bk/i8V1lIjs0Mx1c1kMXPyLfE1/8Q
X3dULDMbU9DOMrMxXZ1OHsWno8ZM4nU0mU7eoSaiUzW/w7HrBEaaQZdPGE+3RP0VSP1MU9QWPh3D
+y3K6zaG37ULs/jJD2H3pfewU8Qge67DfV+EufLdw1u/Bo+/DyNzRz6AJ5Vt5kNb4HBscPkG2Fvg
yM/D/iM3ADvqd+GRM/h0X+Vp1+S28X3brsPR8W9gTMfKMT3zPjz7UpLU3IfwAl5nz+DruRvwSQMm
t+3bdgNeMuCL8LK6e82Ab8Lrk9uPfAj3X9q3/T3wr4O8DtkbkN8CL41fh+Jfh13jX4Y3r8PbL43v
264u6pPrvP+xD+BPqqz+qS3w7kc/dfgG/IgBfwVefx9+TCX2Ldj9IfzEpb0/+R78lW+obO39q+W8
/id7/wZG/7feh7/zHvxnk9v3bceQfx/T3LfNMIx92/FLXr8BP7MFs/eVG3B9O2a4HNHPqoi+DF+f
3PYh/Bx+3M9Pbv8QvnXpQ/j2pUP7tqk8/bfbvgz/3Xvwy5M7PoRfuXQEY/qnSUz/7H345+/Bv5hM
7UthJv7VdfjXe39729fg317auvcr89fhdyeH0Pnf/zzsVpfr8HtfhGGVj3fh7rLDH+z93nUsw537
drxvbNs3ZGDYLZe27ts5f90Ywoyj47uwe3I4vts3/I19qevGXe/Cvsmh5C6NQYf27cQa2zeEVWbc
XVdlyeO9xt4bxn1bAIvawHfG4+8bIy+9Cw/Mqo8//L4x9oFxBODwe8b4N76EwHkCHHgGpuBUbGd7
yvgl49eN38LW+FvGv46vXzB+1/guuv8BNu+t6A+2TG45auxPrk9iE1XN9svxIoaH8U0i0KYw1mmM
92gc82vwCbgCT0MRjsHbcBz+GkLwy/jmBpyEfwDPwT+G5+E3MP3fhBfgd+A0cvWz8HswZyCEjcfg
HKbxSQTDeeM0vGicg4vGJWx9BQiNL4A0fgoi4zuwYPwSZI1fhyvGv4Qc5vqK8Tt4/V1YxJyHW+6G
pS2PY2uchMKWo7C8ZQY+u+UcFA1ldfxX4b6PMCso3Q6l4HwKDoORgqmPYDdsqzqhQ+ya+i4Y34OD
seMLKXj5D2EyBa9/Fz7+h/BoCt77fXj+I8iqBZNyuLKvb6Xg5+K/v5IydiK8T6fgKx/B4zC8ijf0
Eif4Xdj5XJybnavEmmRu6Luw5SMYV/dD+Mc4sdc4GS8wGfATe4bV6JT0O1VD7ocO3zCQsyjjtLlv
m8YwOPolYQ7EhusBW3Uc5F6DXDesv98cBLYZL8Q962ljNkn628Zc3DVuM87AVuNFAysvvnvFeM34
jCEw/EL8N2tcQX9q+vDb5bUvI2csGcubZti90fb54XYbSRsDN28lrdHLq20s7d1i+48P92ux/frw
Oiy2/4vhNVlsf6whkod2dd2T0BhV866EGs3v6m+PQnPMzaujNTpwdz9rpRUr8Ig47CkADh7Sm/Vv
1v3/XfSA16D/62j7r4Oh0LZ9y3V8aknPo6bHHIdHxLJ9m7NAhtq+h8Z/D/hfXQ94Dfa/TH3+82CI
R9T2ictCGtqO6ZgksiNb9QHCE2EUMCEsEnmUaaRo/LfHfzfrzz3Yf7ap1v/7PpG2/7wp9p/XpuhX
s/fcGF7bgdZ0M/f/myD/afuPA+L/BA8pcn5mKDkyfLZFPWFyV3i+HVHphBohGv/d8b/h8h8xNf4H
Qm4oI8sXoS08gn2A69puRF03EL4MLU6Yx6QjuK3lvzse/2s2/9qD/VfSbP/Vsh2N/5tJ/tsg+6+9
yEXa/Ostgv8ezb+uhf83tf3HwZCJTL8jHEmdgMjIDbxIRB6n0ueBGbHQ0yOkHv/Xaf51LfZfibb/
OBiitiC2x1zTdJgbmoLatk8Fo1IwN6BO5Fqu6TqOPufzjsP/2vn9fvFvWbwR/4Rbtj7/4ebl/5Mm
krDTNVuM8ePq9hjLIWrGDJerhgwT60O9SguxcauaFchMNU+3IZN+k+C/V35/3fw/cUy9/2swRAQL
oiBwo8AJTOZQX7iSM2L5rvRc7gcaIRr//fL76+b/iUP0/q/BkB+5xFXn7XpewKyARwKZr4BJkwdB
RAIhHOaTyNL7QG9X/NNm/EsqM6fnnj02d2r2kpoEuCxzuXyGTJDqwzg+9GD2vXf+n7Fm/OMQpPE/
COps53IrbIMri20sv1/85XtMpXmjfkrBEz3FzULZGzg9Nz537OLJM+NnT49UmssINpfh1XRZtrao
D1XTbQzUnHKNDjTlo6I9ojSs8ni9rJG+8fjfvPl/06J6/B8Icd+1OXW459qhcCTxQsuPfGIFwuWS
CEcjROO/I/43bf7ftB2N/8Hw/8zzmGn7NpGhawWBL4gZWY4Z+sQU3HZdZnokivQ+QI3/tvjv4fi3
NZz/FnvX+B8AoWxve5agpunageDM9TxpMdP1JLVo5FhScry1fWn6wiU2smqW41LiUtP3hSn0uuCd
iv/ual+94p9YlLfI/1zv/xsIaf2v/vW/ECETFYSsttkxBssq2l+kk/YXjq3fD6WvpjNZklXWqlPt
8K9+y6XN0q5aU2hd0u2yj7MxK3XPcW61ztqA+//NnP+x9f6vgZAMpC99Hjme73vqMHA/oJJ5ge9G
ns3CSCNE478j/jdv/ocRjf+BkO2EgSWp50RcRpKEQeAK33WdKIikHbqSCDciTOh9IBr/bfG/WfM/
XON/IBSFoSm48HxmWjKy3ciWxLEDk7m+lCFxWORI17EiGkpXhsIUrgw826ZSChMd9LzwHYL/9ewG
74Z/Ru1m/FOm8X9Tzf/0ov+5IfMi7bQ/yTq0P1eZcdGqoevBf++7wdcg/zuW1v8YCPkuixgnIefU
s9yQWJEfEo9Qn0rXIlLv/9Djfyf897wbvH/5nyiRQON/ABSEpmS+FQWmF9jE5o4dEko9rAYqmfAZ
l44MLb0PTOO/Hf57kf7XIv8TyjT+B0JcupRRGgY2NV1bWrYZcmZ6dhSRwOI0cEOX+8gPMFtQPwrN
yCZEhiYN7cCTlHCNoFubSmJxWRZk2OssoFk/C2j2pgXSt/4Hjv9a/3swtAb9jwd/c/hgd/2Pl+v1
P8yN0f9oTrlGWv9DkyZNmjRp0qRJkyZNmjRp0qRJkyZNmjRp0qRJkyZNmjTd0fQfAZkDLzgAIAMA
ARCHIVE
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live,crash,bench ./test/... && go test -count=1 ./test/e2e/fixture/ && make build && go test -tags e2e -count=1 -run 'TestE2E/(rows|maven-tamper)/(maven|gradle)-|TestMatrixRunsEverySnippet|TestMavenRowsProjects' ./test/e2e/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The maven and gradle rows, the maven checks and the snippet check pass, and the sbt row is skipped (about 90 s on a warm machine); `make e2e-quick` and `make e2e` pass; `make e2e-edge` runs sbt. The live case needs the internet: `go test -tags live -run TestLiveMaven ./test/live/` (about 2 minutes).

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e/auth_test.go test/e2e/e2e_test.go test/e2e/fixture/maven test/e2e/fixture/maven.go test/e2e/fixture/maven_test.go test/e2e/instance_test.go test/e2e/matrix.yaml test/e2e/matrix_test.go test/e2e/maven_test.go test/e2e/oci_test.go test/e2e/rows_test.go test/live/maven_test.go
git commit -m "test(maven): the fixture repository in four layouts and its server, the maven matrix rows and checks, the live case over Central, Google and the Gradle Plugin Portal, the maven fuzz targets"
```

---

## Rulings made while drafting

| Where | Ruling |
|---|---|
| Upstreams | B (user, 2026-09-26): Maven Central, Google's Maven repository, the Gradle Plugin Portal |
| Verification | A (user): the checksum file beside each artifact, `.sha256` else `.sha1`, fetched first through the mirror; no engine change for it |
| Lane A | a stricter listing rule for directory names the layout does not fit; the other class limited to root files and dot directories; a bounded 404 memory; a `.sha256` that does not read falls back to `.sha1`; aliases with a leading slash; the http-blocker line for plain-http instances |
| Integration | `.meta/prefixes.txt` checksums computed (Maven 4 otherwise warns); `names` entries that are not paths warned about; the live probe sends a User-Agent (Central answers 429 to Go's default) |
| Review | the 404 memory never decides an artifact goes unverified; `.meta/prefixes.txt` 404 on a repo with several upstreams or a pin (Maven 4's filter); settings plugins through the mirror (`beforeSettings`); checksum files from the artifact's upstream; listing pins with a trailing `/`; computed checksums streamed through `Page.Open`, stopped when the client leaves, 502 past 64 MiB; a missing checksum beside a held artifact remembered; `.sha256` asked first even of Central (one extra request per new artifact, kept for the stronger hash) |
| Execution | Task 1: the same-copy check lives once, in `open`, and `read` is built on it; final review: `errChecksumUnavailable` on a nearly full disk proxies the artifact (never stored, no "no checksum" event), `lowdisk_test.go` makes the race deterministic through a hook, `serve_maven_test.go` checks `/_status`; deferred: a held checksum served from an upstream other than the one that would fill its artifact (the client's own check fails; rare), the 404 memory shared across repos, plain-snapshot checksums revalidated on their own |
| Rebase | rebased onto Plan N: the shared lines list rpm then maven |
