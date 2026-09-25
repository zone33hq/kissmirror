# Plan M: the bench's npm, pypi and apt scenarios — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give `loadgen` package-format scenarios (npm, pypi, apt) that measure metadata service — requests/s and latency of metadata hits, inside and beyond the render caches — next to file throughput, locally and on the cloud bench.

**Architecture:** A `pkgFormat` interface (generate, handler, prepare, install, plus profile, repo YAML, render cache, lockfile) with a registry filled from each format's `init()`, and one driver for seed, cold and run. Each format generates an upstream from a profile of real packages recorded on 2026-09-25, serves it from disk, and installs as its client does. `run --metadata-only` gives the headline; whole installs give installs/s and file throughput; the cloud report adds server CPU per 1000 metadata requests, because the link caps request rates there. Raw and OCI are unchanged.

**Tech Stack:** Go (standard library), bash (`test/bench/local.sh`, `bench/scaleway/run.sh`), Python 3 (`bench/scaleway/report.py`), Make.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-bench-packages-design.md`, with its §10 amendments (through 575a522), which win over §1–§9. The OCI bench spec it inherits from: `docs/superpowers/specs/2026-09-25-kissmirror-bench-oci-design.md`.

**Naming.** This is Plan M; K is the auth plan and L the apk plan.

**How this plan was made.** Code first, in three lanes (the driver with npm and the scripts, then pypi and apt in parallel on top), stacked, reviewed whole by a strong model (2 Critical, 4 Important, 12 Minor), rebased onto main after Plan I and fixed, re-reviewed (1 Important, 5 Minor), fixed again, and checked task by task on clean checkouts: each task's tests fail before its code and pass after (Task 5 passes on arrival, Task 6 has no Go test; see there). The blocks below are those files, byte for byte; extracting them in order reproduces the draft. Transcribe them exactly.

## Global Constraints

- Raw and OCI behaviour, flags, report output (on run directories without CPU files) and server configs stay byte-identical to main's.
- `test/bench/loadgen` stays package `main`, standard library only.
- Formats plug in only through `registerPkgFormat` from an `init()` in their own files; `seed.go`, `run.go`, `cold.go`, `main.go` and the scripts are not edited per format.
- Bench repos use `ttl: 8760h`; the scripts take the bench repo from `loadgen repo-config` (`--entry` for a `repos:` map); for `SCENARIO=pypi` the bench entry replaces the demo `pypi` entry.
- Headline: metadata requests/s and p99 from `run --metadata-only`; whole installs give installs/s and file throughput; the cloud adds CPU-seconds per 1000 metadata requests.
- Overflow copies are computed (twice the render cache by count or bytes); apt refuses overflow.
- Generation checks free space first (estimate + 10 %), writes `manifest.json` atomically, and hard-links files across copies.
- Every commit ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` (the messages below carry it).

## Review Focus

- **The cloud path has never run.** `run.sh` and `report.py` for npm, pypi and apt were traced by reading and exercised on synthetic run directories only; the first `SCENARIO=npm|pypi|apt make bench-cloud` is their real test (seed, cold, then per leg metadata-only and whole installs, CPU from `sar -u`, records `bench/results/<version>-<date>-<format>[-overflow].md`).
- **Link-bound figures.** On 9.6 Gbit/s the full profiles cap metadata requests/s (about 296 npm, 1833 pypi, 1160 apt); the report must say so (link-bound warning) and CPU per 1000 requests is the comparable figure.
- **Disk.** pypi overflow of the full profile: client documents plus hard-linked files, server one file per package (the scaleway README's table). Expect a clear refusal before writing when space is short.
- **apt after a restart.** The cloud bench restarts the mirror between legs; every phase runs the update first, or a package miss is proxied, not stored.
- **Running scenarios back to back on kept cloud machines.** The client tree is per scenario (`/root/bench/tree-<scenario>`); `bench` takes the profile and working set from the seed report and stops if the environment disagrees.


---

### Task 1: The package driver

**Files:**
- Create: `test/bench/loadgen/pkg_phases_test.go`
- Create: `test/bench/loadgen/pkg_test.go`
- Modify (whole file given): `test/bench/loadgen/cold.go`
- Modify (whole file given): `test/bench/loadgen/main.go`
- Create: `test/bench/loadgen/pkg.go`
- Create: `test/bench/loadgen/pkg_client.go`
- Create: `test/bench/loadgen/pkg_cold.go`
- Create: `test/bench/loadgen/pkg_disk.go`
- Create: `test/bench/loadgen/pkg_disk_other.go`
- Create: `test/bench/loadgen/pkg_disk_statfs.go`
- Create: `test/bench/loadgen/pkg_gen.go`
- Create: `test/bench/loadgen/pkg_report.go`
- Create: `test/bench/loadgen/pkg_run.go`
- Create: `test/bench/loadgen/pkg_seed.go`
- Create: `test/bench/loadgen/pkg_upstream.go`
- Modify (whole file given): `test/bench/loadgen/report.go`
- Modify (whole file given): `test/bench/loadgen/run.go`
- Modify (whole file given): `test/bench/loadgen/seed.go`

**Interfaces:**
- Consumes: the existing phases (`seed.go`, `run.go`, `cold.go`, `main.go`), the metrics scrape and deltas (`promdelta.go`), `results` (`report.go`).
- Produces: `pkgFormat` (name, generate, handler, prepare, install, defaultProfile, repoYAML, renderCache, lockfile, readProfile), `registerPkgFormat`, `lookupPkgFormat`, `pkgTree`/`pkgPackage`/`pkgObject`/`pkgFetch`, `pkgGen` (`random`, `document`), `pkgClient` (`metadata`, `file`, `url`, `repoBase`, `pathOf`, `filesOnly`), `verifyBody`, `serveObject`, `benchStem`, `readProfileBytes`, `seedPkg`, `coldPkg`, `runPkg`, `loadgen repo-config [--entry]`, `seed --working-set`, `run --metadata-only`, `cold --format`/`--lockfile`.

Spec §2, §5, §6 and §10: the interface and registry, tree manifest v3, seed/cold/run for any registered format, rows `metadata` and `file`, the metadata-only headline, per package, warnings (one line for packages with nothing completed), the render-cache statement, the free-space check and atomic writes. The tests use a `fake` format registered only in tests.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/pkg_phases_test.go`:

```go
package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSeedPkgFillsTheCache: every warm package installed once, every file a
// miss the first time and a hit for a second seed, and a sample installed
// again with every request a hit.
func TestSeedPkgFillsTheCache(t *testing.T) {
	f := newPkgFixture(t, false)
	rep, err := f.seed(t)
	if err != nil {
		t.Fatal(err)
	}
	fill := rep["fill"].(map[string]any)
	// Three packages, each a document and a file, and one prepare per
	// worker (two) of the shared index.
	if fill["installs"] != 3.0 || fill["files"] != 3.0 || fill["misses"] != 3.0 || fill["requests"] != 8.0 || fill["verified"] != 2.0 {
		t.Errorf("fill = %v", fill)
	}
	rc := rep["render_cache"].(map[string]any)
	if rc["documents"] != 3.0 || rc["inside"] != true || !strings.Contains(rc["text"].(string), "inside the render cache") {
		t.Errorf("render cache = %v", rc)
	}
	rep, err = f.seed(t)
	if err != nil {
		t.Fatal(err)
	}
	if fill := rep["fill"].(map[string]any); fill["hits"] != 3.0 || fill["misses"] != 0.0 {
		t.Errorf("second fill = %v", fill)
	}
}

func TestSeedPkgRefusesAMirrorThatDoesNotCache(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newPkgFixture(t, true)
	if _, err := f.seed(t); err == nil || !strings.Contains(err.Error(), "not hit") {
		t.Errorf("a mirror that never caches: %v", err)
	}
}

// TestColdPkgStormFetchesEachPathOnce: five clients install each package of
// a fresh round at once; the upstream was asked each path of the round once,
// the shared index included, and the phase passes. A second storm of the
// same round is a cached round and fails.
func TestColdPkgStormFetchesEachPathOnce(t *testing.T) {
	f := newPkgFixture(t, false)
	if _, err := f.seed(t); err != nil {
		t.Fatal(err)
	}
	r, log, err := f.cold(t, "--clients", "5")
	if err != nil {
		t.Fatalf("cold: %v\n%s", err, log)
	}
	if r.Installs != 15 || r.Failed != 0 || r.Packages != 3 || r.Round != 1 || r.Paths != 7 || r.FetchesPerPath["1"] != 7 || r.Unfetched != 0 {
		t.Errorf("cold = %+v", r)
	}
	if r.ClientBytes <= r.UpstreamBytes || r.UpstreamBytes == 0 || r.InstallP50Seconds <= 0 {
		t.Errorf("bytes %d to the clients, %d from the upstream, p50 %v", r.ClientBytes, r.UpstreamBytes, r.InstallP50Seconds)
	}
	for _, want := range []string{"fake cold — storm", "every path once", "1 GET × 7 paths", "never installed through this mirror"} {
		if !strings.Contains(log, want) {
			t.Errorf("the report does not hold %q:\n%s", want, log)
		}
	}
	r, log, err = f.cold(t, "--clients", "2", "--round", "1")
	if err == nil || !r.cached() || !strings.Contains(log, "already cached") {
		t.Errorf("the same round again: %v, %+v", err, r)
	}
}

// TestColdPkgSpreadAndLockfile: spread deals one package per client and
// says when it used fewer clients than asked; a lockfile install asks for
// the files only, so a mirror that does not fetch the metadata itself (this
// proxy) leaves the documents unfetched, and the phase says so.
func TestColdPkgSpreadAndLockfile(t *testing.T) {
	f := newPkgFixture(t, false)
	r, log, err := f.cold(t, "--clients", "8", "--shape", "spread")
	if err != nil {
		t.Fatalf("spread: %v\n%s", err, log)
	}
	if r.ActiveClients != 3 || r.Installs != 3 || len(r.Warnings) != 1 || !strings.Contains(log, "8 clients asked for, 3 installed") {
		t.Errorf("spread = %+v\n%s", r, log)
	}
	// The files were fetched and the documents were not: not a cached
	// round, a mirror that fetched other paths than the manifest's, with the
	// missing ones listed (review 1 I4).
	r, log, err = f.cold(t, "--clients", "2", "--lockfile")
	if err == nil || r.Unfetched != 3 || !r.Lockfile || r.cached() || !r.mismatched() || len(r.Missing) != 3 ||
		!strings.Contains(log, "from a lockfile") || !strings.Contains(log, "Round paths never fetched") ||
		!strings.Contains(err.Error(), "3 of 7 round paths never reached the upstream while the others did") {
		t.Errorf("lockfile through a mirror that fetches no metadata: %v, %+v\n%s", err, r, log)
	}
}

// TestColdPkgTellsACachedRoundFromAMismatch: a round is cached only when not
// one of its paths, and nothing else, reached the upstream.
func TestColdPkgTellsACachedRoundFromAMismatch(t *testing.T) {
	paths := []string{"/a", "/b"}
	for name, c := range map[string]struct {
		counts             map[string]int
		cached, mismatched bool
	}{
		"cold":      {map[string]int{"GET /a": 1, "GET /b": 1}, false, false},
		"cached":    {map[string]int{"HEAD /a": 1}, true, false},
		"partial":   {map[string]int{"GET /a": 1}, false, true},
		"elsewhere": {map[string]int{"GET /a/": 1, "GET /b/": 1}, false, true},
	} {
		r := &pkgColdResults{}
		r.fetches(paths, c.counts)
		if r.cached() != c.cached || r.mismatched() != c.mismatched {
			t.Errorf("%s: cached %v, mismatched %v; %+v", name, r.cached(), r.mismatched(), r)
		}
		if name == "elsewhere" && (len(r.Unexpected) != 2 || !strings.Contains(r.Markdown(), "- `GET /a/` × 1")) {
			t.Errorf("elsewhere: %+v\n%s", r.Unexpected, r.Markdown())
		}
	}
	r := &pkgColdResults{PrepareFailed: 1, Installs: 2}
	r.fetches(paths, map[string]int{})
	if r.cached() || r.mismatched() || !strings.Contains(r.Markdown(), "0 of 2 installs and 1 updates failed") {
		t.Errorf("a failed update: %+v\n%s", r, r.Markdown())
	}
}

func TestColdPkgCountsEveryPathOfTheRound(t *testing.T) {
	r := &pkgColdResults{}
	paths := []string{"/a", "/b", "/c", "/d"}
	r.fetches(paths, map[string]int{"GET /a": 1, "GET /b": 3, "HEAD /b": 2, "GET /d": 1, "GET /elsewhere": 9})
	if r.Paths != 4 || r.Unfetched != 1 || len(r.OverFetched) != 1 || r.OverFetched[0] != (overFetch{"/b", 3}) || r.Heads != 2 ||
		r.FetchesPerPath["0"] != 1 || r.FetchesPerPath["1"] != 2 || r.FetchesPerPath["3"] != 1 {
		t.Errorf("fetches = %+v", r)
	}
	r.Failed = 1
	if r.cached() {
		t.Error("a round with a failed install is not a cached one")
	}
	if !strings.Contains(r.Markdown(), "deduplication failure") {
		t.Error(r.Markdown())
	}
	got := roundPaths([]pkgPackage{{Metadata: []pkgObject{{Upstream: "/x"}, {}}, Files: []pkgObject{{Upstream: "/y"}}}},
		[]pkgObject{{Upstream: "/x"}, {Upstream: "/s"}})
	if strings.Join(got, " ") != "/s /x /y" {
		t.Errorf("round paths = %v", got)
	}
}

// TestRunPkgMeasuresInstalls: the warm run installs for its duration, every
// request a hit, with a row per class, the headline and every package.
func TestRunPkgMeasuresInstalls(t *testing.T) {
	f := newPkgFixture(t, false)
	if _, err := f.seed(t); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(f.dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "fake", "--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "3",
		"--duration", "300ms", "--no-metrics", "--label", "t", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	p := r.Pkg
	if r.Format != "fake" || p == nil || p.Profile != "fake-tiny" || p.Prefix != "fake" || p.Packages != 3 {
		t.Fatalf("results = %+v, %+v", r, p)
	}
	m, file := r.Classes[classMetadata], r.Classes[classFile]
	if m.Requests == 0 || file.Requests == 0 || r.Total.Errors != 0 || p.Installs == 0 || p.MetadataRequestsPerSecond <= 0 ||
		p.MetadataP99Seconds <= 0 || p.InstallsPerSecond <= 0 || p.FileBytesPerSecond <= 0 {
		t.Errorf("run: metadata %+v, file %+v, pkg %+v, errors %v", m, file, p, r.ErrorSamples)
	}
	if len(p.PerPackage) != 3 || !p.RenderCache.Inside || p.InstalledBytes <= 0 || p.InstalledBytes > r.Total.Bytes {
		t.Errorf("per package %v, render cache %+v", p.PerPackage, p.RenderCache)
	}
	for _, want := range []string{"load generator, fake — t", "| metadata |", "| file |", "installs/s**", "| `bench1-b` |", "inside the render cache"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the report does not hold %q:\n%s", want, log.String())
		}
	}
}

// TestRunPkgMetadataOnly: --metadata-only asks for no file, and its
// metadata row is the headline; with two copies the table folds them.
func TestRunPkgMetadataOnly(t *testing.T) {
	f := newPkgFixture(t, false)
	if _, err := f.seed(t, "--copies", "2"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(f.dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "fake", "--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "3",
		"--duration", "300ms", "--no-metrics", "--metadata-only", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	p := r.Pkg
	if !p.MetadataOnly || r.Classes[classFile].Requests != 0 || r.Classes[classMetadata].Requests == 0 || r.Total.Errors != 0 ||
		p.MetadataRequestsPerSecond <= 0 || p.MetadataRow != "the fake document, served as stored" || len(p.PerPackage) != 6 ||
		len(p.PerProfile) != 3 || p.PerProfile[0].Copies != 2 {
		t.Errorf("metadata-only run = %+v, %+v", r.Classes, p)
	}
	for _, want := range []string{"fake, metadata only", "metadata requests/s** (p99", "| `a` × 2 |", "the fake document, served as stored"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the report does not hold %q:\n%s", want, log.String())
		}
	}
	if strings.Contains(log.String(), "| file |") {
		t.Errorf("a metadata-only report with a file row:\n%s", log.String())
	}
}

// TestRunPkgStopsWhenTheMirrorDies: a mirror gone in the middle of the run
// fails it after deadMirror of connection errors on every client, instead
// of folding the outage into the figures (review 1 M10).
func TestRunPkgStopsWhenTheMirrorDies(t *testing.T) {
	defer func(d time.Duration) { deadMirror = d }(deadMirror)
	deadMirror = 300 * time.Millisecond
	f := newPkgFixture(t, false)
	if _, err := f.seed(t); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(400*time.Millisecond, f.mirror.Close)
	start := time.Now()
	err := runCmd([]string{"--format", "fake", "--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "3",
		"--duration", "20s", "--no-metrics"}, io.Discard, io.Discard)
	if !errors.Is(err, errDeadMirror) || time.Since(start) > 10*time.Second {
		t.Errorf("run against a mirror that died: %v after %s", err, time.Since(start))
	}
}

// TestTheFreeSpaceIsChecked: a generation that would not fit is refused
// before anything is written (review 1 I3).
func TestTheFreeSpaceIsChecked(t *testing.T) {
	defer func(f func(string) (uint64, bool)) { freeBytes = f }(freeBytes)
	freeBytes = func(string) (uint64, bool) { return 100 << 10, true }
	dir := t.TempDir()
	p, err := fakeFormat{}.readProfile(fakeProfileFile(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	// Two copies: 2 × 1320 bytes of documents and 75010 of files, once.
	if _, err := writePkgSet(filepath.Join(dir, "tree"), fakeFormat{}, p, "t", 1, warmSet, 2, io.Discard); err != nil {
		t.Errorf("77650 bytes and a tenth into 100 KiB: %v", err)
	}
	if _, err := writePkgSet(filepath.Join(dir, "tree2"), fakeFormat{}, p, "t", 1, warmSet, 30, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "writes about") || !strings.Contains(err.Error(), "--working-set fit") {
		t.Errorf("thirty copies into 100 KiB: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "tree2")); len(entries) != 0 {
		t.Errorf("a refused generation wrote %d entries", len(entries))
	}
	if free, ok := statfsFree(dir); !ok || free == 0 {
		t.Errorf("statfs of the temporary directory: %d, %v", free, ok)
	}
}

func TestWriteJSONIsAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	for _, v := range []int{1, 2} {
		if err := writeJSON(p, map[string]int{"v": v}); err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]int
	readJSON(t, p, &got)
	if _, err := os.Stat(p + ".part"); got["v"] != 2 || err == nil {
		t.Errorf("read %v, a .part left: %v", got, err == nil)
	}
	// Not a regular file: written directly, no .part beside it.
	if err := writeJSON(os.DevNull, map[string]int{"v": 3}); err != nil {
		t.Errorf("writeJSON to %s: %v", os.DevNull, err)
	}
	// A directory that takes no new file, and a file in it that can be
	// written.
	ro := t.TempDir()
	target := filepath.Join(ro, "out.json")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ro, 0o755)
	if os.Geteuid() != 0 {
		if err := writeJSON(target, map[string]int{"v": 4}); err != nil {
			t.Errorf("writeJSON into a read-only directory: %v", err)
		}
		readJSON(t, target, &got)
		if got["v"] != 4 {
			t.Errorf("read %v", got)
		}
	}
}

func TestPkgPhasesRefuse(t *testing.T) {
	f := newPkgFixture(t, false)
	base := []string{"--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "1", "--duration", "100ms", "--no-metrics"}
	for name, c := range map[string]struct {
		args []string
		cmd  func([]string, io.Writer, io.Writer) error
		want string
	}{
		"run mix":      {append([]string{"--format", "fake", "--mix", "1:1"}, base...), runCmd, "--mix does not apply"},
		"run platform": {append([]string{"--format", "fake", "--platform", "any"}, base...), runCmd, "--platform does not apply"},
		"run tree":     {append([]string{"--format", "fake"}, base...), runCmd, "manifest.json"},
		"run repo":     {append([]string{"--format", "fake"}, append(append([]string{}, base...), "--mirror", f.mirror.URL+"/fake/")...), runCmd, "has a path"},
		"seed both":    {[]string{"--format", "fake", "--copies", "2", "--working-set", "fit"}, seedCmd, "give one"},
		"seed ws":      {[]string{"--format", "fake", "--profile", f.profile, "--tree", f.tree, "--working-set", "huge"}, seedCmd, "fit or overflow"},
		"seed raw ws":  {[]string{"--working-set", "fit"}, seedCmd, "package formats only"},
		"seed oci ws":  {[]string{"--format", "oci", "--working-set", "overflow"}, seedCmd, "package formats only"},
		"run raw meta": {append([]string{"--metadata-only"}, base...), runCmd, "package formats only"},
		"cold raw":     {[]string{"--format", "raw", "--mirror", "http://x"}, coldCmd, `"raw" is not oci`},
		"seed unknown": {[]string{"--format", "deb"}, seedCmd, "fake"},
		"cold lock":    {[]string{"--mirror", "http://x", "--lockfile"}, coldCmd, "does not apply to --format oci"},
		"cold plat":    {[]string{"--format", "fake", "--mirror", "http://x", "--platform", "linux/amd64"}, coldCmd, "--platform does not apply"},
	} {
		if err := c.cmd(c.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A tree generated and never installed: the probe finds the cache empty.
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	p, err := fakeFormat{}.readProfile(f.profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writePkgSet(f.tree, fakeFormat{}, p, "fake-tiny", 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(append([]string{"--format", "fake"}, base...), io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "not there to be had") {
		t.Errorf("an unfilled cache: %v", err)
	}
}

func TestCopiesFor(t *testing.T) {
	f := fakeFormat{} // 4 documents, 1 MiB
	p := &fakeProfile{}
	p.Packages = make([]struct {
		Name     string `json:"name"`
		Metadata int64  `json:"metadata"`
		File     int64  `json:"file"`
	}, 3)
	for i := range p.Packages {
		p.Packages[i].Metadata = 1000
	}
	if n, err := copiesFor(f, p, workingSetFit); n != 1 || err != nil {
		t.Errorf("fit = %d, %v", n, err)
	}
	// Twice four documents is eight: three copies of three.
	if n, err := copiesFor(f, p, workingSetOverflow); n != 3 || err != nil {
		t.Errorf("overflow by count = %d, %v", n, err)
	}
	// Documents of 400 KiB: twice a MiB is reached at six documents, two
	// copies, before the count.
	for i := range p.Packages {
		p.Packages[i].Metadata = 400 << 10
	}
	if n, err := copiesFor(f, p, workingSetOverflow); n != 2 || err != nil {
		t.Errorf("overflow by bytes = %d, %v", n, err)
	}
	if _, err := copiesFor(noCache{f}, p, workingSetOverflow); err == nil || !strings.Contains(err.Error(), "no render cache") {
		t.Errorf("overflow without a cache: %v", err)
	}
}

type noCache struct{ fakeFormat }

func (noCache) renderCache() renderCache { return renderCache{} }

func TestRenderStatement(t *testing.T) {
	doc := func(file string, size int64) pkgPackage {
		return pkgPackage{Metadata: []pkgObject{{File: file, Size: size, Rendered: true}, {File: file + ".full", Size: 1 << 30}}}
	}
	s := renderStatementOf(fakeFormat{}, []pkgPackage{doc("a", 100), doc("b", 200), doc("a", 100)})
	if s.Documents != 2 || s.Bytes != 300 || !s.Inside || !strings.Contains(s.Text, "working set of 2 documents") ||
		!strings.Contains(s.Text, "4 documents and 1.00 MiB") {
		t.Errorf("inside: %+v", s)
	}
	s = renderStatementOf(fakeFormat{}, []pkgPackage{doc("a", 1), doc("b", 1), doc("c", 1), doc("d", 1), doc("e", 1)})
	if s.Inside || !strings.Contains(s.Text, "beyond it") {
		t.Errorf("five documents in a cache of four: %+v", s)
	}
	s = renderStatementOf(fakeFormat{}, []pkgPackage{doc("a", 2<<20)})
	if s.Inside {
		t.Errorf("two MiB in a cache of one: %+v", s)
	}
	s = renderStatementOf(noCache{}, []pkgPackage{doc("a", 1)})
	if s.Inside || !strings.Contains(s.Text, "has no render cache") {
		t.Errorf("no cache: %+v", s)
	}
}

func TestPkgRunWarnings(t *testing.T) {
	// By repo, not by format: the demo set's pypi repo beside a pypi bench
	// repo must not count (review 1 M5).
	series := func(repo, result string) string {
		return `kissmirror_client_requests_total{format="fake",repo="` + repo + `",result="` + result + `"}`
	}
	before := snapshot{series("fake", "hit"): 1, series("demo", "stale"): 0}
	after := snapshot{series("fake", "hit"): 10, series("fake", "stale"): 3, series("demo", "stale"): 50}
	if w := notOnlyHitsOf("fake", before, after); !strings.Contains(w, "3 of 12 requests to repo fake") || !strings.Contains(w, "stale 3") {
		t.Errorf("warning = %q", w)
	}
	if w := notOnlyHitsOf("fake", before, snapshot{series("fake", "hit"): 5}); w != "" {
		t.Errorf("hits only, yet %q", w)
	}

	packages := []pkgPackage{{Name: "a"}, {Name: "b"}}
	s := newPkgClientStats()
	s.tally("a").installs = 2
	s.tally("a").times.add(time.Millisecond)
	s.requests[classFile], s.bytes[classFile] = 2, 100
	s.cutBytes, s.bytes[classFile] = 50, 150
	res := assemblePkg(fakeFormat{}, pkgRunOptions{Packages: packages, Clients: 1}, []*pkgClientStats{s}, time.Now(), time.Second, nil, nil)
	w := strings.Join(res.Pkg.Warnings, "\n")
	if !strings.Contains(w, "1 of 2 packages completed no install in 1 s (b)") || !strings.Contains(w, "33 % of the file bytes") {
		t.Errorf("warnings = %q", res.Pkg.Warnings)
	}
}

func TestRepoConfig(t *testing.T) {
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "fake", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  fake:\n    format: raw\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	if err := repoConfigCmd([]string{"--entry", "--format", "fake", "--upstream", "http://h/"}, &out, io.Discard); err != nil ||
		out.String() != "  fake:\n    format: raw\n    upstreams:\n      - name: seed\n        url: \"http://h/\"\n        ttl: 8760h\n" {
		t.Errorf("repo-config --entry =\n%s%v", out.String(), err)
	}
	if err := dispatch([]string{"repo-config", "--format", "oci", "--upstream", "x"}, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "not a package format") {
		t.Errorf("repo-config for oci: %v", err)
	}
	if err := repoConfigCmd([]string{"--format", "fake"}, io.Discard, io.Discard); err == nil {
		t.Error("repo-config without an upstream")
	}
}

func TestPkgClientURLs(t *testing.T) {
	c := newPkgClient(pkgClientOptions{Mirror: "http://m:8080/", Prefix: "/npm/"})
	defer c.close()
	if c.repoBase() != "http://m:8080/npm" || c.url("/@s/n") != "http://m:8080/npm/@s/n" {
		t.Errorf("base %q, url %q", c.repoBase(), c.url("/@s/n"))
	}
	for u, want := range map[string]string{
		"http://m:8080/npm/a/-/a-1.tgz":    "a/-/a-1.tgz",
		"http://m:8080/npm/@s%2fn":         "@s/n",
		"http://upstream:9080/a/-/a-1.tgz": "",
		"http://m:8080/npmx/a":             "",
		"http://m:8080/npm/":               "",
	} {
		got, ok := c.pathOf(u)
		if got != want || ok != (want != "") {
			t.Errorf("pathOf(%s) = %q, %v; want %q", u, got, ok, want)
		}
	}
	for m, want := range map[string]string{"http://h:1": "", "http://h:1/": "", "http://h:1/npm/": "has a path", "h:1": "not a URL"} {
		err := checkPkgMirror(m)
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("checkPkgMirror(%s) = %v, want %q", m, err, want)
		}
	}
}

// TestIdleWarningIsOneLine: the packages that completed nothing are one
// warning, with five of them named, worded for the run (review 2 M1).
func TestIdleWarningIsOneLine(t *testing.T) {
	idle := []string{"a", "b", "c", "d", "e", "f", "g"}
	w := idleWarning(idle, 515, 5, false)
	if !strings.Contains(w, "7 of 515 packages completed no install in 5 s (a, b, c, d, e, …)") || !strings.Contains(w, "installs/s") {
		t.Errorf("installs: %q", w)
	}
	w = idleWarning(idle[:1], 515, 5, true)
	if !strings.Contains(w, "1 of 515 packages completed no pass over their metadata in 5 s (a)") || strings.Contains(w, "installs/s") {
		t.Errorf("metadata only: %q", w)
	}
}
```

`test/bench/loadgen/pkg_test.go`:

```go
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeFormat is a package format in a few dozen lines, registered for the
// tests only: a package is one metadata document served as it is and one
// file, and every set shares one index that prepare fetches. It is what the
// driver's phases are tested against, as the oci phases are tested against
// the caching proxy; the real formats have tests of their own.
type fakeFormat struct{}

func init() { registerPkgFormat(fakeFormat{}) }

type fakeProfile struct {
	V        int `json:"v"`
	Packages []struct {
		Name     string `json:"name"`
		Metadata int64  `json:"metadata"`
		File     int64  `json:"file"`
	} `json:"packages"`
}

func (p *fakeProfile) packages() int { return len(p.Packages) }

func (p *fakeProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Packages {
		docs += x.Metadata
		files += x.File
	}
	return int64(copies)*docs + files
}

func (p *fakeProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Packages {
		n += x.Metadata
	}
	return len(p.Packages), n
}

func (fakeFormat) name() string           { return "fake" }
func (fakeFormat) defaultProfile() string { return "profiles/fake.json" }
func (fakeFormat) lockfile() bool         { return true }
func (fakeFormat) metadataRow() string    { return "the fake document, served as stored" }
func (fakeFormat) renderCache() renderCache {
	return renderCache{Documents: 4, Bytes: 1 << 20, What: "documents"}
}

func (fakeFormat) repoYAML(upstream string) string {
	return "format: raw\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

func (fakeFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "fake")
	if err != nil {
		return nil, err
	}
	var p fakeProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (fakeFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*fakeProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Packages {
			name := benchStem(set, c) + "-" + x.Name
			file, err := g.random("fake/"+name+".bin", set+"/"+x.Name, x.File)
			if err != nil {
				return nil, nil, err
			}
			file.Path, file.Upstream = "f/"+name+".bin", "/f/"+name+".bin"
			doc := fmt.Sprintf(`{"name":%q,"file":%q,"pad":"`, name, file.Path)
			doc += strings.Repeat("x", max(int(x.Metadata)-len(doc)-2, 0)) + `"}`
			meta, err := g.document("fake/"+name+".json", []byte(doc))
			if err != nil {
				return nil, nil, err
			}
			meta.Path, meta.Upstream, meta.Rendered = "p/"+name, "/p/"+name, true
			out = append(out, pkgPackage{Set: set, Name: name, Profile: x.Name, Copy: c,
				Metadata: []pkgObject{meta}, Files: []pkgObject{file}})
		}
	}
	index, err := g.document("fake/index-"+set, []byte("index of "+set))
	if err != nil {
		return nil, nil, err
	}
	index.Path, index.Upstream = "i/"+set, "/i/"+set
	return out, []pkgObject{index}, nil
}

func (fakeFormat) handler(tree string, t *pkgTree) http.Handler {
	objects := map[string]pkgObject{}
	for _, s := range t.Sets {
		for _, o := range s.Shared {
			objects[o.Upstream] = o
		}
	}
	for _, p := range t.Packages {
		for _, o := range p.objects() {
			objects[o.Upstream] = o
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveObject(w, r, tree, o, "application/octet-stream")
	})
}

func (fakeFormat) prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch {
	var out []pkgFetch
	for _, o := range shared {
		f, body := c.metadata(ctx, o.Path, o.Path, nil)
		verifyBody(&f, body, o)
		out = append(out, f)
		if f.Err != nil {
			break
		}
	}
	return out
}

func (fakeFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	var out []pkgFetch
	if !c.filesOnly() {
		m := p.Metadata[0]
		f, body := c.metadata(ctx, m.Path, m.Path, nil)
		verifyBody(&f, body, m)
		if out = append(out, f); f.Err != nil {
			return out
		}
	}
	return append(out, c.file(ctx, c.url(p.Files[0].Path), p.Files[0]))
}

// fakeProfileFile writes a profile of three packages.
func fakeProfileFile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "packages": [
		{"name": "a", "metadata": 300, "file": 5000},
		{"name": "b", "metadata": 900, "file": 70000},
		{"name": "c", "metadata": 120, "file": 10}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// pkgProxy is a pull-through cache of a repo in a few dozen lines: the path
// under /<prefix>/ is asked of the upstream once, one fill per path at a
// time, and every answer is labelled as KissMirror labels it.
type pkgProxy struct {
	upstream, prefix string
	alwaysMiss       bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newPkgProxy(t *testing.T, upstream, prefix string, alwaysMiss bool) *httptest.Server {
	t.Helper()
	p := &pkgProxy{upstream: upstream, prefix: prefix, alwaysMiss: alwaysMiss, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func (p *pkgProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/"+p.prefix+"/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p.mu.Lock()
	fill := p.fills[path]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[path] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, held := p.held[path]
	p.mu.Unlock()
	state := "hit"
	if !held {
		state = "miss"
		resp, err := http.Get(p.upstream + "/" + path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		body, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		if !p.alwaysMiss {
			p.mu.Lock()
			p.held[path] = body
			p.mu.Unlock()
		}
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

// pkgFixture is a tiny fake profile, a tree directory and a proxy whose
// upstream is the address the phases serve on.
type pkgFixture struct {
	dir, tree, profile, listen string
	mirror                     *httptest.Server
}

func newPkgFixture(t *testing.T, alwaysMiss bool) *pkgFixture {
	t.Helper()
	dir := t.TempDir()
	f := &pkgFixture{dir: dir, tree: filepath.Join(dir, "tree"), profile: fakeProfileFile(t, dir), listen: freeAddr(t)}
	f.mirror = newPkgProxy(t, "http://"+f.listen, "fake", alwaysMiss)
	return f
}

func (f *pkgFixture) seed(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	out := filepath.Join(f.dir, "seed.json")
	args := append([]string{"--format", "fake", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--concurrency", "2", "--verify-sample", "2", "--out", out}, extra...)
	if err := seedCmd(args, testLog{t}, testLog{t}); err != nil {
		return nil, err
	}
	var rep map[string]any
	readJSON(t, out, &rep)
	return rep, nil
}

func (f *pkgFixture) cold(t *testing.T, extra ...string) (*pkgColdResults, string, error) {
	t.Helper()
	out := filepath.Join(f.dir, "cold.json")
	os.Remove(out)
	var log strings.Builder
	args := append([]string{"--format", "fake", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--no-metrics", "--out", out}, extra...)
	err := coldCmd(args, &log, testLog{t})
	if _, serr := os.Stat(out); serr != nil {
		return nil, log.String(), err
	}
	var r pkgColdResults
	readJSON(t, out, &r)
	return &r, log.String(), err
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestThePackageFormatsAreRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("fake"); !ok || f.name() != "fake" {
		t.Fatalf("lookup fake = %v, %v", f, ok)
	}
	if _, ok := lookupPkgFormat(formatOCI); ok {
		t.Error("oci is not a package format")
	}
	if !strings.Contains(pkgFormatHelp(), "fake") || !strings.Contains(unknownFormat("deb", true).Error(), "raw or oci") {
		t.Errorf("help %q, error %v", pkgFormatHelp(), unknownFormat("deb", true))
	}
	// cold takes no raw, and says so (review 1 M3).
	if err := unknownFormat("raw", false); !strings.Contains(err.Error(), `"raw" is not oci, nor`) {
		t.Errorf("cold's error: %v", err)
	}
	for _, name := range []string{"fake", formatRaw, formatOCI} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registering %s did not panic", name)
				}
			}()
			registerPkgFormat(namedFake{fakeFormat{}, name})
		}()
	}
}

type namedFake struct {
	fakeFormat
	n string
}

func (f namedFake) name() string { return f.n }

// TestTheTreeIsDeterministicAndSkipsWhatIsThere: a second generation of the
// same set writes nothing and names the same digests; every object's size
// and digest are its file's; a cold round names other packages.
func TestTheTreeIsDeterministicAndSkipsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	f := fakeFormat{}
	p, err := f.readProfile(fakeProfileFile(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	t1, err := writePkgSet(tree, f, p, "tiny", 1, warmSet, 2, &log)
	if err != nil {
		t.Fatal(err)
	}
	// Two copies of three packages: the documents and the index are
	// written, the second copy's files are hard links to the first's.
	if !strings.Contains(log.String(), "generated 10 files") || !strings.Contains(log.String(), "3 hard-linked") {
		t.Errorf("first generation: %s", log.String())
	}
	// A stale temporary file of an interrupted generation goes.
	stale := filepath.Join(tree, "fake", "x.bin.part")
	if err := os.WriteFile(stale, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	t2, err := writePkgSet(tree, f, p, "tiny", 1, warmSet, 2, &log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "generated 0 files") || !strings.Contains(log.String(), "13 already there") {
		t.Errorf("second generation: %s", log.String())
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("the stale .part file is still there")
	}
	a, _ := json.Marshal(t1.packagesOf(warmSet))
	b, _ := json.Marshal(t2.packagesOf(warmSet))
	if string(a) != string(b) {
		t.Error("a second generation named other objects")
	}
	for _, pk := range t2.Packages {
		for _, o := range pk.objects() {
			body, err := os.ReadFile(filepath.Join(tree, o.File))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			if int64(len(body)) != o.Size || "sha256:"+hex.EncodeToString(sum[:]) != o.Digest {
				t.Errorf("%s: %d bytes %x, the manifest says %d %s", o.File, len(body), sum, o.Size, o.Digest)
			}
		}
	}
	t3, err := writePkgSet(tree, f, p, "tiny", 1, coldSet(1), 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(t3.packagesOf(warmSet)); n != 6 {
		t.Errorf("the warm set has %d packages after a cold round, want 6", n)
	}
	names := map[string]bool{}
	for _, pk := range t3.Packages {
		if names[pk.Name] {
			t.Errorf("%s is in two sets", pk.Name)
		}
		names[pk.Name] = true
	}
	// The second copy's file is the first's, hard-linked; the cold round's
	// is its own.
	st1, _ := os.Stat(filepath.Join(tree, "fake", "bench1-b.bin"))
	st2, _ := os.Stat(filepath.Join(tree, "fake", "bench2-b.bin"))
	st3, _ := os.Stat(filepath.Join(tree, "fake", "cold1-bench1-b.bin"))
	if st1 == nil || st2 == nil || st3 == nil || !os.SameFile(st1, st2) || os.SameFile(st1, st3) {
		t.Error("the copies' files are not one file, or the cold round shares it")
	}
	// Each file once: the documents of both copies, one index, one of each
	// file (review 1 M1).
	if n := objectsBytes(t2.objectsOf(warmSet)); n != 2*(300+900+120)+int64(len("index of warm"))+5000+70000+10 {
		t.Errorf("the warm set holds %d bytes", n)
	}
	if !names["cold1-bench1-a"] || !names["bench2-c"] || t3.nextRound() != 2 {
		t.Errorf("names %v, next round %d", names, t3.nextRound())
	}
	if _, err := readPkgTree(filepath.Join(tree, "manifest.json"), "npm", false); err == nil || !strings.Contains(err.Error(), "not a npm tree") {
		t.Errorf("a fake tree read as npm: %v", err)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: pkgFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/cold.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The cold phase (bench OCI spec §5.2): images the mirror has never seen,
// pulled by many clients at once while the registry is serving. The warm run
// answers "how many runners does a warm node serve"; this one answers "what
// does a pull storm on images nobody has cached do" — how fast the mirror
// fills, whether it fetches each blob from the upstream once however many
// clients ask for it, and what a client waits while fills are in flight.
// Cold is where images differ most from raw files.

// Shapes of the cold phase.
const (
	// shapeStorm: every client pulls the same image at once, image after
	// image. The deduplication path: N clients, one fill per blob.
	shapeStorm = "storm"
	// shapeSpread: the cold set is dealt round-robin to the clients and
	// each pulls its own images, all at once. The fill-throughput path.
	shapeSpread = "spread"
)

// coldFollowed are the mirror's counters the cold phase reports: the
// client-facing ones run follows, and the upstream side, which is where a
// fill shows — requests and bytes to the registry, and the readers that
// joined a download already in flight instead of starting their own.
var coldFollowed = append(append([]string{}, followed...),
	"kissmirror_upstream_requests_total",
	"kissmirror_upstream_bytes_total",
	"kissmirror_download_readers_coalesced_total",
)

// coldResults is what the cold phase measured.
type coldResults struct {
	V        int    `json:"v"`
	Phase    string `json:"phase"`
	Format   string `json:"format"`
	Profile  string `json:"profile"`
	Label    string `json:"label,omitempty"`
	Mirror   string `json:"mirror"`
	Prefix   string `json:"prefix,omitempty"`
	Platform string `json:"platform"`
	Shape    string `json:"shape"`
	Round    int    `json:"round"`
	Copies   int    `json:"copies"`
	Images   int    `json:"images"`
	Clients  int    `json:"clients"` // as asked
	// ActiveClients are the clients that pulled: all of them in a storm,
	// at most one per image when the set is spread.
	ActiveClients int       `json:"active_clients"`
	StartedAt     time.Time `json:"started_at"`
	Seconds       float64   `json:"seconds"` // the wall time of the shape

	Pulls          int     `json:"pulls"`
	Failed         int     `json:"failed"`
	PullP50Seconds float64 `json:"pull_p50_seconds"`
	PullP95Seconds float64 `json:"pull_p95_seconds"`
	PullMaxSeconds float64 `json:"pull_max_seconds"`

	ClientBytes            int64   `json:"client_bytes"`
	RegistryBytes          int64   `json:"registry_bytes"`
	ClientBytesPerSecond   float64 `json:"client_bytes_per_second"`
	RegistryBytesPerSecond float64 `json:"registry_bytes_per_second"`

	// Blobs are the distinct configs and layers the pulls named, and
	// FetchesPerBlob how many of them the registry answered a GET for how
	// many times ("1": every blob once is the only good answer, "0" is a
	// blob the mirror already held, "2" a deduplication bug).
	Blobs          int            `json:"blobs"`
	FetchesPerBlob map[string]int `json:"fetches_per_blob"`
	// OverFetched lists every path of the round the registry answered more
	// than one GET for: blobs, manifests by digest, and tags, which are
	// allowed one GET and any number of HEADs (OCI spec §6.3).
	OverFetched []overFetch `json:"over_fetched,omitempty"`
	// Unfetched counts the paths the pulls named (tags, manifests by
	// digest, blobs) that the registry never answered a GET for: the mirror
	// held them already, so the round was not cold and its figures are warm
	// ones. The phase fails on it.
	Unfetched int `json:"unfetched"`
	// The HEADs the registry answered on the round's paths, by kind: on a
	// tag it is the mirror revalidating it (allowed in any number, OCI spec
	// §6.3); on a manifest by digest or a blob it is something else, reported
	// and not failed.
	TagHeads    int `json:"tag_heads"`
	DigestHeads int `json:"digest_manifest_heads"`
	BlobHeads   int `json:"blob_heads"`

	Warnings []string `json:"warnings"`

	ErrorSamples  []string           `json:"error_samples,omitempty"`
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

type overFetch struct {
	Path string `json:"path"`
	GETs int    `json:"gets"`
}

func coldCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cold", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		tree     = fs.String("tree", "bench-tree", "directory the images live in; the round is generated into it when missing")
		profile  = fs.String("profile", "profiles/oci.json", "the image (or package) shapes of the cold set (a file, else the copy built into loadgen); a package format's default is profiles/<format>.json")
		seed     = fs.Uint64("seed", 1, "seed of the generator and of the clients' platform choice")
		round    = fs.Int("round", 0, "the cold round: repositories cold<R>/<name>-<c> (packages cold<R>-bench<c>-<name>), digests no other round has; 0 (the default) is one more than the highest round the tree holds")
		copies   = fs.Int("cold-copies", 1, "copies of every image (or package) of the profile in the round")
		listen   = fs.String("listen", ":9080", "address the registry is served on (the mirror's oci repo points here)")
		mirror   = fs.String("mirror", "", "the mirror's base URL, e.g. http://host:8080")
		prefix   = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>, empty for the mirror's default OCI repo; a package format: the repo's path (default: the format's name)")
		platform = fs.String("platform", "linux/amd64", "the platform every pull asks for, or any (one of the image's, at random)")
		shape    = fs.String("shape", shapeStorm, "storm (every client pulls the same image at once, image after image) or spread (the set dealt round-robin, all at once)")
		clients  = fs.Int("clients", 20, "concurrent clients, three connections each")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request (a cold layer crosses two links)")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it")
		label    = fs.String("label", "", "name of this measurement in the report")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the phase")
		out      = fs.String("out", "", "write the results as JSON to this file")
		format   = fs.String("format", formatOCI, "oci (images and a registry) "+pkgFormatHelp()+" (packages and their upstream)")
		lockfile = fs.Bool("lockfile", false, "a package format that has lockfiles (npm): install the files only, and leave the metadata for the mirror to fetch")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	switch {
	case *mirror == "":
		return fmt.Errorf("loadgen: --mirror is required")
	case *clients < 1:
		return fmt.Errorf("loadgen: --clients must be at least 1")
	case *round < 0:
		return fmt.Errorf("loadgen: --round must be at least 1 (or 0 for the next round of the tree)")
	case *shape != shapeStorm && *shape != shapeSpread:
		return fmt.Errorf("loadgen: --shape %q is not storm or spread", *shape)
	}
	if *format != formatOCI {
		f, ok := lookupPkgFormat(*format)
		if !ok {
			return unknownFormat(*format, false)
		}
		if flagSet(fs, "platform") {
			return fmt.Errorf("loadgen: --platform does not apply to --format %s", *format)
		}
		o := pkgColdOptions{
			Tree: *tree, Profile: *profile, Listen: *listen, Mirror: *mirror, Prefix: *prefix, Shape: *shape,
			Label: *label, Metrics: *metrics, Out: *out, Seed: *seed, Round: *round, Copies: *copies, Clients: *clients,
			Timeout: *timeout, Insecure: *insecure, Scrape: !*noScrape, Lockfile: *lockfile,
		}
		if !flagSet(fs, "profile") {
			o.Profile = f.defaultProfile()
		}
		if o.Prefix == "" {
			o.Prefix = f.name()
		}
		return coldPkg(f, o, stdout)
	}
	if *lockfile {
		return fmt.Errorf("loadgen: --lockfile does not apply to --format oci")
	}
	if err := checkOCIMirror(*mirror); err != nil {
		return err
	}
	p, err := readProfile(*profile)
	if err != nil {
		return err
	}
	if *round == 0 {
		existing, err := readOCITree(filepath.Join(*tree, "manifest.json"), true)
		if err != nil {
			return err
		}
		*round = nextRound(existing)
	}
	set := coldSet(*round)
	fmt.Fprintf(stdout, "generating round %d (%d cop%s of profile %s) in %s\n", *round, *copies, plural(*copies, "y", "ies"), p.name, *tree)
	t, err := writeSet(*tree, p, *seed, set, *copies, stdout)
	if err != nil {
		return err
	}
	images := withPlatform(t.imagesOf(set), *platform)
	if len(images) == 0 {
		return fmt.Errorf("loadgen: no image of round %d has the platform %s", *round, *platform)
	}
	reg := newSeedRegistry(*tree, t)
	srv, addr, err := serveRegistry(reg, *listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "registry on http://%s/v2/ (the whole tree)\n", addr)

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}
	res, err := cold(context.Background(), coldOptions{
		Pull: pullOptions{Mirror: *mirror, Prefix: *prefix, Timeout: *timeout, VerifyBlobs: true, Insecure: *insecure,
			MissHint: hintUpstream},
		Registry: reg, Images: images, Platform: *platform, Shape: *shape, Clients: *clients, Seed: *seed,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	res.Profile, res.Label, res.Round, res.Copies = p.name, *label, *round, *copies
	if res.cached() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("round %d was already cached on this mirror: %d paths never reached "+
			"the registry, so these are warm figures; use a new --round, or omit it (the next round is chosen from the tree)",
			res.Round, res.Unfetched))
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	if res.Failed > 0 || len(res.OverFetched) > 0 {
		return fmt.Errorf("loadgen: cold: %d of %d pulls failed and %d objects were fetched from the registry more than once",
			res.Failed, res.Pulls, len(res.OverFetched))
	}
	if res.cached() {
		return fmt.Errorf("loadgen: cold: round %d was already cached on this mirror (%d paths never reached the registry): "+
			"use a new --round, or omit it", res.Round, res.Unfetched)
	}
	return nil
}

// cached reports whether the round was already on the mirror: paths that
// were answered and never reached the registry. It is only said of a phase in
// which every pull succeeded: when pulls failed, the failure is what happened
// (a routing mistake, a mirror that cannot reach the registry), and a round
// that nobody could pull is not a cached one.
func (r *coldResults) cached() bool { return r.Unfetched > 0 && r.Failed == 0 }

// nextRound is one more than the highest cold round the tree holds, 1 for a
// tree with none. The tree lives with the client, so a second measurement
// gets an unseen round by default; a mirror that already holds the round
// anyway (an old mirror, a fresh tree) is caught by the unfetched check.
func nextRound(t *ociTree) int {
	highest := 0
	for set := range t.Sets {
		if n, err := strconv.Atoi(strings.TrimPrefix(set, "cold")); err == nil && strings.HasPrefix(set, "cold") {
			highest = max(highest, n)
		}
	}
	return highest + 1
}

// withPlatform keeps the images that have the platform, or all of them for
// "any".
func withPlatform(images []ociImage, platform string) []ociImage {
	if platform == "any" {
		return images
	}
	var out []ociImage
	for _, im := range images {
		for _, p := range im.Platforms {
			if p.Platform == platform {
				out = append(out, im)
				break
			}
		}
	}
	return out
}

type coldOptions struct {
	Pull       pullOptions
	Registry   *seedRegistry
	Images     []ociImage
	Platform   string
	Shape      string
	Clients    int
	Seed       uint64
	MetricsURL string
	Scrape     bool
}

// coldTally is what the clients report, under one lock: a cold phase is
// minutes of large transfers, and a lock per whole pull costs nothing.
type coldTally struct {
	mu      sync.Mutex
	times   hist
	pulls   int
	failed  int
	bytes   int64
	samples []string
	pulled  map[string]bool // blob and manifest paths the pulls named, by registry path
}

func (c *coldTally) add(elapsed time.Duration, n int64, err error, paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pulls++
	c.bytes += n
	for _, p := range paths {
		c.pulled[p] = true
	}
	if err != nil {
		c.failed++
		if len(c.samples) < 10 {
			c.samples = append(c.samples, err.Error())
		}
		return
	}
	c.times.add(elapsed)
}

// cold runs one shape and reads what the registry was asked.
func cold(ctx context.Context, o coldOptions, stdout io.Writer) (*coldResults, error) {
	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the phase goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}
	sentBefore := o.Registry.bytesSent()

	// Spread deals the images to the clients: with more clients than images
	// the others would sit idle and the figure would claim them, so only as
	// many clients as images pull, and the report says so.
	active := o.Clients
	var warnings []string
	if o.Shape == shapeSpread && active > len(o.Images) {
		active = len(o.Images)
		warnings = append(warnings, fmt.Sprintf("spread deals one image per client: %d clients were asked for and %d pulled, "+
			"one per image of the round (raise --cold-copies for more)", o.Clients, active))
	}
	pullers := make([]*puller, active)
	rnds := make([]*rand.Rand, active)
	for i := range pullers {
		pullers[i] = newPuller(o.Pull)
		rnds[i] = rand.New(rand.NewPCG(o.Seed, uint64(i)))
	}
	defer func() {
		for _, p := range pullers {
			p.close()
		}
	}()
	tally := &coldTally{pulled: map[string]bool{}}
	one := func(i int, im *ociImage) {
		platform := platformOf(im, o.Platform, rnds[i])
		var n int64
		var paths []string
		t0 := time.Now()
		err := pullers[i].pull(ctx, im, platform, func(f fetch) {
			n += f.N
			if f.Err != nil {
				// Only an answered path says where the mirror got it
				// from: a failed one reached nothing, cached or not.
				return
			}
			switch {
			case f.Class == classBlob:
				paths = append(paths, "/v2/"+im.Repository+"/blobs/"+f.Digest)
			case f.Digest == im.Digest:
				// The tag's document is asked for by tag.
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+im.Tag)
			default:
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+f.Digest)
			}
		})
		tally.add(time.Since(t0), n, err, paths)
	}

	fmt.Fprintf(stdout, "cold %s: %d clients, %d images, platform %s, through %s\n",
		o.Shape, active, len(o.Images), o.Platform, o.Pull.Mirror)
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	start := time.Now()
	var wg sync.WaitGroup
	switch o.Shape {
	case shapeStorm:
		for k := range o.Images {
			for i := range active {
				wg.Add(1)
				go func() { defer wg.Done(); one(i, &o.Images[k]) }()
			}
			wg.Wait()
			fmt.Fprintf(stdout, "  %s: %d pulls in %.1f s so far\n", o.Images[k].Repository, active, time.Since(start).Seconds())
		}
	case shapeSpread:
		for i := range active {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := i; k < len(o.Images); k += active {
					one(i, &o.Images[k])
				}
			}()
		}
		wg.Wait()
	}
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	seconds := elapsed.Seconds()
	res := &coldResults{
		V: resultsVersion, Phase: "cold", Format: formatOCI, Mirror: o.Pull.Mirror, Prefix: o.Pull.Prefix,
		Platform: o.Platform, Shape: o.Shape, Images: len(o.Images), Clients: o.Clients, ActiveClients: active,
		Warnings:  append([]string{}, warnings...),
		StartedAt: start.UTC(), Seconds: seconds,
		Pulls: tally.pulls, Failed: tally.failed, ErrorSamples: tally.samples,
		PullP50Seconds: tally.times.quantile(0.50), PullP95Seconds: tally.times.quantile(0.95), PullMaxSeconds: tally.times.max,
		ClientBytes: tally.bytes, RegistryBytes: o.Registry.bytesSent() - sentBefore,
	}
	if seconds > 0 {
		res.ClientBytesPerSecond = float64(res.ClientBytes) / seconds
		res.RegistryBytesPerSecond = float64(res.RegistryBytes) / seconds
	}
	res.fetches(o.Images, tally.pulled, o.Registry.snapshot())
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, coldFollowed)
		res.MetricsTotals = map[string]float64{}
		for _, f := range coldFollowed {
			res.MetricsTotals[f] = total(res.MetricsDelta, f)
		}
	}
	return res, nil
}

// fetches reads the registry's counts for the round: how many GETs each
// blob the pulls named was answered, and every path of the round's
// repositories that was answered more than one GET. The paths are those the
// registry saw, whatever the mirror asked — a mirror that fetched an index by
// digest after resolving its tag, or a blob that no client asked for, is
// counted too.
func (r *coldResults) fetches(images []ociImage, pulled map[string]bool, counts map[string]int) {
	repos := map[string]bool{}
	for _, im := range images {
		repos[im.Repository] = true
	}
	r.FetchesPerBlob = map[string]int{}
	for path := range pulled {
		gets := counts[countKey("GET", path)]
		if gets == 0 {
			r.Unfetched++
		}
		if !strings.Contains(path, "/blobs/") {
			continue
		}
		r.Blobs++
		r.FetchesPerBlob[strconv.Itoa(gets)]++
	}
	for key, n := range counts {
		method, path, _ := strings.Cut(key, " ")
		name, kind, ref := splitRoute(strings.TrimPrefix(path, "/v2/"))
		if !repos[name] {
			continue
		}
		switch {
		case method == "HEAD" && kind == "blobs":
			r.BlobHeads += n
		case method == "HEAD" && strings.HasPrefix(ref, "sha256:"):
			r.DigestHeads += n
		case method == "HEAD":
			r.TagHeads += n
		case method == "GET":
			if n > 1 {
				r.OverFetched = append(r.OverFetched, overFetch{Path: path, GETs: n})
			}
		}
	}
	sort.Slice(r.OverFetched, func(i, j int) bool { return r.OverFetched[i].Path < r.OverFetched[j].Path })
}

// Markdown is the cold phase's report.
func (r *coldResults) Markdown() string {
	var b strings.Builder
	title := "## KissMirror load generator, oci cold — " + r.Shape
	if r.Label != "" {
		title += ", " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if r.Prefix != "" {
		repo = "prefix `" + r.Prefix + "`"
	}
	clients := fmt.Sprintf("%d clients", r.Clients)
	if r.ActiveClients != r.Clients {
		clients = fmt.Sprintf("%d clients asked for, %d pulled", r.Clients, r.ActiveClients)
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %s, platform %s\n", r.Mirror, repo, clients, r.Platform)
	cold := ""
	if r.Unfetched == 0 && len(r.OverFetched) == 0 && r.Failed == 0 {
		// Every pull succeeded and every path it named reached the
		// registry exactly once.
		cold = ", never pulled through this mirror before"
	}
	fmt.Fprintf(&b, "- round %d: %d images (%d cop%s of profile `%s`)%s\n",
		r.Round, r.Images, r.Copies, plural(r.Copies, "y", "ies"), r.Profile, cold)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.1f s | %s (%.1f MB/s) | %s (%.1f MB/s) |\n\n",
		r.Pulls, r.Failed, ms(r.PullP50Seconds), ms(r.PullP95Seconds), ms(r.PullMaxSeconds), r.Seconds,
		human(float64(r.ClientBytes)), r.ClientBytesPerSecond/1e6, human(float64(r.RegistryBytes)), r.RegistryBytesPerSecond/1e6)

	fmt.Fprintf(&b, "Upstream fetches per blob (%d blobs): %s", r.Blobs, fetchesText(r.FetchesPerBlob))
	switch {
	case len(r.OverFetched) > 0:
		fmt.Fprintf(&b, " — **%d objects were fetched more than once: a deduplication failure**\n\n", len(r.OverFetched))
		fmt.Fprintln(&b, "| path | GETs |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, o := range r.OverFetched {
			fmt.Fprintf(&b, "| `%s` | %d |\n", o.Path, o.GETs)
		}
		fmt.Fprintln(&b)
	case r.Failed > 0:
		fmt.Fprintf(&b, " — **%d of %d pulls failed** (see the errors below)\n\n", r.Failed, r.Pulls)
	case r.cached():
		fmt.Fprintf(&b, " — **%d paths never reached the registry: the round was already cached, and these are not cold figures**\n\n",
			r.Unfetched)
	default:
		fmt.Fprint(&b, " — every blob once, however many clients asked\n\n")
	}
	fmt.Fprintf(&b, "- the registry answered %d HEADs on tags (revalidations, allowed in any number), %d on manifests by digest "+
		"and %d on blobs\n\n", r.TagHeads, r.DigestHeads, r.BlobHeads)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}

	if len(r.MetricsDelta) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
	}
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(&b, "Errors (first few, verbatim):")
		fmt.Fprintln(&b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// fetchesText is "1 GET × 34 blobs", or the distribution when it is not
// that.
func fetchesText(m map[string]int) string {
	keys := make([]int, 0, len(m))
	for k := range m {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d GET%s × %d blobs", k, plural(k, "", "s"), m[strconv.Itoa(k)]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
```

`test/bench/loadgen/main.go`:

```go
// Command loadgen is the KissMirror load generator of spec §13.1: cache hits
// from many concurrent clients, with a mix of small metadata files and large
// files, over plain HTTP and over HTTPS.
//
// It is a separate program rather than a sub-command of the product binary
// (plan D, ruling 8): a benchmark client has no business in the binary users
// install, and keeping it out means it can grow flags without growing
// `kissmirror --help`. `make bench` builds it to bin/loadgen and runs it
// against a loopback instance; bench/scaleway/run.sh cross-compiles the same
// program and runs it from the client VM against the server VM.
//
// Two phases:
//
//	loadgen seed --tree DIR --listen :9080 --mirror http://host:8080/bench/
//	loadgen run  --manifest DIR/manifest.json --mirror http://host:8080/bench/ \
//	    --clients 200 --duration 60s --out results.json
//
// seed writes a deterministic tree, serves it over HTTP as the raw upstream
// the mirror's bench repo points at, and pulls every file once through the
// mirror so that the run phase measures hits and nothing else. run replays
// that manifest from N clients for D seconds and reports requests/s, bytes/s
// and latency percentiles per class, plus the deltas of the mirror's own
// counters over the same window.
//
// The two phases are separate commands because they run at different times on
// the cloud bench (seed once, bench per configuration) and because a seed that
// stayed alive would let a revalidation reach the upstream in the middle of a
// measurement. The bench repo's ttl is a year for the same reason.
//
// With --format oci (bench OCI spec) the same phases drive container images:
// seed generates images shaped by a profile of real ones, serves them as a
// registry and pulls every one through the mirror; run pulls the warm images
// as a runtime does; and a third phase, cold, serves the registry again and
// pull-storms a round of images the mirror has never seen, failing when any
// blob was fetched from the registry more than once:
//
//	loadgen seed --format oci --tree DIR --listen :9080 --mirror http://host:8080
//	loadgen cold --tree DIR --listen :9080 --mirror http://host:8080 --clients 20
//	loadgen run  --format oci --tree DIR --mirror http://host:8080 --clients 50 --duration 60s
//
// Each phase owns its upstream's lifetime: nothing serves while run measures.
//
// With --format npm (bench packages spec; pypi and apt the same way) the
// three phases drive packages: generated from a profile of real ones, served
// by an upstream of the format's own shape, and installed as the format's
// client installs — metadata, then files. The figure is metadata service,
// which a hit renders or reads rather than sends with sendfile:
//
//	loadgen seed --format npm --tree DIR --listen :9080 --mirror http://host:8080
//	loadgen cold --format npm --tree DIR --listen :9080 --mirror http://host:8080 --clients 20
//	loadgen run  --format npm --tree DIR --mirror http://host:8080 --clients 50 --duration 60s
//	loadgen repo-config --format npm --upstream http://seed:9080/
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// errFlags says that the flag package has already printed what was wrong with
// the command line, and its usage with it: main exits 2 and says nothing more.
var errFlags = errors.New("loadgen: bad flags")

const usage = `loadgen — the KissMirror benchmark client (spec §13.1)

Usage:
  loadgen seed [flags]   generate the tree, serve it as a raw upstream, fill the cache
                         (--format oci: generate images, serve them as a registry, pull them all)
  loadgen cold [flags]   oci: serve the registry, pull-storm a round of images the mirror never saw
                         (--format <package format>: install-storm a round of packages)
  loadgen run  [flags]   N clients for D seconds against the filled cache (--format oci: image pulls,
                         --format <package format>: installs)
  loadgen repo-config --format <package format> --upstream URL
                         the bench repo's entry of the mirror's configuration, for the scripts

The package formats are generated packages behind an upstream of their own, installed the
way their clients install (bench packages spec); "loadgen seed -h" lists the ones built in.

Run "loadgen seed -h", "loadgen cold -h" or "loadgen run -h" for the flags of a phase.`

func main() {
	err := dispatch(os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case err == nil:
	case errors.Is(err, errFlags):
		os.Exit(2)
	default:
		// Every error the program makes carries its own "loadgen:" prefix.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dispatch(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("loadgen: no phase named")
	}
	switch args[0] {
	case "seed":
		return seedCmd(args[1:], stdout, stderr)
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "cold":
		return coldCmd(args[1:], stdout, stderr)
	case "repo-config":
		return repoConfigCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	fmt.Fprintln(stderr, usage)
	return fmt.Errorf("loadgen: %q is not a phase (seed, cold, run) or repo-config", args[0])
}
```

`test/bench/loadgen/pkg.go`:

```go
package main

import (
	"context" //nolint:gosec // npm's dist.shasum is a sha1, and the generator must write one
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The package scenarios (bench packages spec): npm, pypi and apt. What they
// share is here and in the pkg_*.go files — the phases, the tree's manifest,
// the counting upstream, the client — and what differs per format is one
// value of the pkgFormat interface, registered from the format's own file.
// A format is added by writing its files and nothing else: the phases, the
// flags' help and `repo-config` find it in the registry by its name.
//
// Where raw measures files and oci measures pulls, these measure metadata
// service: the mirror answers a package's metadata from what it stored,
// and for npm and pypi through an in-memory render cache, doing work on every
// hit that a file's sendfile never does. A file (a tarball, a wheel, a .deb)
// is raw bytes again. Every install is therefore two kinds of request, and
// the report has a row for each: metadata and file.

// The classes of a package install's requests, which are the rows of its
// report.
const (
	classMetadata = "metadata"
	classFile     = "file"
)

// pkgTreeVersion is the version of the tree manifest the package formats
// write: 3, after raw's 1 and oci's 2, so that a phase handed another
// scenario's tree stops at the version check instead of misreading it.
const pkgTreeVersion = 3

// pkgFormat is what differs per package format (bench packages spec §2).
// Its methods are called by the phases in pkg_seed.go, pkg_cold.go and
// pkg_run.go, never by another format.
type pkgFormat interface {
	pkgGenerator
	// defaultProfile is the profile the phases read when --profile is not
	// given: "profiles/<name>.json", which is built into loadgen.
	defaultProfile() string
	// repoYAML is the body of the bench repo's entry in the mirror's
	// configuration — its format and its upstream, with ttl 8760h so that no
	// page revalidates while run measures — without the repo's own name,
	// which `repo-config` writes above it. upstream is the seed's URL.
	repoYAML(upstream string) string
	// renderCache is the mirror's in-memory cache of rendered metadata for
	// this format (bench packages spec §6); the zero value is a format that
	// has none.
	renderCache() renderCache
	// lockfile reports whether `cold --lockfile` applies: installs that ask
	// for the files only, as a client with a lockfile does, and leave the
	// metadata for the mirror to fetch itself.
	lockfile() bool

	// readProfile reads a profile of this format, from a file or from the
	// copy built into loadgen (readProfileBytes).
	readProfile(path string) (pkgProfile, error)
	// handler serves the tree as the upstream, every set of it. The phases
	// wrap it in the counting upstream (pkgUpstream): it only answers.
	handler(tree string, t *pkgTree) http.Handler
	// prepare is what a client does once before its installs in each phase
	// (apt's update), with the set's shared objects; nil for npm and pypi.
	prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch
	// install is one install of one package as the client does it
	// (bench packages spec §4), each request classed metadata or file and
	// checked against the tree. It stops at the first failure, which is the
	// last fetch's Err. Files are asked for with c.file, which a
	// metadata-only run answers without a request (pkgClientOptions).
	install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch
	// metadataRow says what the metadata row of this format holds and how
	// the mirror answers it, for the report (the formats differ: npm's
	// packument is rendered, pypi's .metadata and apt's index are sent from
	// the store).
	metadataRow() string
}

// pkgGenerator is the part of a format that writes a set: all that
// writePkgSet needs of it.
type pkgGenerator interface {
	// name is the --format name, the bench repo's format, and the repo's
	// default name and prefix.
	name() string
	// generate writes copies of every package of the profile into the tree
	// as the set (warmSet or coldSet(R)) and returns them, with the
	// objects the whole set shares (apt's InRelease and index; none for npm
	// and pypi). g writes the files and knows what is already there.
	generate(g *pkgGen, p pkgProfile, set string, copies int) (packages []pkgPackage, shared []pkgObject, err error)
}

// pkgProfile is a format's profile, as its readProfile returns it.
type pkgProfile interface {
	// packages is how many packages one copy of the profile holds.
	packages() int
	// rendered is what one copy puts through the render cache when every
	// package is installed once: the documents and their bytes.
	rendered() (docs int, bytes int64)
	// footprint is about what copies copies of the profile write into the
	// tree: every document of every copy, and the random files once, since
	// the copies of a set share their content and are hard-linked
	// (pkgGen.random). The free-space check before a generation reads it.
	footprint(copies int) int64
}

// renderCache is the bound of a format's render cache (bench packages spec
// §6): at most Documents entries and, when Bytes is not zero, Bytes bytes.
// What names its entries in a report: "documents", "projects".
type renderCache struct {
	Documents int
	Bytes     int64
	What      string
}

// pkgFormats are the registered package formats, by name.
var (
	pkgFormatsMu sync.Mutex
	pkgFormats   = map[string]pkgFormat{}
)

// registerPkgFormat adds a format; each format's file calls it from an
// init function. A name taken twice, or raw's or oci's, is a programming
// error.
func registerPkgFormat(f pkgFormat) {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	n := f.name()
	if n == formatRaw || n == formatOCI || n == "" || pkgFormats[n] != nil {
		panic("loadgen: package format " + strconv.Quote(n) + " registered twice or reserved")
	}
	pkgFormats[n] = f
}

// lookupPkgFormat finds a registered format by its --format name.
func lookupPkgFormat(name string) (pkgFormat, bool) {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	f, ok := pkgFormats[name]
	return f, ok
}

// pkgFormatNames are the registered names, sorted.
func pkgFormatNames() []string {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	return slices.Sorted(maps.Keys(pkgFormats))
}

// pkgFormatHelp is the part of a --format help that names the package
// formats, read from the registry when the flags are defined.
func pkgFormatHelp() string {
	return "or a package format (" + strings.Join(pkgFormatNames(), ", ") + ")"
}

// unknownFormat is the error of a --format a phase does not take: seed and
// run take raw, cold does not.
func unknownFormat(format string, withRaw bool) error {
	builtin := "oci"
	if withRaw {
		builtin = "raw or oci"
	}
	return fmt.Errorf("loadgen: --format %q is not %s, nor a package format (%s)", format, builtin, strings.Join(pkgFormatNames(), ", "))
}

// flagSet reports whether a flag was given on the command line, which is
// how a phase tells a default from a choice: a package format's --profile
// and --prefix default to its own, and a flag that does not apply to it is
// refused only when someone set it.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// benchStem is the name every package of a copy starts with: bench<c> in
// the warm set and cold<R>-bench<c> in round R, so that no two sets, and no
// two copies, share a package name (bench packages spec §3.2).
func benchStem(set string, n int) string {
	if set == warmSet {
		return fmt.Sprintf("bench%d", n)
	}
	return fmt.Sprintf("%s-bench%d", set, n)
}

// pkgTree is the tree's manifest for the package formats (spec §3.2):
// every package of every set, with the path, size and digest of each of its
// metadata documents and files, so that seed, cold and run check what they
// are served without reading the tree, and cold knows which upstream paths
// a round must fetch.
type pkgTree struct {
	V        int               `json:"v"`
	Format   string            `json:"format"`
	Sets     map[string]pkgSet `json:"sets"`
	Packages []pkgPackage      `json:"packages"`
}

// pkgSet says how a set was generated, and holds what its packages share.
type pkgSet struct {
	Profile string      `json:"profile"`
	Seed    uint64      `json:"seed"`
	Copies  int         `json:"copies"`
	Shared  []pkgObject `json:"shared,omitempty"`
}

// pkgPackage is one package of a set: what a client installs.
type pkgPackage struct {
	Set string `json:"set"`
	// Name is the package's name in its format (bench1-lodash,
	// @bench1-babel/core, a project, a .deb's package).
	Name string `json:"name"`
	// Profile names the profile entry it copies, and Copy which copy.
	Profile  string      `json:"profile"`
	Copy     int         `json:"copy"`
	Metadata []pkgObject `json:"metadata"`
	Files    []pkgObject `json:"files"`
}

// pkgObject is one document or file of the tree.
type pkgObject struct {
	// Path is where a client asks for it, relative to the repo's prefix.
	Path string `json:"path"`
	// Upstream is the path the mirror fetches it from, as the upstream
	// counts it: cold requires exactly one GET of it per round. Empty for
	// an object the bench never makes the mirror fetch (npm's full
	// document, which no install asks for).
	Upstream string `json:"upstream,omitempty"`
	// File is where its bytes are, relative to the tree.
	File string `json:"file"`
	// Size and Digest (sha256:<hex>) are the file's. Whether a client can
	// compare them with a body as it is served is the format's business: a
	// mirror rewrites some metadata on the way out.
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	// Key is what a random file was generated from, and how a second
	// generation finds it without writing it again.
	Key string `json:"key,omitempty"`
	// Hashes are other digests a format's documents quote, by algorithm
	// ("sha512", "sha1"), in hex.
	Hashes map[string]string `json:"hashes,omitempty"`
	// Rendered marks a document the mirror serves through its render cache,
	// which the report's working-set statement counts (spec §6).
	Rendered bool `json:"rendered,omitempty"`
}

// packagesOf returns the packages of one set, in the tree's order.
func (t *pkgTree) packagesOf(set string) []pkgPackage {
	var out []pkgPackage
	for _, p := range t.Packages {
		if p.Set == set {
			out = append(out, p)
		}
	}
	return out
}

// bytes is what the tree holds on disk.
func (t *pkgTree) bytes() int64 {
	return objectsBytes(t.objectsOf(""))
}

// objectsOf is every object of one set, or of every set for "", shared
// ones included, as often as the packages list them.
func (t *pkgTree) objectsOf(set string) []pkgObject {
	var out []pkgObject
	for name, s := range t.Sets {
		if set == "" || name == set {
			out = append(out, s.Shared...)
		}
	}
	for _, p := range t.Packages {
		if set == "" || p.Set == set {
			out = append(out, p.objects()...)
		}
	}
	return out
}

// objectsBytes is what objects hold on disk: a file listed by several
// packages (apt's InRelease and index, which every install of a suite
// fetches) counts once, and so do the files of several copies that share
// one generated content (pkgGen.random hard-links them).
func objectsBytes(objects []pkgObject) int64 {
	seen := map[string]bool{}
	var n int64
	for _, o := range objects {
		id := o.File
		if o.Key != "" {
			id = "key:" + o.Key
		}
		if !seen[id] {
			seen[id] = true
			n += o.Size
		}
	}
	return n
}

// objects are the package's metadata and files, metadata first.
func (p *pkgPackage) objects() []pkgObject {
	return append(append([]pkgObject{}, p.Metadata...), p.Files...)
}

// withSet replaces one set's packages and description and keeps the rest,
// as ociTree.withSet does.
func (t *pkgTree) withSet(set string, info pkgSet, packages []pkgPackage) {
	kept := t.Packages[:0:0]
	for _, p := range t.Packages {
		if p.Set != set {
			kept = append(kept, p)
		}
	}
	t.Packages = append(kept, packages...)
	if t.Sets == nil {
		t.Sets = map[string]pkgSet{}
	}
	t.Sets[set] = info
}

// nextRound is one more than the highest cold round the tree holds.
func (t *pkgTree) nextRound() int {
	highest := 0
	for set := range t.Sets {
		if rest, ok := strings.CutPrefix(set, "cold"); ok {
			if n, err := strconv.Atoi(rest); err == nil {
				highest = max(highest, n)
			}
		}
	}
	return highest + 1
}

// readPkgTree reads a tree's manifest for format. A missing file is an empty
// tree when missingOK, which is how seed and cold start on a new directory.
func readPkgTree(path, format string, missingOK bool) (*pkgTree, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && missingOK {
		return &pkgTree{V: pkgTreeVersion, Format: format, Sets: map[string]pkgSet{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	var t pkgTree
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("loadgen: %s: %w", path, err)
	}
	if t.V != pkgTreeVersion || t.Format != format {
		return nil, fmt.Errorf("loadgen: %s is not a %s tree of version %d (format %q, version %d): seed it with `loadgen seed --format %s`, or name another --tree",
			path, format, pkgTreeVersion, t.Format, t.V, format)
	}
	return &t, nil
}

// writePkgSet generates one set into the tree, records it in the tree's
// manifest beside the sets already there, and returns the whole tree.
func writePkgSet(tree string, f pkgGenerator, p pkgProfile, profileName string, seed uint64, set string, copies int, stdout io.Writer) (*pkgTree, error) {
	if copies < 1 {
		return nil, fmt.Errorf("loadgen: %d copies: at least one is needed", copies)
	}
	path := filepath.Join(tree, "manifest.json")
	t, err := readPkgTree(path, f.name(), true)
	if err != nil {
		return nil, err
	}
	g, err := newPkgGen(tree, seed, t)
	if err != nil {
		return nil, err
	}
	if err := checkFreeSpace(tree, set, p.footprint(copies)-objectsBytes(t.objectsOf(set))); err != nil {
		return nil, err
	}
	packages, shared, err := f.generate(g, p, set, copies)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(stdout, "generated %d files (%s) for the %s set, %d hard-linked to another copy's, %d already there\n",
		g.written, human(float64(g.writtenBytes)), set, g.linked, g.skipped)
	t.withSet(set, pkgSet{Profile: profileName, Seed: seed, Copies: copies, Shared: shared}, packages)
	if err := writeJSON(path, t); err != nil {
		return nil, err
	}
	return t, nil
}

// readProfileBytes reads a profile's file, or the copy built into loadgen
// when there is no such file and the path names a committed profile of the
// format (profiles/<format>.json or profiles/<format>-small.json, bare or
// with the directory, with or without .json), as readProfile does for oci.
// It checks the version and returns the profile's name for the results.
func readProfileBytes(path, format string) (b []byte, name string, err error) {
	b, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		base := strings.TrimSuffix(strings.TrimPrefix(path, "profiles/"), ".json")
		if base == format || base == format+"-small" {
			b, err = profiles.ReadFile("profiles/" + base + ".json")
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: profile: %w", err)
	}
	var v struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, "", fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if v.V != profileVersion {
		return nil, "", fmt.Errorf("loadgen: profile %s: version %d, this loadgen reads version %d", path, v.V, profileVersion)
	}
	return b, profileNameOf(path), nil
}

// profileNameOf is what results call a profile: its file name without
// .json, as for oci.
func profileNameOf(path string) string { return strings.TrimSuffix(filepath.Base(path), ".json") }
```

`test/bench/loadgen/pkg_client.go`:

```go
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The client of the package formats: one keep-alive HTTP client per bench
// client, and the requests of an install, read and checked. A format's
// install and prepare are written with it; the phases give each of their
// clients one.

// pkgConns is the number of connections a package client keeps (bench
// packages spec §4: "up to three"), as npm, pip and apt open a few.
const pkgConns = 3

// metadataLimit bounds how much of a metadata document is read: the
// mirror's own limit on an npm document is 64 MiB, and a body longer than
// the tree says is a failure anyway.
const metadataLimit = 128 << 20

// pkgClientOptions say where and how a package client asks.
type pkgClientOptions struct {
	// Mirror is the mirror's base URL, the scheme and host; Prefix is the
	// bench repo's path under it, without slashes.
	Mirror string
	Prefix string
	// Timeout is the deadline of one request.
	Timeout time.Duration
	// VerifyFiles hashes every file and compares its digest: seed and cold
	// do, and the warm run does not, where hashing every byte on the client
	// would make it the bottleneck of a throughput figure. Metadata is
	// always checked (bench packages spec §4).
	VerifyFiles bool
	Insecure    bool
	// FilesOnly is cold --lockfile: an install asks for its files only.
	FilesOnly bool
	// MetadataOnly is run --metadata-only: an install's files are not asked
	// for (file answers a Skipped fetch), so that a client loops on the
	// metadata an install reads, which is what a render cache serves and
	// what whole installs cannot show once the files fill the link.
	MetadataOnly bool
}

// pkgFetch is one request of an install, as the phases account for it. N is
// the number of body bytes read, which a failed request reports too.
type pkgFetch struct {
	Class   string
	Path    string // relative to the repo's prefix
	Elapsed time.Duration
	N       int64
	Cache   string
	Status  int
	Err     error
	// Skipped is a file a metadata-only client did not ask for: no request
	// was made, and the phases leave it out of every figure.
	Skipped bool
}

// fetchesErr is the failure of an install: the first fetch that failed.
func fetchesErr(fs []pkgFetch) error {
	for _, f := range fs {
		if f.Err != nil {
			return f.Err
		}
	}
	return nil
}

// pkgClient is one bench client of a package format.
type pkgClient struct {
	o      pkgClientOptions
	client *http.Client
	base   string       // Mirror/Prefix: every URL of the repo starts with it
	doc    bytes.Buffer // the last metadata document read, reused
	buf    []byte
	hash   hash.Hash
}

func newPkgClient(o pkgClientOptions) *pkgClient {
	base := strings.TrimSuffix(o.Mirror, "/")
	if p := strings.Trim(o.Prefix, "/"); p != "" {
		base += "/" + p
	}
	return &pkgClient{o: o, client: newClient(o.Insecure, pkgConns), base: base, buf: make([]byte, 1<<20), hash: sha256.New()}
}

func (c *pkgClient) close() { c.client.CloseIdleConnections() }

// filesOnly reports whether the installs ask for their files only.
func (c *pkgClient) filesOnly() bool { return c.o.FilesOnly }

// repoBase is the URL the repo's paths are under, without a trailing slash:
// what a mirror that rewrites its documents' URLs writes in front of them.
func (c *pkgClient) repoBase() string { return c.base }

// url is the absolute URL of a path of the repo.
func (c *pkgClient) url(path string) string { return c.base + "/" + strings.TrimPrefix(path, "/") }

// pathOf is the repo path of an absolute URL a document gave, and false
// when the URL is not under the repo: a document that sends its client
// elsewhere, which for a mirror is a rewrite that did not happen.
func (c *pkgClient) pathOf(u string) (string, bool) {
	rest, ok := strings.CutPrefix(u, c.base+"/")
	if !ok || rest == "" {
		return "", false
	}
	if p, err := url.PathUnescape(rest); err == nil {
		rest = p
	}
	return rest, true
}

// checkPkgMirror refuses a --mirror with a path: the package formats take
// the mirror's base URL and choose the repo with --prefix, as oci does.
func checkPkgMirror(mirror string) error {
	u, err := url.Parse(mirror)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("loadgen: --mirror %q is not a URL such as http://host:8080", mirror)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("loadgen: --mirror %q has a path: for the package formats it is the mirror's base URL, such as %s://%s, "+
			"and the repo is chosen by --prefix (the format's name by default)", mirror, u.Scheme, u.Host)
	}
	return nil
}

// errNotHere marks a first request answered 404 or 502, with both of its
// readings, as oci's errRouting does: the package is not there to be had, or
// the request never reached the bench repo.
var errNotHere = errors.New("the request did not reach the bench repo: " +
	"--mirror is the mirror's base URL (not …/npm/) and --prefix the repo's path, the format's name by default")

// do sends one GET and returns the answer, or the fetch that says why there
// is none. The caller reads and closes the body.
func (c *pkgClient) do(ctx context.Context, class, target, path string, header http.Header) (*http.Response, pkgFetch) {
	f := pkgFetch{Class: class, Path: path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: %w", err)
		return nil, f
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.client.Do(req)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", target, err)
		return nil, f
	}
	f.Cache = resp.Header.Get(cacheHeader)
	f.Status = resp.StatusCode
	return resp, f
}

// metadata fetches a metadata document at a path of the repo, or at an
// absolute URL a document gave, and returns it read whole. The body is the
// client's own buffer, valid until its next metadata request. It checks the
// status only: whether the body is the tree's document is the format's
// question (verifyBody, or its own check when the mirror rewrites it).
func (c *pkgClient) metadata(ctx context.Context, target, path string, header http.Header) (f pkgFetch, body []byte) {
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	if !strings.Contains(target, "://") {
		target = c.url(target)
	}
	var resp *http.Response
	resp, f = c.do(ctx, classMetadata, target, path, header)
	if resp == nil {
		return f, nil
	}
	defer resp.Body.Close()
	c.doc.Reset()
	n, err := c.doc.ReadFrom(io.LimitReader(resp.Body, metadataLimit))
	f.N = n
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadGateway {
			f.Err = fmt.Errorf("%w: the package is not there to be had, or %w", f.Err, errNotHere)
		}
	}
	return f, c.doc.Bytes()
}

// verifyBody checks a document served as the tree holds it: its length and
// its sha256.
func verifyBody(f *pkgFetch, body []byte, want pkgObject) {
	if f.Err != nil {
		return
	}
	if int64(len(body)) != want.Size {
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", f.Path, len(body), want.Size)
		return
	}
	if sum := sha256.Sum256(body); "sha256:"+hex.EncodeToString(sum[:]) != want.Digest {
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", f.Path, want.Digest)
	}
}

// file fetches a file at an absolute URL (or a path of the repo) and checks
// it against want: its length always, its sha256 when VerifyFiles. The body
// is read to the end into the client's buffer and dropped.
func (c *pkgClient) file(ctx context.Context, target string, want pkgObject) (f pkgFetch) {
	if c.o.MetadataOnly {
		return pkgFetch{Class: classFile, Path: want.Path, Skipped: true}
	}
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	if !strings.Contains(target, "://") {
		target = c.url(target)
	}
	var resp *http.Response
	resp, f = c.do(ctx, classFile, target, want.Path, nil)
	if resp == nil {
		return f
	}
	defer resp.Body.Close()
	var dst sink
	var w io.Writer = &dst
	if c.o.VerifyFiles {
		c.hash.Reset()
		w = io.MultiWriter(&dst, c.hash)
	}
	n, err := io.CopyBuffer(w, resp.Body, c.buf)
	f.N = n
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
	case n != want.Size:
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", target, n, want.Size)
	case c.o.VerifyFiles && "sha256:"+hex.EncodeToString(c.hash.Sum(nil)) != want.Digest:
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", target, want.Digest)
	}
	return f
}
```

`test/bench/loadgen/pkg_cold.go`:

```go
package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The cold phase of the package formats (bench packages spec §5): a round
// of packages the mirror has never seen, installed by many clients at once
// while the upstream is serving. The rules are oci's (bench OCI spec §5.2,
// as amended): every upstream path the round names must be fetched exactly
// once however many clients ask — more is a deduplication failure, none is
// a round that was already cached, unless installs failed, in which case
// the failure is what happened.

// pkgColdOptions are cold's flags for a package format.
type pkgColdOptions struct {
	Tree, Profile, Listen, Mirror, Prefix string
	Shape, Label, Metrics, Out            string
	Seed                                  uint64
	Round, Copies, Clients                int
	Timeout                               time.Duration
	Insecure, Scrape, Lockfile            bool
}

// pkgColdResults is what the cold phase of a package format measured.
type pkgColdResults struct {
	V        int    `json:"v"`
	Phase    string `json:"phase"`
	Format   string `json:"format"`
	Profile  string `json:"profile"`
	Label    string `json:"label,omitempty"`
	Mirror   string `json:"mirror"`
	Prefix   string `json:"prefix"`
	Shape    string `json:"shape"`
	Lockfile bool   `json:"lockfile"`
	Round    int    `json:"round"`
	Copies   int    `json:"copies"`
	Packages int    `json:"packages"`
	Clients  int    `json:"clients"` // as asked
	// ActiveClients installed: all of them in a storm, at most one per
	// package when the round is spread.
	ActiveClients int       `json:"active_clients"`
	StartedAt     time.Time `json:"started_at"`
	Seconds       float64   `json:"seconds"`

	Installs int `json:"installs"`
	Failed   int `json:"failed"` // installs
	// PrepareFailed counts the clients whose update (prepare) failed,
	// apart from the installs (review 1 M4).
	PrepareFailed     int     `json:"prepare_failed"`
	InstallP50Seconds float64 `json:"install_p50_seconds"`
	InstallP95Seconds float64 `json:"install_p95_seconds"`
	InstallMaxSeconds float64 `json:"install_max_seconds"`

	ClientBytes            int64   `json:"client_bytes"`
	UpstreamBytes          int64   `json:"upstream_bytes"`
	ClientBytesPerSecond   float64 `json:"client_bytes_per_second"`
	UpstreamBytesPerSecond float64 `json:"upstream_bytes_per_second"`

	// Paths are the upstream paths the round names (every metadata document
	// and file an install makes the mirror fetch, and what the set shares),
	// and FetchesPerPath how many of them the upstream answered a GET for
	// how many times: "1" for every one is the only good answer.
	Paths          int            `json:"paths"`
	FetchesPerPath map[string]int `json:"fetches_per_path"`
	OverFetched    []overFetch    `json:"over_fetched,omitempty"`
	Unfetched      int            `json:"unfetched"`
	// Missing lists the round's paths never fetched, and Unexpected the
	// paths the upstream answered that the round does not name: with some
	// round paths fetched and others not, they are what the mirror asked
	// for instead (review 1 I4).
	Missing    []string    `json:"missing,omitempty"`
	Unexpected []overFetch `json:"unexpected,omitempty"`
	// Heads are the HEADs the upstream answered on the round's paths:
	// reported, not failed.
	Heads int `json:"heads"`

	Warnings      []string           `json:"warnings"`
	ErrorSamples  []string           `json:"error_samples,omitempty"`
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

// cached reports whether the round was already on the mirror: every install
// and update succeeded and not one path of the round, nor any other, reached
// the upstream. Some fetched and some not is not a cached round (mismatched).
func (r *pkgColdResults) cached() bool {
	return r.Paths > 0 && r.Unfetched == r.Paths && len(r.Unexpected) == 0 && r.succeeded()
}

// mismatched reports a round the mirror fetched otherwise than the manifest
// says: some of its paths never asked while others were, or paths asked
// that the round does not name. Only said when everything succeeded: a
// failure is what happened otherwise.
func (r *pkgColdResults) mismatched() bool {
	return r.succeeded() && !r.cached() && (r.Unfetched > 0 || len(r.Unexpected) > 0)
}

func (r *pkgColdResults) succeeded() bool { return r.Failed == 0 && r.PrepareFailed == 0 }

// coldPkg is `cold --format <f>`.
func coldPkg(f pkgFormat, o pkgColdOptions, stdout io.Writer) error {
	if err := checkPkgMirror(o.Mirror); err != nil {
		return err
	}
	if o.Lockfile && !f.lockfile() {
		return fmt.Errorf("loadgen: --lockfile does not apply to --format %s", f.name())
	}
	p, err := f.readProfile(o.Profile)
	if err != nil {
		return err
	}
	if o.Round == 0 {
		existing, err := readPkgTree(filepath.Join(o.Tree, "manifest.json"), f.name(), true)
		if err != nil {
			return err
		}
		o.Round = existing.nextRound()
	}
	set := coldSet(o.Round)
	name := profileNameOf(o.Profile)
	fmt.Fprintf(stdout, "generating round %d (%d cop%s of profile %s) in %s\n", o.Round, o.Copies, plural(o.Copies, "y", "ies"), name, o.Tree)
	t, err := writePkgSet(o.Tree, f, p, name, o.Seed, set, o.Copies, stdout)
	if err != nil {
		return err
	}
	up := newPkgUpstream(f.handler(o.Tree, t))
	srv, addr, err := serveRegistry(up, o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "%s upstream on http://%s/ (the whole tree)\n", f.name(), addr)

	url := o.Metrics
	if url == "" {
		url = metricsURL(o.Mirror)
	}
	res, err := coldPkgRound(context.Background(), f, pkgColdRun{
		Client: pkgClientOptions{Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyFiles: true,
			Insecure: o.Insecure, FilesOnly: o.Lockfile},
		Upstream: up, Packages: t.packagesOf(set), Shared: t.Sets[set].Shared,
		Shape: o.Shape, Clients: o.Clients, MetricsURL: url, Scrape: o.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	res.Profile, res.Label, res.Round, res.Copies = name, o.Label, o.Round, o.Copies
	if res.cached() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("round %d was already cached on this mirror: %d paths never reached "+
			"the upstream, so these are warm figures; use a new --round, or omit it (the next round is chosen from the tree)",
			res.Round, res.Unfetched))
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", o.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	if !res.succeeded() || len(res.OverFetched) > 0 {
		return fmt.Errorf("loadgen: cold: %d of %d installs and %d updates failed, and %d paths were fetched from the upstream more than once",
			res.Failed, res.Installs, res.PrepareFailed, len(res.OverFetched))
	}
	if res.cached() {
		return fmt.Errorf("loadgen: cold: round %d was already cached on this mirror (%d paths never reached the upstream): "+
			"use a new --round, or omit it", res.Round, res.Unfetched)
	}
	if res.mismatched() {
		return fmt.Errorf("loadgen: cold: %d of %d round paths never reached the upstream while the others did, and the upstream "+
			"answered %d paths outside the round: the mirror asked for other paths than the manifest's (listed in the report)",
			res.Unfetched, res.Paths, len(res.Unexpected))
	}
	return nil
}

// pkgColdRun is one shape over one round.
type pkgColdRun struct {
	Client     pkgClientOptions
	Upstream   *pkgUpstream
	Packages   []pkgPackage
	Shared     []pkgObject
	Shape      string
	Clients    int
	MetricsURL string
	Scrape     bool
}

// pkgColdTally is what the clients report, under one lock: a lock per whole
// install costs nothing next to a cold fill.
type pkgColdTally struct {
	mu       sync.Mutex
	times    hist
	installs int
	failed   int
	prepares int // failed
	bytes    int64
	samples  []string
}

// add records one install, or a prepare when install is false: its bytes
// always, and a failure as a failure of the phase either way.
func (c *pkgColdTally) add(elapsed time.Duration, fs []pkgFetch, install bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range fs {
		c.bytes += x.N
	}
	if install {
		c.installs++
	}
	if err := fetchesErr(fs); err != nil {
		if install {
			c.failed++
		} else {
			c.prepares++
		}
		if len(c.samples) < 10 {
			c.samples = append(c.samples, err.Error())
		}
		return
	}
	if install {
		c.times.add(elapsed)
	}
}

// coldPkgRound runs one shape and reads what the upstream was asked. Every
// client prepares first, all at once — for apt, the update the round's
// suite needs, whose InRelease and index the mirror must fetch once for the
// whole storm.
func coldPkgRound(ctx context.Context, f pkgFormat, o pkgColdRun, stdout io.Writer) (*pkgColdResults, error) {
	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the phase goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}
	sentBefore := o.Upstream.bytesSent()

	active := o.Clients
	var warnings []string
	if o.Shape == shapeSpread && active > len(o.Packages) {
		active = len(o.Packages)
		warnings = append(warnings, fmt.Sprintf("spread deals one package per client: %d clients were asked for and %d installed, "+
			"one per package of the round (raise --cold-copies for more)", o.Clients, active))
	}
	clients := make([]*pkgClient, active)
	for i := range clients {
		clients[i] = newPkgClient(o.Client)
	}
	defer func() {
		for _, c := range clients {
			c.close()
		}
	}()
	tally := &pkgColdTally{}
	one := func(i int, p *pkgPackage) {
		t0 := time.Now()
		fs := f.install(ctx, clients[i], p)
		tally.add(time.Since(t0), fs, true)
	}

	fmt.Fprintf(stdout, "cold %s: %d clients, %d packages, through %s\n", o.Shape, active, len(o.Packages), clients[0].repoBase())
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for i := range active {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A prepare that fails is a failure of the phase, not an
			// install: it is counted with the failures and sampled.
			tally.add(0, f.prepare(ctx, clients[i], o.Shared), false)
		}()
	}
	wg.Wait()
	switch o.Shape {
	case shapeStorm:
		for k := range o.Packages {
			for i := range active {
				wg.Add(1)
				go func() { defer wg.Done(); one(i, &o.Packages[k]) }()
			}
			wg.Wait()
		}
		fmt.Fprintf(stdout, "  %d packages, %d installs each, in %.1f s\n", len(o.Packages), active, time.Since(start).Seconds())
	case shapeSpread:
		for i := range active {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := i; k < len(o.Packages); k += active {
					one(i, &o.Packages[k])
				}
			}()
		}
		wg.Wait()
	}
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	seconds := elapsed.Seconds()
	res := &pkgColdResults{
		V: resultsVersion, Phase: "cold", Format: f.name(), Mirror: o.Client.Mirror, Prefix: o.Client.Prefix,
		Shape: o.Shape, Lockfile: o.Client.FilesOnly, Packages: len(o.Packages), Clients: o.Clients, ActiveClients: active,
		Warnings: append([]string{}, warnings...), StartedAt: start.UTC(), Seconds: seconds,
		Installs: tally.installs, Failed: tally.failed, PrepareFailed: tally.prepares, ErrorSamples: tally.samples,
		InstallP50Seconds: tally.times.quantile(0.50), InstallP95Seconds: tally.times.quantile(0.95), InstallMaxSeconds: tally.times.max,
		ClientBytes: tally.bytes, UpstreamBytes: o.Upstream.bytesSent() - sentBefore,
	}
	if seconds > 0 {
		res.ClientBytesPerSecond = float64(res.ClientBytes) / seconds
		res.UpstreamBytesPerSecond = float64(res.UpstreamBytes) / seconds
	}
	res.fetches(roundPaths(o.Packages, o.Shared), o.Upstream.snapshot())
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, coldFollowed)
		res.MetricsTotals = map[string]float64{}
		for _, fam := range coldFollowed {
			res.MetricsTotals[fam] = total(res.MetricsDelta, fam)
		}
	}
	return res, nil
}

// roundPaths are the upstream paths a round names, once each: every
// object's Upstream, the shared ones included.
func roundPaths(packages []pkgPackage, shared []pkgObject) []string {
	seen := map[string]bool{}
	var out []string
	add := func(o pkgObject) {
		if o.Upstream != "" && !seen[o.Upstream] {
			seen[o.Upstream] = true
			out = append(out, o.Upstream)
		}
	}
	for _, o := range shared {
		add(o)
	}
	for _, p := range packages {
		for _, o := range p.objects() {
			add(o)
		}
	}
	sort.Strings(out)
	return out
}

// fetches reads the upstream's counts: for the round's paths, and every
// other path it answered, which during cold (the upstream serves nothing
// else) is a path the mirror asked for that the manifest does not predict.
func (r *pkgColdResults) fetches(paths []string, counts map[string]int) {
	r.Paths = len(paths)
	r.FetchesPerPath = map[string]int{}
	round := map[string]bool{}
	for _, p := range paths {
		round[p] = true
		gets := counts[countKey("GET", p)]
		r.FetchesPerPath[strconv.Itoa(gets)]++
		r.Heads += counts[countKey("HEAD", p)]
		switch {
		case gets == 0:
			r.Unfetched++
			r.Missing = append(r.Missing, p)
		case gets > 1:
			r.OverFetched = append(r.OverFetched, overFetch{Path: p, GETs: gets})
		}
	}
	for key, n := range counts {
		method, path, _ := strings.Cut(key, " ")
		if !round[path] && method != "HEAD" {
			r.Unexpected = append(r.Unexpected, overFetch{Path: key, GETs: n})
		}
	}
	sort.Slice(r.Unexpected, func(i, j int) bool { return r.Unexpected[i].Path < r.Unexpected[j].Path })
}
```

`test/bench/loadgen/pkg_disk.go`:

```go
package main

import "fmt"

// freeSpaceMargin is the share of the estimate a generation wants free on
// top of it: the estimate leaves out directories and the filesystem's own
// overhead, and a disk filled to the last byte takes the next phase down.
const freeSpaceMargin = 0.10

// freeBytes reports the bytes an unprivileged writer has left on the
// filesystem holding dir, and false where the platform cannot say. It is a
// variable so that the tests can pretend a disk is full.
var freeBytes = statfsFree

// checkFreeSpace refuses a generation that would not fit: need, about what
// it writes (pkgProfile.footprint less what the set already holds), plus a
// tenth, against the tree's free space. A disk filled half-way through a
// set of wheels is an hour lost on a cloud bench; the refusal costs nothing.
func checkFreeSpace(tree, set string, need int64) error {
	if need <= 0 {
		return nil
	}
	free, ok := freeBytes(tree)
	if !ok {
		return nil
	}
	want := uint64(float64(need) * (1 + freeSpaceMargin))
	if free < want {
		return fmt.Errorf("loadgen: generating the %s set writes about %s into %s, and its filesystem has %s free "+
			"(a tenth more than the estimate is wanted): free space, or seed fewer copies (--working-set fit)",
			set, human(float64(need)), tree, human(float64(free)))
	}
	return nil
}
```

`test/bench/loadgen/pkg_disk_other.go`:

```go
//go:build !linux && !darwin

package main

// statfsFree cannot say on this platform: the check is skipped.
func statfsFree(string) (uint64, bool) { return 0, false }
```

`test/bench/loadgen/pkg_disk_statfs.go`:

```go
//go:build linux || darwin

package main

import "syscall"

// statfsFree is the free space of dir's filesystem, as df shows it
// available: the blocks an unprivileged writer may still use.
func statfsFree(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true //nolint:unconvert // Bsize is int64 on linux, uint32 on darwin
}
```

`test/bench/loadgen/pkg_gen.go`:

```go
package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

// The generator's side of the package formats: the files a format's
// generate writes, deterministic and skipped when already on disk.

// pkgGen writes a set's files into the tree. It is what a format's generate
// is given: random files of a size (tarballs, wheels, .debs) and documents
// built in memory, each skipped when it is already on disk as it would be
// written.
type pkgGen struct {
	tree string
	seed uint64
	// known are the random files the tree's manifest names, by File; byKey
	// the ones on disk by the key their content came from, which a copy
	// with the same key is hard-linked to.
	known map[string]pkgObject
	byKey map[string]pkgObject

	written, linked, skipped int
	writtenBytes             int64
	buf                      []byte
}

func newPkgGen(tree string, seed uint64, t *pkgTree) (*pkgGen, error) {
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if err := removeStaleParts(tree); err != nil {
		return nil, err
	}
	g := &pkgGen{tree: tree, seed: seed, known: map[string]pkgObject{}, byKey: map[string]pkgObject{}, buf: make([]byte, 1<<20)}
	for _, o := range t.objectsOf("") {
		if o.Key != "" {
			g.known[o.File] = o
		}
	}
	return g, nil
}

// removeStaleParts deletes the temporary files an interrupted generation
// left anywhere in the tree: nothing else would remove them, and phases do
// not run at the same time on one tree.
func removeStaleParts(tree string) error {
	return filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
		if !d.IsDir() && strings.HasSuffix(p, ".part") {
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("loadgen: %w", err)
			}
		}
		return nil
	})
}

// newHash is a hash by the name a pkgObject's Hashes use.
func newHash(algo string) (hash.Hash, error) {
	switch algo {
	case "sha256":
		return sha256.New(), nil
	case "sha512":
		return sha512.New(), nil
	case "sha1":
		return sha1.New(), nil //nolint:gosec // see the import
	}
	return nil, fmt.Errorf("loadgen: no hash called %q", algo)
}

// random writes size bytes of deterministic pseudo-random data from key to
// rel, a slash path under the tree, and returns its object: the sha256
// Digest and, in Hashes, every other algorithm asked for. The bytes are a
// function of the generator's seed and the key, so a file the manifest
// already names under the same key, with the right size on disk, is the
// right file and is not written again. The data streams through the hashes
// into a temporary file that is renamed: a file never sits whole in memory,
// and an interrupted generation never leaves a short one.
//
// The key is a format's choice, and the formats leave the copy out of it
// (bench packages spec §6, review 1 I3): the copies of a set only need
// names and documents of their own, and a second file with a key already
// written is a hard link to the first. An overflow working set of pypi.json
// is then one torch wheel on the client's disk, not fifty-two; the mirror
// still stores one per package, since it keys by name.
func (g *pkgGen) random(rel, key string, size int64, algos ...string) (pkgObject, error) {
	key = fmt.Sprintf("%d/%s", g.seed, key)
	p := filepath.Join(g.tree, filepath.FromSlash(rel))
	onDisk := func(o pkgObject) bool {
		st, err := os.Stat(filepath.Join(g.tree, filepath.FromSlash(o.File)))
		return err == nil && st.Size() == o.Size
	}
	if o, ok := g.known[rel]; ok && o.Key == key && o.Size == size && hasAll(o.Hashes, algos) && onDisk(o) {
		g.skipped++
		g.byKey[key] = o
		return o, nil
	}
	if src, ok := g.byKey[key]; ok && src.Size == size && hasAll(src.Hashes, algos) && onDisk(src) {
		if err := g.link(src.File, p); err == nil {
			g.linked++
			o := src
			o.File = rel
			return o, nil
		}
		// A filesystem without hard links: the bytes are written again.
	}
	o, err := g.write(p, key, size, algos)
	if err != nil {
		return pkgObject{}, err
	}
	o.File = rel
	g.byKey[key] = o
	return o, nil
}

// link makes p a hard link to the tree's file src, through a temporary
// name, so that a failure leaves whatever p was.
func (g *pkgGen) link(src, p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".part"
	os.Remove(tmp)
	if err := os.Link(filepath.Join(g.tree, filepath.FromSlash(src)), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// write streams the random bytes of key into p.
func (g *pkgGen) write(p, key string, size int64, algos []string) (pkgObject, error) {
	hashes := map[string]hash.Hash{"sha256": sha256.New()}
	for _, a := range algos {
		h, err := newHash(a)
		if err != nil {
			return pkgObject{}, err
		}
		hashes[a] = h
	}
	writers := []io.Writer{}
	for _, h := range hashes {
		writers = append(writers, h)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	tmp := p + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	w := io.MultiWriter(append(writers, f)...)
	rnd := rand.New(rand.NewPCG(g.seed, pathSeed(key)))
	for remaining := size; remaining > 0; {
		n := min(int64(len(g.buf)), remaining)
		fillRandom(g.buf[:n], rnd)
		if _, err := w.Write(g.buf[:n]); err != nil {
			f.Close()
			os.Remove(tmp)
			return pkgObject{}, fmt.Errorf("loadgen: %w", err)
		}
		remaining -= n
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	g.written++
	g.writtenBytes += size
	o := pkgObject{Size: size, Digest: "sha256:" + hex.EncodeToString(hashes["sha256"].Sum(nil)), Key: key}
	for _, a := range algos {
		if o.Hashes == nil {
			o.Hashes = map[string]string{}
		}
		o.Hashes[a] = hex.EncodeToString(hashes[a].Sum(nil))
	}
	return o, nil
}

func hasAll(have map[string]string, algos []string) bool {
	for _, a := range algos {
		if have[a] == "" {
			return false
		}
	}
	return true
}

// document writes a document built in memory to rel, unless the file there
// already holds exactly these bytes, and returns its object.
func (g *pkgGen) document(rel string, b []byte) (pkgObject, error) {
	sum := sha256.Sum256(b)
	o := pkgObject{File: rel, Size: int64(len(b)), Digest: "sha256:" + hex.EncodeToString(sum[:])}
	p := filepath.Join(g.tree, filepath.FromSlash(rel))
	if st, err := os.Stat(p); err == nil && st.Size() == o.Size {
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, b) {
			g.skipped++
			return o, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	tmp := p + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	g.written++
	g.writtenBytes += o.Size
	return o, nil
}
```

`test/bench/loadgen/pkg_report.go`:

```go
package main

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// What the package formats' phases say: the working set against the render
// cache, the warning of a window that was not all hits, and the Markdown of
// run and cold.

// renderStatement is the working set of a run against the format's render
// cache (bench packages spec §6), read from the tree's manifest: the
// documents the installs put through the cache and their bytes, the cache's
// bounds, and whether the set fits. The mirror exposes no render-cache
// counters, so this is what the tree says, not what the cache did.
type renderStatement struct {
	Documents      int    `json:"documents"`
	Bytes          int64  `json:"bytes"`
	CacheDocuments int    `json:"cache_documents,omitempty"`
	CacheBytes     int64  `json:"cache_bytes,omitempty"`
	Inside         bool   `json:"inside"`
	Text           string `json:"text"`
}

// renderStatementOf reads the working set of packages: every metadata
// document marked Rendered, once.
func renderStatementOf(f pkgFormat, packages []pkgPackage) renderStatement {
	rc := f.renderCache()
	s := renderStatement{CacheDocuments: rc.Documents, CacheBytes: rc.Bytes}
	seen := map[string]bool{}
	for _, p := range packages {
		for _, m := range p.Metadata {
			if m.Rendered && !seen[m.File] {
				seen[m.File] = true
				s.Documents++
				s.Bytes += m.Size
			}
		}
	}
	if rc.Documents == 0 {
		s.Text = fmt.Sprintf("the %s format has no render cache: its metadata hits are served from the store", f.name())
		return s
	}
	what := rc.What
	if what == "" {
		what = "documents"
	}
	bound := fmt.Sprintf("%d %s", rc.Documents, what)
	if rc.Bytes > 0 {
		bound += " and " + human(float64(rc.Bytes))
	}
	s.Inside = s.Documents <= rc.Documents && (rc.Bytes == 0 || s.Bytes <= rc.Bytes)
	verdict := "inside the render cache"
	if !s.Inside {
		verdict = "beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again"
	}
	s.Text = fmt.Sprintf("working set of %d %s, %s, against the %s render cache of %s: %s",
		s.Documents, what, human(float64(s.Bytes)), f.name(), bound, verdict)
	return s
}

// notOnlyHitsOf reads the mirror's own counters over the window, as oci's
// notOnlyHits does, for the bench repo: a warm run should see nothing but
// hits, and a page served stale or revalidated says hit to its client. The
// series are chosen by repo, not by format, so that the demo set's repo of
// the same format (pypi) on the cloud instance does not count (review 1 M5).
// Empty when both scrapes did not answer.
func notOnlyHitsOf(repo string, before, after snapshot) string {
	if len(before) == 0 || len(after) == 0 {
		return ""
	}
	var all float64
	others := map[string]float64{}
	for _, s := range delta(before, after, []string{"kissmirror_client_requests_total"}) {
		if !strings.Contains(s.Series, `repo="`+repo+`"`) {
			continue
		}
		all += s.Value
		if m := resultLabel.FindStringSubmatch(s.Series); m != nil && m[1] != "hit" {
			others[m[1]] += s.Value
		}
	}
	if len(others) == 0 {
		return ""
	}
	var n float64
	var parts []string
	for _, r := range slices.Sorted(maps.Keys(others)) {
		n += others[r]
		parts = append(parts, fmt.Sprintf("%s %.0f", r, others[r]))
	}
	return fmt.Sprintf("the mirror's counters show not only hits: %.0f of %.0f requests to repo %s in the window were %s; "+
		"the clients were told hit, but this is not a pure-hit figure; give the bench repo a ttl longer than the run "+
		"(ttl: 8760h) and seed again", n, all, repo, strings.Join(parts, ", "))
}

// pkgMarkdown is a package format's run table: oci's columns, with rows for
// metadata and files; the metadata requests per second the mirror
// sustained, then the installs and each package's, the working set against
// the render cache, and what makes the figures unrepresentative.
func (r *results) pkgMarkdown() string {
	var b strings.Builder
	p := r.Pkg
	title := "## KissMirror load generator, " + r.Format
	if p.MetadataOnly {
		title += ", metadata only"
	}
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	fmt.Fprintf(&b, "- mirror: `%s` (prefix `%s`), %d clients, %.1f s\n", r.Mirror, p.Prefix, r.Clients, r.Seconds)
	if p.MetadataOnly {
		fmt.Fprintf(&b, "- packages: %d warm packages of profile `%s`; each client loops on the metadata requests of an install, no file\n", p.Packages, p.Profile)
	} else {
		fmt.Fprintf(&b, "- packages: %d warm packages of profile `%s`, each install as its client does it\n", p.Packages, p.Profile)
	}
	fmt.Fprintf(&b, "- %s\n", p.RenderCache.Text)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	ociRow(&b, classMetadata, r.Classes[classMetadata])
	if !p.MetadataOnly {
		ociRow(&b, classFile, r.Classes[classFile])
		ociRow(&b, "**total**", r.Total)
	}
	if p.MetadataOnly {
		fmt.Fprintf(&b, "\n**%.0f metadata requests/s** (p99 %s): the metadata figure, with no file on the link (%d passes over an install's metadata in %.1f s)\n\n",
			p.MetadataRequestsPerSecond, ms(p.MetadataP99Seconds), p.Installs, r.Seconds)
	} else {
		fmt.Fprintf(&b, "\n**%.1f installs/s** (%d in %.1f s) and %.1f MB/s of files (%s); their metadata %.0f requests/s (p99 %s), "+
			"which the files bound where they fill the link: the metadata figure is the metadata-only run's\n\n",
			p.InstallsPerSecond, p.Installs, r.Seconds, p.FileBytesPerSecond/1e6, bits(p.FileBytesPerSecond),
			p.MetadataRequestsPerSecond, ms(p.MetadataP99Seconds))
	}
	rows, head := p.PerPackage, "package"
	if len(p.PerProfile) > 0 {
		rows, head = p.PerProfile, "profile entry (every copy)"
	}
	fmt.Fprintf(&b, "| %s | installs | mean | p95 | bytes |\n", head)
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|")
	for _, pr := range rows {
		name := "`" + pr.Package + "`"
		if pr.Copies > 1 {
			name += fmt.Sprintf(" × %d", pr.Copies)
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s |\n", name, pr.Installs, ms(pr.MeanSeconds), ms(pr.P95Seconds), human(float64(pr.Bytes)))
	}
	fmt.Fprintln(&b)
	for _, w := range p.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	fmt.Fprintf(&b, pkgFigureMeaning, p.MetadataRow)
	if r.Total != nil && r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}
	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

// pkgFigureMeaning takes the format's own account of its metadata row.
const pkgFigureMeaning = "" +
	"- **metadata**: %s; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.\n" +
	"- **file**: every tarball, wheel or package file; its throughput is what the link carried.\n" +
	"- **installs/s**: whole installs, every request answered from the cache.\n\n"

// Markdown is the cold phase's report.
func (r *pkgColdResults) Markdown() string {
	var b strings.Builder
	title := fmt.Sprintf("## KissMirror load generator, %s cold — %s", r.Format, r.Shape)
	if r.Lockfile {
		title += " from a lockfile"
	}
	if r.Label != "" {
		title += ", " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	clients := fmt.Sprintf("%d clients", r.Clients)
	if r.ActiveClients != r.Clients {
		clients = fmt.Sprintf("%d clients asked for, %d installed", r.Clients, r.ActiveClients)
	}
	fmt.Fprintf(&b, "- mirror: `%s` (prefix `%s`), %s\n", r.Mirror, r.Prefix, clients)
	cold := ""
	if r.Unfetched == 0 && len(r.OverFetched) == 0 && len(r.Unexpected) == 0 && r.Failed == 0 && r.PrepareFailed == 0 {
		cold = ", never installed through this mirror before"
	}
	fmt.Fprintf(&b, "- round %d: %d packages (%d cop%s of profile `%s`)%s\n",
		r.Round, r.Packages, r.Copies, plural(r.Copies, "y", "ies"), r.Profile, cold)
	if r.Lockfile {
		fmt.Fprintln(&b, "- the clients asked for the files only, as with a lockfile: the mirror fetched the metadata itself")
	}
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.1f s | %s (%.1f MB/s) | %s (%.1f MB/s) |\n\n",
		r.Installs, r.Failed, ms(r.InstallP50Seconds), ms(r.InstallP95Seconds), ms(r.InstallMaxSeconds), r.Seconds,
		human(float64(r.ClientBytes)), r.ClientBytesPerSecond/1e6, human(float64(r.UpstreamBytes)), r.UpstreamBytesPerSecond/1e6)

	fmt.Fprintf(&b, "Upstream fetches per path (%d paths): %s", r.Paths, pathFetchesText(r.FetchesPerPath))
	switch {
	case len(r.OverFetched) > 0:
		fmt.Fprintf(&b, " — **%d paths were fetched more than once: a deduplication failure**\n\n", len(r.OverFetched))
		fmt.Fprintln(&b, "| path | GETs |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, o := range r.OverFetched {
			fmt.Fprintf(&b, "| `%s` | %d |\n", o.Path, o.GETs)
		}
		fmt.Fprintln(&b)
	case r.Failed > 0 || r.PrepareFailed > 0:
		fmt.Fprintf(&b, " — **%d of %d installs and %d updates failed** (see the errors below)\n\n", r.Failed, r.Installs, r.PrepareFailed)
	case r.cached():
		fmt.Fprintf(&b, " — **%d paths never reached the upstream: the round was already cached, and these are not cold figures**\n\n",
			r.Unfetched)
	case r.mismatched():
		fmt.Fprintf(&b, " — **%d of %d round paths never reached the upstream while the others did, or the mirror asked for "+
			"paths outside the round: it fetched other paths than the bench expects**\n\n", r.Unfetched, r.Paths)
		r.pathLists(&b)
	default:
		fmt.Fprint(&b, " — every path once, however many clients asked\n\n")
	}
	fmt.Fprintf(&b, "- the upstream answered %d HEADs on the round's paths\n\n", r.Heads)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	if len(r.MetricsDelta) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
	}
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(&b, "Errors (first few, verbatim):")
		fmt.Fprintln(&b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// pathLists writes the round's paths the upstream never answered and the
// paths it answered that the round does not name (the upstream serves this
// round alone during cold, so the second list is exactly what the mirror
// asked for instead), twenty of each at most.
func (r *pkgColdResults) pathLists(b *strings.Builder) {
	if len(r.Missing) > 0 {
		fmt.Fprintln(b, "Round paths never fetched:")
		fmt.Fprintln(b)
		for i, p := range r.Missing {
			if i == 20 {
				fmt.Fprintf(b, "- … %d more\n", len(r.Missing)-20)
				break
			}
			fmt.Fprintf(b, "- `%s`\n", p)
		}
		fmt.Fprintln(b)
	}
	if len(r.Unexpected) > 0 {
		fmt.Fprintln(b, "Upstream requests outside the round:")
		fmt.Fprintln(b)
		for i, o := range r.Unexpected {
			if i == 20 {
				fmt.Fprintf(b, "- … %d more\n", len(r.Unexpected)-20)
				break
			}
			fmt.Fprintf(b, "- `%s` × %d\n", o.Path, o.GETs)
		}
		fmt.Fprintln(b)
	}
}

// pathFetchesText is "1 GET × 10 paths", or the distribution.
func pathFetchesText(m map[string]int) string {
	keys := make([]int, 0, len(m))
	for k := range m {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d GET%s × %d paths", k, plural(k, "", "s"), m[strconv.Itoa(k)]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
```

`test/bench/loadgen/pkg_run.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// pkgRunFlags are run's flags for a package format.
type pkgRunFlags struct {
	Mirror, Tree, Manifest, Prefix string
	Clients                        int
	Duration, Timeout              time.Duration
	Seed                           uint64
	Insecure, Scrape, MetadataOnly bool
	Label, Metrics, Out            string
}

// runPkgCmd is `run --format <f>` (bench packages spec §5): no upstream
// runs, and the clients install warm packages for the duration — or, with
// --metadata-only, loop on the installs' metadata requests (review 1 C2:
// the headline, which whole installs bound by the link on the cloud).
func runPkgCmd(f pkgFormat, o pkgRunFlags, stdout io.Writer) error {
	if err := checkPkgMirror(o.Mirror); err != nil {
		return err
	}
	path := o.Manifest
	if path == "" {
		path = filepath.Join(o.Tree, "manifest.json")
	}
	t, err := readPkgTree(path, f.name(), false)
	if err != nil {
		return err
	}
	warm := t.packagesOf(warmSet)
	if len(warm) == 0 {
		return fmt.Errorf("loadgen: the tree holds no warm package — run `loadgen seed --format %s` first", f.name())
	}
	url := o.Metrics
	if url == "" {
		url = metricsURL(o.Mirror)
	}
	res, err := runPkg(context.Background(), f, pkgRunOptions{
		Client: pkgClientOptions{Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, Insecure: o.Insecure,
			MetadataOnly: o.MetadataOnly},
		Packages: warm, Shared: t.Sets[warmSet].Shared, Profile: t.Sets[warmSet].Profile,
		Clients: o.Clients, Duration: o.Duration, Seed: o.Seed, Label: o.Label, MetricsURL: url, Scrape: o.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", o.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

type pkgRunOptions struct {
	Client     pkgClientOptions
	Packages   []pkgPackage
	Shared     []pkgObject
	Profile    string
	Clients    int
	Duration   time.Duration
	Seed       uint64
	Label      string
	MetricsURL string
	Scrape     bool
}

// pkgRunResults is what only a package format's run reports (bench packages
// spec §5, §6). The headline is metadata requests per second and their p99,
// from a metadata-only run: what these scenarios measure that raw and oci do
// not. A run of whole installs gives installs/s and the file throughput.
type pkgRunResults struct {
	Profile  string `json:"profile"`
	Prefix   string `json:"prefix"`
	Packages int    `json:"packages"` // the warm packages the clients chose from
	// MetadataOnly is a run whose clients asked for no file: its installs
	// are the metadata requests of an install, its file row is empty.
	MetadataOnly bool `json:"metadata_only"`
	// MetadataRow says what the format's metadata row holds.
	MetadataRow string `json:"metadata_row"`

	MetadataRequestsPerSecond float64 `json:"metadata_requests_per_second"`
	MetadataP99Seconds        float64 `json:"metadata_p99_seconds"`
	// Installs are the installs that completed within the window, every
	// request of them answered from the cache, and InstalledBytes their
	// bytes (the cut and failed ones left out): the exact mean size of an
	// install, which report.py divides the link by.
	Installs           int64   `json:"installs"`
	InstalledBytes     int64   `json:"installed_bytes"`
	InstallsPerSecond  float64 `json:"installs_per_second"`
	FileBytesPerSecond float64 `json:"file_bytes_per_second"`
	// CutBytes are the file bytes of the transfers the deadline cut.
	CutBytes   int64           `json:"cut_bytes"`
	PerPackage []packageResult `json:"per_package"`
	// PerProfile folds the copies of each profile entry together, when
	// there are several: the tables print it, and PerPackage stays whole in
	// the JSON (an overflow set is hundreds of packages).
	PerProfile  []packageResult `json:"per_profile,omitempty"`
	RenderCache renderStatement `json:"render_cache"`
	Warnings    []string        `json:"warnings"`
}

// packageResult is one warm package over the run, or every copy of one
// entry of the profile.
type packageResult struct {
	Package     string  `json:"package"`
	Profile     string  `json:"profile,omitempty"`
	Copies      int     `json:"copies,omitempty"` // in PerProfile
	Installs    int64   `json:"installs"`
	MeanSeconds float64 `json:"mean_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
	Bytes       int64   `json:"bytes"`
}

// pkgClientStats is one client's counters: the classes' (clientStats, the
// raw run's type) and the packages'. Each client owns its own and they are
// folded together once the run is over.
type pkgClientStats struct {
	*clientStats
	packages map[string]*pkgTally
	cutBytes int64
}

type pkgTally struct {
	installs int64
	bytes    int64
	// installed is the bytes of the completed installs alone, from which
	// report.py reads the exact mean size of an install (review 2 M3).
	installed int64
	times     hist
}

func newPkgClientStats() *pkgClientStats {
	return &pkgClientStats{
		clientStats: &clientStats{
			requests: map[string]int64{}, bytes: map[string]int64{},
			errors: map[string]int64{}, cut: map[string]int64{},
			hists: map[string]*hist{classMetadata: {}, classFile: {}},
		},
		packages: map[string]*pkgTally{},
	}
}

// idleWarning is one line for the packages that completed nothing in the
// window (review 2 M1): their number and a few of them, worded for the run.
// An overflow set is hundreds of packages, and a warning each would bury the
// table.
func idleWarning(idle []string, packages int, seconds float64, metadataOnly bool) string {
	examples := strings.Join(idle[:min(len(idle), 5)], ", ")
	if len(idle) > 5 {
		examples += ", …"
	}
	if metadataOnly {
		return fmt.Sprintf("%d of %d packages completed no pass over their metadata in %.0f s (%s): the rate is the "+
			"other packages' documents only; lengthen the duration or lower the clients", len(idle), packages, seconds, examples)
	}
	return fmt.Sprintf("%d of %d packages completed no install in %.0f s (%s): installs/s counts the other packages "+
		"only; lengthen the duration or lower the clients", len(idle), packages, seconds, examples)
}

// deadMirror is how long every client may get nothing but connection
// errors before the run gives up (review 1 M10): a mirror that died or
// restarted must fail the run, not fold an outage into its figures. A
// variable for the tests.
var deadMirror = 5 * time.Second

// failBackoff is how long a client waits after a request that got no
// answer, so that fifty clients do not spin on connection-refused.
const failBackoff = 50 * time.Millisecond

// errDeadMirror is the run's failure when the mirror stopped answering.
var errDeadMirror = errors.New("loadgen: the mirror stopped answering: every client got only connection errors")

func (c *pkgClientStats) tally(name string) *pkgTally {
	t := c.packages[name]
	if t == nil {
		t = &pkgTally{}
		c.packages[name] = t
	}
	return t
}

// runPkg is the measurement: Clients goroutines, each a package client of
// its own, installing a warm package chosen at random until the duration is
// up. Every request must be a hit: nothing else is serving. Each client
// prepares once before the window opens (apt's update), because a mirror
// restarted since the seed needs it before its first package, and it is not
// what the figure measures. The window is exact, as raw's.
func runPkg(ctx context.Context, f pkgFormat, o pkgRunOptions, stdout io.Writer) (*results, error) {
	if len(o.Packages) == 0 {
		return nil, fmt.Errorf("loadgen: no warm package to install")
	}
	// One install first, outside the measurement: a wrong URL or prefix, a
	// mirror that is not up or a cache that was never filled says so now
	// rather than after a minute of errors.
	probe := newPkgClient(o.Client)
	err := installCached(ctx, f, probe, &o.Packages[0], o.Shared, nil)
	probe.close()
	if err != nil {
		if errors.Is(err, errNotHere) {
			return nil, err
		}
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --format %s --mirror …)", err, f.name())
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	clients := make([]*pkgClient, o.Clients)
	var wg sync.WaitGroup
	var prepErr error
	var mu sync.Mutex
	for i := range clients {
		clients[i] = newPkgClient(o.Client)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fetchesErr(f.prepare(ctx, clients[i], o.Shared)); err != nil {
				mu.Lock()
				prepErr = err
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	defer func() {
		for _, c := range clients {
			c.close()
		}
	}()
	if prepErr != nil {
		return nil, prepErr
	}

	what := "installs"
	if o.Client.MetadataOnly {
		what = "metadata only, no file"
	}
	fmt.Fprintf(stdout, "running %d clients for %s against %s (%d warm %s packages, %s)\n",
		o.Clients, o.Duration, clients[0].repoBase(), len(o.Packages), f.name(), what)
	stats := make([]*pkgClientStats, o.Clients)
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	// failing[i] is when client i's requests started getting no answer at
	// all, 0 while they are answered; the watch stops the run when every
	// client has been failing for deadMirror.
	failing := make([]atomic.Int64, o.Clients)
	var dead atomic.Bool
	watched := make(chan struct{})
	go func() {
		tick := time.NewTicker(deadMirror / 20)
		defer tick.Stop()
		for {
			select {
			case <-watched:
				return
			case now := <-tick.C:
				all := true
				for i := range failing {
					since := failing[i].Load()
					if since == 0 || now.Sub(time.Unix(0, since)) < deadMirror {
						all = false
						break
					}
				}
				if all {
					dead.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	for i := range o.Clients {
		s := newPkgClientStats()
		stats[i] = s
		wg.Add(1)
		go func() {
			defer wg.Done()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			for runCtx.Err() == nil {
				p := &o.Packages[rnd.IntN(len(o.Packages))]
				t := s.tally(p.Name)
				t0 := time.Now()
				whole, answered, unanswered := true, false, false
				var n int64
				for _, x := range f.install(runCtx, clients[i], p) {
					if x.Skipped {
						continue
					}
					t.bytes += x.N
					n += x.N
					answered = answered || x.Status != 0
					unanswered = unanswered || (x.Status == 0 && x.Err != nil && runCtx.Err() == nil)
					switch {
					case x.Err != nil && runCtx.Err() != nil:
						// The deadline: the bytes are part of the
						// measurement, the request is not.
						s.bytes[x.Class] += x.N
						s.cut[x.Class]++
						if x.Class == classFile {
							s.cutBytes += x.N
						}
						whole = false
					case x.Err != nil:
						s.fail(x.Class, x.Err)
						whole = false
					case x.Cache != "hit":
						s.fail(x.Class, fmt.Errorf("loadgen: %s answered %q, not hit", x.Path, x.Cache))
						whole = false
					default:
						s.requests[x.Class]++
						s.bytes[x.Class] += x.N
						s.hists[x.Class].add(x.Elapsed)
					}
				}
				if whole {
					t.installs++
					t.installed += n
					t.times.add(time.Since(t0))
				}
				switch {
				case answered:
					failing[i].Store(0)
				case unanswered:
					failing[i].CompareAndSwap(0, time.Now().UnixNano())
					select {
					case <-time.After(failBackoff):
					case <-runCtx.Done():
					}
				}
			}
		}()
	}
	wg.Wait()
	close(watched)
	elapsed := time.Since(start)
	if dead.Load() {
		return nil, fmt.Errorf("%w for %s, %.0f s into the run: the run is abandoned (is the mirror still up?)", errDeadMirror, deadMirror, elapsed.Seconds())
	}

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	res := assemblePkg(f, o, stats, start, elapsed, before, after)
	for _, w := range res.Pkg.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return res, nil
}

// assemblePkg folds the per-client counters into the report. Every client
// asks for both classes, so each row's clients is all of them.
func assemblePkg(f pkgFormat, o pkgRunOptions, stats []*pkgClientStats, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	seconds := elapsed.Seconds()
	res := &results{
		V: resultsVersion, Phase: "run", Format: f.name(), Label: o.Label,
		Mirror: o.Client.Mirror, StartedAt: start.UTC(), Seconds: seconds, Clients: o.Clients,
		Classes: map[string]*classResult{},
		Pkg: &pkgRunResults{
			Profile: o.Profile, Prefix: o.Client.Prefix, Packages: len(o.Packages),
			MetadataOnly: o.Client.MetadataOnly, MetadataRow: f.metadataRow(),
			PerPackage: []packageResult{}, Warnings: []string{}, RenderCache: renderStatementOf(f, o.Packages),
		},
	}
	totals := &hist{}
	overall := &classResult{Clients: o.Clients}
	for _, class := range []string{classMetadata, classFile} {
		h := &hist{}
		c := &classResult{Clients: o.Clients}
		for _, s := range stats {
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall

	pk := res.Pkg
	type folded struct {
		r packageResult
		h hist
	}
	var profiles []*folded
	byProfile := map[string]*folded{}
	var idle []string
	for _, p := range o.Packages {
		pr := packageResult{Package: p.Name, Profile: p.Profile}
		h := &hist{}
		for _, s := range stats {
			if t := s.packages[p.Name]; t != nil {
				pr.Installs += t.installs
				pr.Bytes += t.bytes
				pk.InstalledBytes += t.installed
				h.merge(&t.times)
			}
		}
		pr.MeanSeconds, pr.P95Seconds = h.mean(), h.quantile(0.95)
		pk.PerPackage = append(pk.PerPackage, pr)
		fp := byProfile[p.Profile]
		if fp == nil {
			fp = &folded{r: packageResult{Package: p.Profile, Profile: p.Profile}}
			byProfile[p.Profile] = fp
			profiles = append(profiles, fp)
		}
		fp.r.Copies++
		fp.r.Installs += pr.Installs
		fp.r.Bytes += pr.Bytes
		fp.h.merge(h)
		pk.Installs += pr.Installs
		if pr.Installs == 0 {
			idle = append(idle, p.Name)
		}
	}
	if len(idle) > 0 {
		pk.Warnings = append(pk.Warnings, idleWarning(idle, len(o.Packages), seconds, o.Client.MetadataOnly))
	}
	if len(profiles) < len(pk.PerPackage) {
		for _, fp := range profiles {
			fp.r.MeanSeconds, fp.r.P95Seconds = fp.h.mean(), fp.h.quantile(0.95)
			pk.PerProfile = append(pk.PerProfile, fp.r)
		}
	}
	for _, s := range stats {
		pk.CutBytes += s.cutBytes
	}
	file := res.Classes[classFile]
	if file.Bytes > 0 && float64(pk.CutBytes) > cutWarnShare*float64(file.Bytes) {
		pk.Warnings = append(pk.Warnings, fmt.Sprintf("%.0f %% of the file bytes belong to transfers the deadline cut: "+
			"the file latencies and installs/s leave those transfers out; lengthen the duration or lower the clients",
			100*float64(pk.CutBytes)/float64(file.Bytes)))
	}
	meta := res.Classes[classMetadata]
	pk.MetadataRequestsPerSecond, pk.MetadataP99Seconds = meta.RequestsPerSecond, meta.P99Seconds
	pk.FileBytesPerSecond = file.BytesPerSecond
	if seconds > 0 {
		pk.InstallsPerSecond = float64(pk.Installs) / seconds
	}
	for _, s := range stats {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	if w := notOnlyHitsOf(o.Client.Prefix, before, after); w != "" {
		pk.Warnings = append(pk.Warnings, w)
	}
	return res
}
```

`test/bench/loadgen/pkg_seed.go`:

```go
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The working sets of bench packages spec §6: fit, well inside the
// format's render cache, and overflow, at least twice it.
const (
	workingSetFit      = "fit"
	workingSetOverflow = "overflow"
)

// overflowFactor is how many times the render cache an overflow working
// set holds, in documents or in bytes, whichever it reaches first.
const overflowFactor = 2

// copiesFor is the number of copies of the profile a working set takes:
// one for fit, the fewest whose rendered documents are at least twice the
// render cache, by count or by bytes, for overflow. It is computed from the
// profile rather than written in the scripts, so that a profile recorded
// again, or another format's, overflows its cache by the same rule.
func copiesFor(f renderCacher, p pkgProfile, workingSet string) (int, error) {
	switch workingSet {
	case workingSetFit:
		return 1, nil
	case workingSetOverflow:
	default:
		return 0, fmt.Errorf("loadgen: --working-set %q is not fit or overflow", workingSet)
	}
	rc := f.renderCache()
	if rc.Documents == 0 {
		return 0, fmt.Errorf("loadgen: --working-set overflow: the %s format has no render cache to overflow", f.name())
	}
	docs, bytes := p.rendered()
	if docs == 0 {
		return 0, fmt.Errorf("loadgen: --working-set overflow: the profile renders no document")
	}
	copies := (overflowFactor*rc.Documents + docs - 1) / docs
	if rc.Bytes > 0 && bytes > 0 {
		copies = min(copies, int((overflowFactor*rc.Bytes+bytes-1)/bytes))
	}
	return max(copies, 1), nil
}

// renderCacher is the part of a format copiesFor reads.
type renderCacher interface {
	name() string
	renderCache() renderCache
}

// pkgSeedOptions are seed's flags for a package format.
type pkgSeedOptions struct {
	Tree, Listen, Mirror, Prefix string
	Profile, WorkingSet          string
	Seed                         uint64
	Copies, Concurrency, Sample  int
	Timeout                      time.Duration
	Insecure, Keep               bool
	Out                          string
}

// seedPkg is `seed --format <f>` (bench packages spec §5): generate the warm
// set, serve the whole tree as the upstream the bench repo points at,
// install every warm package once through the mirror, prove on a sample
// that the mirror now answers every request of an install from its cache,
// and stop the upstream.
func seedPkg(f pkgFormat, o pkgSeedOptions, stdout io.Writer) error {
	if o.Mirror != "" {
		if err := checkPkgMirror(o.Mirror); err != nil {
			return err
		}
	}
	p, err := f.readProfile(o.Profile)
	if err != nil {
		return err
	}
	profileName := profileNameOf(o.Profile)
	copies := o.Copies
	if o.WorkingSet != "" {
		if copies, err = copiesFor(f, p, o.WorkingSet); err != nil {
			return err
		}
	}
	start := time.Now()
	fmt.Fprintf(stdout, "generating %d cop%s of the %d %s packages of profile %s in %s\n",
		copies, plural(copies, "y", "ies"), p.packages(), f.name(), profileName, o.Tree)
	t, err := writePkgSet(o.Tree, f, p, profileName, o.Seed, warmSet, copies, stdout)
	if err != nil {
		return err
	}
	generated := time.Since(start)
	warm := t.packagesOf(warmSet)

	up := newPkgUpstream(f.handler(o.Tree, t))
	srv, addr, err := serveRegistry(up, o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "%s upstream on http://%s/ (%d warm packages, %s in the whole tree)\n",
		f.name(), addr, len(warm), human(float64(t.bytes())))

	report := map[string]any{
		"v": seedReportVersion, "phase": "seed", "format": f.name(), "profile": profileName, "profile_path": o.Profile, "copies": copies,
		"working_set": o.WorkingSet, "tree": o.Tree, "upstream": "http://" + addr + "/", "packages": len(warm),
		"bytes": t.bytes(), "generate_seconds": generated.Seconds(),
		"render_cache": renderStatementOf(f, warm),
	}
	if o.Mirror != "" {
		fill, err := fillPkg(context.Background(), f, pkgClientOptions{
			Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyFiles: true, Insecure: o.Insecure,
		}, warm, t.Sets[warmSet].Shared, o.Concurrency, o.Sample, stdout)
		if err != nil {
			return err
		}
		report["fill"] = fill
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, report); err != nil {
			return err
		}
	}
	if o.Keep {
		fmt.Fprintln(stdout, "serving the upstream until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

// pkgFillReport is what seed says about filling the cache with packages.
type pkgFillReport struct {
	Installs int     `json:"installs"`
	Requests int     `json:"requests"`
	Files    int     `json:"files"`
	Misses   int     `json:"misses"` // files the mirror fetched
	Hits     int     `json:"hits"`   // files it already held (a second seed)
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // installs done again with every request a hit
}

// fillPkg installs every package once through the mirror, concurrency at a
// time, with every file's digest checked; each worker prepares once first.
// A file answered as anything but miss or hit is a failure: a mirror that
// proxied every byte would otherwise produce a good-looking benchmark of the
// seed. Then a sample is installed again and every request of it, metadata
// included, must be a hit.
func fillPkg(ctx context.Context, f pkgFormat, o pkgClientOptions, packages []pkgPackage, shared []pkgObject,
	concurrency, sampleN int, stdout io.Writer) (*pkgFillReport, error) {
	if len(packages) == 0 {
		return nil, fmt.Errorf("loadgen: the warm set holds no package")
	}
	start := time.Now()
	var (
		requests, files, misses, hits atomic.Int64
		bytes, done                   atomic.Int64
		failed                        atomic.Pointer[error]
		wg                            sync.WaitGroup
		work                          = make(chan *pkgPackage)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := func(err error) {
		if failed.CompareAndSwap(nil, &err) {
			cancel()
		}
	}
	account := func(fs []pkgFetch) error {
		for _, x := range fs {
			requests.Add(1)
			bytes.Add(x.N)
			if x.Err != nil || x.Class != classFile {
				continue
			}
			files.Add(1)
			switch x.Cache {
			case "miss":
				misses.Add(1)
			case "hit":
				hits.Add(1)
			default:
				return fmt.Errorf("loadgen: %s: the mirror answered %q, not a cached copy: a fill must end cached", x.Path, x.Cache)
			}
		}
		return fetchesErr(fs)
	}
	progress := max(len(packages)/10, 1)
	for range min(max(concurrency, 1), len(packages)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := newPkgClient(o)
			defer c.close()
			if err := account(f.prepare(ctx, c, shared)); err != nil {
				fail(err)
				return
			}
			for p := range work {
				if err := account(f.install(ctx, c, p)); err != nil {
					fail(err)
					return
				}
				if n := done.Add(1); n%int64(progress) == 0 {
					fmt.Fprintf(stdout, "  installed %d/%d\n", n, len(packages))
				}
			}
		}()
	}
	for i := range packages {
		select {
		case work <- &packages[i]:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}
	rep := &pkgFillReport{
		Installs: len(packages), Requests: int(requests.Load()), Files: int(files.Load()),
		Misses: int(misses.Load()), Hits: int(hits.Load()), Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}
	c := newPkgClient(o)
	defer c.close()
	for _, p := range spreadSample(packages, sampleN) {
		if err := installCached(ctx, f, c, &p, shared, nil); err != nil {
			return nil, err
		}
		rep.Verified++
	}
	fmt.Fprintf(stdout, "filled %d installs (%d requests; %d files: %d miss, %d already cached), %s in %.1f s; %d installed again and served from the cache\n",
		rep.Installs, rep.Requests, rep.Files, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// installCached installs a package that has just been filled, after the
// client's prepare, and insists that every request of both is a hit. It
// retries for cacheSettle, as pullCached does: the mirror sends a file's
// last byte before it commits the file, so an install right behind the fill
// may find it not yet held and be proxied, which is correct behaviour and
// would be a false alarm here. obs, when not nil, sees the requests of the
// last attempt only.
func installCached(ctx context.Context, f pkgFormat, c *pkgClient, p *pkgPackage, shared []pkgObject, obs func(pkgFetch)) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		fs := append(f.prepare(ctx, c, shared), f.install(ctx, c, p)...)
		if err := fetchesErr(fs); err != nil {
			return err
		}
		notHit := ""
		for _, x := range fs {
			if !x.Skipped && x.Cache != "hit" {
				notHit = fmt.Sprintf("%s said %q", x.Path, x.Cache)
				break
			}
		}
		if notHit == "" {
			if obs != nil {
				for _, x := range fs {
					obs(x)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s was filled and installed again %d times over %s, and %s, not hit",
				p.Name, attempt, cacheSettle, notHit)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
```

`test/bench/loadgen/pkg_upstream.go`:

```go
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The upstream's side of the package formats: the counting server every
// format's handler is wrapped in, and the bench repo's configuration.

// pkgUpstream is the seed's server for every package format: the format's
// handler, with every request counted by method and path and every body
// byte counted, and the counts published at /_seed/counts, as the oci
// registry does. cold reads them to prove that the mirror fetched each
// path of a round once.
type pkgUpstream struct {
	h      http.Handler
	mu     sync.Mutex
	counts map[string]int
	sent   atomic.Int64
}

func newPkgUpstream(h http.Handler) *pkgUpstream {
	return &pkgUpstream{h: h, counts: map[string]int{}}
}

// ServeHTTP counts the request under its decoded path — the form a format's
// manifest names as an object's Upstream — and hands it to the format.
func (u *pkgUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == countsPath {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u.snapshot())
		return
	}
	u.mu.Lock()
	u.counts[countKey(r.Method, r.URL.Path)]++
	u.mu.Unlock()
	u.h.ServeHTTP(countingWriter{ResponseWriter: w, n: &u.sent}, r)
}

func (u *pkgUpstream) snapshot() map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.counts)
}

func (u *pkgUpstream) bytesSent() int64 { return u.sent.Load() }

// serveObject answers one object of the tree from its file with
// http.ServeContent, so that HEAD and Range behave as a file host's do and
// on Linux the bytes leave through sendfile.
func serveObject(w http.ResponseWriter, r *http.Request, tree string, o pkgObject, contentType string) {
	f, err := os.Open(filepath.Join(tree, filepath.FromSlash(o.File)))
	if err != nil {
		// The manifest names it and the file is not there: the tree is
		// damaged, and a 404 would pass for a routing mistake.
		http.Error(w, "the tree is missing "+o.File, http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, "", time.Time{}, f)
}

// repoConfigCmd is `loadgen repo-config`: the bench repo's entry of the
// mirror's configuration for a package format, which test/bench/local.sh
// and bench/scaleway/run.sh append to the configuration they write, so that
// a new format needs nothing in either script. With --entry it prints the
// entry alone, indented for a repos: map the caller writes itself — the
// cloud's, which lists the demo set beside the bench repo.
func repoConfigCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("repo-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		format   = fs.String("format", "", "the package format: "+strings.Join(pkgFormatNames(), ", "))
		upstream = fs.String("upstream", "", "the seed's URL the bench repo points at, e.g. http://127.0.0.1:19080/")
		prefix   = fs.String("prefix", "", "the repo's name and prefix (default: the format's name)")
		entry    = fs.Bool("entry", false, "print the repo's entry only, indented for a repos: map, without the repos: line")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	f, ok := lookupPkgFormat(*format)
	if !ok {
		return fmt.Errorf("loadgen: repo-config: --format %q is not a package format (%s); raw and oci repos are written by the scripts themselves",
			*format, strings.Join(pkgFormatNames(), ", "))
	}
	if *upstream == "" {
		return fmt.Errorf("loadgen: repo-config: --upstream is required")
	}
	name := *prefix
	if name == "" {
		name = f.name()
	}
	if !*entry {
		fmt.Fprintln(stdout, "repos:")
	}
	fmt.Fprintf(stdout, "  %s:\n", name)
	for _, line := range strings.Split(strings.TrimRight(f.repoYAML(*upstream), "\n"), "\n") {
		fmt.Fprintf(stdout, "    %s\n", line)
	}
	return nil
}
```

`test/bench/loadgen/report.go`:

```go
package main

import (
	"fmt"
	"strings"
	"time"
)

// resultsVersion is the version of results.json. bench/scaleway/report.py
// reads it, and a change that report.py would misread bumps it.
//
// 2: the mix is a share of the clients, not of the requests (each class's
// `clients` says how many looped on it), and `cut` counts the transfers the
// deadline cut, whose bytes are in `bytes`. A v1 file's per-class figures mean
// something else and must not be compared with a v2 one.
const resultsVersion = 2

// classResult is one class of the mix, or the total.
type classResult struct {
	Clients           int     `json:"clients"`
	Requests          int64   `json:"requests"`
	Bytes             int64   `json:"bytes"`
	Errors            int64   `json:"errors"`
	Cut               int64   `json:"cut"`
	RequestsPerSecond float64 `json:"requests_per_second"`
	BytesPerSecond    float64 `json:"bytes_per_second"`
	MeanSeconds       float64 `json:"mean_seconds"`
	P50Seconds        float64 `json:"p50_seconds"`
	P95Seconds        float64 `json:"p95_seconds"`
	P99Seconds        float64 `json:"p99_seconds"`
	MaxSeconds        float64 `json:"max_seconds"`
}

// results is what one run phase produced: the client's own measurement, and
// the mirror's counters over the same window.
type results struct {
	V         int       `json:"v"`
	Phase     string    `json:"phase"`
	Label     string    `json:"label,omitempty"`
	Mirror    string    `json:"mirror"`
	StartedAt time.Time `json:"started_at"`
	Seconds   float64   `json:"seconds"`
	Clients   int       `json:"clients"`
	Mix       mix       `json:"mix,omitzero"`
	Small     classSpec `json:"small,omitzero"`
	Large     classSpec `json:"large,omitzero"`

	// Format is raw, oci or a package format, so that results of two
	// scenarios are never compared by mistake: raw's classes are small and
	// large, oci's manifest and blob, a package format's metadata and file.
	// OCI holds what only an oci run has, the profile's name among it, and
	// Pkg what only a package format's has; a raw result has neither.
	Format string         `json:"format"`
	OCI    *ociRunResults `json:"oci,omitempty"`
	Pkg    *pkgRunResults `json:"pkg,omitempty"`

	Classes map[string]*classResult `json:"classes"`
	Total   *classResult            `json:"total"`

	ErrorSamples []string `json:"error_samples,omitempty"`

	// MetricsDelta is what the mirror counted over the same window, series by
	// series, and MetricsTotals the sums a reader compares with the client
	// figures above. Empty when /_metrics could not be scraped.
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

// assemble folds the per-client counters into the report.
func assemble(o loadOptions, stats []*clientStats, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatRaw, Label: o.Label, Mirror: o.Mirror,
		StartedAt: start.UTC(), Seconds: elapsed.Seconds(), Clients: o.Clients, Mix: o.Mix,
		Small: o.Manifest.Small, Large: o.Manifest.Large,
		Classes: map[string]*classResult{},
	}
	seconds := elapsed.Seconds()
	totals := &hist{}
	overall := &classResult{}
	for _, class := range []string{classSmall, classLarge} {
		h := &hist{}
		c := &classResult{}
		for _, s := range stats {
			if s.class == class {
				c.Clients++
			}
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Clients += c.Clients
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall
	for _, s := range stats {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	return res
}

// addMetrics records the mirror's counters over the window, when both
// scrapes answered.
func (r *results) addMetrics(before, after snapshot) {
	if len(before) > 0 && len(after) > 0 {
		r.MetricsDelta = delta(before, after, followed)
		r.MetricsTotals = map[string]float64{}
		for _, f := range followed {
			r.MetricsTotals[f] = total(r.MetricsDelta, f)
		}
	}
}

func fillRates(c *classResult, h *hist, seconds float64) {
	if seconds > 0 {
		c.RequestsPerSecond = float64(c.Requests) / seconds
		c.BytesPerSecond = float64(c.Bytes) / seconds
	}
	c.MeanSeconds = h.mean()
	c.P50Seconds = h.quantile(0.50)
	c.P95Seconds = h.quantile(0.95)
	c.P99Seconds = h.quantile(0.99)
	c.MaxSeconds = h.max
}

// Markdown is the table the bench prints on stdout and the cloud report
// embeds. It is Markdown rather than a table drawn with box characters
// because it is pasted into bench/results/<version>-<date>.md as it is.
func (r *results) Markdown() string {
	if r.Format == formatOCI {
		return r.ociMarkdown()
	}
	if r.Pkg != nil {
		return r.pkgMarkdown()
	}
	var b strings.Builder
	title := "## KissMirror load generator"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	fmt.Fprintf(&b, "- mirror: `%s`, %d clients, %.1f s, mix %s (small:large **by client**: %d loop on small files, %d on large)\n",
		r.Mirror, r.Clients, r.Seconds, r.Mix, r.classClients(classSmall), r.classClients(classLarge))
	fmt.Fprintf(&b, "- tree: %d small of %s, %d large of %s\n",
		r.Small.Count, human(float64(r.Small.Size)), r.Large.Count, human(float64(r.Large.Size)))
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | clients | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classSmall, classLarge} {
		row(&b, class, r.Classes[class])
	}
	row(&b, "**total**", r.Total)
	fmt.Fprintln(&b)
	fmt.Fprint(&b, figureMeaning)
	if r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}

	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

// mirrorCounters is the part of the report that sets the mirror's counters
// beside the clients' figures.
func (r *results) mirrorCounters(b *strings.Builder) {
	if len(r.MetricsTotals) > 0 {
		fmt.Fprintln(b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(b)
		fmt.Fprintln(b, "| series | delta |")
		fmt.Fprintln(b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(b)
		req := r.MetricsTotals["kissmirror_client_requests_total"]
		bytes := r.MetricsTotals["kissmirror_client_response_bytes_total"]
		note := ""
		if r.Total.Cut > 0 {
			note = fmt.Sprintf(" — the mirror counts a request when it answers, so the %d transfers "+
				"the deadline cut are its and not the clients'", r.Total.Cut)
		}
		fmt.Fprintf(b, "- mirror requests %.0f vs client requests %d (%+.0f)%s\n",
			req, r.Total.Requests, req-float64(r.Total.Requests), note)
		fmt.Fprintf(b, "- mirror bytes %s vs client bytes %s (%+.0f B)\n\n", human(bytes), human(float64(r.Total.Bytes)), bytes-float64(r.Total.Bytes))
	}
}

// errorSamples lists the first errors verbatim.
func (r *results) errorSamples(b *strings.Builder) {
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(b, "Errors (first few, verbatim):")
		fmt.Fprintln(b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(b, "- `%s`\n", s)
		}
		fmt.Fprintln(b)
	}
}

// figureMeaning is what a reader of the table must know to read it: each class
// is a fixed set of clients, so each row is a measurement of its own and the
// total row is their sum, not an average of one workload.
const figureMeaning = "" +
	"- **small**: the metadata figure — how many small files the mirror serves per second, and the latency of one, " +
	"while the large clients hold the link busy. This is what a build farm's `simple/` traffic feels.\n" +
	"- **large**: the link figure — the throughput column is what the large clients pulled through the cache; " +
	"that is the number HA design §8 reads against the 10 GbE target. Its latency is the time of a whole file.\n" +
	"- **total**: the two added together. Its throughput is dominated by the large clients and its p50 by the " +
	"small ones; neither class is diluted by the other, because the classes never share a client.\n\n"

func (r *results) classClients(class string) int {
	if c := r.Classes[class]; c != nil {
		return c.Clients
	}
	return 0
}

func row(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %d | %.0f | %s | %s | %s | %s | %s | %s | %d |\n",
		name, c.Clients, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}
```

`test/bench/loadgen/run.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"time"
)

func runCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		mirror   = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/; with --format oci the mirror itself, e.g. http://host:8080")
		tree     = fs.String("tree", "bench-tree", "directory the seed phase generated (where its manifest is)")
		manifest = fs.String("manifest", "", "manifest to replay; the default is <tree>/manifest.json")
		clients  = fs.Int("clients", 200, "concurrent clients, one keep-alive connection each (HA design §8: at least 200)")
		duration = fs.Duration("duration", 60*time.Second, "how long the clients request")
		mixFlag  = fs.String("mix", "90:10", "small:large share of the clients (90:10 with 200 clients: 180 loop on small files, 20 on large)")
		seed     = fs.Uint64("seed", 1, "seed of the request stream; the same seed asks for the same files")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		label    = fs.String("label", "", "name of this run in the report (the cloud bench uses http and https)")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror host>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the run")
		out      = fs.String("out", "", "write the results as JSON to this file")
		format   = fs.String("format", formatRaw, "raw (files), oci (image pulls of the warm set) "+pkgFormatHelp()+" (installs of the warm set)")
		prefix   = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>, empty for the mirror's default OCI repo; a package format: the repo's path (default: the format's name)")
		platform = fs.String("platform", "linux/amd64", "oci: the platform every pull asks for, or any (one of the image's, at random)")
		metaOnly = fs.Bool("metadata-only", false, "a package format: each client loops the installs' metadata requests only, no file: the metadata figure, which whole installs bound by the link")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	if _, pkg := lookupPkgFormat(*format); *metaOnly && !pkg {
		return fmt.Errorf("loadgen: --metadata-only applies to the package formats only")
	}
	if *mirror == "" {
		return fmt.Errorf("loadgen: --mirror is required")
	}
	if *clients < 1 {
		return fmt.Errorf("loadgen: --clients must be at least 1")
	}
	switch *format {
	case formatRaw:
	case formatOCI:
		mixSet := false
		fs.Visit(func(f *flag.Flag) { mixSet = mixSet || f.Name == "mix" })
		if mixSet {
			return fmt.Errorf("loadgen: --mix does not apply to --format oci: a pull is its own mix of manifests and blobs")
		}
		return runOCICmd(ociRunFlags{
			Mirror: *mirror, Tree: *tree, Manifest: *manifest, Prefix: *prefix, Platform: *platform,
			Clients: *clients, Duration: *duration, Seed: *seed, Timeout: *timeout, Insecure: *insecure,
			Label: *label, Metrics: *metrics, Scrape: !*noScrape, Out: *out,
		}, stdout)
	default:
		f, ok := lookupPkgFormat(*format)
		if !ok {
			return unknownFormat(*format, true)
		}
		for _, name := range []string{"mix", "platform"} {
			if flagSet(fs, name) {
				return fmt.Errorf("loadgen: --%s does not apply to --format %s: an install is its own mix of metadata and files", name, *format)
			}
		}
		o := pkgRunFlags{
			Mirror: *mirror, Tree: *tree, Manifest: *manifest, Prefix: *prefix,
			Clients: *clients, Duration: *duration, Seed: *seed, Timeout: *timeout, Insecure: *insecure,
			Label: *label, Metrics: *metrics, Scrape: !*noScrape, Out: *out, MetadataOnly: *metaOnly,
		}
		if o.Prefix == "" {
			o.Prefix = f.name()
		}
		return runPkgCmd(f, o, stdout)
	}
	m, err := parseMix(*mixFlag)
	if err != nil {
		return err
	}
	path := *manifest
	if path == "" {
		path = filepath.Join(*tree, "manifest.json")
	}
	man, err := readManifest(path)
	if err != nil {
		return err
	}
	pools := man.byClass()
	small, large := m.counts(*clients)
	if small > 0 && len(pools[classSmall]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on small files and the manifest holds none", small)
	}
	if large > 0 && len(pools[classLarge]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on large files and the manifest holds none", large)
	}

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}

	res, err := load(context.Background(), loadOptions{
		Mirror: *mirror, Manifest: man, Pools: pools, Clients: *clients, Duration: *duration,
		Mix: m, Seed: *seed, Timeout: *timeout, Insecure: *insecure, Label: *label,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

type loadOptions struct {
	Mirror     string
	Manifest   *manifest
	Pools      map[string][]seedie
	Clients    int
	Duration   time.Duration
	Mix        mix
	Seed       uint64
	Timeout    time.Duration
	Insecure   bool
	Label      string
	MetricsURL string
	Scrape     bool
}

// clientStats is what one client counted. Each client owns its own, so that
// the measurement never touches a shared cache line; they are folded together
// once the run is over.
type clientStats struct {
	class    string // the class this client loops on for the whole run
	requests map[string]int64
	bytes    map[string]int64
	errors   map[string]int64
	cut      map[string]int64 // requests the deadline cut, whose bytes are still counted
	hists    map[string]*hist
	samples  []string // the first few error messages, verbatim
}

func newClientStats(class string) *clientStats {
	s := &clientStats{
		class:    class,
		requests: map[string]int64{}, bytes: map[string]int64{},
		errors: map[string]int64{}, cut: map[string]int64{}, hists: map[string]*hist{},
	}
	for _, c := range []string{classSmall, classLarge} {
		s.hists[c] = &hist{}
	}
	return s
}

func (s *clientStats) fail(class string, err error) {
	s.errors[class]++
	if len(s.samples) < 3 {
		s.samples = append(s.samples, err.Error())
	}
}

// load is the measurement: Clients goroutines, each with its own connection
// and its own class for the whole run (see mix), asking for a file of that
// class until the duration is up, checking every answer's length and that it
// came from the cache.
//
// The window is exact: the run's context carries the deadline, so a transfer
// still in flight when the duration is up is cut there and the bytes it had
// read are counted. Waiting for it instead would add a drain during which
// fewer and fewer clients are active, and bytes/elapsed would under-report the
// link by whatever that drain cost.
func load(ctx context.Context, o loadOptions, stdout io.Writer) (*results, error) {
	// One request first, outside the measurement: a wrong URL, a mirror that
	// is not up or a cache that was never filled must say so now rather than
	// after a minute of errors.
	probe := newClient(o.Insecure, 1)
	buf := make([]byte, 1<<20)
	pool := o.Pools[classSmall]
	if len(pool) == 0 {
		pool = o.Pools[classLarge]
	}
	if len(pool) == 0 {
		return nil, errors.New("loadgen: the manifest holds no small or large file")
	}
	err := waitCached(ctx, probe, o.Mirror, pool[0], buf, o.Timeout)
	probe.CloseIdleConnections()
	if err != nil {
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	classes := o.Mix.split(o.Clients)
	small, large := o.Mix.counts(o.Clients)
	fmt.Fprintf(stdout, "running %d clients for %s against %s (mix %s: %d small, %d large)\n",
		o.Clients, o.Duration, o.Mirror, o.Mix, small, large)
	stats := make([]*clientStats, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		s := newClientStats(classes[i])
		stats[i] = s
		wg.Add(1)
		go func(i int, s *clientStats) {
			defer wg.Done()
			// One connection per client: what "200 concurrent clients" means
			// in the acceptance criterion is 200 sockets, not 200 goroutines
			// sharing a pool.
			c := newClient(o.Insecure, 1)
			defer c.CloseIdleConnections()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			buf := make([]byte, 1<<20)
			class := s.class
			files := o.Pools[class]
			if len(files) == 0 {
				return
			}
			for runCtx.Err() == nil {
				f := files[rnd.IntN(len(files))]
				t0 := time.Now()
				res, err := get(runCtx, c, o.Mirror, f, buf, o.Timeout)
				elapsed := time.Since(t0)
				if err != nil {
					// The deadline: what this request had read is part of the
					// measurement, the request itself is not (it has no
					// latency to report, only a truncated one).
					if runCtx.Err() != nil {
						s.bytes[class] += res.n
						s.cut[class]++
						return
					}
					s.fail(class, err)
					continue
				}
				if res.cache != "hit" {
					s.fail(class, fmt.Errorf("loadgen: %s answered %q, not hit", f.Path, res.cache))
					continue
				}
				s.requests[class]++
				s.bytes[class] += res.n
				s.hists[class].add(elapsed)
			}
		}(i, s)
	}
	wg.Wait()
	elapsed := time.Since(start)

	// The scrape is taken at the deadline: the mirror records a request when
	// its handler finishes, so the last responses of the run (and the ones
	// the deadline cut) may not be in it yet. A few requests out of a run's
	// total; the integration test polls for them rather than tolerating.
	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	return assemble(o, stats, start, elapsed, before, after), nil
}
```

`test/bench/loadgen/seed.go`:

```go
package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// manifestVersion is the version of the manifest the seed phase writes and
// the run phase reads. A run refuses a manifest it does not know rather than
// guess at its fields.
const manifestVersion = 1

// manifest is the tree the two phases share: what was generated, and every
// file's path, size and class. The run phase needs the sizes to check what it
// was served without touching the tree, which on the cloud bench is on the
// same machine but need not be.
type manifest struct {
	V     int       `json:"v"`
	Seed  uint64    `json:"seed"`
	Small classSpec `json:"small"`
	Large classSpec `json:"large"`
	Files []seedie  `json:"files"`
}

// classSpec is one class of the mix: how many files and how big.
type classSpec struct {
	Count int   `json:"count"`
	Size  int64 `json:"size"`
}

// seedie is one generated file. (Named for what it is rather than "file", so
// that nothing reads as an *os.File.)
type seedie struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Class string `json:"class"`
}

// byClass splits the manifest into the two request pools of the run phase.
func (m *manifest) byClass() map[string][]seedie {
	out := map[string][]seedie{classSmall: nil, classLarge: nil}
	for _, f := range m.Files {
		out[f.Class] = append(out[f.Class], f)
	}
	return out
}

func seedCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		tree        = fs.String("tree", "bench-tree", "directory the generated files live in")
		listen      = fs.String("listen", ":9080", "address the raw upstream is served on (the mirror's bench repo points here)")
		mirror      = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/; with --format oci the mirror itself, e.g. http://host:8080 (empty: generate and serve only)")
		smallN      = fs.Int("small", 10000, "number of small files (spec §13.1's metadata mix)")
		smallSize   = fs.String("small-size", "4KiB", "size of a small file")
		largeN      = fs.Int("large", 8, "number of large files")
		largeSize   = fs.String("large-size", "512MiB", "size of a large file")
		seed        = fs.Uint64("seed", 1, "seed of the generator; the same seed gives the same tree")
		concurrency = fs.Int("concurrency", 16, "parallel fills while the cache is being filled")
		sampleN     = fs.Int("verify-sample", 8, "files (oci: pulls) re-requested after the fill to prove they are hits")
		timeout     = fs.Duration("request-timeout", 10*time.Minute, "deadline of one fill request (a large file crosses the link twice)")
		insecure    = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		keep        = fs.Bool("keep", false, "keep serving the upstream after the fill, until SIGINT")
		out         = fs.String("out", "", "write the seed report as JSON to this file")
		format      = fs.String("format", formatRaw, "raw (a tree of files and a file server), oci (generated images and a registry) "+pkgFormatHelp()+" (generated packages and their upstream)")
		profile     = fs.String("profile", "profiles/oci.json", "oci: the image shapes to generate (a file, else the copy built into loadgen); a package format's default is profiles/<format>.json")
		copies      = fs.Int("copies", 1, "oci and the package formats: copies of every image or package of the profile, each with digests of its own")
		prefix      = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>, empty for the mirror's default OCI repo; a package format: the repo's path (default: the format's name)")
		platform    = fs.String("platform", "all", "oci: the platform the fill pulls, or all")
		workingSet  = fs.String("working-set", "", "a package format: fit (one copy) or overflow (the copies that make the working set at least twice the format's render cache), in place of --copies")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	if _, pkg := lookupPkgFormat(*format); *workingSet != "" && !pkg {
		return fmt.Errorf("loadgen: --working-set applies to the package formats only")
	}
	switch *format {
	case formatRaw:
	case formatOCI:
		return seedOCI(ociSeedOptions{
			Tree: *tree, Listen: *listen, Mirror: *mirror, Prefix: *prefix, Profile: *profile, Platform: *platform,
			Seed: *seed, Copies: *copies, Concurrency: *concurrency, Sample: *sampleN, Timeout: *timeout,
			Insecure: *insecure, Keep: *keep, Out: *out,
		}, stdout)
	default:
		f, ok := lookupPkgFormat(*format)
		if !ok {
			return unknownFormat(*format, true)
		}
		if flagSet(fs, "platform") {
			return fmt.Errorf("loadgen: --platform does not apply to --format %s", *format)
		}
		if *workingSet != "" && flagSet(fs, "copies") {
			return fmt.Errorf("loadgen: --working-set and --copies both say how many copies: give one")
		}
		o := pkgSeedOptions{
			Tree: *tree, Listen: *listen, Mirror: *mirror, Prefix: *prefix, Profile: *profile, WorkingSet: *workingSet,
			Seed: *seed, Copies: *copies, Concurrency: *concurrency, Sample: *sampleN, Timeout: *timeout,
			Insecure: *insecure, Keep: *keep, Out: *out,
		}
		if !flagSet(fs, "profile") {
			o.Profile = f.defaultProfile()
		}
		if o.Prefix == "" {
			o.Prefix = f.name()
		}
		return seedPkg(f, o, stdout)
	}
	small, err := parseSize(*smallSize)
	if err != nil {
		return err
	}
	large, err := parseSize(*largeSize)
	if err != nil {
		return err
	}

	m := &manifest{V: manifestVersion, Seed: *seed,
		Small: classSpec{Count: *smallN, Size: small},
		Large: classSpec{Count: *largeN, Size: large}}
	for i := range *smallN {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: small, Class: classSmall})
	}
	for i := range *largeN {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: large, Class: classLarge})
	}

	start := time.Now()
	fmt.Fprintf(stdout, "generating %d small (%s) and %d large (%s) files in %s\n",
		*smallN, human(float64(small)), *largeN, human(float64(large)), *tree)
	if err := generate(*tree, m, stdout); err != nil {
		return err
	}
	if err := writeManifest(*tree, m); err != nil {
		return err
	}
	generated := time.Since(start)

	srv, addr, err := serveTree(*tree, *listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "raw upstream on http://%s/ (%d files, %s)\n", addr, len(m.Files), human(float64(m.bytes())))

	report := map[string]any{
		"v": manifestVersion, "phase": "seed", "tree": *tree, "upstream": "http://" + addr + "/",
		"files": len(m.Files), "bytes": m.bytes(), "generate_seconds": generated.Seconds(),
	}

	if *mirror != "" {
		f, err := fill(context.Background(), *mirror, m, *concurrency, *sampleN, *timeout, *insecure, stdout)
		if err != nil {
			return err
		}
		report["fill"] = f
	}
	if *out != "" {
		if err := writeJSON(*out, report); err != nil {
			return err
		}
	}
	if *keep {
		fmt.Fprintln(stdout, "serving the upstream until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

func (m *manifest) bytes() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// generate writes the tree. A file that is already there with the right size
// is left alone, so that a second seed on a live bench costs nothing: the
// content is a pure function of the seed and the path, so "right size" is
// "right file".
func generate(tree string, m *manifest, stdout io.Writer) error {
	for _, dir := range []string{"small", "large"} {
		if err := os.MkdirAll(filepath.Join(tree, dir), 0o755); err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
	}
	var written, skipped int
	for _, f := range m.Files {
		p := filepath.Join(tree, filepath.FromSlash(f.Path))
		if st, err := os.Stat(p); err == nil && st.Size() == f.Size {
			skipped++
			continue
		}
		if err := writeDeterministic(p, f.Size, m.Seed, f.Path); err != nil {
			return err
		}
		written++
	}
	fmt.Fprintf(stdout, "generated %d files, %d already there\n", written, skipped)
	return nil
}

// writeDeterministic fills one file with bytes derived from the seed and the
// path, through a temporary file and a rename, so that an interrupted seed
// never leaves a short file that the next run would take for a good one.
func writeDeterministic(p string, size int64, seed uint64, key string) error {
	tmp := p + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	rnd := rand.New(rand.NewPCG(seed, pathSeed(key)))
	buf := make([]byte, 1<<20)
	for remaining := size; remaining > 0; {
		n := int64(len(buf))
		if remaining < n {
			n = remaining
		}
		fillRandom(buf[:n], rnd)
		if _, err := f.Write(buf[:n]); err != nil {
			f.Close()
			os.Remove(tmp)
			return fmt.Errorf("loadgen: %w", err)
		}
		remaining -= n
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	return nil
}

// pathSeed is the per-file half of the generator's seed: FNV-1a of the path,
// so that two files of the same size never hold the same bytes and a
// deduplicating filesystem cannot flatter the figure.
func pathSeed(key string) uint64 {
	const (
		offset = 14695981039346656037
		prime  = 1099511628211
	)
	h := uint64(offset)
	for i := range len(key) {
		h ^= uint64(key[i])
		h *= prime
	}
	return h
}

func fillRandom(buf []byte, rnd *rand.Rand) {
	i := 0
	for ; i+8 <= len(buf); i += 8 {
		binary.LittleEndian.PutUint64(buf[i:], rnd.Uint64())
	}
	for ; i < len(buf); i++ {
		buf[i] = byte(rnd.Uint32())
	}
}

func writeManifest(tree string, m *manifest) error {
	return writeJSON(filepath.Join(tree, "manifest.json"), m)
}

// writeJSON writes v as indented JSON, through a temporary file and a
// rename: a full disk or an interrupted phase leaves the previous file (a
// tree's manifest, a report) whole rather than truncated, which every later
// phase would fail to read. A target that is not a regular file
// (--out /dev/stdout), or one whose directory takes no new file, is written
// directly: there is nothing to keep whole there (review 2 M5).
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	b = append(b, '\n')
	direct := func() error {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
		return nil
	}
	if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		return direct()
	}
	tmp := path + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		os.Remove(tmp)
		if errors.Is(err, fs.ErrPermission) {
			return direct()
		}
		return fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("loadgen: %w", err)
	}
	return nil
}

func readManifest(path string) (*manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("loadgen: %s: %w", path, err)
	}
	if m.V != manifestVersion {
		return nil, fmt.Errorf("loadgen: %s: manifest version %d, want %d — run the seed phase again", path, m.V, manifestVersion)
	}
	if len(m.Files) == 0 {
		return nil, fmt.Errorf("loadgen: %s: the manifest names no file", path)
	}
	return &m, nil
}

// serveTree is the raw upstream: the generated tree over HTTP/1.1, exactly
// what an upstream of a raw repo looks like (spec §8.5). http.FileServer is
// what answers, so Range, HEAD and conditional requests behave as they do on
// a real file host — and on Linux the bytes leave through sendfile, so the
// upstream is not what the fill measures.
func serveTree(tree, listen string) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: listen %s: %w", listen, err)
	}
	fileServer := http.FileServer(http.Dir(tree))
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Everything is opaque bytes: the mirror stores what it is given,
			// and a guessed content type would only be a second thing to
			// compare between the two sides.
			if path.Ext(r.URL.Path) == ".bin" {
				w.Header().Set("Content-Type", "application/octet-stream")
			}
			fileServer.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "loadgen: upstream:", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}

// fillReport is what the seed phase says about filling the cache.
type fillReport struct {
	Requests int     `json:"requests"`
	Misses   int     `json:"misses"`
	Hits     int     `json:"hits"`
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // files re-requested and answered from the cache
}

// fill pulls every file once through the mirror, so that the run phase
// measures hits and nothing else, and proves as it goes that the mirror is
// really caching: the first request for a file must say miss (or hit, when a
// previous seed already filled it), and a sample is asked a second time and
// must say hit. Without that check a mirror that proxied every byte would
// produce a perfectly good-looking benchmark of its upstream.
func fill(ctx context.Context, mirror string, m *manifest, concurrency, sampleN int, timeout time.Duration, insecure bool, stdout io.Writer) (*fillReport, error) {
	if concurrency < 1 {
		concurrency = 1
	}
	client := newClient(insecure, concurrency)
	defer client.CloseIdleConnections()

	start := time.Now()
	var (
		misses, hits atomic.Int64
		bytes        atomic.Int64
		done         atomic.Int64
		failed       atomic.Pointer[error]
		wg           sync.WaitGroup
		work         = make(chan seedie)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for f := range work {
				res, err := get(ctx, client, mirror, f, buf, timeout)
				if err != nil {
					if failed.CompareAndSwap(nil, &err) {
						cancel()
					}
					return
				}
				switch res.cache {
				case "miss":
					misses.Add(1)
				case "hit":
					hits.Add(1)
				default:
					err := fmt.Errorf("loadgen: %s: the mirror answered %q, not a cached copy: a fill must end cached", f.Path, res.cache)
					if failed.CompareAndSwap(nil, &err) {
						cancel()
					}
					return
				}
				bytes.Add(res.n)
				if n := done.Add(1); n%1000 == 0 {
					fmt.Fprintf(stdout, "  filled %d/%d files\n", n, len(m.Files))
				}
			}
		}()
	}
	for _, f := range m.Files {
		select {
		case work <- f:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}

	rep := &fillReport{
		Requests: len(m.Files), Misses: int(misses.Load()), Hits: int(hits.Load()),
		Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}
	if rep.Misses == 0 && rep.Hits == 0 {
		return nil, errors.New("loadgen: the fill pulled nothing")
	}

	// The sample: ask again, and this time only "hit" will do. Small files are
	// sampled with a GET, large ones with a HEAD, because re-reading half a
	// gigabyte to learn one header is a waste of the link.
	byClass := m.byClass()
	verified := 0
	buf := make([]byte, 1<<20)
	for _, f := range sampleOf(byClass[classSmall], sampleN) {
		if err := waitCached(ctx, client, mirror, f, buf, timeout); err != nil {
			return nil, err
		}
		verified++
	}
	for _, f := range byClass[classLarge] {
		if err := waitCached(ctx, client, mirror, f, nil, timeout); err != nil {
			return nil, err
		}
		verified++
	}
	rep.Verified = verified
	fmt.Fprintf(stdout, "filled %d files (%d miss, %d already cached), %s in %.1f s; %d re-checked and served from the cache\n",
		rep.Requests, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// cacheSettle is how long waitCached gives the mirror to finish committing a
// file that was just filled, and the interval between its attempts.
// They are variables so that the tests can shorten the wait; nothing else
// writes them.
var (
	cacheSettle   = 5 * time.Second
	cacheInterval = 100 * time.Millisecond
)

// waitCached asks for a file that has just been filled and insists on "hit".
// It retries for a few seconds because the fill publishes the last bytes to
// the client before it commits the object (spec §4.5, §6.6: rename, sidecar,
// stamp — in that order, after the body): a request that arrives in that
// window finds nothing held and is proxied, which is correct behaviour and
// would be a false alarm here. A file that is still not a hit after that is
// a real one: the mirror is not caching what it serves.
//
// buf is the read buffer of a GET; a nil buf asks with a HEAD instead, which
// is what large files are checked with.
func waitCached(ctx context.Context, c *http.Client, mirror string, f seedie, buf []byte, timeout time.Duration) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		var state string
		var err error
		if buf != nil {
			var res result
			res, err = get(ctx, c, mirror, f, buf, timeout)
			state = res.cache
		} else {
			state, err = head(ctx, c, mirror, f, timeout)
		}
		if err != nil {
			return err
		}
		if state == "hit" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s was filled and asked again %d times over %s, and the mirror still says %q, not hit",
				f.Path, attempt, cacheSettle, state)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// sampleOf takes up to n entries spread across the slice, not the first n:
// the first files of a tree are the ones a bug is least likely to hide in.
func sampleOf(files []seedie, n int) []seedie {
	if n <= 0 || len(files) == 0 {
		return nil
	}
	if n >= len(files) {
		return files
	}
	out := make([]seedie, 0, n)
	step := len(files) / n
	for i := 0; i < len(files) && len(out) < n; i += step {
		out = append(out, files[i])
	}
	return out
}

// newClient is one HTTP/1.1 client with keep-alive. HTTP/2 is off on purpose:
// the acceptance figure of HA design §8 is about one connection per client
// carrying bytes through sendfile, and h2 would multiplex the whole run onto
// one connection and measure something else.
func newClient(insecure bool, conns int) *http.Client {
	if conns < 1 {
		conns = 1
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil, // never a proxy: the mirror is the thing being measured
			MaxIdleConns:        conns,
			MaxIdleConnsPerHost: conns,
			MaxConnsPerHost:     conns,
			IdleConnTimeout:     90 * time.Second,
			// One read syscall per mebibyte rather than per 4 KiB. At
			// 1.25 GB/s the default buffer costs the client ~300 000 reads a
			// second, and the client is the one machine that must not be the
			// bottleneck; 200 clients × 1 MiB is nothing on the bench node.
			ReadBufferSize:     1 << 20,
			DisableCompression: true, // the bodies are random bytes; compression would only cost CPU
			ForceAttemptHTTP2:  false,
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // the bench certificate is self-signed on purpose
			DialContext:        (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		},
	}
}

// result is one answered request. n is the number of body bytes read, which a
// failed request reports too: a transfer the run's deadline cut has carried
// real bytes over the link, and they belong in the throughput.
type result struct {
	n     int64
	cache string
}

// sink counts the bytes of a body and throws them away.
//
// It deliberately does NOT implement io.ReaderFrom. io.Discard does, and
// io.CopyBuffer hands the whole copy to a ReaderFrom, ignoring the caller's
// buffer: the body is then read in 8 KiB pieces from Discard's own pool. With
// this type the 1 MiB buffer below is the one the reads use.
type sink struct{ n int64 }

func (s *sink) Write(p []byte) (int, error) {
	s.n += int64(len(p))
	return len(p), nil
}

// get fetches one file through the mirror and checks that what arrived is
// what the manifest says is there. The body is read into a reused buffer and
// dropped: the bytes are the measurement, not the content.
func get(ctx context.Context, c *http.Client, mirror string, f seedie, buf []byte, timeout time.Duration) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, join(mirror, f.Path), nil)
	if err != nil {
		return result{}, fmt.Errorf("loadgen: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return result{}, fmt.Errorf("loadgen: get %s: %w", f.Path, err)
	}
	defer resp.Body.Close()
	var dst sink
	n, err := io.CopyBuffer(&dst, resp.Body, buf)
	if err != nil {
		return result{n: n}, fmt.Errorf("loadgen: read %s: %w", f.Path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return result{}, fmt.Errorf("loadgen: get %s: status %d", f.Path, resp.StatusCode)
	}
	if n != f.Size {
		return result{}, fmt.Errorf("loadgen: get %s: %d bytes, want %d", f.Path, n, f.Size)
	}
	return result{n: n, cache: resp.Header.Get(cacheHeader)}, nil
}

func head(ctx context.Context, c *http.Client, mirror string, f seedie, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, join(mirror, f.Path), nil)
	if err != nil {
		return "", fmt.Errorf("loadgen: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("loadgen: head %s: %w", f.Path, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("loadgen: head %s: status %d", f.Path, resp.StatusCode)
	}
	if got := resp.ContentLength; got >= 0 && got != f.Size {
		return "", fmt.Errorf("loadgen: head %s: Content-Length %d, want %d", f.Path, got, f.Size)
	}
	return resp.Header.Get(cacheHeader), nil
}

// cacheHeader is what the mirror says about every answer (spec §6.8). The
// constant is repeated here rather than imported: the load generator is built
// and cross-compiled on its own, and a benchmark client that needed the
// product's packages to compile would be a benchmark of the build.
const cacheHeader = "X-KissMirror-Cache"

func join(base, p string) string {
	if base == "" {
		return p
	}
	if base[len(base)-1] == '/' {
		return base + p
	}
	return base + "/" + p
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/pkg_phases_test.go test/bench/loadgen/pkg_test.go test/bench/loadgen/cold.go test/bench/loadgen/main.go test/bench/loadgen/pkg.go test/bench/loadgen/pkg_client.go test/bench/loadgen/pkg_cold.go test/bench/loadgen/pkg_disk.go test/bench/loadgen/pkg_disk_other.go test/bench/loadgen/pkg_disk_statfs.go test/bench/loadgen/pkg_gen.go test/bench/loadgen/pkg_report.go test/bench/loadgen/pkg_run.go test/bench/loadgen/pkg_seed.go test/bench/loadgen/pkg_upstream.go test/bench/loadgen/report.go test/bench/loadgen/run.go test/bench/loadgen/seed.go
git commit -F - <<'EOF'
feat(bench): the package driver: one pkgFormat interface (generate, handler, prepare, install, render cache, repo YAML) with a registry the phases dispatch to for any --format but raw and oci; tree manifest v3; seed, cold (storm, spread, --lockfile, one upstream GET per path of the round) and run (metadata and file rows, per package folded by profile entry, warnings, the working set against the render cache; --metadata-only, the headline's run; stopped when every client gets only connection errors); a round is cached only when none of its paths was fetched, and a partial fetch lists the missing and unexpected paths; --working-set fit|overflow, a free-space check before generating, copies hard-linked, manifests written atomically; loadgen repo-config [--entry]

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 2: The npm profile and generator

**Files:**
- Create: `test/bench/loadgen/npm_profile_test.go`
- Create: `test/bench/loadgen/npm_profile.go`
- Create: `test/bench/loadgen/profiles/npm-small.json`
- Create: `test/bench/loadgen/profiles/npm.json`

**Interfaces:**
- Consumes: Task 1's driver types and `pkgGen`.
- Produces: `npmFormat` (profile and generate parts), `profiles/npm.json` (twelve packages), `profiles/npm-small.json`.

Spec §3 and §10: packuments of the recorded full and abbreviated sizes with the recorded version count, integrity and shasum of the latest tarball, scoped names `@bench<c>-<scope>/<name>`, a placeholder base in `dist.tarball`.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/npm_profile_test.go`:

```go
package main

import (
	"crypto/sha1" //nolint:gosec // the shasum the documents quote
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npmTinyProfile writes a profile of three packages, one scoped, small
// enough for a unit test and with sizes the generator can reach exactly.
func npmTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "npm-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "packages": [
		{"name": "left-pad", "source": "test", "versions": 3, "full": 3000, "abbreviated": 1500, "tarball": 4000},
		{"name": "@scope/core", "source": "test", "versions": 12, "full": 20000, "abbreviated": 9000, "tarball": 70000},
		{"name": "tiny", "source": "test", "versions": 1, "full": 10, "abbreviated": 10, "tarball": 1}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustNPMProfile(t *testing.T, path string) *npmProfile {
	t.Helper()
	p, err := npmFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*npmProfile)
}

// TestTheCommittedNPMProfiles: npm.json has the twelve packages of spec
// §3.1, npm-small.json five of them as they are there, each recorded on
// 2026-09-25, and the embedded copies answer away from the repository.
func TestTheCommittedNPMProfiles(t *testing.T) {
	full := mustNPMProfile(t, "profiles/npm.json")
	small := mustNPMProfile(t, "profiles/npm-small.json")
	if len(full.Packages) != 12 || len(small.Packages) != 5 {
		t.Fatalf("%d and %d packages, want 12 and 5", len(full.Packages), len(small.Packages))
	}
	byName := map[string]npmProfilePackage{}
	for _, x := range full.Packages {
		byName[x.Name] = x
		if !strings.Contains(x.Source, "recorded 2026-09-25") || !strings.Contains(x.Source, "registry.npmjs.org") {
			t.Errorf("%s: source %q", x.Name, x.Source)
		}
		if x.Abbreviated >= x.Full {
			t.Errorf("%s: the abbreviated document (%d) is not smaller than the full one (%d)", x.Name, x.Abbreviated, x.Full)
		}
	}
	for _, want := range []string{"lodash", "express", "chalk", "react", "webpack", "eslint", "@types/node", "typescript", "next", "aws-sdk", "@babel/core", "@angular/core"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("npm.json has no %s", want)
		}
	}
	scoped := 0
	for _, x := range small.Packages {
		if byName[x.Name] != x {
			t.Errorf("npm-small's %s is not npm.json's", x.Name)
		}
		if strings.HasPrefix(x.Name, "@") {
			scoped++
		}
	}
	if scoped == 0 {
		t.Error("npm-small.json has no scoped package: the laptop would not exercise %2f")
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"npm-small", "profiles/npm-small.json"} {
		if p := mustNPMProfile(t, name); len(p.Packages) != 5 {
			t.Errorf("%s: the embedded npm-small has %d packages", name, len(p.Packages))
		}
	}
	if _, err := (npmFormat{}).readProfile("profiles/oci-small.json"); err == nil {
		t.Error("an oci profile was read as npm's")
	}
}

func TestAnNPMProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"version": `{"v": 2, "packages": [{"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"empty":   `{"v": 1, "packages": []}`,
		"name":    `{"v": 1, "packages": [{"name": "Upper", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"twice":   `{"v": 1, "packages": [{"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}, {"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"sizes":   `{"v": 1, "packages": [{"name": "a", "versions": 0, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (npmFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

func TestNPMBenchNames(t *testing.T) {
	for _, c := range []struct {
		set  string
		n    int
		name string
		want string
	}{
		{warmSet, 1, "lodash", "bench1-lodash"},
		{warmSet, 2, "@babel/core", "@bench2-babel/core"},
		{coldSet(3), 1, "@angular/core", "@cold3-bench1-angular/core"},
		{coldSet(3), 4, "next", "cold3-bench4-next"},
	} {
		if got := npmBenchName(c.set, c.n, c.name); got != c.want || !npmName.MatchString(got) {
			t.Errorf("npmBenchName(%s, %d, %s) = %s, want %s", c.set, c.n, c.name, got, c.want)
		}
	}
}

// npmDoc is what the tests read of a generated document.
type npmDoc struct {
	Name     string            `json:"name"`
	DistTags map[string]string `json:"dist-tags"`
	Versions map[string]struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Description  *string           `json:"description"`
		Dependencies map[string]string `json:"dependencies"`
		Dist         struct {
			Integrity string `json:"integrity"`
			Shasum    string `json:"shasum"`
			Tarball   string `json:"tarball"`
		} `json:"dist"`
	} `json:"versions"`
	Time map[string]string `json:"time"`
}

func readNPMDoc(t *testing.T, tree string, o pkgObject) (npmDoc, map[string]json.RawMessage) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tree, o.File))
	if err != nil {
		t.Fatal(err)
	}
	var d npmDoc
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("%s: %v", o.File, err)
	}
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	return d, top
}

// TestTheGeneratedPackumentsAreValid: each package's two documents are
// valid JSON of the recorded sizes, list the recorded number of versions
// with the latest as the dist-tag, give every version a tarball on the
// placeholder host with a well-formed integrity and shasum, quote the
// latest tarball's own sha512 and sha1, and the abbreviated document is the
// full one's subset, as the registry derives it.
func TestTheGeneratedPackumentsAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustNPMProfile(t, npmTinyProfile(t, dir))
	tr, err := writePkgSet(tree, npmFormat{}, prof, "npm-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Packages) != 3 {
		t.Fatalf("%d packages", len(tr.Packages))
	}
	for i, pk := range tr.Packages {
		x := prof.Packages[i]
		ab, fu, tb := pk.Metadata[0], pk.Metadata[1], pk.Files[0]
		if pk.Name != npmBenchName(warmSet, 1, x.Name) || ab.Path != pk.Name || ab.Upstream != "/"+pk.Name || !ab.Rendered ||
			fu.Upstream != "" || fu.Rendered || tb.Path != pk.Name+"/-/"+npmUnscoped(pk.Name)+"-"+npmVersion(x.Versions-1)+".tgz" ||
			tb.Upstream != "/"+tb.Path {
			t.Errorf("%s: objects %+v %+v %+v", x.Name, ab, fu, tb)
		}
		if x.Name != "tiny" && (ab.Size != x.Abbreviated || fu.Size != x.Full) {
			t.Errorf("%s: documents of %d and %d bytes, the profile says %d and %d", x.Name, ab.Size, fu.Size, x.Abbreviated, x.Full)
		}
		if tb.Size != x.Tarball {
			t.Errorf("%s: a tarball of %d bytes, want %d", x.Name, tb.Size, x.Tarball)
		}
		tarball, err := os.ReadFile(filepath.Join(tree, tb.File))
		if err != nil {
			t.Fatal(err)
		}
		s512, s1 := sha512.Sum512(tarball), sha1.Sum(tarball) //nolint:gosec // as the document
		abd, abTop := readNPMDoc(t, tree, ab)
		fud, fuTop := readNPMDoc(t, tree, fu)
		latest := npmVersion(x.Versions - 1)
		for _, d := range []npmDoc{abd, fud} {
			if d.Name != pk.Name || len(d.Versions) != x.Versions || d.DistTags["latest"] != latest {
				t.Errorf("%s: name %s, %d versions, latest %s", x.Name, d.Name, len(d.Versions), d.DistTags["latest"])
			}
			for v, e := range d.Versions {
				sum, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.Dist.Integrity, "sha512-"))
				if err != nil || len(sum) != 64 || len(e.Dist.Shasum) != 40 ||
					e.Dist.Tarball != npmPlaceholder+"/"+pk.Name+"/-/"+npmUnscoped(pk.Name)+"-"+v+".tgz" {
					t.Errorf("%s@%s: dist %+v", x.Name, v, e.Dist)
				}
			}
			l := d.Versions[latest].Dist
			if l.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]) || l.Shasum != hex.EncodeToString(s1[:]) {
				t.Errorf("%s: the latest dist %+v does not hash the tarball", x.Name, l)
			}
		}
		for _, k := range []string{"_id", "time", "readme"} {
			if _, ok := abTop[k]; ok {
				t.Errorf("%s: the abbreviated document holds %s", x.Name, k)
			}
			if _, ok := fuTop[k]; !ok {
				t.Errorf("%s: the full document has no %s", x.Name, k)
			}
		}
		for v, e := range abd.Versions {
			f := fud.Versions[v]
			if e.Description != nil || f.Description == nil || e.Dist != f.Dist || len(e.Dependencies) != len(f.Dependencies) {
				t.Errorf("%s@%s: abbreviated %+v, full %+v", x.Name, v, e, f)
			}
		}
		if x.Name == "@scope/core" && len(abd.Versions[latest].Dependencies) == 0 {
			t.Errorf("%s: 9000 bytes of abbreviated document and no dependency", x.Name)
		}
	}
	docs, bytes := prof.rendered()
	if docs != 3 || bytes != 10510 || prof.packages() != 3 {
		t.Errorf("rendered = %d, %d", docs, bytes)
	}
}

// TestNPMGenerationIsDeterministicAndRoundsAreDisjoint: the same seed gives
// the same digests, another seed others, and a cold round's packages share
// no name and no digest with the warm set.
func TestNPMGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustNPMProfile(t, npmTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string) map[string]string {
		tr, err := writePkgSet(tree, npmFormat{}, prof, "npm-tiny", seed, set, 2, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				out[o.File] = o.Digest
			}
		}
		return out
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet)
	b := digests(filepath.Join(dir, "b"), 1, warmSet)
	c := digests(filepath.Join(dir, "c"), 2, warmSet)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1))
	if len(a) != 18 {
		t.Fatalf("%d objects, want 18 (two copies of three packages, three objects each)", len(a))
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if strings.HasSuffix(file, ".tgz") && c[file] == d {
			t.Errorf("%s: the same tarball from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

func TestNPMDeps(t *testing.T) {
	for extra := 0; extra < 200; extra++ {
		b := npmDeps(extra)
		var m map[string]string
		if len(b) != 2+extra || json.Unmarshal(b, &m) != nil {
			t.Fatalf("npmDeps(%d) = %q (%d bytes)", extra, b, len(b))
		}
	}
	if got := spread(10, 4); got[0] != 3 || got[1] != 3 || got[2] != 2 || got[3] != 2 {
		t.Errorf("spread(10, 4) = %v", got)
	}
	if got := spread(-5, 2); got[0] != 0 || got[1] != 0 {
		t.Errorf("spread(-5, 2) = %v", got)
	}
}

// TestNPMWorkingSets: the render cache is the mirror's (256 documents,
// 128 MiB), and overflow is reached by bytes on the full profile, whose
// abbreviated documents are about 46 MiB a copy (six copies), and by count
// on the small one, five documents of about 2 MiB a copy (103 copies).
func TestNPMWorkingSets(t *testing.T) {
	f := npmFormat{}
	if rc := f.renderCache(); rc.Documents != 256 || rc.Bytes != 128<<20 || f.defaultProfile() != "profiles/npm.json" || !f.lockfile() {
		t.Errorf("render cache %+v, profile %s, lockfile %v", rc, f.defaultProfile(), f.lockfile())
	}
	for profile, want := range map[string]int{"profiles/npm.json": 6, "profiles/npm-small.json": 103} {
		p := mustNPMProfile(t, profile)
		if n, err := copiesFor(f, p, workingSetOverflow); n != want || err != nil {
			t.Errorf("%s: overflow at %d copies (%v), want %d", profile, n, err, want)
		}
		if n, _ := copiesFor(f, p, workingSetFit); n != 1 {
			t.Errorf("%s: fit at %d copies", profile, n)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: npmFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/npm_profile.go`:

```go
package main

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // the dist.shasum of a version nobody downloads, as the registry writes one
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The npm scenario's packages (bench packages spec §3): generated
// packuments shaped by a profile of real ones. The profile records, for a
// dozen packages across the range, the number of versions, the size of the
// full and of the abbreviated document the registry serves, and the size of
// the latest version's tarball; the generator writes documents of exactly
// those sizes, with the versions a real one has and the fields an installer
// reads, and one real tarball per package. The mirror's work on a packument
// hit — a render-cache lookup and a splice of every dist.tarball — grows
// with the document and its versions, which is what the shapes are for.

// npmFormat is the npm package format of the bench.
type npmFormat struct{}

// The npm render cache (internal/format/npm/npm.go: renderedDocs,
// renderedBytes): 256 rendered documents or 128 MiB, whichever is reached
// first. Repeated here rather than imported, as cacheHeader is.
const (
	npmRenderedDocs  = 256
	npmRenderedBytes = 128 << 20
)

func (npmFormat) name() string           { return "npm" }
func (npmFormat) defaultProfile() string { return "profiles/npm.json" }
func (npmFormat) lockfile() bool         { return true }
func (npmFormat) renderCache() renderCache {
	return renderCache{Documents: npmRenderedDocs, Bytes: npmRenderedBytes, What: "documents"}
}

// npmProfile is the shape of a set of real npm packages.
type npmProfile struct {
	V        int                 `json:"v"`
	Packages []npmProfilePackage `json:"packages"`
}

type npmProfilePackage struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Versions int    `json:"versions"`
	// Full and Abbreviated are the sizes of the two documents, as served to
	// Accept: application/json and to npm's install Accept.
	Full        int64 `json:"full"`
	Abbreviated int64 `json:"abbreviated"`
	// Tarball is the size of the latest version's tarball.
	Tarball int64 `json:"tarball"`
}

func (p *npmProfile) packages() int { return len(p.Packages) }

// footprint: both documents of every copy, and each tarball once (the
// copies of a set share their tarballs' content, hard-linked).
func (p *npmProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Packages {
		docs += x.Full + x.Abbreviated
		files += x.Tarball
	}
	return int64(copies)*docs + files
}

// rendered is the abbreviated documents, which are what an install asks for
// and what the render cache holds for the bench.
func (p *npmProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Packages {
		n += x.Abbreviated
	}
	return len(p.Packages), n
}

// npmName is the grammar of a package name of the profile: npm's own
// (lower case, no leading dot or underscore), with or without a scope.
var npmName = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)

func (npmFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "npm")
	if err != nil {
		return nil, err
	}
	var p npmProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if len(p.Packages) == 0 {
		return nil, fmt.Errorf("loadgen: profile %s names no package", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Packages {
		switch {
		case !npmName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not an npm package name", path, x.Name)
		case seen[npmBenchName(warmSet, 1, x.Name)]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case x.Versions < 1 || x.Full <= 0 || x.Abbreviated <= 0 || x.Tarball <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs versions and the sizes of both documents and the tarball", path, x.Name)
		}
		seen[npmBenchName(warmSet, 1, x.Name)] = true
	}
	return &p, nil
}

// npmBenchName is the name of copy n of a profile's package in a set
// (spec §3.2): bench<c>-<name>, and for a scoped one @bench<c>-<scope>/<name>
// — the scope carries the copy, so that @babel/core and @angular/core stay
// two packages, and the name keeps its scoped shape.
func npmBenchName(set string, n int, name string) string {
	stem := benchStem(set, n)
	if scope, rest, ok := strings.Cut(strings.TrimPrefix(name, "@"), "/"); ok && strings.HasPrefix(name, "@") {
		return "@" + stem + "-" + scope + "/" + rest
	}
	return stem + "-" + name
}

// npmUnscoped is a name without its scope: what a tarball's file name
// starts with.
func npmUnscoped(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// npmPlaceholder stands where the upstream's base URL goes in a stored
// document: the upstream puts the address it was asked at in its place on
// every answer (npm_upstream.go), as the registry writes its own host, and a
// client puts it back in place of the mirror's base before it hashes what it
// was served (npm_install.go). It is a URL, so a stored document is a valid
// packument on its own.
const npmPlaceholder = "http://kissmirror-bench.invalid"

// npmCreated is every date a generated document holds.
const npmCreated = "2026-09-25T00:00:00.000Z"

// npmVersion is the i-th version of a package, from 1.0.0 on; the last is
// the latest.
func npmVersion(i int) string { return fmt.Sprintf("%d.%d.%d", 1+i/100, (i/10)%10, i%10) }

func (npmFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*npmProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Packages {
			pk, err := npmPackage(g, x, set, c)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, pk)
		}
	}
	return out, nil, nil
}

// npmPackage writes one package: its latest version's tarball, then its
// abbreviated and full documents, which quote the tarball's hashes.
func npmPackage(g *pkgGen, x npmProfilePackage, set string, n int) (pkgPackage, error) {
	name := npmBenchName(set, n, x.Name)
	latest := npmVersion(x.Versions - 1)
	file := npmUnscoped(name) + "-" + latest + ".tgz"
	// The content's key leaves the copy out: the copies share it (pkgGen.random).
	tarball, err := g.random("npm/"+name+"/-/"+file, "npm/"+set+"/"+x.Name+"/tarball", x.Tarball, "sha512", "sha1")
	if err != nil {
		return pkgPackage{}, err
	}
	tarball.Path, tarball.Upstream = name+"/-/"+file, "/"+name+"/-/"+file

	sha512sum, err := hex.DecodeString(tarball.Hashes["sha512"])
	if err != nil {
		return pkgPackage{}, fmt.Errorf("loadgen: %w", err)
	}
	d := npmDocs{name: name, versions: make([]npmDocVersion, x.Versions)}
	for i := range d.versions {
		v := npmDocVersion{version: npmVersion(i)}
		if i == x.Versions-1 {
			v.integrity = "sha512-" + base64.StdEncoding.EncodeToString(sha512sum)
			v.shasum = tarball.Hashes["sha1"]
		} else {
			// A version nobody downloads: hashes of the right form, of its
			// name, so that the document reads as the registry's does.
			key := []byte(name + "@" + v.version)
			s := sha512.Sum512(key)
			s1 := sha1.Sum(key) //nolint:gosec // see the import
			v.integrity = "sha512-" + base64.StdEncoding.EncodeToString(s[:])
			v.shasum = hex.EncodeToString(s1[:])
		}
		v.tarball = npmPlaceholder + "/" + name + "/-/" + npmUnscoped(name) + "-" + v.version + ".tgz"
		d.versions[i] = v
	}
	abbrev, full := d.render(x.Abbreviated, x.Full)
	ab, err := g.document("npm/"+name+"/abbreviated.json", abbrev)
	if err != nil {
		return pkgPackage{}, err
	}
	ab.Path, ab.Upstream, ab.Rendered = name, "/"+name, true
	fu, err := g.document("npm/"+name+"/full.json", full)
	if err != nil {
		return pkgPackage{}, err
	}
	// Nothing asks the mirror for the full document: no Upstream to count.
	fu.Path = name
	return pkgPackage{Set: set, Name: name, Profile: x.Name, Copy: n,
		Metadata: []pkgObject{ab, fu}, Files: []pkgObject{tarball}}, nil
}

// npmDocs is what a package's two documents are written from.
type npmDocs struct {
	name     string
	versions []npmDocVersion
}

type npmDocVersion struct {
	version, integrity, shasum, tarball string
	deps                                []byte // the dependencies object, the same in both documents
}

// render writes the abbreviated document to abbrevSize bytes and the full
// one to fullSize, as the registry derives the one from the other: the
// abbreviated one holds, per version, the name, the version, the
// dependencies and the dist; the full one holds the same and more. The
// abbreviated document is brought to its size with dependencies (what makes
// real ones large), the full one with each version's description. A size
// smaller than the document with nothing added gives that document.
func (d *npmDocs) render(abbrevSize, fullSize int64) (abbrev, full []byte) {
	for i := range d.versions {
		d.versions[i].deps = []byte("{}")
	}
	for i, extra := range spread(abbrevSize-int64(len(d.abbreviated())), len(d.versions)) {
		d.versions[i].deps = npmDeps(extra)
	}
	abbrev = d.abbreviated()
	descriptions := make([]int, len(d.versions))
	copy(descriptions, spread(fullSize-int64(len(d.full(descriptions))), len(d.versions)))
	return abbrev, d.full(descriptions)
}

// spread cuts total into n near-equal parts, the first ones one larger;
// nothing when total is not positive.
func spread(total int64, n int) []int {
	out := make([]int, n)
	if total <= 0 || n == 0 {
		return out
	}
	for i := range out {
		out[i] = int(total / int64(n))
		if int64(i) < total%int64(n) {
			out[i]++
		}
	}
	return out
}

// npmDepEntry is one generated dependency, "dep-00001":"^1.0.0".
const npmDepEntry = len(`"dep-00001":"^1.0.0"`)

// npmDeps is a dependencies object exactly 2+extra bytes long: entries of
// npmDepEntry bytes, the last one's name lengthened by what is left, or, for
// fewer bytes than one entry, spaces inside the braces (valid JSON, which
// the mirror copies as it is).
func npmDeps(extra int) []byte {
	if extra < npmDepEntry {
		return []byte("{" + strings.Repeat(" ", extra) + "}")
	}
	k := (extra + 1) / (npmDepEntry + 1) // k entries and k-1 commas
	left := extra - (k*(npmDepEntry+1) - 1)
	var b bytes.Buffer
	b.WriteByte('{')
	for j := 1; j <= k; j++ {
		if j > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"dep-%05d`, j%100000)
		if j == k {
			b.WriteString(strings.Repeat("x", left))
		}
		b.WriteString(`":"^1.0.0"`)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// dist is a version's dist object, the same in both documents.
func (v *npmDocVersion) dist(b *bytes.Buffer) {
	b.WriteString(`"dist":{"integrity":"` + v.integrity + `","shasum":"` + v.shasum + `","tarball":"` + v.tarball + `"}`)
}

// abbreviated is the document npm install asks for.
func (d *npmDocs) abbreviated() []byte {
	var b bytes.Buffer
	latest := d.versions[len(d.versions)-1].version
	b.WriteString(`{"name":"` + d.name + `","modified":"` + npmCreated + `","dist-tags":{"latest":"` + latest + `"},"versions":{`)
	for i := range d.versions {
		v := &d.versions[i]
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v.version + `":{"name":"` + d.name + `","version":"` + v.version + `","dependencies":`)
		b.Write(v.deps)
		b.WriteByte(',')
		v.dist(&b)
		b.WriteByte('}')
	}
	b.WriteString(`}}`)
	return b.Bytes()
}

// npmLorem is what descriptions are cut from: ASCII that JSON writes as it
// is, so a description grows the document by exactly its length.
const npmLorem = "Generated by the KissMirror bench to the size of a real packument. "

// full is the document npm view and the registry's web pages read, with
// each version's description descriptions[i] bytes long.
func (d *npmDocs) full(descriptions []int) []byte {
	var b bytes.Buffer
	latest := d.versions[len(d.versions)-1].version
	b.WriteString(`{"_id":"` + d.name + `","name":"` + d.name + `","description":"A package of the KissMirror bench",` +
		`"dist-tags":{"latest":"` + latest + `"},"versions":{`)
	for i := range d.versions {
		v := &d.versions[i]
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v.version + `":{"name":"` + d.name + `","version":"` + v.version + `","description":"`)
		for n := descriptions[i]; n > 0; n -= min(n, len(npmLorem)) {
			b.WriteString(npmLorem[:min(n, len(npmLorem))])
		}
		b.WriteString(`","main":"index.js","license":"MIT","dependencies":`)
		b.Write(v.deps)
		b.WriteByte(',')
		v.dist(&b)
		b.WriteByte('}')
	}
	b.WriteString(`},"time":{"created":"` + npmCreated + `","modified":"` + npmCreated + `"`)
	for i := range d.versions {
		b.WriteString(`,"` + d.versions[i].version + `":"` + npmCreated + `"`)
	}
	b.WriteString(`},"license":"MIT","readme":"` + strconv.Itoa(len(d.versions)) + ` versions"}`)
	return b.Bytes()
}
```

`test/bench/loadgen/profiles/npm-small.json`:

```json
{
  "v": 1,
  "packages": [
    {
      "name": "lodash",
      "source": "https://registry.npmjs.org/lodash: 117 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 4.18.1 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 117,
      "full": 247678,
      "abbreviated": 69555,
      "tarball": 315640
    },
    {
      "name": "express",
      "source": "https://registry.npmjs.org/express: 289 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 5.2.1 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 289,
      "full": 808982,
      "abbreviated": 341170,
      "tarball": 22560
    },
    {
      "name": "chalk",
      "source": "https://registry.npmjs.org/chalk: 44 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 6.0.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 44,
      "full": 134775,
      "abbreviated": 48851,
      "tarball": 16388
    },
    {
      "name": "@babel/core",
      "source": "https://registry.npmjs.org/@babel%2fcore: 231 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 8.0.6 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 231,
      "full": 797193,
      "abbreviated": 426222,
      "tarball": 40125
    },
    {
      "name": "@angular/core",
      "source": "https://registry.npmjs.org/@angular%2fcore: 1115 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 22.2.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 1115,
      "full": 3194893,
      "abbreviated": 1215998,
      "tarball": 1566068
    }
  ]
}
```

`test/bench/loadgen/profiles/npm.json`:

```json
{
  "v": 1,
  "packages": [
    {
      "name": "lodash",
      "source": "https://registry.npmjs.org/lodash: 117 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 4.18.1 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 117,
      "full": 247678,
      "abbreviated": 69555,
      "tarball": 315640
    },
    {
      "name": "express",
      "source": "https://registry.npmjs.org/express: 289 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 5.2.1 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 289,
      "full": 808982,
      "abbreviated": 341170,
      "tarball": 22560
    },
    {
      "name": "chalk",
      "source": "https://registry.npmjs.org/chalk: 44 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 6.0.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 44,
      "full": 134775,
      "abbreviated": 48851,
      "tarball": 16388
    },
    {
      "name": "react",
      "source": "https://registry.npmjs.org/react: 2957 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 19.3.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 2957,
      "full": 7006748,
      "abbreviated": 2923429,
      "tarball": 26394
    },
    {
      "name": "webpack",
      "source": "https://registry.npmjs.org/webpack: 889 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 5.111.1 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 889,
      "full": 5200717,
      "abbreviated": 2074595,
      "tarball": 2422918
    },
    {
      "name": "eslint",
      "source": "https://registry.npmjs.org/eslint: 430 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 10.11.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 430,
      "full": 2085131,
      "abbreviated": 1198307,
      "tarball": 627973
    },
    {
      "name": "@types/node",
      "source": "https://registry.npmjs.org/@types%2fnode: 2373 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 26.6.2 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 2373,
      "full": 11150508,
      "abbreviated": 2327706,
      "tarball": 470953
    },
    {
      "name": "typescript",
      "source": "https://registry.npmjs.org/typescript: 3835 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 7.0.2 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 3835,
      "full": 15719078,
      "abbreviated": 8703302,
      "tarball": 365612
    },
    {
      "name": "next",
      "source": "https://registry.npmjs.org/next: 3957 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 16.3.6 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 3957,
      "full": 31310325,
      "abbreviated": 25581023,
      "tarball": 41747455
    },
    {
      "name": "aws-sdk",
      "source": "https://registry.npmjs.org/aws-sdk: 1966 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 2.1693.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 1966,
      "full": 10595791,
      "abbreviated": 3771153,
      "tarball": 11791955
    },
    {
      "name": "@babel/core",
      "source": "https://registry.npmjs.org/@babel%2fcore: 231 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 8.0.6 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 231,
      "full": 797193,
      "abbreviated": 426222,
      "tarball": 40125
    },
    {
      "name": "@angular/core",
      "source": "https://registry.npmjs.org/@angular%2fcore: 1115 versions, the full and abbreviated documents as served (Accept application/json, application/vnd.npm.install-v1+json), the tarball of the latest version 22.2.0 (Content-Range of a one-byte GET), recorded 2026-09-25",
      "versions": 1115,
      "full": 3194893,
      "abbreviated": 1215998,
      "tarball": 1566068
    }
  ]
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/npm_profile_test.go test/bench/loadgen/npm_profile.go test/bench/loadgen/profiles/npm-small.json test/bench/loadgen/profiles/npm.json
git commit -F - <<'EOF'
feat(bench): the npm profile and generator: twelve packages recorded from registry.npmjs.org on 2026-09-25 (versions, full and abbreviated document sizes, the latest tarball's size) and five of them as npm-small; packuments generated to exactly those sizes with the versions, dependencies and dist an installer reads, the abbreviated document derived from the full one, one real tarball per package with its sha512 integrity and sha1 shasum; scoped names as @bench<c>-<scope>/<name>

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 3: The npm upstream

**Files:**
- Create: `test/bench/loadgen/npm_upstream_test.go`
- Create: `test/bench/loadgen/npm_upstream.go`

**Interfaces:**
- Consumes: Task 2's tree.
- Produces: `npmFormat.handler`: abbreviated versus full by `Accept`, scoped names (`@s/n`, `%2f`, `%2F`), tarballs from disk.

The upstream answers with the host it was asked at in every `dist.tarball`, serves tarballs with Range and HEAD, and answers unknown paths with a 404 JSON body.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/npm_upstream_test.go`:

```go
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npmTinyUpstream generates the tiny profile's warm set and serves it
// through the counting upstream, as the phases do.
func npmTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writePkgSet(tree, npmFormat{}, mustNPMProfile(t, npmTinyProfile(t, dir)), "npm-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(npmFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

func npmAsk(t *testing.T, method, url, accept string) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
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
	return answer{status: resp.StatusCode, header: resp.Header, body: body}
}

// npmClientAccept is what npm itself sends for a packument.
const npmClientAccept = "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*"

// TestTheNPMUpstreamServesPackuments: the abbreviated document to npm's
// Accept, the full one to anything else, each with the address the upstream
// was asked at in every dist.tarball, for the three spellings of a scoped
// name.
func TestTheNPMUpstreamServesPackuments(t *testing.T) {
	tr, _, srv, tree := npmTinyUpstream(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	scoped := tr.Packages[1]
	if scoped.Name != "@bench1-scope/core" {
		t.Fatalf("the second package is %s", scoped.Name)
	}
	want := func(o pkgObject) []byte {
		b, err := os.ReadFile(filepath.Join(tree, o.File))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.ReplaceAll(b, []byte(npmPlaceholder), []byte("http://"+host))
	}
	for _, path := range []string{"/@bench1-scope/core", "/@bench1-scope%2fcore", "/@bench1-scope%2Fcore"} {
		a := npmAsk(t, http.MethodGet, srv.URL+path, npmClientAccept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, want(scoped.Metadata[0])) ||
			a.header.Get("Content-Type") != npmInstallAccept || a.header.Get("Vary") != "Accept" {
			t.Errorf("GET %s with npm's Accept: %d %s, %d bytes", path, a.status, a.header.Get("Content-Type"), len(a.body))
		}
	}
	for _, accept := range []string{"", "application/json", "*/*"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/@bench1-scope%2fcore", accept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, want(scoped.Metadata[1])) || a.header.Get("Content-Type") != "application/json" {
			t.Errorf("GET with Accept %q: %d, %d bytes", accept, a.status, len(a.body))
		}
	}
	a := npmAsk(t, http.MethodGet, srv.URL+"/bench1-left-pad", npmClientAccept)
	var d npmDoc
	if err := json.Unmarshal(a.body, &d); err != nil {
		t.Fatal(err)
	}
	if tb := d.Versions[npmVersion(2)].Dist.Tarball; tb != srv.URL+"/bench1-left-pad/-/bench1-left-pad-1.0.2.tgz" {
		t.Errorf("dist.tarball = %s", tb)
	}
	a = npmAsk(t, http.MethodHead, srv.URL+"/bench1-left-pad", "")
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, %d bytes, length %q", a.status, len(a.body), a.header.Get("Content-Length"))
	}
}

func TestTheNPMUpstreamServesTarballs(t *testing.T) {
	tr, up, srv, tree := npmTinyUpstream(t)
	tb := tr.Packages[1].Files[0]
	body, err := os.ReadFile(filepath.Join(tree, tb.File))
	if err != nil {
		t.Fatal(err)
	}
	a := npmAsk(t, http.MethodGet, srv.URL+"/"+tb.Path, "")
	if a.status != http.StatusOK || !bytes.Equal(a.body, body) {
		t.Errorf("GET %s: %d, %d bytes of %d", tb.Path, a.status, len(a.body), len(body))
	}
	// The mirror asks for a scoped package's tarball as its document names
	// it, with the slash; %2f works too.
	a = npmAsk(t, http.MethodGet, srv.URL+"/"+strings.Replace(tb.Path, "/", "%2f", 1), "")
	if a.status != http.StatusOK || !bytes.Equal(a.body, body) {
		t.Errorf("GET with %%2f: %d", a.status)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/"+tb.Path, nil)
	req.Header.Set("Range", "bytes=10-19")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(part, body[10:20]) {
		t.Errorf("Range: %d, %q", resp.StatusCode, part)
	}
	for path, status := range map[string]int{
		"/bench1-left-pad/-/bench1-left-pad-1.0.0.tgz": http.StatusNotFound, // listed, never a file
		"/nothing":                     http.StatusNotFound,
		"/bench1-left-pad/-/other.tgz": http.StatusNotFound,
	} {
		if a := npmAsk(t, http.MethodGet, srv.URL+path, ""); a.status != status || !strings.Contains(string(a.body), `"error"`) {
			t.Errorf("GET %s: %d %s", path, a.status, a.body)
		}
	}
	if a := npmAsk(t, http.MethodPut, srv.URL+"/bench1-left-pad", ""); a.status != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", a.status)
	}
	// Every request is counted under its decoded path, which is how the
	// manifest names an object's Upstream; the counts are not counted.
	counts := up.snapshot()
	if counts["GET /"+tb.Path] != 3 || counts["GET /nothing"] != 1 || counts["PUT /bench1-left-pad"] != 1 {
		t.Errorf("counts = %v", counts)
	}
	a = npmAsk(t, http.MethodGet, srv.URL+countsPath, "")
	var published map[string]int
	if err := json.Unmarshal(a.body, &published); err != nil || published["GET /"+tb.Path] != 3 || published["GET "+countsPath] != 0 {
		t.Errorf("/_seed/counts = %s, %v", a.body, err)
	}
	// Two whole tarballs and ten bytes of a third, and the error documents.
	if up.bytesSent() < int64(2*len(body)+10) {
		t.Errorf("%d bytes sent", up.bytesSent())
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: npmFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/npm_upstream.go`:

```go
package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The npm scenario's upstream (bench packages spec §3.2): the read side of
// the registry API over a generated tree, as registry.npmjs.org answers it —
// GET /<name> for a packument, abbreviated or full by Accept, and GET
// /<name>/-/<file> for a tarball — and nothing else: no search, no audit, no
// authentication, no ETag. It is the e2e fixture's registry in spirit
// (test/e2e/fixture/npm.go) but serves documents of real sizes from disk.

// npmInstallAccept is the media type of the abbreviated document.
const npmInstallAccept = "application/vnd.npm.install-v1+json"

// npmUpstream serves every set of an npm tree.
type npmUpstream struct {
	tree string
	docs map[string]npmServed // by package name
	// tarballs by upstream path, /<name>/-/<file>
	tarballs map[string]pkgObject
}

// npmServed is a package's two documents.
type npmServed struct{ abbreviated, full pkgObject }

func (npmFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &npmUpstream{tree: tree, docs: map[string]npmServed{}, tarballs: map[string]pkgObject{}}
	for _, p := range t.Packages {
		if len(p.Metadata) != 2 || len(p.Files) != 1 {
			continue // not a package this generator wrote
		}
		u.docs[p.Name] = npmServed{abbreviated: p.Metadata[0], full: p.Metadata[1]}
		u.tarballs["/"+p.Files[0].Path] = p.Files[0]
	}
	return u
}

// ServeHTTP answers the registry's read API. The path is the decoded one,
// so the spellings of a scoped name — @scope/name, @scope%2fname and
// @scope%2Fname, the one npm and the mirror send — are one.
func (u *npmUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		npmError(w, http.StatusMethodNotAllowed, "the bench's registry is read-only")
		return
	}
	if o, ok := u.tarballs[r.URL.Path]; ok {
		serveObject(w, r, u.tree, o, "application/octet-stream")
		return
	}
	d, ok := u.docs[strings.TrimPrefix(r.URL.Path, "/")]
	if !ok {
		npmError(w, http.StatusNotFound, "Not found")
		return
	}
	o, contentType := d.full, "application/json"
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), npmInstallAccept) {
		o, contentType = d.abbreviated, npmInstallAccept
	}
	b, err := os.ReadFile(filepath.Join(u.tree, filepath.FromSlash(o.File)))
	if err != nil {
		npmError(w, http.StatusInternalServerError, "the tree is missing "+o.File)
		return
	}
	// The registry writes its own address into every dist.tarball; this one
	// writes the address it was asked at, which is the upstream URL the
	// mirror was configured with, so that the mirror serves every version.
	b = bytes.ReplaceAll(b, []byte(npmPlaceholder), []byte("http://"+r.Host))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}

// npmError is the registry's error document.
func npmError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"`+msg+`"}`+"\n")
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/npm_upstream_test.go test/bench/loadgen/npm_upstream.go
git commit -F - <<'EOF'
feat(bench): the npm scenario's upstream: GET /<name> answers the abbreviated packument to npm's Accept and the full one otherwise, with the address it was asked at in every dist.tarball; scoped names as @s/n, @s%2fn and @s%2Fn; tarballs from disk with Range and HEAD; every request counted under its decoded path

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 4: npm installs and registration

**Files:**
- Create: `test/bench/loadgen/npm_install_test.go`
- Create: `test/bench/loadgen/npm_install.go`

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces: `npmFormat.install`, `lockfile() == true`, registration of `npm`.

Spec §4.1: the abbreviated packument with npm's `Accept`, then the tarball at the URL the served document gives, checked to point at the mirror; `cold --lockfile` asks for tarballs only.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/npm_install_test.go`:

```go
package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// npmProxy is an npm pull-through cache in a few dozen lines, the way
// KissMirror's npm format behaves where the bench looks: a packument is
// asked of the upstream once per variant (abbreviated or full, by Accept)
// and served with every upstream URL rewritten to the proxy's own base; a
// tarball is asked once; and a tarball asked for before its packument
// makes the proxy fetch the abbreviated packument first (npm spec §4.3, the
// lockfile install). With rewrite false it serves the upstream's documents
// as they came, the mistake the install must catch.
type npmProxy struct {
	upstream string // http://host:port
	rewrite  bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newNPMProxy(t *testing.T, upstream string, rewrite bool) *httptest.Server {
	t.Helper()
	p := &npmProxy{upstream: upstream, rewrite: rewrite, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

// fetch returns what the proxy holds for key, asking the upstream at path
// with accept the first time; state is miss or hit.
func (p *npmProxy) fetch(key, path, accept string) ([]byte, string, bool) {
	p.mu.Lock()
	fill := p.fills[key]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[key] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, ok := p.held[key]
	p.mu.Unlock()
	if ok {
		return body, "hit", true
	}
	req, _ := http.NewRequest(http.MethodGet, p.upstream+path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", false
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	p.mu.Lock()
	p.held[key] = body
	p.mu.Unlock()
	return body, "miss", true
}

func (p *npmProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/npm/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	escaped := strings.Replace(path, "/", "%2f", 1)
	var body []byte
	var state string
	if name, _, isTarball := strings.Cut(path, "/-/"); isTarball {
		if _, _, ok := p.fetch(name+"/-/abbrev", "/"+strings.Replace(name, "/", "%2f", 1), npmInstallAccept); !ok {
			http.Error(w, "no document", http.StatusBadGateway)
			return
		}
		body, state, ok = p.fetch(path, "/"+path, "")
	} else {
		variant := "full"
		if strings.Contains(r.Header.Get("Accept"), npmInstallAccept) {
			variant = "abbrev"
		}
		body, state, ok = p.fetch(path+"/-/"+variant, "/"+escaped, r.Header.Get("Accept"))
		if ok && p.rewrite {
			body = bytes.ReplaceAll(body, []byte(p.upstream), []byte("http://"+r.Host+"/npm"))
		}
	}
	if !ok {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

func TestNPMIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("npm"); !ok || f.name() != "npm" {
		t.Fatal("npm is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "npm", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  npm:\n    format: npm\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
}

// recorder notes every request a handler answers: the request line's path
// as sent, and the Accept.
type recorder struct {
	h    http.Handler
	mu   sync.Mutex
	seen []string
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec.mu.Lock()
	rec.seen = append(rec.seen, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Accept"))
	rec.mu.Unlock()
	rec.h.ServeHTTP(w, r)
}

// TestAnNPMInstallAsNPMDoesIt: against the upstream itself, whose documents
// point at itself as a mirror's point at the mirror, an install is the
// packument by the escaped name with npm's Accept, then the latest tarball
// at the URL the document gave, each checked.
func TestAnNPMInstallAsNPMDoesIt(t *testing.T) {
	tr, _, _, tree := npmTinyUpstream(t)
	rec := &recorder{h: npmFormat{}.handler(tree, tr)}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true})
	defer c.close()
	for _, p := range tr.Packages {
		fs := npmFormat{}.install(context.Background(), c, &p)
		if err := fetchesErr(fs); err != nil || len(fs) != 2 {
			t.Fatalf("%s: %d fetches, %v", p.Name, len(fs), err)
		}
		if fs[0].Class != classMetadata || fs[0].Path != p.Name || fs[0].N != p.Metadata[0].Size+int64(strings.Count(
			string(mustReadFile(t, filepath.Join(tree, p.Metadata[0].File))), npmPlaceholder))*int64(len(srv.URL)-len(npmPlaceholder)) ||
			fs[1].Class != classFile || fs[1].Path != p.Files[0].Path || fs[1].N != p.Files[0].Size {
			t.Errorf("%s: fetches %+v", p.Name, fs)
		}
	}
	want := "GET /@bench1-scope%2fcore " + npmAccept.Get("Accept")
	if len(rec.seen) != 6 || rec.seen[2] != want || !strings.HasPrefix(rec.seen[3], "GET /@bench1-scope/core/-/core-") {
		t.Errorf("requests %q, want the third %q", rec.seen, want)
	}

	// With a lockfile, the tarball only.
	lc := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true, FilesOnly: true})
	defer lc.close()
	fs := npmFormat{}.install(context.Background(), lc, &tr.Packages[1])
	if fetchesErr(fs) != nil || len(fs) != 1 || fs[0].Class != classFile {
		t.Errorf("lockfile install: %+v", fs)
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAnNPMInstallChecksWhatItIsServed: a mirror that left the upstream's
// tarball URLs in the document, a document that differs by one byte, and a
// tarball of the wrong length each fail the install, and say why.
func TestAnNPMInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := npmTinyUpstream(t)
	p := &tr.Packages[0]
	ask := func(mirror string) error {
		c := newPkgClient(pkgClientOptions{Mirror: mirror, Prefix: "npm", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(npmFormat{}.install(context.Background(), c, p))
	}
	if err := ask(newNPMProxy(t, up.URL, true).URL); err != nil {
		t.Fatalf("through a rewriting proxy: %v", err)
	}
	if err := ask(newNPMProxy(t, up.URL, false).URL); err == nil || !strings.Contains(err.Error(), "put back as the upstream's") {
		t.Errorf("a proxy that did not rewrite: %v", err)
	}
	tamper := func(change func(path string, b []byte) []byte) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequest(http.MethodGet, up.URL+strings.TrimPrefix(r.URL.EscapedPath(), "/npm"), nil)
			req.Header.Set("Accept", r.Header.Get("Accept"))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			b = bytes.ReplaceAll(b, []byte(up.URL), []byte("http://"+r.Host+"/npm"))
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	oneByte := tamper(func(path string, b []byte) []byte {
		if !strings.Contains(path, "/-/") {
			return bytes.Replace(b, []byte(`"name"`), []byte(`"Name"`), 1)
		}
		return b
	})
	if err := ask(oneByte); err == nil || !strings.Contains(err.Error(), "not the tree's") {
		t.Errorf("a document one byte off: %v", err)
	}
	short := tamper(func(path string, b []byte) []byte {
		if strings.Contains(path, "/-/") {
			return b[:len(b)-1]
		}
		return b
	})
	if err := ask(short); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a short tarball: %v", err)
	}
	elsewhere := tamper(func(path string, b []byte) []byte {
		if !strings.Contains(path, "/-/") {
			// The tarballs under another prefix than the client's.
			return bytes.ReplaceAll(b, []byte("/npm/bench1-left-pad/-/"), []byte("/npmx/bench1-left-pad/-/"))
		}
		return b
	})
	if err := ask(elsewhere); err == nil {
		t.Error("a document that points elsewhere was accepted")
	}
}

func TestNPMTarballURL(t *testing.T) {
	body := []byte(`{"versions":{"1.0.0":{"dist":{"tarball":"http://m/npm/a/-/a-1.0.0.tgz"}},` +
		`"1.0.1":{"dist":{"shasum":"x","tarball":"http://m/npm/a/-/a-1.0.1.tgz"}}}}`)
	for file, want := range map[string]string{"a-1.0.1.tgz": "http://m/npm/a/-/a-1.0.1.tgz", "a-1.0.0.tgz": "http://m/npm/a/-/a-1.0.0.tgz", "a-2.tgz": ""} {
		if got, ok := npmTarballURL(body, file); got != want || ok != (want != "") {
			t.Errorf("npmTarballURL(%s) = %q, %v", file, got, ok)
		}
	}
}

// TestNPMPhasesThroughAProxy: seed, a cold storm, a cold storm from a
// lockfile and a warm run of the tiny profile through the npm proxy, which
// behaves as the mirror's npm format does where the phases look: the
// integration test runs the same against the real binary.
func TestNPMPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := npmTinyProfile(t, dir)
	mirror := newNPMProxy(t, "http://"+listen, true)
	common := []string{"--format", "npm", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2"}, common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, extra := range [][]string{nil, {"--lockfile"}} {
		out := filepath.Join(dir, "cold.json")
		var log strings.Builder
		args := append(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out}, common...), extra...)
		if err := coldCmd(args, &log, testLog{t}); err != nil {
			t.Fatalf("cold %v: %v\n%s", extra, err, log.String())
		}
		var r pkgColdResults
		readJSON(t, out, &r)
		// Three packages: each a packument and a tarball the mirror fetched
		// once, whether the clients asked for the packument or not.
		if r.Installs != 12 || r.Failed != 0 || r.Paths != 6 || r.FetchesPerPath["1"] != 6 {
			t.Errorf("cold %v = %+v", extra, r)
		}
	}
	out := filepath.Join(dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "npm", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	if r.Pkg == nil || r.Pkg.Profile != "npm-tiny" || r.Pkg.Packages != 6 || r.Total.Errors != 0 || r.Pkg.Installs == 0 ||
		r.Pkg.RenderCache.Documents != 6 || !r.Pkg.RenderCache.Inside {
		t.Errorf("run = %+v, %+v, errors %v", r, r.Pkg, r.ErrorSamples)
	}
	if u, _ := url.Parse(mirror.URL); !strings.Contains(log.String(), u.Host) {
		t.Errorf("the report does not name the mirror:\n%s", log.String())
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: npmFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/npm_install.go`:

```go
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
)

// One npm install (bench packages spec §4.1), as npm does it for a package
// it has no lockfile entry for: the packument with npm's Accept, which the
// mirror answers with the abbreviated document, then the latest version's
// tarball at the URL that document gives. The URL is read from the document
// as it was served, so an install also checks that the mirror rewrote it to
// point at itself; with a lockfile (cold --lockfile), npm ci asks for the
// tarballs only, at the URLs the lockfile recorded.

func init() { registerPkgFormat(npmFormat{}) }

// npmAccept is npm's own Accept for a packument.
var npmAccept = http.Header{"Accept": []string{npmInstallAccept + "; q=1.0, application/json; q=0.8, */*"}}

func (npmFormat) repoYAML(upstream string) string {
	return "format: npm\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

func (npmFormat) metadataRow() string {
	return "the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) " +
		"with every dist.tarball pointed at the mirror"
}

// prepare: npm has nothing to do before its installs.
func (npmFormat) prepare(context.Context, *pkgClient, []pkgObject) []pkgFetch { return nil }

func (npmFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	doc, tarball := p.Metadata[0], p.Files[0]
	if c.filesOnly() {
		return []pkgFetch{c.file(ctx, c.url(tarball.Path), tarball)}
	}
	// The name as npm sends it: a scope's slash encoded, in lower case.
	f, body := c.metadata(ctx, strings.Replace(p.Name, "/", "%2f", 1), p.Name, npmAccept)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	if err := npmVerify(body, doc, c.repoBase()); err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", p.Name, err)
		return []pkgFetch{f}
	}
	u, ok := npmTarballURL(body, tarball.Path[strings.LastIndex(tarball.Path, "/")+1:])
	if path, under := c.pathOf(u); !ok || !under || path != tarball.Path {
		f.Err = fmt.Errorf("loadgen: get %s: the latest version's dist.tarball is %q, not %s: the mirror did not point it at itself",
			p.Name, u, c.url(tarball.Path))
		return []pkgFetch{f}
	}
	return []pkgFetch{f, c.file(ctx, u, tarball)}
}

// npmVerify checks a packument as the mirror serves it against the tree's
// document: the mirror copies the upstream's bytes and writes its own base
// (the scheme, host and repo prefix the client used) in front of every
// tarball's path, so putting the placeholder back in place of the base must
// give the stored document exactly — its length and its sha256. A version
// the mirror dropped, a field it changed or a tarball it left pointing at
// the upstream fails the digest.
func npmVerify(body []byte, want pkgObject, base string) error {
	h := sha256.New()
	var n int64
	b, ph := []byte(base), []byte(npmPlaceholder)
	for rest := body; ; {
		i := bytes.Index(rest, b)
		if i < 0 {
			h.Write(rest)
			n += int64(len(rest))
			break
		}
		h.Write(rest[:i])
		h.Write(ph)
		n += int64(i + len(ph))
		rest = rest[i+len(b):]
	}
	if n != want.Size {
		return fmt.Errorf("%d bytes with the mirror's base %s put back as the upstream's, want %d", n, base, want.Size)
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != want.Digest {
		return fmt.Errorf("the document with the mirror's base %s put back as the upstream's is not the tree's %s", base, want.Digest)
	}
	return nil
}

// npmTarballURL reads the dist.tarball whose file is file out of a served
// document: the last "tarball" value that ends in /-/<file>, which in a
// generated document is the latest version's, near the end. It reads the
// bytes rather than decoding the document: a warm run asks for tens of
// megabytes of packuments a second, and the digest has already been
// checked.
func npmTarballURL(body []byte, file string) (string, bool) {
	end := bytes.LastIndex(body, []byte("/-/"+file+`"`))
	if end < 0 {
		return "", false
	}
	end += len("/-/" + file)
	key := []byte(`"tarball":"`)
	start := bytes.LastIndex(body[:end], key)
	if start < 0 {
		return "", false
	}
	u := string(body[start+len(key) : end])
	if strings.ContainsAny(u, `"\`) {
		return "", false
	}
	return u, true
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/npm_install_test.go test/bench/loadgen/npm_install.go
git commit -F - <<'EOF'
feat(bench): npm installs and the npm scenario's wiring: the packument by the escaped name with npm's Accept, checked byte for byte against the tree once the mirror's base is put back as the upstream's, then the latest tarball at the URL the served document gives, which must point at the mirror; cold --lockfile asks for the tarballs only; npm registered, with its bench repo for repo-config

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 5: The integration test and the laptop scenario

**Files:**
- Create: `test/bench/loadgen/pkg_integration_test.go`
- Modify (whole file given): `Makefile`
- Modify (whole file given): `test/bench/local.sh`

**Interfaces:**
- Consumes: Tasks 1–4.
- Produces: `TestPackageFormatsAgainstTheBinary` (`bench` tag, one row per registered format, mirror restarted between cold and run), `pkgIntegrations`, the generic `test/bench/local.sh`, `WORKING_SET` in the `Makefile`.

**This task's test passes on arrival**: it drives Tasks 1–4 against the real binary. Its red step is the scenario: before this task, `local.sh` refuses `SCENARIO=npm`.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/pkg_integration_test.go`:

```go
//go:build bench

// The package formats against the real binary, on loopback (bench packages
// spec §8): for every format with an integration case, a tiny profile
// seeded, stormed (and, for a format with lockfiles, stormed again from a
// lockfile), then the mirror restarted on the same data and a warm run
// made. Like the raw and oci integration tests it needs bin/kissmirror and
// runs under the `bench` tag:
//
//	go test -tags bench ./test/bench/...
//
// The bench repo's configuration is what `loadgen repo-config` prints, as
// the scripts use it. The restart is apt's update-first rule (a restarted
// mirror needs the suite's update before a package miss can be stored) and,
// for every format, the proof that a warm run is served from the store and
// not from a process that still remembers the fill.
//
// A format adds its row from a test file of its own, under the same tag:
//
//	func init() { pkgIntegrations["pypi"] = pkgIntegration{profile: pypiTinyProfile} }
package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// pkgIntegration is one format's row.
type pkgIntegration struct {
	// profile writes a tiny profile of the format into dir, a few packages
	// of a few KiB, and returns its path.
	profile func(t *testing.T, dir string) string
}

// pkgIntegrations are the rows, by format name.
var pkgIntegrations = map[string]pkgIntegration{}

func init() { pkgIntegrations["npm"] = pkgIntegration{profile: npmTinyProfile} }

func TestPackageFormatsAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	for _, name := range pkgFormatNames() {
		if name == "fake" {
			continue // the unit tests' own format
		}
		c, ok := pkgIntegrations[name]
		if !ok {
			t.Errorf("the %s format has no integration row: add one from its own test file", name)
			continue
		}
		f, _ := lookupPkgFormat(name)
		t.Run(name, func(t *testing.T) { pkgAgainstTheBinary(t, bin, f, c) })
	}
}

func pkgAgainstTheBinary(t *testing.T, bin string, f pkgFormat, c pkgIntegration) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	profile := c.profile(t, dir)
	listen := freeAddr(t)
	var repo strings.Builder
	if err := repoConfigCmd([]string{"--format", f.name(), "--upstream", "http://" + listen + "/"}, &repo, testWriter{t}); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`# Generated by the loadgen package integration test.
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
%s`, filepath.Join(dir, "data"), repo.String())
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	common := []string{"--format", f.name(), "--profile", profile, "--tree", tree}

	var packages int
	t.Run("seed and cold", func(t *testing.T) {
		mirror := "http://" + serveConfig(t, bin, cfgPath, cfg)
		seedOut := filepath.Join(dir, "seed.json")
		if err := seedCmd(append([]string{"--listen", listen, "--mirror", mirror, "--concurrency", "4", "--verify-sample", "3",
			"--out", seedOut}, common...), testWriter{t}, testWriter{t}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		var seed struct {
			Packages int           `json:"packages"`
			Fill     pkgFillReport `json:"fill"`
		}
		readJSONFile(t, seedOut, &seed)
		packages = seed.Packages
		if seed.Packages == 0 || seed.Fill.Installs != seed.Packages || seed.Fill.Files == 0 || seed.Fill.Misses != seed.Fill.Files ||
			seed.Fill.Verified != min(3, seed.Packages) {
			t.Errorf("fill = %+v of %d packages, want every file a miss and the sample verified", seed.Fill, seed.Packages)
		}

		shapes := [][]string{{"--shape", "storm"}}
		if f.lockfile() {
			shapes = append(shapes, []string{"--shape", "storm", "--lockfile"})
		}
		for _, shape := range shapes {
			coldOut := filepath.Join(dir, "cold.json")
			if err := coldCmd(append(append([]string{"--listen", listen, "--mirror", mirror, "--clients", "10", "--out", coldOut},
				common...), shape...), testWriter{t}, testWriter{t}); err != nil {
				t.Fatalf("cold %v: %v", shape, err)
			}
			var r pkgColdResults
			readJSONFile(t, coldOut, &r)
			if r.Installs != 10*r.Packages || r.Failed != 0 || r.Paths == 0 || r.FetchesPerPath["1"] != r.Paths || len(r.OverFetched) != 0 {
				t.Errorf("cold %v = %d installs of %d packages, %d failed, fetches %v over %d paths, over-fetched %v; want each path once",
					shape, r.Installs, r.Packages, r.Failed, r.FetchesPerPath, r.Paths, r.OverFetched)
			}
			if len(r.MetricsTotals) == 0 {
				t.Errorf("cold %v scraped no metrics", shape)
			}
		}
	})
	if t.Failed() {
		return
	}

	// The same data, a new process: nothing is serving upstream now.
	mirror := "http://" + serveConfig(t, bin, cfgPath, cfg)
	runOut := filepath.Join(dir, "run.json")
	if err := runCmd([]string{"--format", f.name(), "--tree", tree, "--mirror", mirror, "--clients", "4",
		"--duration", "2s", "--label", "loopback", "--out", runOut}, testWriter{t}, testWriter{t}); err != nil {
		t.Fatalf("run: %v", err)
	}
	r := readResults(t, runOut)
	if r.Format != f.name() || r.Pkg == nil || r.Pkg.Packages != packages {
		t.Fatalf("run results say format %q, pkg %+v", r.Format, r.Pkg)
	}
	if r.Total.Errors != 0 || r.Pkg.Installs == 0 || r.Pkg.MetadataRequestsPerSecond <= 0 || r.Classes[classFile].Requests == 0 {
		t.Errorf("run = %d installs, %.0f metadata requests/s, %d file requests, %d errors %v", r.Pkg.Installs,
			r.Pkg.MetadataRequestsPerSecond, r.Classes[classFile].Requests, r.Total.Errors, r.ErrorSamples)
	}
	for _, p := range r.Pkg.PerPackage {
		if p.Installs == 0 {
			t.Errorf("%s completed no install in two seconds of kilobyte packages", p.Package)
		}
	}
	for _, w := range r.Pkg.Warnings {
		t.Errorf("warning: %s", w)
	}
	if len(r.MetricsDelta) == 0 {
		t.Error("the run scraped no metrics")
	}
	for _, s := range r.MetricsDelta {
		if strings.HasPrefix(s.Series, "kissmirror_client_requests_total") && !strings.Contains(s.Series, `result="hit"`) {
			t.Errorf("the mirror answered the warm run with %s = %.0f", s.Series, s.Value)
		}
	}

	// The headline's run: the installs' metadata only, no file asked for.
	metaOut := filepath.Join(dir, "run-metadata.json")
	if err := runCmd([]string{"--format", f.name(), "--tree", tree, "--mirror", mirror, "--clients", "4",
		"--duration", "1s", "--metadata-only", "--out", metaOut}, testWriter{t}, testWriter{t}); err != nil {
		t.Fatalf("run --metadata-only: %v", err)
	}
	m := readResults(t, metaOut)
	if !m.Pkg.MetadataOnly || m.Total.Errors != 0 || m.Classes[classFile].Requests != 0 || m.Pkg.MetadataRequestsPerSecond <= 0 ||
		len(m.Pkg.Warnings) != 0 {
		t.Errorf("run --metadata-only = %+v, %+v, errors %v", m.Classes, m.Pkg, m.ErrorSamples)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `make build && go test -race -count=1 -tags bench -run PackageFormats ./test/bench/loadgen/`
Expected: PASS already (see above). Then: `make bench SCENARIO=npm BENCH_DURATION=5s` — Expected: exit 1, `SCENARIO=npm: the scenarios are raw and oci`.

- [ ] **Step 3: Write the code**

`Makefile`:

```make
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

`test/bench/local.sh`:

```bash
#!/usr/bin/env bash
# `make bench`: the load generator against a loopback instance of the real
# binary. It is a smoke figure — a laptop is not the reference node of HA
# design §8, and nothing here is recorded anywhere. What it is for is seeing
# that the two phases still work and reading the table; the figure that counts
# comes from bench/scaleway (`make bench-cloud`).
#
# Tunables: DURATION (30s), CLIENTS (50), SMALL (2000), SMALL_SIZE (4KiB),
# LARGE (2), LARGE_SIZE (128MiB), MIX (90:10), MIRROR_PORT (18080),
# SEED_PORT (19080), KEEP=1 (leave the work directory behind).
#
# MIX is a share of the clients: 90:10 over 50 clients is 45 looping on the
# small files and 5 on the large ones, for the whole run. The small row of the
# table is then metadata service under load and the large row is the link.
#
# SCENARIO=oci (bench OCI spec §6) benches container images instead: the bench
# repo is an oci repo and the default OCI repo, its upstream the load
# generator's registry, and the phases are seed (generate and fill the warm
# set), cold (a pull storm on a round the mirror has never seen, which fails
# when a blob is fetched from the registry twice) and run (warm pulls). Its
# tunables: PROFILE (profiles/oci-small.json, about 240 MB a set), COPIES (1),
# COLD_CLIENTS (20), and CLIENTS and DURATION as above.
#
# SCENARIO=npm, pypi or apt (bench packages spec §7) benches a package
# format: the bench repo is named for the format, its entry is what
# `loadgen repo-config` prints (the format's upstream, ttl a year), and the
# phases are seed, cold (an install storm on a round the mirror has never
# seen, which fails when an upstream path is fetched twice) and two warm
# runs of DURATION each: the installs' metadata only (--metadata-only, the
# headline: metadata requests/s and their p99), then whole installs
# (installs/s and the file throughput). Its tunables: PROFILE
# (profiles/<format>-small.json), WORKING_SET (fit, or overflow: enough
# copies to make the working set at least twice the format's render cache),
# COLD_CLIENTS (20), and CLIENTS and DURATION as above. On a laptop the
# figures are partly the client's: every metadata body is hashed on the same
# cores the mirror runs on.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="${KISSMIRROR_BIN:-$ROOT/bin/kissmirror}"
LOADGEN="${LOADGEN:-$ROOT/bin/loadgen}"

DURATION="${DURATION:-30s}"
CLIENTS="${CLIENTS:-50}"
SMALL="${SMALL:-2000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-2}"
LARGE_SIZE="${LARGE_SIZE:-128MiB}"
MIX="${MIX:-90:10}"
MIRROR_PORT="${MIRROR_PORT:-18080}"
SEED_PORT="${SEED_PORT:-19080}"
SCENARIO="${SCENARIO:-raw}"
COPIES="${COPIES:-1}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"
WORKING_SET="${WORKING_SET:-fit}"

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
log() { printf '\033[1;34m[bench]\033[0m %s\n' "$*" >&2; }

# PKG is set for the package formats, whose phases and configuration are
# the same for every format: loadgen knows the difference.
PKG=""
case "$SCENARIO" in
  raw) ;;
  oci) PROFILE="${PROFILE:-profiles/oci-small.json}" ;;
  npm | pypi | apt) PKG="$SCENARIO"; PROFILE="${PROFILE:-profiles/$SCENARIO-small.json}" ;;
  *) die "SCENARIO=$SCENARIO: the scenarios are raw, oci, npm, pypi and apt" ;;
esac
[ -x "$BIN" ] || die "$BIN is missing: run 'make build' first"
[ -x "$LOADGEN" ] || die "$LOADGEN is missing: run 'make bench' (it builds it)"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/kissmirror-bench.XXXXXX")"
PID=""
cleanup() {
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  [ -n "$PID" ] && wait "$PID" 2>/dev/null || true
  if [ "${KEEP:-0}" = 1 ]; then
    log "work directory kept at $WORK"
  else
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

cat > "$WORK/kissmirror.yaml" <<CFG
# Generated by test/bench/local.sh. The bench repo's upstream is the load
# generator's own seed server; its ttl is a year so that no revalidation ever
# lands in the middle of a measurement.
listen: "127.0.0.1:$MIRROR_PORT"
# The admin listener's default is a fixed 127.0.0.1:8081; port 0 keeps this run
# from colliding with an instance already running on the machine.
admin_listen: "127.0.0.1:0"
data: "$WORK/data"
dashboard: false
shutdown_drain: 0s
log: { level: warn, format: json }
CFG
if [ "$SCENARIO" = oci ]; then
  # The bench repo is the default OCI repo, so the pulls are /v2/warm/...,
  # which is what dockerd's registry-mirrors sends. Its ttl is a year for the
  # same reason as raw's: no tag revalidates while run measures.
  cat >> "$WORK/kissmirror.yaml" <<CFG
oci: { default_repo: bench }
repos:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT"
        ttl: 8760h
CFG
elif [ -n "$PKG" ]; then
  # The format's own bench repo, as loadgen writes it: the repo is named for
  # the format, which is also the prefix the phases use by default.
  "$LOADGEN" repo-config --format "$PKG" --upstream "http://127.0.0.1:$SEED_PORT/" >> "$WORK/kissmirror.yaml"
else
  cat >> "$WORK/kissmirror.yaml" <<CFG
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT/"
        ttl: 8760h
CFG
fi

log "starting the mirror on 127.0.0.1:$MIRROR_PORT (data in $WORK/data)"
# --allow-case-insensitive-fs: the work directory is under /tmp, which on macOS
# is case-insensitive. A development machine is exactly what this target is for.
"$BIN" serve --config "$WORK/kissmirror.yaml" --allow-case-insensitive-fs > "$WORK/kissmirror.log" 2>&1 &
PID=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null 2>&1; then break; fi
  kill -0 "$PID" 2>/dev/null || { cat "$WORK/kissmirror.log" >&2; die "the mirror exited before it was healthy"; }
  sleep 0.1
done
curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null || { cat "$WORK/kissmirror.log" >&2; die "/_health never answered"; }

if [ "$SCENARIO" = oci ]; then
  MIRROR="http://127.0.0.1:$MIRROR_PORT"
  log "seeding $COPIES cop(ies) of $PROFILE, then filling the cache"
  "$LOADGEN" seed --format oci \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --copies "$COPIES" --concurrency 8

  log "cold: $COLD_CLIENTS clients pull-storm round 1, image after image"
  "$LOADGEN" cold \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --clients "$COLD_CLIENTS" --shape storm --label loopback \
    --out "$WORK/cold.json"

  log "running $CLIENTS clients for $DURATION (warm pulls, nothing upstream)"
  "$LOADGEN" run --format oci \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label loopback \
    --out "$WORK/results.json"
elif [ -n "$PKG" ]; then
  MIRROR="http://127.0.0.1:$MIRROR_PORT"
  log "seeding the $WORKING_SET working set of $PROFILE, then installing every package through the mirror"
  "$LOADGEN" seed --format "$PKG" \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --working-set "$WORKING_SET" --concurrency 8 \
    --out "$WORK/seed.json"

  log "cold: $COLD_CLIENTS clients install-storm round 1, package after package"
  "$LOADGEN" cold --format "$PKG" \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --clients "$COLD_CLIENTS" --shape storm --label loopback \
    --out "$WORK/cold.json"

  log "running $CLIENTS clients for $DURATION (the installs' metadata only, nothing upstream)"
  "$LOADGEN" run --format "$PKG" --metadata-only \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label "loopback, $WORKING_SET" \
    --out "$WORK/results-metadata.json"

  log "running $CLIENTS clients for $DURATION (whole installs, nothing upstream)"
  "$LOADGEN" run --format "$PKG" \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label "loopback, $WORKING_SET" \
    --out "$WORK/results.json"
else
  log "seeding $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the cache"
  "$LOADGEN" seed \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" \
    --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --small "$SMALL" --small-size "$SMALL_SIZE" --large "$LARGE" --large-size "$LARGE_SIZE" \
    --concurrency 8

  log "running $CLIENTS clients for $DURATION"
  "$LOADGEN" run \
    --tree "$WORK/tree" --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --clients "$CLIENTS" --duration "$DURATION" --mix "$MIX" --label loopback \
    --out "$WORK/results.json"
fi

log "this is a smoke figure on this machine, not the published one (bench/results/ holds those)"
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `make build && go vet -tags bench ./test/bench/loadgen/ && go test -race -count=1 -tags bench ./test/bench/...`
Expected: `ok`.

Run: `make bench SCENARIO=npm BENCH_DURATION=10s` and `make bench SCENARIO=npm WORKING_SET=overflow BENCH_DURATION=10s`
Expected: both exit 0 with a metadata-only headline (draft machine: about 4500 and 3800 metadata requests/s, p99 about 21 and 107 ms), then whole installs; 0 errors; the cold phase fetched every path once.

Run: `make bench SCENARIO=oci BENCH_DURATION=5s` and `make bench BENCH_DURATION=5s`
Expected: both exit 0, as before.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/pkg_integration_test.go Makefile test/bench/local.sh
git commit -F - <<'EOF'
feat(bench): the package formats against the real binary and on the laptop: an integration row per registered format (seed, a cold storm and a storm from a lockfile with one upstream GET per path, the mirror restarted on the same data, a warm run of hits only, then a metadata-only one), the bench repo from loadgen repo-config; make bench SCENARIO=npm|pypi|apt with the small profiles and WORKING_SET=fit|overflow, a metadata-only run then whole installs

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 6: The cloud bench for package formats

**Files:**
- Modify (whole file given): `bench/results/README.md`
- Modify (whole file given): `bench/scaleway/README.md`
- Modify (whole file given): `bench/scaleway/report.py`
- Modify (whole file given): `bench/scaleway/run.sh`

**Interfaces:**
- Consumes: Tasks 1–5.
- Produces: `SCENARIO=npm|pypi|apt` in `bench/scaleway/run.sh` (per-scenario client tree, profile and working set from the seed report, metadata-only then whole installs per leg, `sar -u` for every measured run), package rendering and CPU per 1000 metadata requests in `report.py`, link ceilings and link-bound warnings, both READMEs.

Spec §7 and §10. No Go test: this runs only on Scaleway. Raw and OCI reports stay byte-identical on run directories without CPU files.

- [ ] **Step 1: Write the code**

`bench/results/README.md`:

```markdown
# Recorded benchmark figures

One file per measured release: `<version>-<date>.md`, for example
`v0.2.0-2026-10-14.md`. Spec §13.1: *"throughput is recorded per release, so
that a regression is noticed."* This directory is the record; a regression is
read by comparing two files of it.

An oci record (`SCENARIO=oci`, bench OCI spec) is `<version>-<date>-oci.md`:
container-image pulls, not files. Its rows are `manifest` and `blob` plus pulls
per second, and a cold section with the upstream fetches per blob; it is never
compared with a raw record.

A package-format record (`SCENARIO=npm`, `pypi` or `apt`, bench packages spec)
is `<version>-<date>-<format>.md`, and `<version>-<date>-<format>-overflow.md`
for a working set twice the format's render cache. Its rows are `metadata` and
`file`; its headline is **metadata requests per second and their p99** from
the metadata-only run of each leg (the installs' metadata requests, no file),
then installs per second and the file throughput from whole installs, which
the link bounds on the cloud (the record says *link-bound* where a figure is
within a tenth of what the link allows) — on the cloud the metadata-only
figure is link-bound too, and the fit/overflow comparison is the server's
CPU-seconds per 1000 metadata requests, which the record prints per run; it
states its working set against
the render cache (`inside the render cache` or `beyond it`), and has a cold
section with the upstream fetches per path. Compare a record only with
the same format and working set; the fit and overflow records of one release
read together are the render-cache cliff, if there is one.

## How a file gets here

    RECORD=1 bench/scaleway/run.sh all      # or: RECORD=1 make bench-cloud

`run.sh report` writes `out/run-<timestamp>/results.md` and, with `RECORD=1`,
copies it to `bench/results/<version>-<date>.md`. The version is
`git describe --tags --always --dirty` at the time of the run, so a recorded
figure names the exact commit it measured — and a file whose name carries
`-dirty` was measured on an uncommitted tree and should not be published as a
release figure.

The file is `report.py`'s output, unedited. Notes belong under a heading of
their own at the end, not inside the tables: the tables are generated, and a
re-render (`run.sh report out/run-<ts>`) must produce the same file.

## What a record must carry

`report.py` prints all of it; this is what a reader of the record needs, and
what a hand-written record (a bare-metal run, another provider) must also
carry:

- **The version** measured, and what the binary reports as its own version.
- **The machines**: the instance types of the server and the client, the
  server's core count and its link bandwidth in Gbit/s. A figure without the
  link is not a figure: "3 GB/s" means one thing on 10 GbE and another on 25.
- **The load**: number of clients, duration, the small/large mix, and the tree
  (how many files of each size). The mix is a share of the **clients**: 90:10
  with 200 clients is 180 clients looping on small files and 20 on large ones,
  for the whole run. A record must say how many clients each class had, because
  that is what makes its row readable.
- **What each row means**: *small* is metadata service under load — small files
  per second and the latency of one while the link is busy; *large* is the link
  — the throughput the large clients pulled through the cache, which is the
  figure HA design §8's 10 GbE acceptance is read against; *total* is their sum
  (its throughput is the large clients', its p50 the small clients').
- **Both legs**: plain HTTP and HTTPS. §13.2 item 10 asks for the TLS figure to
  be measured and published; a record with `HTTPS=0` says so, and is
  incomplete.
- **Per class and total**: requests, requests/s, bytes, throughput, p50, p95,
  p99, max, errors. A run with errors is not a throughput result.
- **The mirror's own counters** over the same window, and whether they agree
  with what the clients counted (§13.2 item 9).
- **`sar` and `iostat`** averages, so that a figure short of the link can be
  read against the link and the disk.
- **How the machine differs from the reference node** (16 cores, 64 GiB, 10 GbE
  of HA design §8). The default Scaleway type has three times the cores and
  96 % of the link, which flatters the HTTPS leg; `report.py` prints that note
  and it must stay in the record.

## Comparing two records

Two records only compare when their loadgen results carry the same `v` (the
version of `results.json`): `v: 1` split the mix by request count and its
per-class rows mean something else than `v: 2`'s, which splits it by client.

Read the plain-HTTP **large** throughput first (the link), then the **small**
row's requests/s and p99 (metadata under load), then the HTTPS totals. A drop in throughput with the same instance types and the same
tree is the regression the record exists to catch — most often a
`http.ResponseWriter` wrapper that lost `io.ReaderFrom` and took the hit path
off `sendfile` (HA design §8; `TestHitFromTheFrontDoorKeepsSendfile` in
`internal/server` is the unit test that catches it before a benchmark has to).
```

`bench/scaleway/README.md`:

```markdown
# Scaleway benchmark

One KissMirror server and one load-generating client on Scaleway, driven by
`run.sh`. The client generates a deterministic tree (10 000 small files of
4 KiB and 8 large ones of 512 MiB by default), serves it as the mirror's raw
upstream long enough to fill the cache, and then asks for it again from 200
concurrent clients — over plain HTTP, and then over HTTPS with a self-signed
certificate. `/_metrics`, `sar` and `iostat` are captured around each leg and
rendered into `out/run-<timestamp>/results.md`.

This is the benchmark of spec §13.1 and the acceptance criterion of §13.2
item 10: *"on the reference node (16 cores, 64 GiB of RAM, local NVMe, 10 GbE),
cache hits saturate the link over plain HTTP with at least 200 concurrent
clients. The figure over HTTPS is measured and published."*

`make bench` is the local smoke run (a loopback instance, 30 seconds, recorded
nowhere). This directory is where the published figure comes from.

## Prerequisites

- `terraform` (>= 1.5), `go`, `ssh`, `python3` on this machine.
- A `.env` at the repository root with `SCW_ACCESS_KEY`, `SCW_SECRET_KEY` and
  `SCW_DEFAULT_PROJECT_ID` (an API key allowed to manage instances, block
  volumes, security groups and flexible IPs in the project). `run.sh` sources
  only the `SCW_` lines of it and never prints them.
- Your SSH public key at `~/.ssh/id_ed25519.pub`, or `TF_VAR_ssh_public_key_path`
  pointing at another one.

## Run

    bench/scaleway/run.sh all      # build, apply, provision, seed, bench, report
    bench/scaleway/run.sh down     # destroy everything (YES=1 skips the prompt)

Or step by step: `build`, `up`, `provision`, `seed`, `bench`, `report`, `down`.
From the repository root, `make bench-cloud` is `all` followed by `down`, and
`make bench-cloud-up` is `all` without it.

Tunables (environment): `YES=1` (no Terraform prompt), `HTTPS=0` (skip the TLS
leg), `RECORD=1` (also write `bench/results/<version>-<date>.md`), `CLIENTS`
(200), `DURATION` (60s), `SMALL` (10000), `SMALL_SIZE` (4KiB), `LARGE` (8),
`LARGE_SIZE` (512MiB), `MIX` (90:10), `CONCURRENCY` (32, the fill's
parallelism).

`SCENARIO=oci` benches container images instead of files (bench OCI spec §6):
the server's `bench` repo is an oci repo and the default OCI repo, the client
seeds `COPIES` (1) copies of the images shaped by `PROFILE`
(`profiles/oci.json`, about 3.9 GB, built into loadgen), and `bench` first
pull-storms a cold round (`COLD_CLIENTS`, 20; `COLD_SHAPE`, storm or spread) on
the HTTP listener, then measures warm pulls on each leg with `CLIENTS` (50 for
oci) and `DURATION` (600s for oci: the heavy image must be able to finish pulls
within a leg). A leg warns when the transfers cut at the deadline hold more
than a tenth of its blob bytes, because the blob latencies and pulls/s leave
them out. With the defaults that takes a leg below about 3.5 Gbit/s, such as
an HTTPS leg bound by TLS. Such a warning then describes that leg's
pulls/s and latencies, not its pull-equivalents/s, which counts every byte. The round is by default the next one the client's tree has not
had, so a second `bench` on the same machines is cold again; `ROUND` forces one.
Each round adds about 3.9 GB on both machines. The cold phase fails when a blob
was fetched from the registry more than once, or when the round was already
cached; `bench` still runs the legs and writes the report, then exits non-zero.
`SCENARIO` must be the same for `provision` (which writes the server's
configuration) and for `seed` and `bench`. `RECORD=1` writes
`bench/results/<version>-<date>-oci.md`.

`SCENARIO=npm`, `pypi` or `apt` benches a package format (bench packages
spec §7): the server's bench repo is the format's own, named for it (`npm`,
`pypi`, `apt`), as `loadgen repo-config --entry` writes it — `build` also
makes a loadgen for this machine for that — listed with the demo set (`pypi`
and `docker`; for `SCENARIO=pypi` the bench repo takes the demo `pypi`
entry's place), with the client's upstream for the format and a ttl of a
year. The client generates `PROFILE` (`profiles/<format>.json`, built into
loadgen) for the `WORKING_SET`: `fit` (one copy, inside the format's render
cache) or `overflow` (the fewest copies whose documents are at least twice
the render cache, by count or by bytes: six copies of `npm.json`, 52 of
`pypi.json`), and installs every package through the mirror. `bench`
install-storms a fresh cold round (`COLD_CLIENTS`, 20; `COLD_SHAPE`) on the
HTTP listener — it fails when an upstream path was fetched more than once, or
when the mirror fetched other paths than the round's — then runs each leg
twice, `CLIENTS` (50) for `DURATION` (300s) each, so a leg takes ten minutes:

- **the installs' metadata only** (`loadgen run --metadata-only`): every
  client loops on the requests an install makes before its files (npm: the
  packument; pypi: the page and the `.metadata`; apt: `InRelease` and the
  `Packages.gz` by hash). Its metadata requests per second and their p99 are
  **the headline**; see below for what it can show on the cloud.
- **whole installs**: installs/s and the file throughput. On the cloud the
  files fill the link — with `pypi.json`, torch's 555 MB wheel is about nine
  tenths of the bytes — so the metadata rate of this run is the link's, not
  the mirror's. `report.py` computes what the link allows of each figure
  (its bytes per second over the mean bytes of a request, or of an install)
  and says *link-bound* when a figure is within a tenth of it.

On the cloud the metadata-only figure is itself link-bound: the mirror
sends documents uncompressed, and even the small profiles' documents fill
the link before the mirror runs out of cores (a laptop on loopback already
serves more than these). What the link allows of metadata requests per
second at 9.6 Gbit/s, from the committed profiles' mean document size:

| profile | the link allows |
|---|---:|
| `npm.json` | ~296 req/s |
| `pypi.json` | ~1833 req/s |
| `apt.json` | ~1160 req/s |
| `npm-small.json` | ~2855 req/s |
| `pypi-small.json` | ~4066 req/s |
| `apt-small.json` | ~6960 req/s |

So the figure to compare between the fit and the overflow record of a
format is **the server's CPU-seconds per 1000 metadata requests**: a
document re-rendered beyond the render cache costs CPU whatever the link
does. `run.sh` captures the server's CPU (`sar -u`) during every measured
run, and `report.py` prints each run's mean cores busy (user + system), the
CPU-seconds per 1000 metadata requests of the metadata-only run, and the
CPU-seconds per install of the whole installs. Every run — metadata only,
whole installs, the cold phase, and the raw and oci legs — has its own
network, disk and CPU capture.

The profile and the working set of `bench` are the seed's: `bench` reads them
from the client's seed report, and stops when `PROFILE` or `WORKING_SET` is
given and names something else. `RECORD=1` writes
`bench/results/<version>-<date>-<format>.md`, with `-overflow` appended for
an overflow working set; run both to see the render-cache cliff, if there is
one. apt has no render cache, and `WORKING_SET=overflow` is refused for it.
`apt-small.json` is no lighter per install than `apt.json` (its fifteen
samples keep a 22 MB `.deb`), so it is not a lighter cloud profile for apt.

The disk a package scenario takes (client: the generated tree, where the
copies of a set share their files through hard links; server: the store,
which keeps a copy per package, since the mirror keys by name). Each cold
round adds about the `fit` figures again on both machines.

| profile | working set | client tree | server store |
|---|---|---:|---:|
| `npm.json` | fit | 0.2 GB | 0.1 GB |
| `npm.json` | overflow (6 copies) | 0.9 GB | 0.7 GB |
| `pypi.json` | fit | 0.6 GB | 0.6 GB |
| `pypi.json` | overflow (52 copies) | 2.0 GB | 32.5 GB |
| `apt.json` | fit (overflow refused) | 0.06 GB | 0.05 GB |
| `*-small.json` | fit | under 0.03 GB | under 0.03 GB |
| `npm-small.json` | overflow (103 copies) | 0.8 GB | 0.4 GB |
| `pypi-small.json` | overflow (103 copies) | 0.6 GB | 1.2 GB |

The client's root volume is 60 GB and the server's store 100 GB; loadgen
refuses a generation its filesystem has no room for (the estimate and a
tenth), before writing anything.

The client's tree is `/root/bench/tree-<scenario>` and its seed report
`/root/bench/seed-<scenario>.json`, so scenarios seeded on the same machines
never overwrite each other's; the server's configuration is still one
scenario's, so each needs its own `provision`.

The three ports — 8080 (HTTP), 8443 (HTTPS) and 9080 (the seed tree) — are
**not** tunables. They are constants in `variables.tf`, which the security
groups and the Terraform side come from, and in `run.sh`, which writes the
listener and points the client at it; the two have to agree, so change them in
both places or not at all.

`run.sh all` destroys nothing, and neither does a failure inside it: when a
step fails, the script says `machines may still be running: … down destroys
them` on stderr, because that is the message worth EUR 2.60 an hour.

## What the figures mean

`MIX` is a share of the **clients**, not of the requests: `90:10` with 200
clients is 180 clients looping on 4 KiB files and 20 looping on 512 MiB files,
each on its own keep-alive connection, from the first second to the last. Each
row of the report is then a measurement of its own:

- **small** — metadata service *under load*: how many 4 KiB files the mirror
  answers per second, and the latency of one, while the large clients are
  saturating the link. This is what a build farm's `simple/` traffic feels.
- **large** — the link: the throughput of the 20 clients pulling whole files
  through the cache. This is the number HA design §8's "hits saturate a 10 GbE
  link" is read against; its latency is the time of a complete 512 MiB file.
- **total** — the two added. Its throughput is the large clients' and its p50
  the small clients', because the classes never share a client.

A mix by request count would measure neither: a 512 MiB transfer takes about a
thousand times as long as a 4 KiB one, so a client choosing per request spends
~99 % of the run inside a large file, the small figure becomes a handful of
requests made in the first second, and the large p50 becomes the whole run.

The window is exact. Whatever is still in flight when `DURATION` is up is cut
there through the request's context and the bytes it had already read are
counted, so the throughput is bytes over the duration and not bytes over a
duration stretched by a drain in which fewer and fewer clients were active.

## The machines, and why these types

The reference node of HA design §8 is 16 cores, 64 GiB and a 10 GbE link.
Scaleway sells bandwidth with vCPUs, and no 16-core type comes near 10 Gbit/s —
`POP2-16C-64G` is 3.2 Gbit/s and `STANDARD3-X16C-64G` is 4.0. The link is what
the criterion is about, so the link is what was chosen:

| type | vCPU | RAM | bandwidth | EUR/hour | note |
|---|---:|---:|---:|---:|---|
| `POP2-HC-48C-96G` | 48 | 96 GiB | **9.6 Gbit/s** | 1.2700 | the default, server and client |
| `COMPUTE3-X48C-96G` | 48 | 96 GiB | 16.0 Gbit/s | 1.3970 | headroom above 10 GbE |
| `POP2-HN-10` | 4 | 8 GiB | 10.0 Gbit/s | 0.7264 | the cheapest exact 10 GbE; too few cores for the TLS leg |
| `GP1-XL` | 48 | 256 GiB | 10.0 Gbit/s | 1.6738 | an older generation, exactly 10 GbE |
| `COMPUTE3-X32C-64G` | 32 | 64 GiB | 8.0 Gbit/s | 0.9363 | the reference's RAM, 80 % of its link |
| `POP2-16C-64G` | 16 | 64 GiB | 3.2 Gbit/s | 0.5900 | the reference's shape, a third of its link |

(Bandwidth from the Instance API's `network.sum_internal_bandwidth` per type in
`fr-par-1`, read on 2026-09-23; prices exclude VAT and change — check the
current ones before quoting a cost.)

`POP2-HC-48C-96G` is 96 % of the reference link and its block-storage bandwidth
(5.9 GB/s) is far above its NIC, so a large object read from the volume rather
than from the page cache never becomes the limit. Its **48 cores are three
times the reference's 16**: that does not matter for plain HTTP, which leaves
through `sendfile`, but it flatters the HTTPS leg, where Go encrypts every byte
in user space. Read the TLS figure as an upper bound for a 16-core node, and
say so wherever it is published; `report.py` prints that note with the results.

The client is the same type on purpose. A client with a narrower link caps the
whole run, and the figure would be the client's rather than the mirror's.

Other defaults: a 100 GB `sbs_15k` block volume mounted at `/var/lib/kissmirror`
(the store), a 60 GB root volume on the client (the generated tree is about
4 GiB, with room to raise `LARGE`), Ubuntu 24.04, zone `fr-par-1`.

## Cost per run

Two `POP2-HC-48C-96G` at EUR 1.27/hour is EUR 2.54/hour, plus a few cents an
hour for the block volume, the two root volumes and the two flexible IPs: about
**EUR 2.60 per hour**. A default run — apply, provision, seed about 4 GiB, two
60-second legs, report — takes 20 to 30 minutes, so roughly **EUR 1 to 1.50**,
and nothing is billed once `down` completes. Raising `LARGE` or `DURATION`
mostly costs time, not money; leaving the machines up costs EUR 2.60 an hour
until they are destroyed.

## Keeping the machines up

`run.sh all` never destroys anything: when it ends, both machines are still
there. That is how to poke at a running instance.

    bench/scaleway/run.sh all
    ssh root@$(terraform -chdir=bench/scaleway output -raw server_ip)

On the server: `systemctl status kissmirror`, `journalctl -u kissmirror -f`,
`curl -s http://127.0.0.1:8081/status | jq` (the admin listener stays on
loopback, spec §11.1), and the dashboard at
`http://<server_ip>:8080/` from an address in the allow-list. The load
generator is on the client as `/usr/local/bin/loadgen`, with its tree in
`/root/bench/tree-<scenario>`; another measurement is one `run.sh bench` away, and
`loadgen run --help` lists what can be changed without touching anything else.

When you are done:

    bench/scaleway/run.sh down       # or: make bench-cloud-down

## What is opened to whom

Both security groups drop everything inbound except what is named here:

- **server**: SSH from `var.allowed_cidrs`; ports 8080 and 8443 from
  `var.allowed_cidrs` and from the client's address. The admin listener
  (127.0.0.1:8081) is not opened at all — it is reached over SSH.
- **client**: SSH from `var.allowed_cidrs`; the seed port (9080) from the
  server's address only, because the tree is the mirror's upstream and nothing
  else has any business reading it.

`var.allowed_cidrs` defaults to the public IP of the machine running Terraform,
as a /32 (the `http` provider asks `api.ipify.org` for it). Run it from behind
the VPN whose egress you want whitelisted, or pass
`-var 'allowed_cidrs=["a.b.c.d/32"]'`.

## The two legs

One listener serves one scheme, so the legs are sequential: `provision` writes
`/etc/kissmirror/http.yaml` and `/etc/kissmirror/https.yaml`, and `bench` copies
one over `/etc/kissmirror/kissmirror.yaml` and restarts the service between
them. The store is the same directory both times, so the TLS leg measures the
same hits as the plain one; only the transport changes. The certificate is a
self-signed ECDSA P-256 certificate for the server's IP, written by `provision`
(the load generator is given `--insecure` for that leg, which is the only thing
it turns off).

`HTTPS=0` skips the second leg. Spec §13.2 item 10 asks for that figure to be
measured and published, so a recorded result should have it; the report says so
when it is missing.

## Output

`out/run-<timestamp>/` holds `run.env` (the parameters and the instance types),
`seed.json`, `results-<leg>.json` (the load generator's own measurement),
`metrics-<leg>-{before,after}.prom`, `sar-<leg>.log`, `iostat-<leg>.log`,
`status-after.json` (read after the last leg and before the restart back to
HTTP, so that it still describes the process that served it) and `results.md`.
`report.py` renders the Markdown; it reads
only those files, so a run directory can be re-rendered later
(`run.sh report out/run-<ts>`).

`RECORD=1` copies `results.md` to `bench/results/<version>-<date>.md` (with
`-<scenario>` for oci and the package formats, and `-overflow` for an overflow
working set), which is the per-release record of spec §13.1. The version and the date are the run's
own, read from its `run.env`, so an old run re-rendered later is filed under
the release it was measured on; an existing file is never overwritten — the
second record of the same release on the same day is `-2`, the third `-3` —
and the name is printed. `out/`, the Terraform state and any `*.tfvars` are
git-ignored.
```

`bench/scaleway/report.py`:

````python
#!/usr/bin/env python3
"""Render a KissMirror benchmark run directory as Markdown.

Reads what run.sh's bench phase captured into out/run-<ts>/:

    run.env                     the run's parameters and the instance types
    seed.json                   what the seed phase generated and filled
    results-<leg>.json          the load generator's own measurement (v 2)
    metrics-<leg>-before.prom   the whole /_metrics document around each leg
    metrics-<leg>-after.prom
    sar-<leg>.log               the server's network counters during the leg
    iostat-<leg>.log            the store volume during the leg
    status-after.json           /status from the admin listener, when it answered

and, for SCENARIO=oci (run.env's scenario=oci), the cold phase's
results-cold.json, metrics-cold-{before,after}.prom, sar-cold.log and
iostat-cold.log, with legs whose classes are manifest and blob rather than
small and large.

A package format's run (SCENARIO=npm, pypi or apt: results with a "pkg"
part) has the same files, with legs whose classes are metadata and file.
It is rendered from what loadgen wrote — the headline, the rows, each
package, the warnings and the working set against the render cache — with
no line that knows one format from another, so a new format needs nothing
here.

The client-side figures come from the load generator; the server-side ones
from the difference between the two /_metrics documents. Both are printed,
because a disagreement between them is exactly what spec §13.2 item 9 is
about. Standard library only.
"""
import json
import os
import re
import sys

LINE = re.compile(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{([^}]*)\})?\s+(\S+)')
LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')

# Network bandwidth of the instance types this bench documents, in Gbit/s
# (Scaleway Instance API, network.sum_internal_bandwidth, fr-par-1, read on
# 2026-09-23). A type that is not here prints as "?" — add it rather than
# guess, the whole point of the figure is the share of the link it reached.
BANDWIDTH = {
    'POP2-HC-48C-96G': 9.6,
    'POP2-HC-32C-64G': 6.4,
    'POP2-HC-64C-128G': 12.8,
    'COMPUTE3-X48C-96G': 16.0,
    'COMPUTE3-X32C-64G': 8.0,
    'COMPUTE3-X64C-128G': 16.0,
    'POP2-HN-10': 10.0,
    'POP2-HN-5': 5.0,
    'GP1-XL': 10.0,
    'POP2-16C-64G': 3.2,
    'STANDARD3-X16C-64G': 4.0,
}

# The reference node of HA design §8, which the figures are read against.
REFERENCE_GBIT = 10.0
REFERENCE_CORES = 16

# The version of results.json this script reads (loadgen's resultsVersion). A
# v1 file split the mix by request count, so its per-class rows are not
# comparable with a v2 one's; the report says so rather than drawing them as if
# they were the same measurement.
RESULTS_VERSION = 2

# What each row of the per-leg table means. The mix is a share of the clients,
# so each class is a measurement of its own rather than a slice of one stream.
FIGURE_MEANING = (
    '- **small**: metadata service under load — small files answered per second, and the latency of '
    'one, while the large clients keep the link busy.\n'
    '- **large**: the link — what the large clients pulled through the cache. This is the figure HA '
    "design §8's 10 GbE acceptance is read against; its latency is the time of one whole file.\n"
    '- **total**: the two added together (its throughput is the large clients\', its p50 the small '
    "clients'). Nothing is diluted: a client belongs to one class for the whole run.\n"
)


def load_env(run):
    env = {}
    p = os.path.join(run, 'run.env')
    if os.path.exists(p):
        for line in open(p):
            if '=' in line:
                k, v = line.rstrip('\n').split('=', 1)
                env[k] = v
    return env


def load_json(run, name):
    p = os.path.join(run, name)
    if not os.path.exists(p):
        return None
    try:
        return json.load(open(p))
    except ValueError:
        return None


def parse_prom(path):
    """Return {(name, ((label, value), ...)): float}."""
    out = {}
    if not os.path.exists(path):
        return out
    for line in open(path):
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        m = LINE.match(line)
        if not m:
            continue
        name, _, labels, value = m.groups()
        labs = tuple(sorted(LABEL.findall(labels or '')))
        try:
            out[(name, labs)] = float(value)
        except ValueError:
            pass
    return out


def delta(before, after):
    """after − before for every counter-like series."""
    return {k: after[k] - before.get(k, 0.0)
            for k in after if k[0].endswith(('_total', '_bucket', '_sum', '_count'))}


def by_label(d, name, label):
    res = {}
    for (n, labs), v in d.items():
        if n != name or v == 0:
            continue
        key = dict(labs).get(label, '')
        res[key] = res.get(key, 0) + v
    return res


def gauge(snapshot, name):
    return sum(v for (n, _), v in snapshot.items() if n == name)


def human(n):
    n = float(n)
    for unit in ('B', 'KiB', 'MiB', 'GiB', 'TiB'):
        if abs(n) < 1024 or unit == 'TiB':
            return f'{n:.2f} {unit}' if unit != 'B' else f'{int(n)} B'
        n /= 1024
    return f'{n:.2f} TiB'


def gbit(bytes_per_second):
    return bytes_per_second * 8 / 1e9


def counts(d):
    return ' '.join(f'{k or "-"}:{int(v)}' for k, v in sorted(d.items())) or '-'


def sar_summary(path):
    """Average received and transmitted MB/s per interface over the leg."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if 'IFACE' in parts:
            cols = parts[parts.index('IFACE'):]
            continue
        if not cols or len(parts) < len(cols) + 1 or parts[0] == 'Average:':
            continue
        row = dict(zip(cols, parts[len(parts) - len(cols):]))
        iface = row.get('IFACE', '')
        if iface in ('lo', ''):
            continue
        a = acc.setdefault(iface, {'n': 0, 'rxkB/s': 0.0, 'txkB/s': 0.0})
        try:
            a['rxkB/s'] += float(row.get('rxkB/s', 0))
            a['txkB/s'] += float(row.get('txkB/s', 0))
        except ValueError:
            continue
        a['n'] += 1
    return {k: {'rx': v['rxkB/s'] / v['n'], 'tx': v['txkB/s'] / v['n']}
            for k, v in acc.items() if v['n'] > 0}


def iostat_summary(path):
    """Average r/s, w/s, read MB/s, write MB/s and %util per device."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if parts[0] == 'Device':
            cols = parts
            continue
        if cols and len(parts) == len(cols) and not parts[0].startswith(('Linux', 'avg')):
            row = dict(zip(cols, parts))
            a = acc.setdefault(row['Device'], {'n': 0, 'r/s': 0.0, 'w/s': 0.0, 'rMB/s': 0.0, 'wMB/s': 0.0, '%util': 0.0})
            a['n'] += 1
            for k in ('r/s', 'w/s', 'rMB/s', 'wMB/s', '%util'):
                try:
                    a[k] += float(row.get(k, 0))
                except ValueError:
                    pass
    return {dev: {k: (v / a['n'] if k != 'n' else v) for k, v in a.items()}
            for dev, a in acc.items() if a['n'] > 1}


def cpu_summary(path):
    """Mean %user + %system over a `sar -u` capture (LC_ALL=C), or None."""
    if not os.path.exists(path):
        return None
    cols, total, n = None, 0.0, 0
    for line in open(path):
        parts = line.split()
        if '%user' in parts and 'CPU' in parts:
            cols = parts[parts.index('CPU'):]
            continue
        if not cols or not parts or parts[0] == 'Average:' or len(parts) < len(cols) + 1:
            continue
        row = dict(zip(cols, parts[len(parts) - len(cols):]))
        if row.get('CPU') != 'all':
            continue
        try:
            total += float(row['%user']) + float(row['%system'])
        except (KeyError, ValueError):
            continue
        n += 1
    return total / n if n else None


def busy_cores(run, name):
    """The server's cores busy over a capture (user + system), and its core
    count, or (None, cores) without a `sar -u` capture."""
    cores = load_env(run).get('server_cores', '')
    cores = int(cores) if cores.isdigit() else None
    share = cpu_summary(os.path.join(run, f'cpu-{name}.log'))
    if share is None or not cores:
        return None, cores
    return share / 100 * cores, cores


def print_cpu(run, name):
    """One line of the server's CPU over a capture, when there is one (runs
    before the CPU capture have none, and their report is unchanged)."""
    busy, cores = busy_cores(run, name)
    if busy is not None:
        print(f'- server CPU (sar -u): {busy:.1f} of {cores} cores busy, user + system, mean over the capture\n')


def legs(run):
    out = []
    for name in ('http', 'https'):
        res = load_json(run, f'results-{name}.json')
        if res:
            out.append((name, res))
    return out


def link_gbit(env):
    server = env.get('server_type', '')
    return BANDWIDTH.get(server)


def print_header(run, env, seed):
    print(f'# KissMirror benchmark, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- load: {env.get("clients", "?")} clients, {env.get("duration", "?")}, mix {env.get("mix", "?")} '
          f'(small:large **by client**: each client loops on one class for the whole run)')
    print(f'- tree: {env.get("small", "?")} x {env.get("small_size", "?")} and '
          f'{env.get("large", "?")} x {env.get("large_size", "?")}')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("files", "?")} files, {human(seed.get("bytes", 0))}, filled in '
              f'{fill.get("seconds", 0):.0f} s ({fill.get("misses", 0)} misses, {fill.get("verified", 0)} re-checked as hits)')
    print()
    print('Reference (HA design §8): 16 cores, 64 GiB, 10 GbE, cache hits saturating the link from at '
          'least 200 concurrent clients over plain HTTP; the HTTPS figure measured and published.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES}. No Scaleway '
              f'instance type pairs 16 cores with a 10 Gbit/s link (the best 16-core types are 3.2 and 4.0 '
              f'Gbit/s), so the link was chosen over the core count. Plain HTTP goes out through sendfile '
              f'and barely uses the cores; the HTTPS figure below encrypts in user space and should be read '
              f'as an upper bound for a 16-core node.')
    print()


def print_summary(env, all_legs):
    link = link_gbit(env)
    print('## Result\n')
    print('| leg | requests/s | throughput | share of the link | p50 | p95 | p99 | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|')
    for name, res in all_legs:
        t = res['total']
        g = gbit(t['bytes_per_second'])
        share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
        print(f'| {name} | {t["requests_per_second"]:.0f} | {g:.2f} Gbit/s | {share} | '
              f'{t["p50_seconds"] * 1000:.2f} ms | {t["p95_seconds"] * 1000:.2f} ms | '
              f'{t["p99_seconds"] * 1000:.2f} ms | {t["errors"]} |')
    print()
    if link:
        print(f'The 10 GbE target of HA design §8 is 1.25 GB/s; this link is {link:.1f} Gbit/s '
              f'({link / REFERENCE_GBIT * 100:.0f} % of the reference).\n')


def row(name, c):
    print(f'| {name} | {c.get("clients", "?")} | {c["requests"]} | {c["requests_per_second"]:.0f} | '
          f'{human(c["bytes"])} | {gbit(c["bytes_per_second"]):.2f} Gbit/s | {c["mean_seconds"] * 1000:.2f} ms | '
          f'{c["p50_seconds"] * 1000:.2f} ms | {c["p95_seconds"] * 1000:.2f} ms | '
          f'{c["p99_seconds"] * 1000:.2f} ms | {c["max_seconds"] * 1000:.2f} ms | {c["errors"]} |')


def print_leg(run, name, res):
    print(f'## Leg {name}\n')
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`\n')
    if res.get('v') != RESULTS_VERSION:
        print(f'> This leg\'s `results.json` is version {res.get("v", "?")} and this report reads '
              f'version {RESULTS_VERSION}. Version 1 split the mix by request count, so its per-class '
              f'rows measure something else and must not be compared with a version 2 record.\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('small', 'large'):
        c = res['classes'].get(cls)
        if not c:
            continue
        row(cls, c)
    row('**total**', res['total'])
    print()
    print(FIGURE_MEANING)
    cut = sum(res['classes'].get(cls, {}).get('cut', 0) for cls in ('small', 'large'))
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def print_server_side(run, name, res):
    """The mirror's counters, the network and the disk over one leg."""
    before = parse_prom(os.path.join(run, f'metrics-{name}-before.prom'))
    after = parse_prom(os.path.join(run, f'metrics-{name}-after.prom'))
    if after:
        d = delta(before, after)
        results = by_label(d, 'kissmirror_client_requests_total', 'result')
        sources = by_label(d, 'kissmirror_client_response_bytes_total', 'source')
        upstream = by_label(d, 'kissmirror_upstream_requests_total', 'code_class')
        print('The mirror\'s own counters over the same window (spec §11.4):\n')
        print(f'- client requests by result: {counts(results)}')
        by_source = ' '.join(f'{k}:{human(v)}' for k, v in sorted(sources.items()) if v) or '-'
        print(f'- response bytes by source: {by_source}')
        print(f'- upstream requests by class: {counts(upstream)} '
              f'(a run against a filled cache reaches no upstream)')
        print(f'- store: {human(gauge(after, "kissmirror_store_bytes"))} in '
              f'{int(gauge(after, "kissmirror_store_objects"))} objects; '
              f'disk free {human(gauge(after, "kissmirror_disk_free_bytes"))}')
        client_requests = sum(results.values())
        if client_requests and abs(client_requests - res['total']['requests']) > 0.02 * client_requests:
            print(f'- **the mirror counted {int(client_requests)} requests and the clients {res["total"]["requests"]}** '
                  f'(more than 2 % apart; §13.2 item 9 wants them to agree)')
        print()

    net = sar_summary(os.path.join(run, f'sar-{name}.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    disk = iostat_summary(os.path.join(run, f'iostat-{name}.log'))
    if disk:
        print('| device | r/s | w/s | read MB/s | write MB/s | %util |')
        print('|---|---:|---:|---:|---:|---:|')
        for dev, a in sorted(disk.items()):
            if a['r/s'] + a['w/s'] < 0.5:
                continue
            print(f'| {dev} | {a["r/s"]:.0f} | {a["w/s"]:.0f} | {a["rMB/s"]:.1f} | {a["wMB/s"]:.1f} | {a["%util"]:.0f} |')
        print()
    print_cpu(run, name)


# SCENARIO=oci (bench OCI spec). The rows are named for what a pull asks:
# manifests (tags, indexes, platform manifests) and blobs (configs, layers).
OCI_MEANING = (
    '- **manifest**: every request for a tag, an index or a platform\'s manifest — the metadata of a pull, '
    'and what a runner waits on before the first layer.\n'
    '- **blob**: every config and layer; its throughput is what the link carried to the runners, and its '
    'latency is the time of one whole blob.\n'
    '- **pull-equivalents/s**: the blob throughput in pulls of the set\'s mean size, the figure that does not '
    'depend on the duration; **pulls/s** counts whole pulls only and favours the small images when the heavy ones '
    'cannot finish within the leg (the per-image table and the warnings say when).\n'
)


def oci_of(res):
    """The oci part of a run result (loadgen's results.oci)."""
    return res.get('oci') or {}


def is_oci(run, env, all_legs):
    return (env.get('scenario') == 'oci' or any(res.get('format') == 'oci' for _, res in all_legs)
            or os.path.exists(os.path.join(run, 'results-cold.json')))


def ms(seconds):
    return f'{seconds * 1000:.2f} ms'


def cold_clients(cold):
    """The clients that pulled, and those asked for when spread used fewer."""
    asked, active = cold.get('clients', '?'), cold.get('active_clients', cold.get('clients', '?'))
    if active != asked:
        return f'{asked} clients asked for, {active} pulled'
    return f'{asked} clients'


def print_oci_header(run, env, seed, cold):
    print(f'# KissMirror benchmark, oci, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- images: profile `{env.get("profile", "?")}`, {env.get("copies", "?")} cop(ies) in the warm set')
    print(f'- warm: {env.get("clients", "?")} clients, {env.get("duration", "?")} per leg, each a whole pull at a '
          f'time (layers three at a time, as dockerd)')
    # The round actually measured is the cold phase's own: run.env says only
    # what was asked for ("next" when ROUND was left to the tree).
    round_used = cold.get('round', '?') if cold else env.get('round', '?')
    print(f'- cold: round {round_used}, {env.get("cold_clients", "?")} clients, shape '
          f'{env.get("cold_shape", "?")}, on the HTTP listener')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("images", "?")} warm images, {human(seed.get("bytes", 0))} in the tree, filled with '
              f'{fill.get("pulls", 0)} pulls ({fill.get("blobs", 0)} blobs, {fill.get("misses", 0)} misses) in '
              f'{fill.get("seconds", 0):.0f} s; {fill.get("verified", 0)} pulled again with every blob a hit')
    print()
    print('The oci figure is the reference for images (bench OCI spec §1): warm pull-equivalents per second (the '
          'blob throughput in pulls of the set\'s mean size) and the link they fill, and what a pull storm on images '
          'nobody has cached does.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES} (HA design §8); the '
              f'link was chosen over the core count, as for the raw record.')
    print()


def print_oci_summary(env, all_legs, cold):
    link = link_gbit(env)
    print('## Result\n')
    if all_legs:
        print('| leg | pull-equivalents/s | pulls/s | blob throughput | share of the link | manifest p50 | manifest p99 | '
              'blob p50 | blob p99 | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
        for name, res in all_legs:
            o = oci_of(res)
            m = res['classes'].get('manifest', {})
            b = res['classes'].get('blob', {})
            g = gbit(b.get('bytes_per_second', 0))
            share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
            print(f'| {name} | {o.get("pull_equivalents_per_second", 0):.1f} | {o.get("pulls_per_second", 0):.1f} | '
                  f'{g:.2f} Gbit/s | {share} | '
                  f'{ms(m.get("p50_seconds", 0))} | {ms(m.get("p99_seconds", 0))} | '
                  f'{ms(b.get("p50_seconds", 0))} | {ms(b.get("p99_seconds", 0))} | {res["total"]["errors"]} |')
        print()
        for name, res in all_legs:
            for w in oci_of(res).get('warnings') or []:
                print(f'> **Warning** ({name}): {w}.\n')
    if cold:
        over = len(cold.get('over_fetched') or [])
        unfetched = cold.get('unfetched', 0)
        if over:
            verdict = f'**{over} objects fetched from the registry more than once**'
        elif cold.get('failed', 0):
            verdict = f'**{cold["failed"]} pulls failed**'
        elif unfetched:
            verdict = f'**the round was already cached ({unfetched} paths never reached the registry): not a cold figure**'
        else:
            verdict = 'every blob fetched from the registry once'
        print(f'Cold ({cold.get("shape", "?")}, {cold_clients(cold)}): {cold.get("pulls", 0)} pulls, '
              f'{cold.get("failed", 0)} failed, pull p50 {ms(cold.get("pull_p50_seconds", 0))}, '
              f'p95 {ms(cold.get("pull_p95_seconds", 0))}; {verdict}.\n')


def print_cold(run, cold):
    print(f'## Cold round {cold.get("round", "?")}, {cold.get("shape", "?")}\n')
    print(f'- {cold_clients(cold)}, {cold.get("images", "?")} images of profile '
          f'`{cold.get("profile", "?")}` ({cold.get("copies", "?")} cop(ies)), platform {cold.get("platform", "?")}, '
          f'against `{cold.get("mirror", "?")}`\n')
    print('| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |')
    print('|---:|---:|---:|---:|---:|---:|---:|---:|')
    print(f'| {cold.get("pulls", 0)} | {cold.get("failed", 0)} | {ms(cold.get("pull_p50_seconds", 0))} | '
          f'{ms(cold.get("pull_p95_seconds", 0))} | {ms(cold.get("pull_max_seconds", 0))} | '
          f'{cold.get("seconds", 0):.1f} s | {human(cold.get("client_bytes", 0))} '
          f'({gbit(cold.get("client_bytes_per_second", 0)):.2f} Gbit/s) | {human(cold.get("registry_bytes", 0))} '
          f'({gbit(cold.get("registry_bytes_per_second", 0)):.2f} Gbit/s) |')
    print()
    per_blob = cold.get('fetches_per_blob') or {}
    dist = ', '.join(f'{k} GET(s) × {v} blobs' for k, v in sorted(per_blob.items(), key=lambda kv: int(kv[0])))
    print(f'Upstream fetches per blob ({cold.get("blobs", 0)} blobs): {dist or "none"}; the registry answered '
          f'{cold.get("tag_heads", 0)} HEADs on tags (revalidations, allowed in any number), '
          f'{cold.get("digest_manifest_heads", 0)} on manifests by digest and {cold.get("blob_heads", 0)} on blobs.\n')
    over = cold.get('over_fetched') or []
    if over:
        print('**Deduplication failure**: these paths were answered more than one GET.\n')
        print('| path | GETs |')
        print('|---|---:|')
        for o in over:
            print(f'| `{o["path"]}` | {o["gets"]} |')
        print()
    # A round already cached is said once, by loadgen's own warning below.
    for w in cold.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    for sample in (cold.get('error_samples') or [])[:5]:
        print(f'- error: `{sample}`')
    if cold.get('error_samples'):
        print()
    before = parse_prom(os.path.join(run, 'metrics-cold-before.prom'))
    after = parse_prom(os.path.join(run, 'metrics-cold-after.prom'))
    if after:
        d = delta(before, after)
        print('The mirror\'s own counters over the phase (spec §11.4):\n')
        print(f'- client requests by result: {counts(by_label(d, "kissmirror_client_requests_total", "result"))}')
        print(f'- upstream requests by class: {counts(by_label(d, "kissmirror_upstream_requests_total", "code_class"))}')
        up = sum(by_label(d, 'kissmirror_upstream_bytes_total', 'upstream').values())
        print(f'- upstream bytes: {human(up)}; readers that joined a download in flight: '
              f'{int(sum(by_label(d, "kissmirror_download_readers_coalesced_total", "repo").values()))}')
        print()
    net = sar_summary(os.path.join(run, 'sar-cold.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    print_cpu(run, 'cold')


def print_oci_leg(run, name, res):
    print(f'## Leg {name}\n')
    o = oci_of(res)
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`, platform '
          f'{o.get("platform", "?")}, {o.get("images", "?")} warm images of profile `{o.get("profile", "?")}`\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('manifest', 'blob'):
        c = res['classes'].get(cls)
        if c:
            row(cls, c)
    row('**total**', res['total'])
    print()
    print(f'**{o.get("pull_equivalents_per_second", 0):.1f} pull-equivalents/s** (blob bytes per second over the mean '
          f'pull of the set, {human(o.get("mean_pull_bytes", 0))}); whole pulls: {o.get("pulls_per_second", 0):.1f} '
          f'pulls/s ({o.get("pulls", 0)})\n')
    if o.get('per_image'):
        print('| image | pulls | mean | p95 | bytes |')
        print('|---|---:|---:|---:|---:|')
        for im in o['per_image']:
            print(f'| `{im["image"]}` | {im["pulls"]} | {ms(im["mean_seconds"])} | {ms(im["p95_seconds"])} | '
                  f'{human(im["bytes"])} |')
        print()
    for w in o.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    print(OCI_MEANING)
    cut = res['total'].get('cut', 0)
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def print_cold_lost(run):
    """The cold phase failed before writing its results: say so, with the end
    of its log, rather than leave a record that looks complete without a cold
    figure."""
    print('## Cold phase\n')
    print('**The cold phase failed before writing its results**: this run has no cold figure. '
          'The end of `cold.log`:\n')
    lines = []
    p = os.path.join(run, 'cold.log')
    if os.path.exists(p):
        with open(p, errors='replace') as f:
            lines = f.read().splitlines()[-20:]
    print('```')
    print('\n'.join(lines) if lines else '(no cold.log)')
    print('```\n')


def main_oci(run, env, seed, all_legs):
    cold = load_json(run, 'results-cold.json')
    print_oci_header(run, env, seed, cold)
    # run.sh writes cold_failed=1 when loadgen cold exited non-zero; with no
    # results file, the log is all there is to say why.
    cold_lost = env.get('cold_failed') == '1' and not cold
    if not all_legs and not cold and not cold_lost:
        print('No phase produced results: the run failed before the measurement.')
        return
    print_oci_summary(env, all_legs, cold)
    if cold:
        print_cold(run, cold)
    elif cold_lost:
        print_cold_lost(run)
    for name, res in all_legs:
        print_oci_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0).\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


# The package formats (bench packages spec). The rows are metadata (every
# document an install asks for) and file (every tarball, wheel or .deb). Each
# leg is two runs: the installs' metadata only (results-<leg>-metadata.json),
# whose metadata requests/s is the headline, and whole installs
# (results-<leg>.json), for installs/s and the file throughput, which on the
# cloud the link bounds (review 1 C2).
PKG_MEANING = (
    '- **metadata**: {row}; its requests/s and latency, from the metadata-only run, are the figure these '
    'scenarios exist for.\n'
    '- **file**: every tarball, wheel or package file; its throughput is what the link carried.\n'
    '- **installs/s**: whole installs, every request answered from the cache.\n'
)

# A figure within this share of what the link allows is the link's, not the
# mirror's.
LINK_BOUND_SHARE = 0.90


def pkg_of(res):
    """The package-format part of a run result (loadgen's results.pkg)."""
    return res.get('pkg') or {}


def is_pkg(run, env, all_legs):
    if env.get('scenario') not in (None, '', 'raw', 'oci'):
        return True
    if any(res.get('pkg') for _, res in all_legs):
        return True
    cold = load_json(run, 'results-cold.json')
    return bool(cold) and cold.get('format') not in (None, 'raw', 'oci')


def pkg_format(env, all_legs, cold):
    for _, res in all_legs:
        if res.get('format'):
            return res['format']
    if cold and cold.get('format'):
        return cold['format']
    return env.get('scenario', '?')


def metadata_legs(run):
    """The metadata-only runs, by leg."""
    out = {}
    for name in ('http', 'https'):
        res = load_json(run, f'results-{name}-metadata.json')
        if res:
            out[name] = res
    return out


def cold_installers(cold):
    """The clients that installed, and those asked for when spread used fewer."""
    asked, active = cold.get('clients', '?'), cold.get('active_clients', cold.get('clients', '?'))
    if active != asked:
        return f'{asked} clients asked for, {active} installed'
    return f'{asked} clients'


def link_bytes(env):
    link = link_gbit(env)
    return link * 1e9 / 8 if link else None


def per_request_bytes(c):
    return c['bytes'] / c['requests'] if c and c.get('requests') else 0


def metadata_ceiling(env, res):
    """What the link allows of metadata requests/s: its bytes/s over the mean
    bytes of one metadata request of this run."""
    lb, mean = link_bytes(env), per_request_bytes(res['classes'].get('metadata'))
    return lb / mean if lb and mean else None


def install_ceiling(env, res):
    """What the link allows of installs/s: its bytes/s over the mean bytes of
    one install (metadata and files) of this run, from the completed
    installs' own bytes (installed_bytes). An older result without it falls
    back to all the bytes over the completed installs, which counts the cut
    and failed ones' bytes too and makes the ceiling a little low."""
    lb, p = link_bytes(env), pkg_of(res)
    installs = p.get('installs', 0)
    size = p.get('installed_bytes') or res['total']['bytes']
    return lb / (size / installs) if lb and installs and size else None


def cpu_per_1000(run, tag, res):
    """CPU-seconds of the server per 1000 metadata requests of a run: the
    figure the link does not bound (review 2 I1)."""
    busy, _ = busy_cores(run, tag)
    requests = (res['classes'].get('metadata') or {}).get('requests', 0)
    return busy * res['seconds'] * 1000 / requests if busy is not None and requests else None


def cpu_per_install(run, tag, res):
    busy, _ = busy_cores(run, tag)
    installs = pkg_of(res).get('installs', 0)
    return busy * res['seconds'] / installs if busy is not None and installs else None


def fmt_or(value, pattern):
    return pattern.format(value) if value is not None else '?'


def link_bound(figure, ceiling):
    return ceiling is not None and figure >= LINK_BOUND_SHARE * ceiling


def print_pkg_header(run, env, seed, cold, fmt):
    print(f'# KissMirror benchmark, {fmt}, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    # What was seeded is the seed report's; run.env only repeats it.
    seed = seed or {}
    profile = seed.get('profile_path') or env.get('profile', '?')
    working_set = seed.get('working_set') or env.get('working_set', '?')
    print(f'- packages: profile `{profile}`, working set {working_set} '
          f'({seed.get("copies", "?")} cop(ies) in the warm set)')
    print(f'- warm: {env.get("clients", "?")} clients, {env.get("duration", "?")} per run, two runs a leg: the '
          f'installs\' metadata only, then whole installs, each as its client does it')
    round_used = cold.get('round', '?') if cold else env.get('round', '?')
    print(f'- cold: round {round_used}, {env.get("cold_clients", "?")} clients, shape '
          f'{env.get("cold_shape", "?")}, on the HTTP listener')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("packages", "?")} warm packages, {human(seed.get("bytes", 0))} in the tree, filled with '
              f'{fill.get("installs", 0)} installs ({fill.get("requests", 0)} requests, {fill.get("files", 0)} files, '
              f'{fill.get("misses", 0)} misses) in {fill.get("seconds", 0):.0f} s; {fill.get("verified", 0)} installed '
              f'again with every request a hit')
        statement = (seed.get('render_cache') or {}).get('text')
        if statement:
            print(f'- {statement}')
    print()
    print(f'The {fmt} figure is metadata service (bench packages spec §1): metadata requests per second and their '
          f'latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file '
          f'throughput of whole installs.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES} (HA design §8); the '
              f'link was chosen over the core count, as for the raw record.')
    print()


def pkg_cold_verdict(cold):
    over = len(cold.get('over_fetched') or [])
    unfetched = cold.get('unfetched', 0)
    paths = cold.get('paths', 0)
    if over:
        return f'**{over} paths fetched from the upstream more than once**'
    if cold.get('failed', 0) or cold.get('prepare_failed', 0):
        return f'**{cold.get("failed", 0)} installs and {cold.get("prepare_failed", 0)} updates failed**'
    if unfetched and unfetched == paths and not cold.get('unexpected'):
        return f'**the round was already cached ({unfetched} paths never reached the upstream): not a cold figure**'
    if unfetched or cold.get('unexpected'):
        return (f'**{unfetched} of {paths} round paths never reached the upstream, and the upstream answered '
                f'{len(cold.get("unexpected") or [])} paths outside the round: the mirror fetched other paths**')
    return 'every path fetched from the upstream once'


def print_pkg_summary(run, env, all_legs, meta, cold):
    link = link_gbit(env)
    print('## Result\n')
    warnings = []
    if meta:
        print('Metadata only (the headline):\n')
        print('| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|')
        for name in ('http', 'https'):
            res = meta.get(name)
            if not res:
                continue
            p, m = pkg_of(res), res['classes'].get('metadata', {})
            ceiling = metadata_ceiling(env, res)
            print(f'| {name} | **{p.get("metadata_requests_per_second", 0):.0f}** | {ms(m.get("p50_seconds", 0))} | '
                  f'{ms(m.get("p95_seconds", 0))} | {ms(p.get("metadata_p99_seconds", 0))} | '
                  f'{f"{ceiling:.0f} req/s" if ceiling else "?"} | '
                  f'{fmt_or(cpu_per_1000(run, f"{name}-metadata", res), "{:.2f}")} | {res["total"]["errors"]} |')
            if link_bound(p.get('metadata_requests_per_second', 0), ceiling):
                warnings.append(f'link-bound ({name}, metadata only): {p.get("metadata_requests_per_second", 0):.0f} '
                                f'metadata requests/s is {100 * LINK_BOUND_SHARE:.0f} % or more of the {ceiling:.0f} '
                                f'the link allows at {human(per_request_bytes(res["classes"].get("metadata")))} a request: '
                                f'this is what the link allowed, not what the mirror can serve')
        print()
    if all_legs:
        print('Whole installs:\n')
        print('| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | '
              'file p99 | server CPU s / install | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|---:|')
        for name, res in all_legs:
            p = pkg_of(res)
            f = res['classes'].get('file', {})
            g = gbit(res['total'].get('bytes_per_second', 0))
            share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
            ceiling = install_ceiling(env, res)
            print(f'| {name} | {p.get("installs_per_second", 0):.1f} | {f"{ceiling:.1f}" if ceiling else "?"} | '
                  f'{g:.2f} Gbit/s | {share} | {p.get("metadata_requests_per_second", 0):.0f} | '
                  f'{ms(f.get("p99_seconds", 0))} | {fmt_or(cpu_per_install(run, name, res), "{:.4f}")} | '
                  f'{res["total"]["errors"]} |')
            if link_bound(p.get('installs_per_second', 0), ceiling):
                warnings.append(f'link-bound ({name}, installs): {p.get("installs_per_second", 0):.1f} installs/s is '
                                f'{100 * LINK_BOUND_SHARE:.0f} % or more of the {ceiling:.1f} the link allows: the '
                                f'installs\' metadata rate here is the link\'s, read the metadata-only figure')
        print()
    for w in warnings:
        print(f'> **Warning**: {w}.\n')
    for name, res in list(meta.items()) + list(all_legs):
        for w in pkg_of(res).get('warnings') or []:
            kind = 'metadata only' if pkg_of(res).get('metadata_only') else 'installs'
            print(f'> **Warning** ({name}, {kind}): {w}.\n')
    if cold:
        print(f'Cold ({cold.get("shape", "?")}{", from a lockfile" if cold.get("lockfile") else ""}, '
              f'{cold_installers(cold)}): {cold.get("installs", 0)} installs, {cold.get("failed", 0)} failed, install p50 '
              f'{ms(cold.get("install_p50_seconds", 0))}, p95 {ms(cold.get("install_p95_seconds", 0))}; '
              f'{pkg_cold_verdict(cold)}.\n')


def print_pkg_cold(run, cold):
    print(f'## Cold round {cold.get("round", "?")}, {cold.get("shape", "?")}\n')
    print(f'- {cold_installers(cold)}, {cold.get("packages", "?")} packages of profile `{cold.get("profile", "?")}` '
          f'({cold.get("copies", "?")} cop(ies)), against `{cold.get("mirror", "?")}` (prefix `{cold.get("prefix", "?")}`)'
          f'{"; the clients asked for the files only, as with a lockfile" if cold.get("lockfile") else ""}\n')
    print('| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |')
    print('|---:|---:|---:|---:|---:|---:|---:|---:|')
    print(f'| {cold.get("installs", 0)} | {cold.get("failed", 0)} | {ms(cold.get("install_p50_seconds", 0))} | '
          f'{ms(cold.get("install_p95_seconds", 0))} | {ms(cold.get("install_max_seconds", 0))} | '
          f'{cold.get("seconds", 0):.1f} s | {human(cold.get("client_bytes", 0))} '
          f'({gbit(cold.get("client_bytes_per_second", 0)):.2f} Gbit/s) | {human(cold.get("upstream_bytes", 0))} '
          f'({gbit(cold.get("upstream_bytes_per_second", 0)):.2f} Gbit/s) |')
    print()
    per_path = cold.get('fetches_per_path') or {}
    dist = ', '.join(f'{k} GET(s) × {v} paths' for k, v in sorted(per_path.items(), key=lambda kv: int(kv[0])))
    print(f'Upstream fetches per path ({cold.get("paths", 0)} paths): {dist or "none"} — '
          f'{pkg_cold_verdict(cold)}; the upstream answered {cold.get("heads", 0)} HEADs on the round\'s paths.\n')
    over = cold.get('over_fetched') or []
    if over:
        print('**Deduplication failure**: these paths were answered more than one GET.\n')
        print('| path | GETs |')
        print('|---|---:|')
        for o in over:
            print(f'| `{o["path"]}` | {o["gets"]} |')
        print()
    missing, unexpected = cold.get('missing') or [], cold.get('unexpected') or []
    if (missing and len(missing) < cold.get('paths', 0)) or unexpected:
        if missing:
            print('Round paths never fetched: ' + ', '.join(f'`{p}`' for p in missing[:20])
                  + (f' and {len(missing) - 20} more' if len(missing) > 20 else '') + '\n')
        if unexpected:
            print('Upstream requests outside the round: ' + ', '.join(f'`{o["path"]}` × {o["gets"]}' for o in unexpected[:20])
                  + (f' and {len(unexpected) - 20} more' if len(unexpected) > 20 else '') + '\n')
    for w in cold.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    for sample in (cold.get('error_samples') or [])[:5]:
        print(f'- error: `{sample}`')
    if cold.get('error_samples'):
        print()
    before = parse_prom(os.path.join(run, 'metrics-cold-before.prom'))
    after = parse_prom(os.path.join(run, 'metrics-cold-after.prom'))
    if after:
        d = delta(before, after)
        print('The mirror\'s own counters over the phase (spec §11.4):\n')
        print(f'- client requests by result: {counts(by_label(d, "kissmirror_client_requests_total", "result"))}')
        print(f'- upstream requests by class: {counts(by_label(d, "kissmirror_upstream_requests_total", "code_class"))}')
        up = sum(by_label(d, 'kissmirror_upstream_bytes_total', 'upstream').values())
        print(f'- upstream bytes: {human(up)}; readers that joined a download in flight: '
              f'{int(sum(by_label(d, "kissmirror_download_readers_coalesced_total", "repo").values()))}')
        print()
    net = sar_summary(os.path.join(run, 'sar-cold.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    print_cpu(run, 'cold')


def print_pkg_run(run, env, name, res):
    """One run of a leg: its rows, its figure, its packages and its warnings."""
    p = pkg_of(res)
    metadata_only = p.get('metadata_only')
    kind = 'the installs\' metadata only' if metadata_only else 'whole installs'
    print(f'### {kind.capitalize()}\n')
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}` (prefix `{p.get("prefix", "?")}`), '
          f'{p.get("packages", "?")} warm packages of profile `{p.get("profile", "?")}`')
    statement = (p.get('render_cache') or {}).get('text')
    if statement:
        print(f'- {statement}')
    print()
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    classes = ('metadata',) if metadata_only else ('metadata', 'file')
    for cls in classes:
        c = res['classes'].get(cls)
        if c:
            row(cls, c)
    if not metadata_only:
        row('**total**', res['total'])
    print()
    tag = f'{name}-metadata' if metadata_only else name
    if metadata_only:
        ceiling = metadata_ceiling(env, res)
        allows = f'; the link allows {ceiling:.0f}' if ceiling else ''
        cpu = cpu_per_1000(run, tag, res)
        cpu_text = f'; {cpu:.2f} server CPU-seconds per 1000 metadata requests' if cpu is not None else ''
        print(f'**{p.get("metadata_requests_per_second", 0):.0f} metadata requests/s** (p99 '
              f'{ms(p.get("metadata_p99_seconds", 0))}), with no file on the link{allows}{cpu_text}\n')
    else:
        ceiling = install_ceiling(env, res)
        allows = f'; the link allows {ceiling:.1f}' if ceiling else ''
        cpu = cpu_per_install(run, tag, res)
        cpu_text = f'; {cpu:.4f} server CPU-seconds per install' if cpu is not None else ''
        print(f'**{p.get("installs_per_second", 0):.1f} installs/s** ({p.get("installs", 0)}){allows}, '
              f'{gbit(p.get("file_bytes_per_second", 0)):.2f} Gbit/s of files; their metadata '
              f'{p.get("metadata_requests_per_second", 0):.0f} requests/s{cpu_text}\n')
    rows, head = p.get('per_package') or [], 'package'
    if p.get('per_profile'):
        rows, head = p['per_profile'], 'profile entry (every copy)'
    if rows:
        print(f'| {head} | installs | mean | p95 | bytes |')
        print('|---|---:|---:|---:|---:|')
        for pk in rows:
            copies = f' × {pk["copies"]}' if pk.get('copies', 0) > 1 else ''
            print(f'| `{pk["package"]}`{copies} | {pk["installs"]} | {ms(pk["mean_seconds"])} | {ms(pk["p95_seconds"])} | '
                  f'{human(pk["bytes"])} |')
        print()
    for w in p.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    cut = res['total'].get('cut', 0)
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()


def print_pkg_leg(run, env, name, meta, res):
    print(f'## Leg {name}\n')
    row_text = pkg_of(res or meta).get('metadata_row') or 'every request for a package\'s metadata'
    if meta:
        print_pkg_run(run, env, name, meta)
        print_server_side(run, f'{name}-metadata', meta)
    if res:
        print_pkg_run(run, env, name, res)
        print_server_side(run, name, res)
    print(PKG_MEANING.format(row=row_text))


def main_pkg(run, env, seed, all_legs):
    cold = load_json(run, 'results-cold.json')
    meta = metadata_legs(run)
    fmt = pkg_format(env, all_legs + list(meta.items()), cold)
    print_pkg_header(run, env, seed, cold, fmt)
    cold_lost = env.get('cold_failed') == '1' and not cold
    if not all_legs and not meta and not cold and not cold_lost:
        print('No phase produced results: the run failed before the measurement.')
        return
    print_pkg_summary(run, env, all_legs, meta, cold)
    if cold:
        print_pkg_cold(run, cold)
    elif cold_lost:
        print_cold_lost(run)
    installs = dict(all_legs)
    for name in ('http', 'https'):
        if name in meta or name in installs:
            print_pkg_leg(run, env, name, meta.get(name), installs.get(name))
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0).\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


def main():
    run = sys.argv[1]
    env = load_env(run)
    seed = load_json(run, 'seed.json')
    all_legs = legs(run)
    # Before oci: a package format's run has a results-cold.json too.
    if is_pkg(run, env, all_legs):
        main_pkg(run, env, seed, all_legs)
        return
    if is_oci(run, env, all_legs):
        main_oci(run, env, seed, all_legs)
        return
    print_header(run, env, seed)
    if not all_legs:
        print('No leg produced results: the run failed before the measurement.')
        return
    print_summary(env, all_legs)
    for name, res in all_legs:
        print_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0). Spec §13.2 item 10 asks for that figure to be '
              'measured and published, so a recorded result should have it.\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


if __name__ == '__main__':
    main()
````

`bench/scaleway/run.sh`:

```bash
#!/usr/bin/env bash
# KissMirror Scaleway benchmark: one server, one load-generating client.
#
#   bench/scaleway/run.sh build      cross-compile kissmirror and loadgen for linux/amd64
#   bench/scaleway/run.sh up         terraform apply (asks; YES=1 skips the prompt)
#   bench/scaleway/run.sh provision  mount the volume, push the binaries, write the config and the
#                                    self-signed certificate, start the service, wait for /_health
#   bench/scaleway/run.sh seed       generate the tree on the client and fill the mirror's cache through it
#   bench/scaleway/run.sh bench      the measurement: plain HTTP, then HTTPS (HTTPS=0 skips the second leg);
#                                    SCENARIO=oci (or a package format) first storms a cold round on the
#                                    HTTP listener
#   bench/scaleway/run.sh report     out/run-<ts>/results.md from the captured data (RECORD=1 also
#                                    writes bench/results/<version>-<date>.md, -<scenario>.md for oci and the
#                                    package formats, from the run's own run.env, suffixed -2, -3, … rather
#                                    than overwriting)
#   bench/scaleway/run.sh all        build up provision seed bench report
#   bench/scaleway/run.sh down       terraform destroy (asks; YES=1 skips the prompt)
#
# Tunables (environment): YES=1 (no terraform prompt), HTTPS=0 (skip the TLS leg),
# RECORD=1 (write bench/results/<version>-<date>.md), CLIENTS (200), DURATION (60s),
# SMALL (10000), SMALL_SIZE (4KiB), LARGE (8), LARGE_SIZE (512MiB), MIX (90:10),
# SEED (1), CONCURRENCY (32, the fill's parallelism).
#
# SCENARIO=oci (bench OCI spec §6) benches container images instead of files:
# the server's bench repo is an oci repo and the default OCI repo, the client
# generates images shaped by PROFILE (profiles/oci.json, about 3.9 GB a set,
# built into loadgen) and seeds COPIES (1) copies of them; `bench` pull-storms a
# fresh cold round (ROUND: by default the next one the client's tree has not
# had, so a second `bench` on the same machines is cold again) with
# COLD_CLIENTS (20) clients in COLD_SHAPE (storm, or spread), then measures warm
# pulls on each leg with CLIENTS (50 for oci) and DURATION (600s for oci).
# SMALL, LARGE and MIX do not apply. Each cold round adds about 3.9 GB on both
# machines. SCENARIO must be the same for `provision` (which writes the
# server's configuration) and for `seed` and `bench`.
#
# SCENARIO=npm, pypi or apt (bench packages spec §7) benches a package format:
# the server's bench repo is the format's own, named for it, as `loadgen
# repo-config` writes it (build makes a loadgen for this machine for that);
# the client generates PROFILE (profiles/<format>.json, built into loadgen)
# for the WORKING_SET (fit: one copy; overflow: enough copies for twice the
# format's render cache) and installs every package through the mirror;
# `bench` install-storms a fresh cold round with COLD_CLIENTS (20) in
# COLD_SHAPE, then measures each leg twice with CLIENTS (50), DURATION (300s)
# each: the installs' metadata only (--metadata-only: the headline, metadata
# requests/s, which whole installs bound by the link), then whole installs
# (installs/s and the file throughput); a leg is twice DURATION. The profile
# and the working set are the seed's, read from the client's seed report:
# PROFILE or WORKING_SET given to `bench` must name the same, or it stops. A
# RECORD of it is bench/results/<version>-<date>-<format>.md, with -overflow
# appended for WORKING_SET=overflow. The README says what disk each profile
# and working set takes on both machines. On the cloud the metadata figure is
# link-bound too: compare the server's CPU-seconds per 1000 metadata requests
# (sar -u is captured for every measured run, of every scenario).
#
# The client's tree is /root/bench/tree-<scenario> and its seed report
# /root/bench/seed-<scenario>.json, so two scenarios seeded on the same
# machines never overwrite each other's; each still needs its own provision.
#
# The three ports are not tunables: they are constants here and in variables.tf,
# which the security groups come from, and have to agree.
#
# MIX is a share of the CLIENTS, not of the requests: 90:10 with 200 clients is
# 180 clients looping on 4 KiB files and 20 on 512 MiB files, for the whole run.
# The small figure is then metadata service under load (requests/s and latency)
# and the large one is the link.
#
# Nothing is destroyed unless `down` is run: `all` leaves both machines up, which is
# what the README's "keep the VMs" section is about — and every failure path after
# `up` says so, because at EUR 2.60/hour the silence is the expensive part.
#
# Credentials: SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID are read from
# the repository's .env (only the SCW_ lines are sourced) and never printed.
#
# -E so that the ERR trap `all` installs is inherited by the functions it calls;
# nothing else sets one.
set -Eeuo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
OUT="$HERE/out"
mkdir -p "$OUT"

# Tunables.
SCENARIO="${SCENARIO:-raw}"
# oci's own defaults: its heaviest image is a 1.4 GB pull with a 1.37 GB layer
# on one connection. With 200 clients × 3 connections sharing a 10 GbE link
# no such pull finishes in 60 s, and the whole pulls and the blob latencies
# would describe the small images only; 50 clients for 600 s let the heavy
# image complete pulls on every leg. The headline, pull-equivalents/s, does
# not depend on either. The length also keeps the transfers the deadline cuts
# (about half a heavy layer per client, some 26 GB in all) under a tenth of
# what a leg carries down to about 3.5 Gbit/s, where loadgen's cut-bytes
# warning starts (a TLS-bound HTTPS leg below that still warns, and rightly).
# The package formats (bench packages spec §7): 50 clients for 300 s, twice a
# leg. The headline, metadata requests/s, is a rate from the metadata-only
# run; the installs' heaviest file is pypi's torch wheel (555 MB), which a
# client's share of the link completes many times in 300 s, and loadgen's
# cut-bytes warning says when the window cut too much of it.
PKG=""
case "$SCENARIO" in
  npm | pypi | apt) PKG="$SCENARIO" ;;
esac
if [ "$SCENARIO" = oci ]; then
  CLIENTS="${CLIENTS:-50}"
  DURATION="${DURATION:-600s}"
elif [ -n "$PKG" ]; then
  CLIENTS="${CLIENTS:-50}"
  DURATION="${DURATION:-300s}"
else
  CLIENTS="${CLIENTS:-200}"
  DURATION="${DURATION:-60s}"
fi
SMALL="${SMALL:-10000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-8}"
LARGE_SIZE="${LARGE_SIZE:-512MiB}"
MIX="${MIX:-90:10}"
SEED="${SEED:-1}"
CONCURRENCY="${CONCURRENCY:-32}"
HTTPS="${HTTPS:-1}"
RECORD="${RECORD:-0}"
# Whether PROFILE and WORKING_SET were given, before the defaults: `bench`
# takes a package format's from the seed and stops on a contradiction.
PROFILE_GIVEN="${PROFILE:+1}"
WORKING_SET_GIVEN="${WORKING_SET:+1}"
if [ -n "$PKG" ]; then PROFILE="${PROFILE:-profiles/$SCENARIO.json}"; else PROFILE="${PROFILE:-profiles/oci.json}"; fi
COPIES="${COPIES:-1}"
WORKING_SET="${WORKING_SET:-fit}"
# The client's tree and seed report, per scenario.
TREE="/root/bench/tree-$SCENARIO"
SEED_JSON="/root/bench/seed-$SCENARIO.json"
ROUND="${ROUND:-}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"
COLD_SHAPE="${COLD_SHAPE:-storm}"

# Ports: the same values as variables.tf, which is where the security groups and
# the Terraform side of the listeners come from. Constants on purpose, not
# tunables — an override here would open one port and listen on another. Change
# them in variables.tf and here together.
HTTP_PORT=8080
HTTPS_PORT=8443
SEED_PORT=9080

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$OUT/known_hosts" -o ConnectTimeout=10 -o ServerAliveInterval=30)

log() { printf '\033[1;34m[%s]\033[0m %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

# warn_running names the machines `up` created and how to destroy them. `all`
# creates them in step 2 of 5 and nothing after that destroys anything — a
# failing provision, seed or bench under `make bench-cloud` stops make before
# its `down` line, deliberately, so that the evidence survives. The one thing
# that must not happen is ending there in silence. Printed once. hosts.env is
# written only after a successful apply, so an apply that failed part-way (a
# quota refusal after the first instance) is recognised by the state file
# Terraform wrote for what it did create.
WARNED=0
warn_running() {
  [ "$WARNED" = 0 ] || return 0
  if ! [ -f "$OUT/hosts.env" ] && ! grep -qs '"scaleway_instance_server"' "$HERE/terraform.tfstate"; then return 0; fi
  WARNED=1
  printf 'machines may still be running: %s down destroys them\n' "$0" >&2
}

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; warn_running; exit 1; }

case "$SCENARIO" in
  raw | oci | npm | pypi | apt) ;;
  *) die "SCENARIO=$SCENARIO: the scenarios are raw, oci, npm, pypi and apt" ;;
esac

load_env() {
  [ -f "$ROOT/.env" ] || die "no $ROOT/.env with SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID"
  # Only the SCW_ lines: the file holds other things, and none of them belong
  # in this process's environment.
  #
  # The value is taken verbatim, quotes included: SCW_SECRET_KEY="abc" exports
  # the four characters "abc" with the quotes, and the API then refuses the
  # credential with a message about the key, not about the quoting. Write the
  # .env lines unquoted (as KISS3's does).
  while IFS='=' read -r k v; do export "$k=$v"; done < <(grep -E '^SCW_(ACCESS_KEY|SECRET_KEY|DEFAULT_ORGANIZATION_ID|DEFAULT_PROJECT_ID)=' "$ROOT/.env")
  : "${SCW_ACCESS_KEY:?}" "${SCW_SECRET_KEY:?}" "${SCW_DEFAULT_PROJECT_ID:?}"
}

tf() { terraform -chdir="$HERE" "$@"; }

# tf_init is quiet, but its output is kept rather than dropped: a failure here
# is usually a provider that could not be downloaded or a lock file that does
# not match, and "terraform init failed" with no reason is a bad half-hour.
# Both `up` and `down` run it — `terraform destroy` refuses to run without it
# after a .terraform/ wipe, on the path whose whole purpose is to stop the bill.
tf_init() {
  if ! tf init -input=false > "$OUT/init.log" 2>&1; then
    cat "$OUT/init.log" >&2
    die "terraform init failed (the output above is also in $OUT/init.log)"
  fi
}

hosts() {
  [ -f "$OUT/hosts.env" ] || die "no $OUT/hosts.env: run '$0 up' first"
  # shellcheck disable=SC1091
  . "$OUT/hosts.env"
  : "${SERVER_IP:?}" "${CLIENT_IP:?}"
}

# rssh runs a command on a machine. The command is expanded by the remote
# shell, not this one (shellcheck's SC2029): that is what every caller wants —
# $(cat /root/sar.pid) below must be read on the instance.
# shellcheck disable=SC2029
rssh() { # rssh <ip> <command...>
  local ip="$1"; shift
  ssh "${SSH_OPTS[@]}" "root@$ip" "$@"
}

rscp() { scp "${SSH_OPTS[@]}" "$@"; }

wait_ssh() { # wait_ssh <ip>
  local ip="$1"
  for _ in $(seq 1 60); do
    if rssh "$ip" true 2>/dev/null; then return 0; fi
    sleep 5
  done
  die "ssh to $ip never came up"
}

wait_cloud_init() { # wait_cloud_init <ip>
  rssh "$1" 'cloud-init status --wait >/dev/null 2>&1 || true; cloud-init status || true'
}

# mount_volume <ip> <mountpoint> <label>: format the first blank disk and mount
# it, or find the one an earlier provision labelled and mount that. Idempotent,
# so that a re-provision of a live bench keeps the store it already filled.
mount_volume() {
  local ip="$1" mp="$2" label="$3"
  rssh "$ip" bash -s -- "$mp" "$label" <<'REMOTE'
set -euo pipefail
mp="$1"; label="$2"
if mountpoint -q "$mp"; then echo "$mp already mounted"; df -h "$mp"; exit 0; fi
if dev=$(blkid -L "$label" 2>/dev/null) && [ -n "$dev" ]; then
  mkdir -p "$mp"
  grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
  mount "$mp"; df -h "$mp"; exit 0
fi
dev=""
for d in $(lsblk -dn -o NAME,TYPE | awk '$2=="disk"{print $1}'); do
  if [ "$(lsblk -n "/dev/$d" | wc -l)" = 1 ] && [ -z "$(lsblk -dn -o FSTYPE "/dev/$d")" ]; then dev="/dev/$d"; break; fi
done
[ -n "$dev" ] || { lsblk; echo "no blank disk found for $mp" >&2; exit 1; }
mkfs.ext4 -q -L "$label" "$dev"
mkdir -p "$mp"
grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
mount "$mp"
df -h "$mp"
REMOTE
}

version() { (cd "$ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev); }

cmd_build() {
  log "cross-compiling kissmirror and loadgen for linux/amd64"
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
    -ldflags "-X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(version)" \
    -o "$OUT/kissmirror-linux-amd64" ./cmd/kissmirror)
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$OUT/loadgen-linux-amd64" ./test/bench/loadgen)
  build_host_loadgen
  ls -la "$OUT/kissmirror-linux-amd64" "$OUT/loadgen-linux-amd64" "$OUT/loadgen"
}

# build_host_loadgen: a loadgen for this machine, which server_config asks
# for a package format's bench repo (loadgen repo-config).
build_host_loadgen() {
  (cd "$ROOT" && CGO_ENABLED=0 go build -o "$OUT/loadgen" ./test/bench/loadgen)
}

cmd_up() {
  load_env
  local key="${TF_VAR_ssh_public_key_path:-$HOME/.ssh/id_ed25519.pub}"
  [ -f "$key" ] || die "no SSH public key at $key (set TF_VAR_ssh_public_key_path)"
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf apply -input=false -auto-approve; else tf apply -input=false; fi
  {
    echo "SERVER_IP=$(tf output -raw server_ip)"
    echo "CLIENT_IP=$(tf output -raw client_ip)"
    echo "MIRROR_URL=$(tf output -raw mirror_url)"
    echo "SERVER_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["server"])')"
    echo "CLIENT_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["client"])')"
  } > "$OUT/hosts.env"
  cat "$OUT/hosts.env"
}

# server_config <leg>: the configuration the server runs with. The bench repo's
# upstream is the load generator's seed tree on the client, with a ttl of a
# year: the seed server is gone by the time the measurement starts, and a
# revalidation in the middle of a run would measure the upstream. The demo
# set, pypi and docker, is listed beside it, as an instance with no repos: of
# its own would have it: the bench instance is the instance users would run,
# not a stripped one.
#
# SCENARIO=oci: the bench repo is an oci repo whose upstream is the load
# generator's registry, and the default OCI repo in place of the built-in
# docker repo (still listed, as the demo set has it), so that the clients pull
# /v2/warm/... as dockerd's registry-mirrors does.
#
# SCENARIO=npm, pypi or apt: the bench repo is the format's own, named for
# it, as loadgen writes it (repo-config --entry), listed with the demo set;
# its upstream is the load generator's server for the format. For pypi the
# bench repo takes the demo set's pypi entry's place.
server_config() {
  local leg="$1" listen tls=""
  if [ "$leg" = https ]; then
    listen="0.0.0.0:$HTTPS_PORT"
    tls=$'tls:\n  cert: "/etc/kissmirror/tls.crt"\n  key: "/etc/kissmirror/tls.key"'
  else
    listen="0.0.0.0:$HTTP_PORT"
  fi
  cat <<CFG
# Generated by bench/scaleway/run.sh ($leg leg). Do not edit on the instance:
# the next provision overwrites it.
listen: "$listen"
data: "/var/lib/kissmirror"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 0s
log: { level: info, format: json }
$tls
CFG
  if [ "$SCENARIO" = oci ]; then
    cat <<CFG
oci: { default_repo: bench }
repos:
  pypi:
  docker:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: "http://$CLIENT_IP:$SEED_PORT"
        ttl: 8760h
CFG
    return
  fi
  if [ -n "$PKG" ]; then
    echo "repos:"
    if [ "$PKG" != pypi ]; then echo "  pypi:"; fi
    echo "  docker:"
    "$OUT/loadgen" repo-config --entry --format "$PKG" --upstream "http://$CLIENT_IP:$SEED_PORT/"
    return
  fi
  cat <<CFG
repos:
  pypi:
  docker:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://$CLIENT_IP:$SEED_PORT/"
        ttl: 8760h
CFG
}

cmd_provision() {
  hosts
  [ -x "$OUT/kissmirror-linux-amd64" ] || cmd_build
  # A package format's server_config needs the host loadgen; an out/ built
  # before it existed gets that one alone, never a new server binary.
  if [ -n "$PKG" ] && ! [ -x "$OUT/loadgen" ]; then build_host_loadgen; fi

  log "server $SERVER_IP: waiting for ssh and cloud-init"
  wait_ssh "$SERVER_IP"; wait_cloud_init "$SERVER_IP"
  mount_volume "$SERVER_IP" /var/lib/kissmirror kissmirrordata

  log "server: installing the binary, the configurations and a self-signed certificate"
  rscp "$OUT/kissmirror-linux-amd64" "root@$SERVER_IP:/usr/local/bin/kissmirror.new"
  server_config http  | rssh "$SERVER_IP" "cat > /etc/kissmirror/http.yaml"
  server_config https | rssh "$SERVER_IP" "cat > /etc/kissmirror/https.yaml"
  rssh "$SERVER_IP" bash -s -- "$SERVER_IP" <<'REMOTE'
set -euo pipefail
ip="$1"
mv /usr/local/bin/kissmirror.new /usr/local/bin/kissmirror && chmod 755 /usr/local/bin/kissmirror
chown -R kissmirror:kissmirror /var/lib/kissmirror
# A self-signed ECDSA certificate for the TLS leg. P-256 keeps the handshake
# cheap, so that what the HTTPS figure shows is the cost of encrypting the
# bytes (AES-GCM in user space, HA design §8) and not of the key exchange.
if [ ! -s /etc/kissmirror/tls.crt ]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
    -subj "/CN=$ip" -addext "subjectAltName=IP:$ip" \
    -keyout /etc/kissmirror/tls.key -out /etc/kissmirror/tls.crt >/dev/null 2>&1
fi
chown kissmirror:kissmirror /etc/kissmirror/tls.key /etc/kissmirror/tls.crt
chmod 600 /etc/kissmirror/tls.key
cp /etc/kissmirror/http.yaml /etc/kissmirror/kissmirror.yaml
systemctl daemon-reload
systemctl enable --now kissmirror
kissmirror version || true
REMOTE
  wait_health http
  log "server: healthy on port $HTTP_PORT"

  log "client $CLIENT_IP: waiting for ssh and cloud-init"
  wait_ssh "$CLIENT_IP"; wait_cloud_init "$CLIENT_IP"
  rscp "$OUT/loadgen-linux-amd64" "root@$CLIENT_IP:/usr/local/bin/loadgen"
  # `| head` would leave the pipeline on a SIGPIPE under `set -o pipefail`, so
  # the check is an exit status, not a few lines of usage.
  rssh "$CLIENT_IP" 'chmod 755 /usr/local/bin/loadgen; mkdir -p /root/bench; loadgen help >/dev/null && echo "loadgen installed"'
  if [ "$SCENARIO" = oci ]; then
    log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT (oci repo bench, the default), registry will be served on $CLIENT_IP:$SEED_PORT"
  elif [ -n "$PKG" ]; then
    log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT/$PKG/, the $PKG upstream will be served on $CLIENT_IP:$SEED_PORT"
  else
    log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT/bench/, seed tree will be served on $CLIENT_IP:$SEED_PORT"
  fi
}

# leg_url <leg>: the mirror's base URL for a leg, as the client reaches it.
leg_url() {
  if [ "$1" = https ]; then echo "https://$SERVER_IP:$HTTPS_PORT"; else echo "http://$SERVER_IP:$HTTP_PORT"; fi
}

# local_url <leg>: the same listener as seen from the server itself, which is
# how /_metrics and /_health are read without going through the public port.
local_url() {
  if [ "$1" = https ]; then echo "https://127.0.0.1:$HTTPS_PORT"; else echo "http://127.0.0.1:$HTTP_PORT"; fi
}

wait_health() { # wait_health <leg>
  local leg="$1" url
  url="$(local_url "$leg")/_health"
  for _ in $(seq 1 60); do
    if rssh "$SERVER_IP" "curl -fsSk '$url' >/dev/null 2>&1"; then return 0; fi
    sleep 1
  done
  die "the server's $url never answered 200"
}

# switch_leg <leg>: point the service at that leg's configuration and wait for
# it. The store is the same directory, so the cache the seed filled survives the
# restart and the TLS leg measures the same hits as the plain one.
switch_leg() {
  local leg="$1"
  log "server: switching to the $leg listener"
  rssh "$SERVER_IP" "cp /etc/kissmirror/$leg.yaml /etc/kissmirror/kissmirror.yaml && systemctl restart kissmirror"
  wait_health "$leg"
}

cmd_seed() {
  hosts
  if [ "$SCENARIO" = oci ]; then
    seed_oci
    return
  fi
  if [ -n "$PKG" ]; then
    seed_pkg
    return
  fi
  log "client: generating $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the mirror's cache"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$SMALL" "$SMALL_SIZE" "$LARGE" "$LARGE_SIZE" "$SEED" "$CONCURRENCY" "$TREE" "$SEED_JSON" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed \
  --tree "${10}" \
  --listen ":$1" \
  --mirror "http://$2:$3/bench/" \
  --small "$4" --small-size "$5" --large "$6" --large-size "$7" \
  --seed "$8" --concurrency "$9" \
  --out "${11}"
df -h /
REMOTE
  log "seeded"
}

# seed_oci: SCENARIO=oci's seed. The profile is read from the client's
# /root/bench when it is there and from the copy built into loadgen otherwise,
# so a PROFILE of the repository (profiles/oci.json) needs no copying.
seed_oci() {
  log "client: generating $COPIES cop(ies) of $PROFILE, then pulling every image through the mirror"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$PROFILE" "$COPIES" "$SEED" "$CONCURRENCY" "$TREE" "$SEED_JSON" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed --format oci \
  --tree "$8" \
  --listen ":$1" \
  --mirror "http://$2:$3" \
  --profile "$4" --copies "$5" \
  --seed "$6" --concurrency "$7" \
  --out "$9"
df -h /
REMOTE
  log "seeded"
}

# seed_pkg: a package format's seed, the WORKING_SET's copies of PROFILE
# (read as seed_oci reads it).
seed_pkg() {
  log "client: generating the $WORKING_SET working set of $PROFILE, then installing every package through the mirror"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$PROFILE" "$WORKING_SET" "$SEED" "$CONCURRENCY" "$TREE" "$SEED_JSON" "$PKG" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed --format "${10}" \
  --tree "$8" \
  --listen ":$1" \
  --mirror "http://$2:$3" \
  --profile "$4" --working-set "$5" \
  --seed "$6" --concurrency "$7" \
  --out "$9"
df -h /
REMOTE
  log "seeded"
}

# capture_start <leg>: sar (network) and iostat (the store's volume) on the
# server for the whole leg, so that a figure that fell short can be read
# against the link and the disk.
#
# The server's CPU too (sar -u): a figure the link bounds says nothing of
# the work behind it, and CPU per request does (review 2 I1).
capture_start() {
  local leg="$1"
  rssh "$SERVER_IP" "nohup sar -n DEV 5 > /root/sar-$leg.log 2>&1 & echo \$! > /root/sar.pid; nohup iostat -dxm 10 > /root/iostat-$leg.log 2>&1 & echo \$! > /root/iostat.pid; nohup env LC_ALL=C sar -u 5 > /root/cpu-$leg.log 2>&1 & echo \$! > /root/cpu.pid" >/dev/null
}

capture_stop() { # capture_stop <dir> <leg>
  local dir="$1" leg="$2"
  # Single quotes on purpose: the pid files are read on the instance.
  # shellcheck disable=SC2016
  rssh "$SERVER_IP" 'kill "$(cat /root/sar.pid)" 2>/dev/null || true; kill "$(cat /root/iostat.pid)" 2>/dev/null || true; kill "$(cat /root/cpu.pid)" 2>/dev/null || true' || true
  rscp "root@$SERVER_IP:/root/sar-$leg.log" "$dir/sar-$leg.log" 2>/dev/null || true
  rscp "root@$SERVER_IP:/root/iostat-$leg.log" "$dir/iostat-$leg.log" 2>/dev/null || true
  rscp "root@$SERVER_IP:/root/cpu-$leg.log" "$dir/cpu-$leg.log" 2>/dev/null || true
}

snapshot_metrics() { # snapshot_metrics <dir> <leg>[-<run>] <before|after>
  local dir="$1" leg="$2" when="$3" url
  # The listener is the leg's: http-metadata is read on http, https-metadata
  # on https.
  url="$(local_url "${leg%%-*}")/_metrics"
  rssh "$SERVER_IP" "curl -sSk '$url'" > "$dir/metrics-$leg-$when.prom" || true
}

# capture_status <dir>: /status from the admin listener. It is a live snapshot —
# downloads in flight, breaker state, the last upstream error — so it is read
# while the process that served the last leg is still running. Taken after the
# restart back to HTTP it would describe a process that has served nothing,
# losing exactly the upstream evidence it is there for.
capture_status() {
  rssh "$SERVER_IP" 'curl -sS http://127.0.0.1:8081/status 2>/dev/null || true' > "$1/status-after.json" || true
}

# leg <dir> <leg>: one measurement. The load generator scrapes /_metrics itself
# around the run and puts the deltas in its JSON; the .prom files captured here
# are the whole documents, which is what the store and upstream figures of the
# report come from.
leg() {
  local dir="$1" name="$2" insecure="" url
  url="$(leg_url "$name")/bench/"
  if [ "$SCENARIO" = oci ] || [ -n "$PKG" ]; then url="$(leg_url "$name")"; fi
  if [ "$name" = https ]; then insecure="--insecure"; fi
  if [ -n "$PKG" ]; then
    # Two runs, each with its own window of the mirror's counters and its
    # own sar, iostat and CPU capture: the installs' metadata only, then
    # whole installs.
    log "leg $name: $CLIENTS clients, $DURATION, the installs' metadata only, against $url"
    pkg_run "$dir" "$name-metadata" "$url" "--metadata-only --label $name $insecure"
    log "leg $name: $CLIENTS clients, $DURATION, warm $PKG installs against $url"
    pkg_run "$dir" "$name" "$url" "--label $name $insecure"
    return
  fi
  snapshot_metrics "$dir" "$name" before
  capture_start "$name"
  # A failing loadgen (or a broken ssh) ends the script under `set -e` and
  # `pipefail`, and sar and iostat would then keep running on the server for
  # the rest of the day. The trap stops them whatever happens; the normal path
  # clears it and stops them itself.
  # shellcheck disable=SC2064  # expanded now on purpose: the trap names this leg
  trap "capture_stop '$dir' '$name'" EXIT
  if [ "$SCENARIO" = oci ]; then
    log "leg $name: $CLIENTS clients, $DURATION, warm image pulls against $url"
    # shellcheck disable=SC2086
    # The results file is removed first, so that a run that fails before it
    # writes one never leaves the previous run's to be copied.
    rssh "$CLIENT_IP" "cd /root/bench && rm -f /root/bench/results-$name.json && loadgen run --format oci --tree '$TREE' --mirror '$url' \
      --clients $CLIENTS --duration $DURATION --label $name $insecure \
      --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  else
    log "leg $name: $CLIENTS clients, $DURATION, mix $MIX (by client) against $url"
    # shellcheck disable=SC2086
    rssh "$CLIENT_IP" "cd /root/bench && loadgen run --tree '$TREE' --mirror '$url' \
      --clients $CLIENTS --duration $DURATION --mix '$MIX' --label $name $insecure \
      --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  fi
  trap - EXIT
  capture_stop "$dir" "$name"
  snapshot_metrics "$dir" "$name" after
  rscp "root@$CLIENT_IP:/root/bench/results-$name.json" "$dir/results-$name.json"
}

# pkg_run <dir> <tag> <url> <flags>: one warm run of a package format, as
# results-<tag>.json, <tag>.log, and its own metrics, sar, iostat and CPU
# files.
pkg_run() {
  local dir="$1" tag="$2" url="$3" flags="$4"
  snapshot_metrics "$dir" "$tag" before
  capture_start "$tag"
  # shellcheck disable=SC2064  # expanded now on purpose: the trap names this run
  trap "capture_stop '$dir' '$tag'" EXIT
  # shellcheck disable=SC2086
  # The results file is removed first, as for oci.
  rssh "$CLIENT_IP" "cd /root/bench && rm -f /root/bench/results-$tag.json && loadgen run --format $PKG \
    --tree '$TREE' --mirror '$url' --clients $CLIENTS --duration $DURATION $flags \
    --out /root/bench/results-$tag.json" | tee "$dir/$tag.log"
  trap - EXIT
  capture_stop "$dir" "$tag"
  snapshot_metrics "$dir" "$tag" after
  rscp "root@$CLIENT_IP:/root/bench/results-$tag.json" "$dir/results-$tag.json"
}

# cold_leg <dir>: SCENARIO=oci's cold phase, and a package format's, on the
# plain HTTP listener. The client serves the registry (or the format's
# upstream) for as long as the storm lasts. A deduplication
# failure (a blob or path fetched from the upstream twice) or a failed client makes
# loadgen exit 1; that is a result, not a broken run, so it is recorded, the
# warm legs still run, and `bench` fails after the report instead of before it.
COLD_FAILED=0
cold_leg() {
  local dir="$1" url
  url="$(leg_url http)"
  snapshot_metrics "$dir" cold before
  capture_start cold
  # shellcheck disable=SC2064  # expanded now on purpose, as in leg
  trap "capture_stop '$dir' cold" EXIT
  local round="" format=""
  if [ -n "$ROUND" ]; then round="--round $ROUND"; fi
  if [ -n "$PKG" ]; then format="--format $PKG"; fi
  log "cold: round ${ROUND:-next of the tree}, $COLD_CLIENTS clients, $COLD_SHAPE, against $url"
  # The results file is removed first: the copy below tolerates its absence,
  # and a cold phase that failed before writing it must not leave the last
  # run's figures to be reported as this one's.
  # shellcheck disable=SC2086
  if ! rssh "$CLIENT_IP" "cd /root/bench && rm -f /root/bench/results-cold.json && loadgen cold $format --tree '$TREE' --listen ':$SEED_PORT' \
    --mirror '$url' --profile '$PROFILE' --seed $SEED $round --clients $COLD_CLIENTS \
    --shape $COLD_SHAPE --label http --out /root/bench/results-cold.json" | tee "$dir/cold.log"; then
    COLD_FAILED=1
    # Recorded in the run's own run.env, so that the report names the failure
    # even when loadgen died before writing results-cold.json (a full disk
    # while the round was generated, a port still held).
    echo "cold_failed=1" >> "$dir/run.env"
    log "cold: loadgen reported a failure (see $dir/cold.log); the warm legs run anyway"
  fi
  trap - EXIT
  capture_stop "$dir" cold
  snapshot_metrics "$dir" cold after
  rscp "root@$CLIENT_IP:/root/bench/results-cold.json" "$dir/results-cold.json" 2>/dev/null || true
}

# seed_value <seed.json> <key>: one string of a seed report, empty when the
# report does not have it.
seed_value() {
  python3 -c 'import json, sys; v = json.load(open(sys.argv[1])).get(sys.argv[2]); print("" if v is None else v)' "$1" "$2"
}

# seeded_settings <seed.json>: a package format's PROFILE and WORKING_SET
# are what the client's tree was seeded with, not the environment of
# `bench`: the cold round, run.env and the record's name follow the seed, and
# a PROFILE or WORKING_SET given now that names something else stops the run
# rather than filing an overflow tree under the fit name (or the reverse).
seeded_settings() {
  local profile ws copies
  profile="$(seed_value "$1" profile_path)"
  ws="$(seed_value "$1" working_set)"
  copies="$(seed_value "$1" copies)"
  [ -n "$profile" ] || die "the client's seed report names no profile path: seed again with this run.sh (SCENARIO=$SCENARIO $0 seed)"
  if [ -n "$PROFILE_GIVEN" ] && [ "$PROFILE" != "$profile" ]; then
    die "PROFILE=$PROFILE, but the client's $SCENARIO tree was seeded with $profile: seed again, or leave PROFILE out"
  fi
  if [ -n "$WORKING_SET_GIVEN" ] && [ "$WORKING_SET" != "$ws" ]; then
    die "WORKING_SET=$WORKING_SET, but the client's $SCENARIO tree was seeded with ${ws:-$copies copies}: seed again, or leave WORKING_SET out"
  fi
  PROFILE="$profile"
  WORKING_SET="${ws:-copies-$copies}"
  log "the seed's profile $PROFILE, working set $WORKING_SET"
}

cmd_bench() {
  hosts
  local ts dir
  ts=$(date +%Y%m%d-%H%M%S); dir="$OUT/run-$ts"; mkdir -p "$dir"
  log "run directory $dir"
  rscp "root@$CLIENT_IP:$SEED_JSON" "$dir/seed.json" 2>/dev/null || die "no $SCENARIO seed on the client: run 'SCENARIO=$SCENARIO $0 seed' first"
  if [ -n "$PKG" ]; then seeded_settings "$dir/seed.json"; fi
  {
    # version and date are what `report` files a record under, so they are the
    # run's own and not the tree's on the day somebody re-renders it.
    echo "version=$(version)"
    echo "date=$(date +%Y-%m-%d)"
    echo "server_type=${SERVER_TYPE:-unknown}"
    echo "client_type=${CLIENT_TYPE:-unknown}"
    echo "server_cores=$(rssh "$SERVER_IP" nproc)"
    echo "server_kernel=$(rssh "$SERVER_IP" uname -r)"
    echo "kissmirror_version=$(rssh "$SERVER_IP" 'kissmirror version 2>/dev/null | head -1' || true)"
    echo "clients=$CLIENTS"
    echo "duration=$DURATION"
    if [ "$SCENARIO" = oci ]; then
      echo "scenario=oci"
      echo "profile=$PROFILE"
      echo "copies=$COPIES"
      echo "round=${ROUND:-next}"
      echo "cold_clients=$COLD_CLIENTS"
      echo "cold_shape=$COLD_SHAPE"
    elif [ -n "$PKG" ]; then
      echo "scenario=$PKG"
      echo "profile=$PROFILE"
      echo "working_set=$WORKING_SET"
      echo "round=${ROUND:-next}"
      echo "cold_clients=$COLD_CLIENTS"
      echo "cold_shape=$COLD_SHAPE"
    else
      echo "mix=$MIX"
      echo "small=$SMALL"
      echo "small_size=$SMALL_SIZE"
      echo "large=$LARGE"
      echo "large_size=$LARGE_SIZE"
    fi
    echo "https=$HTTPS"
  } > "$dir/run.env"

  # The service is on the HTTP listener after provision; a re-run of `bench`
  # may find it on the TLS one, so the leg is always switched explicitly.
  switch_leg http
  if [ "$SCENARIO" = oci ] || [ -n "$PKG" ]; then cold_leg "$dir"; fi
  leg "$dir" http
  if [ "$HTTPS" != 0 ]; then
    switch_leg https
    leg "$dir" https
    capture_status "$dir" # before the restart below, while the TLS leg's process is up
    switch_leg http
  else
    log "HTTPS=0: the TLS leg is skipped (spec §13.2 item 10 wants it measured and published)"
    capture_status "$dir"
  fi

  log "captured into $dir"
  cmd_report "$dir"
  if [ "$COLD_FAILED" = 1 ]; then die "the cold phase failed: see the report's cold section and $dir/cold.log"; fi
}

# run_meta <dir> <version|date>: one line of the run's own run.env. A standalone
# re-render (`run.sh report out/run-<ts>`) must file an old run under the release
# it was measured on, not under whatever the tree is on the day it is re-rendered
# (bench/results/README.md: a re-render reproduces the same file). A run.env
# written before this existed is filled in here, so the next re-render agrees.
run_meta() {
  local dir="$1" key="$2" value=""
  if [ -f "$dir/run.env" ]; then
    value=$(awk -F= -v k="$key" '$1 == k { sub(/^[^=]*=/, ""); print; exit }' "$dir/run.env")
  fi
  if [ -z "$value" ]; then
    case "$key" in
      version) value=$(version) ;;
      date) value=$(date +%Y-%m-%d) ;;
    esac
    if [ -f "$dir/run.env" ]; then echo "$key=$value" >> "$dir/run.env"; fi
  fi
  printf '%s' "$value"
}

# run_scenario <dir>: the scenario a run measured, from its run.env; a run.env
# without the line is raw (every run before the oci scenario). Read only, unlike
# run_meta: a raw run's run.env is never touched.
run_scenario() {
  local value=""
  if [ -f "$1/run.env" ]; then
    value=$(awk -F= '$1 == "scenario" { sub(/^[^=]*=/, ""); print; exit }' "$1/run.env")
  fi
  printf '%s' "${value:-raw}"
}

# run_working_set <dir>: a package format's working set, from its run.env;
# empty for every other run. Read only.
run_working_set() {
  if [ -f "$1/run.env" ]; then
    awk -F= '$1 == "working_set" { sub(/^[^=]*=/, ""); print; exit }' "$1/run.env"
  fi
}

cmd_report() {
  local dir="${1:-}"
  if [ -z "$dir" ]; then dir=$(find "$OUT" -maxdepth 1 -type d -name 'run-*' | sort | tail -1); fi
  [ -d "$dir" ] || die "no run directory"
  python3 "$HERE/report.py" "$dir" > "$dir/results.md"
  log "report: $dir/results.md"
  cat "$dir/results.md"
  if [ "$RECORD" = 1 ]; then
    local base record n=2
    base="$ROOT/bench/results/$(run_meta "$dir" version)-$(run_meta "$dir" date)"
    # An oci or package-format record is a figure of another kind: its own
    # name, so that it is never read against the raw record of the same
    # release; an overflow run is named apart from the fit one.
    local scenario
    scenario="$(run_scenario "$dir")"
    if [ "$scenario" != raw ]; then base="$base-$scenario"; fi
    if [ "$(run_working_set "$dir")" = overflow ]; then base="$base-overflow"; fi
    mkdir -p "$ROOT/bench/results"
    # Two runs on the same commit on the same day — an HTTPS=0 smoke run and
    # then the real one, which is the first day — must not replace each other
    # silently, so the second is -2, the third -3, and the name is printed.
    record="$base.md"
    while [ -e "$record" ]; do record="$base-$n.md"; n=$((n + 1)); done
    cp "$dir/results.md" "$record"
    log "recorded as $record (spec §13.1: the figure is recorded per release)"
  fi
}

cmd_all() {
  # `all` destroys nothing, so every non-zero exit from `up` onwards has to say
  # the machines are there. die() warns itself; this covers what `set -e`
  # aborts (a failing ssh, scp, terraform or loadgen).
  trap warn_running ERR
  cmd_build; cmd_up; cmd_provision; cmd_seed; cmd_bench
  trap - ERR
}

cmd_down() {
  load_env
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf destroy -input=false -auto-approve; else tf destroy -input=false; fi
  rm -f "$OUT/hosts.env" "$OUT/known_hosts"
}

case "${1:-}" in
  build) cmd_build ;;
  up) cmd_up ;;
  provision) cmd_provision ;;
  seed) cmd_seed ;;
  bench) cmd_bench ;;
  report) cmd_report "${2:-}" ;;
  down) cmd_down ;;
  all) cmd_all ;;
  *) sed -n '2,69p' "$0"; exit 2 ;;
esac
```

- [ ] **Step 2: Run the checks and see them pass**

Run: `bash -n bench/scaleway/run.sh && bash -n test/bench/local.sh && python3 -m py_compile bench/scaleway/report.py`
Expected: no output.

Run: `for d in bench/scaleway/out/run-*; do python3 bench/scaleway/report.py "$d" > /tmp/new.md; git show HEAD~1:bench/scaleway/report.py | python3 - "$d" > /tmp/old.md; cmp /tmp/old.md /tmp/new.md; done` (only where run directories exist locally)
Expected: no differences.

- [ ] **Step 3: Commit**

```bash
git add bench/results/README.md bench/scaleway/README.md bench/scaleway/report.py bench/scaleway/run.sh
git commit -F - <<'EOF'
feat(bench): the package formats on the cloud bench: SCENARIO=npm|pypi|apt in run.sh (the format's bench repo from loadgen repo-config --entry beside the demo set, full profiles, the profile and working set taken from the seed, 50 clients for 300 s of the installs' metadata only then 300 s of whole installs per leg, the cold storm before the legs, records named -<format> and -overflow, the disk each working set takes), a client tree and seed report per scenario (/root/bench/tree-<scenario>), and report.py rendering any package format's results with no format-specific line, the metadata-only headline, what the link allows and a link-bound warning, the server's CPU (sar -u) captured for every measured run with CPU-seconds per 1000 metadata requests and per install; raw and oci reports byte for byte as before

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 7: The pypi profile and generator

**Files:**
- Create: `test/bench/loadgen/pypi_profile_test.go`
- Create: `test/bench/loadgen/profiles/pypi-small.json`
- Create: `test/bench/loadgen/profiles/pypi.json`
- Create: `test/bench/loadgen/pypi_profile.go`

**Interfaces:**
- Consumes: Task 1's driver.
- Produces: `pypiFormat` (profile and generate parts), `profiles/pypi.json` (ten projects), `profiles/pypi-small.json`, `served.json` per page.

Spec §3 and §10: PEP 691 pages of the recorded size and file count with relative links, sha256 and core-metadata hashes, the chosen wheel and its `.metadata`, and the page as the mirror renders it.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/pypi_profile_test.go`:

```go
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pypiTinyProfile writes a profile of three projects small enough for a
// unit test: a pure-Python one with its sizes reachable exactly, a binary
// one with more wheels in a release than python and platform pairs (build
// numbers), and one whose recorded page is smaller than its entries.
func pypiTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "pypi-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "projects": [
		{"name": "tiny-requests", "source": "test", "files": 5, "versions": 3, "page": 6000, "wheel_tag": "py3-none-any", "wheel": 4000, "metadata": 900},
		{"name": "native", "source": "test", "files": 70, "versions": 1, "page": 60000, "wheel_tag": "cp312-cp312-manylinux_2_28_x86_64", "wheel": 70000, "metadata": 3000},
		{"name": "small", "source": "test", "files": 2, "versions": 2, "page": 10, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustPyPIProfile(t *testing.T, path string) *pypiProfile {
	t.Helper()
	p, err := pypiFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*pypiProfile)
}

// TestTheCommittedPyPIProfiles: pypi.json has the ten projects of spec
// §3.1, pypi-small.json five of them as they are there, each recorded from
// pypi.org on 2026-09-25, and the embedded copies answer away from the
// repository.
func TestTheCommittedPyPIProfiles(t *testing.T) {
	full := mustPyPIProfile(t, "profiles/pypi.json")
	small := mustPyPIProfile(t, "profiles/pypi-small.json")
	if len(full.Projects) != 10 || len(small.Projects) != 5 {
		t.Fatalf("%d and %d projects, want 10 and 5", len(full.Projects), len(small.Projects))
	}
	byName := map[string]pypiProfileProject{}
	for _, x := range full.Projects {
		byName[x.Name] = x
		if !strings.Contains(x.Source, "recorded 2026-09-25") || !strings.Contains(x.Source, "https://pypi.org/simple/"+x.Name+"/") {
			t.Errorf("%s: source %q", x.Name, x.Source)
		}
	}
	for _, want := range []string{"requests", "urllib3", "numpy", "pandas", "django", "boto3", "botocore", "cryptography", "torch"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("pypi.json has no %s", want)
		}
	}
	if byName["torch"].Wheel < 100<<20 || byName["botocore"].Files < 1000 || byName["boto3"].Files < 1000 {
		t.Errorf("the heavy wheel and the pages of thousands of files are missing: %+v", byName)
	}
	for _, x := range small.Projects {
		if byName[x.Name] != x {
			t.Errorf("pypi-small's %s is not pypi.json's", x.Name)
		}
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"pypi-small", "profiles/pypi-small.json"} {
		if p := mustPyPIProfile(t, name); len(p.Projects) != 5 {
			t.Errorf("%s: the embedded pypi-small has %d projects", name, len(p.Projects))
		}
	}
	if _, err := (pypiFormat{}).readProfile("profiles/npm-small.json"); err == nil {
		t.Error("an npm profile was read as pypi's")
	}
}

func TestAPyPIProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	ok := `"files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1`
	for name, body := range map[string]string{
		"version": `{"v": 2, "projects": [{"name": "a", ` + ok + `}]}`,
		"empty":   `{"v": 1, "projects": []}`,
		"name":    `{"v": 1, "projects": [{"name": "Django", ` + ok + `}]}`,
		"under":   `{"v": 1, "projects": [{"name": "a_b", ` + ok + `}]}`,
		"twice":   `{"v": 1, "projects": [{"name": "a", ` + ok + `}, {"name": "a", ` + ok + `}]}`,
		"tag":     `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3", "wheel": 1, "metadata": 1}]}`,
		"files":   `{"v": 1, "projects": [{"name": "a", "files": 1, "versions": 2, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}]}`,
		"sizes":   `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 0}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (pypiFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

// pypiDoc is what the tests read of a generated page.
type pypiDoc struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
	Meta     struct {
		APIVersion string `json:"api-version"`
	} `json:"meta"`
	Files []struct {
		Filename     string            `json:"filename"`
		URL          string            `json:"url"`
		Hashes       map[string]string `json:"hashes"`
		CoreMetadata json.RawMessage   `json:"core-metadata"`
		DistInfo     json.RawMessage   `json:"data-dist-info-metadata"`
		Size         int64             `json:"size"`
		Yanked       bool              `json:"yanked"`
	} `json:"files"`
}

func readPyPIDoc(t *testing.T, b []byte) pypiDoc {
	t.Helper()
	var d pypiDoc
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// pypiMirrorRender is the mirror's JSON rendering of a JSON upstream's page
// (internal/format/pypi/render.go, RenderJSON), written again from its
// description: the document and each file entry decoded as objects and
// encoded again by Go — keys sorted, compact — with each entry's url
// resolved against the page's URL and replaced by
// ../../files/<upstream>/<project>/<file>#sha256=<hex>. It checks, without
// the binary, that a page's served.json is what the mirror will serve.
func pypiMirrorRender(t *testing.T, upstream []byte, pageURL, upstreamName, project string) []byte {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(upstream, &doc); err != nil {
		t.Fatal(err)
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(doc["files"], &files); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		var name, href string
		var hashes map[string]string
		if json.Unmarshal(f["filename"], &name) != nil || json.Unmarshal(f["url"], &href) != nil || json.Unmarshal(f["hashes"], &hashes) != nil {
			t.Fatalf("an entry of %s is not readable", project)
		}
		ref, err := url.Parse(href)
		if err != nil || base.ResolveReference(ref).Host != base.Host {
			t.Fatalf("%s: url %q is not on the upstream's host", name, href)
		}
		link, _ := json.Marshal("../../files/" + upstreamName + "/" + project + "/" + name + "#sha256=" + hashes["sha256"])
		f["url"] = link
	}
	doc["files"], err = json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTheGeneratedPagesAreValid: each project's upstream page is valid PEP
// 691 JSON of the recorded size, lists the recorded files and versions
// under unique names, quotes the chosen wheel's own sha256 and its
// .metadata's, with a url that resolves to where the upstream keeps it;
// served.json is the mirror's rendering of it; the wheel and the .metadata
// have the recorded sizes.
func TestTheGeneratedPagesAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Packages) != 3 {
		t.Fatalf("%d packages", len(tr.Packages))
	}
	for i, pk := range tr.Packages {
		x := prof.Projects[i]
		served, meta, up, wheel := pk.Metadata[pypiServed], pk.Metadata[pypiCoreMetadata], pk.Metadata[pypiUpstreamPage], pk.Files[0]
		if pk.Name != "bench1-"+x.Name || served.Path != "simple/"+pk.Name+"/" || served.Upstream != "/simple/"+pk.Name+"/" || !served.Rendered ||
			up.Upstream != "" || up.Rendered || meta.Rendered || meta.Path != wheel.Path+".metadata" || meta.Upstream != wheel.Upstream+".metadata" ||
			!strings.HasPrefix(wheel.Path, "files/seed/"+pk.Name+"/") || !strings.HasPrefix(wheel.Upstream, "/packages/") {
			t.Errorf("%s: objects %+v", x.Name, pk)
		}
		if x.Name != "small" && (up.Size != x.Page || meta.Size != x.Metadata) {
			t.Errorf("%s: a page of %d bytes and metadata of %d, the profile says %d and %d", x.Name, up.Size, meta.Size, x.Page, x.Metadata)
		}
		if wheel.Size != x.Wheel {
			t.Errorf("%s: a wheel of %d bytes, want %d", x.Name, wheel.Size, x.Wheel)
		}
		upBody := mustReadFile(t, filepath.Join(tree, up.File))
		d := readPyPIDoc(t, upBody)
		if d.Name != pk.Name || len(d.Files) != x.Files || len(d.Versions) != x.Versions || d.Meta.APIVersion != "1.1" {
			t.Errorf("%s: name %s, %d files, %d versions, api %s", x.Name, d.Name, len(d.Files), len(d.Versions), d.Meta.APIVersion)
		}
		seen := map[string]bool{}
		chosen := 0
		for _, f := range d.Files {
			if seen[f.Filename] || !strings.HasPrefix(f.Filename, strings.ReplaceAll(pk.Name, "-", "_")+"-") || len(f.Hashes["sha256"]) != 64 {
				t.Errorf("%s: entry %s", x.Name, f.Filename)
			}
			seen[f.Filename] = true
			if string(f.CoreMetadata) != string(f.DistInfo) {
				t.Errorf("%s: the two spellings of core-metadata differ", f.Filename)
			}
			if f.Filename != wheel.Path[strings.LastIndex(wheel.Path, "/")+1:] {
				continue
			}
			chosen++
			wb := mustReadFile(t, filepath.Join(tree, wheel.File))
			mb := mustReadFile(t, filepath.Join(tree, meta.File))
			ws, ms := sha256.Sum256(wb), sha256.Sum256(mb)
			if f.Hashes["sha256"] != hex.EncodeToString(ws[:]) || string(f.CoreMetadata) != `{"sha256":"`+hex.EncodeToString(ms[:])+`"}` ||
				f.Size != x.Wheel {
				t.Errorf("%s: the chosen wheel's entry %+v does not describe it", x.Name, f)
			}
			base, _ := url.Parse("http://upstream.test" + served.Upstream)
			ref, _ := url.Parse(f.URL)
			if u := base.ResolveReference(ref); u.Host != "upstream.test" || u.Path != wheel.Upstream {
				t.Errorf("%s: url %s resolves to %s, want %s", x.Name, f.URL, u, wheel.Upstream)
			}
		}
		if chosen != 1 {
			t.Errorf("%s: the chosen wheel is listed %d times", x.Name, chosen)
		}
		want := pypiMirrorRender(t, upBody, "http://upstream.test"+served.Upstream, "seed", pk.Name)
		if got := mustReadFile(t, filepath.Join(tree, served.File)); string(got) != string(want) {
			t.Errorf("%s: served.json is not the mirror's rendering of the page:\n%.300s\n%.300s", x.Name, got, want)
		}
		if !strings.HasPrefix(string(mustReadFile(t, filepath.Join(tree, meta.File))), "Metadata-Version: 2.4\nName: "+pk.Name+"\n") {
			t.Errorf("%s: the .metadata does not start as core metadata does", x.Name)
		}
	}
	docs, bytes := prof.rendered()
	if docs != 3 || bytes != 66010 || prof.packages() != 3 {
		t.Errorf("rendered = %d, %d", docs, bytes)
	}
}

// TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint: the same seed
// gives the same digests, another seed another wheel, and a cold round's
// projects share no name and no digest with the warm set.
func TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string) map[string]string {
		tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", seed, set, 2, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				out[o.File] = o.Digest
			}
		}
		return out
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet)
	b := digests(filepath.Join(dir, "b"), 1, warmSet)
	c := digests(filepath.Join(dir, "c"), 2, warmSet)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1))
	if len(a) != 24 {
		t.Fatalf("%d objects, want 24 (two copies of three projects, four objects each)", len(a))
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if strings.HasSuffix(file, ".whl") && c[file] == d {
			t.Errorf("%s: the same wheel from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

// TestPyPIWorkingSets: the render cache is the mirror's (256 pages, no
// byte bound), and overflow is reached by count: 52 copies of the ten
// projects, 103 of the five small ones.
func TestPyPIWorkingSets(t *testing.T) {
	f := pypiFormat{}
	if rc := f.renderCache(); rc.Documents != 256 || rc.Bytes != 0 || rc.What != "projects" || f.defaultProfile() != "profiles/pypi.json" || f.lockfile() {
		t.Errorf("render cache %+v, profile %s, lockfile %v", rc, f.defaultProfile(), f.lockfile())
	}
	for profile, want := range map[string]int{"profiles/pypi.json": 52, "profiles/pypi-small.json": 103} {
		p := mustPyPIProfile(t, profile)
		if n, err := copiesFor(f, p, workingSetOverflow); n != want || err != nil {
			t.Errorf("%s: overflow at %d copies (%v), want %d", profile, n, err, want)
		}
		if n, _ := copiesFor(f, p, workingSetFit); n != 1 {
			t.Errorf("%s: fit at %d copies", profile, n)
		}
	}
}

// TestTheCommittedPyPIPagesReachTheirSizes: every project of pypi.json
// generates a page of exactly its recorded size, so that the generator's
// entries are no larger than pypi.org's.
func TestTheCommittedPyPIPagesReachTheirSizes(t *testing.T) {
	for _, x := range mustPyPIProfile(t, "profiles/pypi.json").Projects {
		versions := make([]string, x.Versions)
		for i := range versions {
			versions[i] = npmVersion(i)
		}
		project := pypiBenchName(coldSet(10), 99, x.Name)
		wheel := pypiDist(project) + "-" + versions[len(versions)-1] + "-" + x.WheelTag + ".whl"
		p := pypiPage{project: project, versions: versions,
			entries: pypiEntries(project, versions, x, wheel, strings.Repeat("a", 64), x.Wheel, strings.Repeat("b", 64))}
		p.pad(x.Page)
		if n := len(p.render(false)); int64(n) != x.Page || len(p.entries) != x.Files {
			t.Errorf("%s: a page of %d bytes and %d files, want %d and %d", x.Name, n, len(p.entries), x.Page, x.Files)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: pypiFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/profiles/pypi-small.json`:

```json
{
  "v": 1,
  "projects": [
    {
      "name": "requests",
      "source": "https://pypi.org/simple/requests/ with Accept application/vnd.pypi.simple.v1+json: 244 files and 160 versions on a page of 123104 bytes; the wheel requests-2.34.2-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 244,
      "versions": 160,
      "page": 123104,
      "wheel_tag": "py3-none-any",
      "wheel": 73075,
      "metadata": 4806
    },
    {
      "name": "urllib3",
      "source": "https://pypi.org/simple/urllib3/ with Accept application/vnd.pypi.simple.v1+json: 192 files and 105 versions on a page of 103762 bytes; the wheel urllib3-2.8.0-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 192,
      "versions": 105,
      "page": 103762,
      "wheel_tag": "py3-none-any",
      "wheel": 135717,
      "metadata": 7389
    },
    {
      "name": "certifi",
      "source": "https://pypi.org/simple/certifi/ with Accept application/vnd.pypi.simple.v1+json: 140 files and 75 versions on a page of 75538 bytes; the wheel certifi-2026.7.22-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 140,
      "versions": 75,
      "page": 75538,
      "wheel_tag": "py3-none-any",
      "wheel": 136983,
      "metadata": 2474
    },
    {
      "name": "django",
      "source": "https://pypi.org/simple/django/ with Accept application/vnd.pypi.simple.v1+json: 803 files and 435 versions on a page of 412409 bytes; the wheel django-6.1.1-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 803,
      "versions": 435,
      "page": 412409,
      "wheel_tag": "py3-none-any",
      "wheel": 8419512,
      "metadata": 3886
    },
    {
      "name": "boto3",
      "source": "https://pypi.org/simple/boto3/ with Accept application/vnd.pypi.simple.v1+json: 4252 files and 2126 versions on a page of 2211244 bytes; the wheel boto3-1.43.103-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 4252,
      "versions": 2126,
      "page": 2211244,
      "wheel_tag": "py3-none-any",
      "wheel": 140044,
      "metadata": 6571
    }
  ]
}
```

`test/bench/loadgen/profiles/pypi.json`:

```json
{
  "v": 1,
  "projects": [
    {
      "name": "requests",
      "source": "https://pypi.org/simple/requests/ with Accept application/vnd.pypi.simple.v1+json: 244 files and 160 versions on a page of 123104 bytes; the wheel requests-2.34.2-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 244,
      "versions": 160,
      "page": 123104,
      "wheel_tag": "py3-none-any",
      "wheel": 73075,
      "metadata": 4806
    },
    {
      "name": "urllib3",
      "source": "https://pypi.org/simple/urllib3/ with Accept application/vnd.pypi.simple.v1+json: 192 files and 105 versions on a page of 103762 bytes; the wheel urllib3-2.8.0-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 192,
      "versions": 105,
      "page": 103762,
      "wheel_tag": "py3-none-any",
      "wheel": 135717,
      "metadata": 7389
    },
    {
      "name": "certifi",
      "source": "https://pypi.org/simple/certifi/ with Accept application/vnd.pypi.simple.v1+json: 140 files and 75 versions on a page of 75538 bytes; the wheel certifi-2026.7.22-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 140,
      "versions": 75,
      "page": 75538,
      "wheel_tag": "py3-none-any",
      "wheel": 136983,
      "metadata": 2474
    },
    {
      "name": "numpy",
      "source": "https://pypi.org/simple/numpy/ with Accept application/vnd.pypi.simple.v1+json: 4232 files and 137 versions on a page of 2780148 bytes; the wheel numpy-2.5.3-cp312-cp312-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 4232,
      "versions": 137,
      "page": 2780148,
      "wheel_tag": "cp312-cp312-manylinux_2_27_x86_64.manylinux_2_28_x86_64",
      "wheel": 16717410,
      "metadata": 6635
    },
    {
      "name": "pandas",
      "source": "https://pypi.org/simple/pandas/ with Accept application/vnd.pypi.simple.v1+json: 2451 files and 118 versions on a page of 1555037 bytes; the wheel pandas-3.0.6-cp312-cp312-manylinux_2_24_x86_64.manylinux_2_28_x86_64.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 2451,
      "versions": 118,
      "page": 1555037,
      "wheel_tag": "cp312-cp312-manylinux_2_24_x86_64.manylinux_2_28_x86_64",
      "wheel": 10788193,
      "metadata": 79524
    },
    {
      "name": "django",
      "source": "https://pypi.org/simple/django/ with Accept application/vnd.pypi.simple.v1+json: 803 files and 435 versions on a page of 412409 bytes; the wheel django-6.1.1-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 803,
      "versions": 435,
      "page": 412409,
      "wheel_tag": "py3-none-any",
      "wheel": 8419512,
      "metadata": 3886
    },
    {
      "name": "boto3",
      "source": "https://pypi.org/simple/boto3/ with Accept application/vnd.pypi.simple.v1+json: 4252 files and 2126 versions on a page of 2211244 bytes; the wheel boto3-1.43.103-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 4252,
      "versions": 2126,
      "page": 2211244,
      "wheel_tag": "py3-none-any",
      "wheel": 140044,
      "metadata": 6571
    },
    {
      "name": "botocore",
      "source": "https://pypi.org/simple/botocore/ with Accept application/vnd.pypi.simple.v1+json: 4924 files and 2524 versions on a page of 2586310 bytes; the wheel botocore-1.43.103-py3-none-any.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 4924,
      "versions": 2524,
      "page": 2586310,
      "wheel_tag": "py3-none-any",
      "wheel": 15938608,
      "metadata": 5570
    },
    {
      "name": "cryptography",
      "source": "https://pypi.org/simple/cryptography/ with Accept application/vnd.pypi.simple.v1+json: 3683 files and 159 versions on a page of 2495622 bytes; the wheel cryptography-50.0.1-cp39-abi3-manylinux_2_34_x86_64.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 3683,
      "versions": 159,
      "page": 2495622,
      "wheel_tag": "cp39-abi3-manylinux_2_34_x86_64",
      "wheel": 4772694,
      "metadata": 4343
    },
    {
      "name": "torch",
      "source": "https://pypi.org/simple/torch/ with Accept application/vnd.pypi.simple.v1+json: 935 files and 50 versions on a page of 588142 bytes; the wheel torch-2.14.0-cp312-cp312-manylinux_2_28_x86_64.whl (its size from the page) and its .metadata (Content-Length of a HEAD), recorded 2026-09-25",
      "files": 935,
      "versions": 50,
      "page": 588142,
      "wheel_tag": "cp312-cp312-manylinux_2_28_x86_64",
      "wheel": 554620488,
      "metadata": 37834
    }
  ]
}
```

`test/bench/loadgen/pypi_profile.go`:

```go
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The pypi scenario's projects (bench packages spec §3): generated PEP 691
// project pages shaped by a profile of real ones. The profile records, for
// about ten projects of pypi.org, the number of files and versions on the
// page, the size of the JSON page, and the latest release's wheel for one
// platform with the size of the wheel and of its PEP 658 .metadata; the
// generator writes pages of exactly those sizes, with the entries pypi.org
// writes, and one real wheel and .metadata per project. The mirror's work on
// a page hit — a render-cache lookup, and beyond the cache a re-read, a
// parse of every file entry and a re-render — grows with the page and its
// files, which is what the shapes are for.

// pypiFormat is the pypi package format of the bench.
type pypiFormat struct{}

// pypiRenderedPages is the pypi render cache (internal/format/pypi/lru.go:
// renderedPages): 256 rendered pages and no byte bound. Repeated here rather
// than imported, as cacheHeader is. The bench asks for JSON only, so a
// project is one entry.
const pypiRenderedPages = 256

// pypiUpstreamName is the name of the bench repo's one upstream, which the
// mirror writes into every file link of a page it serves
// (../../files/<upstream>/<project>/<file>).
const pypiUpstreamName = "seed"

func (pypiFormat) name() string           { return "pypi" }
func (pypiFormat) defaultProfile() string { return "profiles/pypi.json" }

// lockfile is false: an install from a lockfile asks for the wheel only,
// the mirror then fetches the page itself but never the .metadata, which
// cold's one-GET-per-path rule would read as a path already cached.
func (pypiFormat) lockfile() bool { return false }
func (pypiFormat) renderCache() renderCache {
	return renderCache{Documents: pypiRenderedPages, What: "projects"}
}

// pypiProfile is the shape of a set of real pypi projects.
type pypiProfile struct {
	V        int                  `json:"v"`
	Projects []pypiProfileProject `json:"projects"`
}

type pypiProfileProject struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// Files and Versions are what the page lists; Page is its size, as
	// served to Accept: application/vnd.pypi.simple.v1+json.
	Files    int   `json:"files"`
	Versions int   `json:"versions"`
	Page     int64 `json:"page"`
	// WheelTag is the chosen wheel's python, abi and platform tags
	// (py3-none-any, cp312-cp312-manylinux_2_28_x86_64); Wheel and Metadata
	// are the sizes of the wheel and of its .metadata.
	WheelTag string `json:"wheel_tag"`
	Wheel    int64  `json:"wheel"`
	Metadata int64  `json:"metadata"`
}

func (p *pypiProfile) packages() int { return len(p.Projects) }

// footprint: the page twice (the upstream's and the mirror's rendering) and
// the .metadata of every copy, and each wheel once (the copies of a set
// share their wheels' content, hard-linked).
func (p *pypiProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Projects {
		docs += 2*x.Page + x.Metadata
		files += x.Wheel
	}
	return int64(copies)*docs + files
}

// rendered is the pages, one per project: what an install puts through the
// render cache. The bytes are the pages as the upstream serves them; the
// mirror's rendering of one differs by its links only.
func (p *pypiProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Projects {
		n += x.Page
	}
	return len(p.Projects), n
}

var (
	// pypiName is a normalised project name (PEP 503): what the profile
	// holds, so that a bench name is its own canonical URL and the mirror
	// never answers it with a redirect.
	pypiName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// pypiTag is a wheel's compressed tag set: python, abi and platform,
	// none of which holds a dash.
	pypiTag = regexp.MustCompile(`^[a-z0-9_.]+-[a-z0-9_.]+-[a-z0-9_.]+$`)
)

func (pypiFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "pypi")
	if err != nil {
		return nil, err
	}
	var p pypiProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if len(p.Projects) == 0 {
		return nil, fmt.Errorf("loadgen: profile %s names no project", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Projects {
		switch {
		case !pypiName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not a normalised pypi project name", path, x.Name)
		case seen[x.Name]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case !pypiTag.MatchString(x.WheelTag):
			return nil, fmt.Errorf("loadgen: profile %s: %q: wheel_tag %q is not python-abi-platform", path, x.Name, x.WheelTag)
		case x.Versions < 1 || x.Files < x.Versions || x.Page <= 0 || x.Wheel <= 0 || x.Metadata <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs versions, at least as many files, and the sizes of the page, the wheel and its metadata", path, x.Name)
		}
		seen[x.Name] = true
	}
	return &p, nil
}

// pypiBenchName is the name of copy n of a profile's project in a set
// (spec §3.2): bench<c>-<name>, cold<R>-bench<c>-<name>, which is already
// normalised.
func pypiBenchName(set string, n int, name string) string { return benchStem(set, n) + "-" + name }

// pypiDist is a project's name as a distribution file spells it: the
// dashes of the normalised name become underscores (binary distribution
// format, escaping of the name).
func pypiDist(project string) string { return strings.ReplaceAll(project, "-", "_") }

// The indexes of a pypi package's metadata objects in the manifest.
const (
	// pypiServed is the page as the mirror serves it to a JSON client: the
	// upstream's page with every file's url turned into the mirror's
	// relative link. It is what an install checks, byte for byte, and what
	// the render cache holds; its Upstream is the page's path upstream.
	pypiServed = iota
	// pypiCoreMetadata is the chosen wheel's .metadata, served as it is.
	pypiCoreMetadata
	// pypiUpstreamPage is the page as the upstream serves it. No client of
	// the mirror asks for it, and the upstream path is counted once, under
	// pypiServed.
	pypiUpstreamPage
)

// pypiUploadTime is every upload time of a generated page.
const pypiUploadTime = "2026-09-25T00:00:00.000000Z"

func (pypiFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*pypiProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Projects {
			pk, err := pypiPackage(g, x, set, c)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, pk)
		}
	}
	return out, nil, nil
}

// pypiPackage writes one project: the chosen wheel's .metadata and the
// wheel, then the page as the upstream serves it, which quotes both hashes,
// and the page as the mirror will serve it.
func pypiPackage(g *pkgGen, x pypiProfileProject, set string, n int) (pkgPackage, error) {
	project := pypiBenchName(set, n, x.Name)
	versions := make([]string, x.Versions)
	for i := range versions {
		versions[i] = npmVersion(i)
	}
	latest := versions[len(versions)-1]
	wheelName := pypiDist(project) + "-" + latest + "-" + x.WheelTag + ".whl"
	dir := "pypi/" + project + "/"

	meta, err := g.document(dir+wheelName+metadataExt, pypiMetadataDoc(project, latest, x.Metadata))
	if err != nil {
		return pkgPackage{}, err
	}
	// The content's key leaves the copy out: the copies share it (pkgGen.random).
	wheel, err := g.random(dir+wheelName, "pypi/"+set+"/"+x.Name+"/wheel", x.Wheel)
	if err != nil {
		return pkgPackage{}, err
	}
	wheelSum := strings.TrimPrefix(wheel.Digest, "sha256:")
	wheel.Path, wheel.Upstream = pypiFilePath(project, wheelName), pypiPackagesPath(wheelSum, wheelName)
	meta.Path, meta.Upstream = wheel.Path+metadataExt, wheel.Upstream+metadataExt

	entries := pypiEntries(project, versions, x, wheelName, wheelSum, x.Wheel, strings.TrimPrefix(meta.Digest, "sha256:"))
	pg := pypiPage{project: project, versions: versions, entries: entries}
	pg.pad(x.Page)
	up, err := g.document(dir+"page.json", pg.render(false))
	if err != nil {
		return pkgPackage{}, err
	}
	up.Path = "simple/" + project + "/"
	served, err := g.document(dir+"served.json", pg.render(true))
	if err != nil {
		return pkgPackage{}, err
	}
	served.Path, served.Upstream, served.Rendered = up.Path, "/simple/"+project+"/", true
	return pkgPackage{Set: set, Name: project, Profile: x.Name, Copy: n,
		Metadata: []pkgObject{served, meta, up}, Files: []pkgObject{wheel}}, nil
}

// metadataExt is what PEP 658 adds to a file's URL for its core metadata.
const metadataExt = ".metadata"

// pypiFilePath is where the mirror serves a file of the bench repo's
// upstream, relative to the repo (internal/format/pypi: files/<upstream>/
// <project>/<file>).
func pypiFilePath(project, file string) string {
	return "files/" + pypiUpstreamName + "/" + project + "/" + file
}

// pypiPackagesPath is where the upstream keeps a file, laid out as
// files.pythonhosted.org lays out its own: two levels of the file's hash,
// then the rest of it, then the name.
func pypiPackagesPath(sum, file string) string {
	return "/packages/" + sum[:2] + "/" + sum[2:4] + "/" + sum[4:] + "/" + file
}

// pypiUpstreamURL is an entry's url on the upstream's page: relative to the
// page, /simple/<project>/, as PEP 691 allows, so that the page is served
// from disk as it is and still names the host the mirror asked.
func pypiUpstreamURL(e *pypiEntry) string { return "../.." + pypiPackagesPath(e.sha256, e.filename) }

// pypiServedLink is an entry's url as the mirror renders it
// (internal/format/pypi/render.go, fileLink): relative to the page, under
// the repo's files/<upstream>/<project>/, with the sha256 as a fragment.
func pypiServedLink(project string, e *pypiEntry) string {
	return "../../" + pypiFilePath(project, e.filename) + "#sha256=" + e.sha256
}

// pypiEntry is one file of a page.
type pypiEntry struct {
	filename string
	sha256   string // hex
	size     int64
	metadata string // the .metadata's sha256 in hex; empty for "false"
	pad      int    // bytes the entry's provenance adds to the page
	// old is a file of the oldest third of the releases, which, as on
	// pypi.org, declares no requires-python.
	old bool
}

// The tags generated wheels of a binary project take, cycled python by
// platform: what a project with compiled code uploads for each release.
var (
	pypiPythons   = []string{"cp39", "cp310", "cp311", "cp312", "cp313", "cp314"}
	pypiPlatforms = []string{
		"manylinux_2_17_x86_64.manylinux2014_x86_64", "manylinux_2_17_aarch64.manylinux2014_aarch64",
		"musllinux_1_2_x86_64", "musllinux_1_2_aarch64", "macosx_10_13_x86_64", "macosx_11_0_arm64",
		"win_amd64", "win_arm64", "win32",
	}
)

// pypiEntries lists a project's files, oldest version first: the recorded
// number of files spread over the recorded versions, the newer versions
// holding more, as they do on pypi.org. Each version has an sdist and
// wheels; the latest version's first file is the chosen wheel, the one file
// the bench downloads. A pure-Python project (a wheel tag ending in
// none-any) has one wheel per release and build-numbered ones beyond it; a
// binary project has one per python and platform. The oldest third of the
// releases declare no requires-python, as old uploads do. The other files are
// listed with hashes of their names and never exist.
func pypiEntries(project string, versions []string, x pypiProfileProject, wheelName, wheelSum string, wheelSize int64, metaSum string) []pypiEntry {
	dist := pypiDist(project)
	pure := strings.HasSuffix(x.WheelTag, "-none-any")
	counts := spread(int64(x.Files), len(versions))
	var out []pypiEntry
	listed := func(name string, wheel bool) pypiEntry {
		sum := sha256.Sum256([]byte(project + "/" + name))
		e := pypiEntry{filename: name, sha256: hex.EncodeToString(sum[:]), size: wheelSize}
		if wheel {
			m := sha256.Sum256([]byte(project + "/" + name + metadataExt))
			e.metadata = hex.EncodeToString(m[:])
		}
		return e
	}
	for i, v := range versions {
		k := counts[len(versions)-1-i] // the first counts are the larger: the newest versions get them
		var names []pypiEntry
		if i == len(versions)-1 {
			names = append(names, pypiEntry{filename: wheelName, sha256: wheelSum, size: wheelSize, metadata: metaSum})
		}
		if len(names) < k {
			names = append(names, listed(dist+"-"+v+".tar.gz", false))
		}
		for w := 0; len(names) < k; w++ {
			var name string
			if pure {
				name = dist + "-" + v + "-" + x.WheelTag + ".whl"
				if w > 0 {
					name = dist + "-" + v + "-" + strconv.Itoa(w) + "-" + x.WheelTag + ".whl"
				}
			} else {
				tag := pypiPythons[w/len(pypiPlatforms)%len(pypiPythons)] + "-" + pypiPythons[w/len(pypiPlatforms)%len(pypiPythons)] +
					"-" + pypiPlatforms[w%len(pypiPlatforms)]
				name = dist + "-" + v + "-" + tag + ".whl"
				if b := w / (len(pypiPlatforms) * len(pypiPythons)); b > 0 {
					name = dist + "-" + v + "-" + strconv.Itoa(b) + "-" + tag + ".whl"
				}
			}
			if name == wheelName {
				continue // the chosen wheel, listed already
			}
			names = append(names, listed(name, true))
		}
		for j := range names {
			names[j].old = i < len(versions)/3
		}
		out = append(out, names...)
	}
	return out
}

// pypiPage is what a project's two pages are written from.
type pypiPage struct {
	project  string
	versions []string
	entries  []pypiEntry
}

// pad brings the upstream's page to size bytes, spreading what is missing
// over the entries' provenance (PEP 740), which the mirror passes through
// as it is: a size smaller than the page with nothing added gives that
// page.
func (p *pypiPage) pad(size int64) {
	for i := range p.entries {
		p.entries[i].pad = 0
	}
	for i, extra := range spread(size-int64(len(p.render(false))), len(p.entries)) {
		p.entries[i].pad = extra
	}
}

// pypiLorem is what provenance values are cut from: ASCII that JSON and
// the mirror's HTML-escaping encoder write as it is.
const pypiLorem = "https://kissmirror-bench.invalid/provenance/generated-to-the-size-of-a-real-page/"

// render writes the page as pypi.org does — compact JSON, every object's
// keys sorted — as the upstream serves it, or, with mirror, as the mirror
// will serve it. The mirror decodes the page and each file entry and
// encodes them again with Go's encoder, which sorts keys, compacts, and
// escapes <, > and & in strings: a page written this way comes back from it
// unchanged but for the links and the > of every requires-python, which
// becomes \u003e.
func (p *pypiPage) render(mirror bool) []byte {
	url, python := pypiUpstreamURL, `">=3.9"`
	if mirror {
		url = func(e *pypiEntry) string { return pypiServedLink(p.project, e) }
		python = `"\u003e=3.9"`
	}
	var b bytes.Buffer
	b.WriteString(`{"files":[`)
	for i := range p.entries {
		e := &p.entries[i]
		if i > 0 {
			b.WriteByte(',')
		}
		meta := "false"
		if e.metadata != "" {
			meta = `{"sha256":"` + e.metadata + `"}`
		}
		// A provenance of null is four bytes; a string of n+2 characters
		// is n more.
		provenance := "null"
		if e.pad > 0 {
			var s strings.Builder
			for n := e.pad + 2; n > 0; n -= min(n, len(pypiLorem)) {
				s.WriteString(pypiLorem[:min(n, len(pypiLorem))])
			}
			provenance = `"` + s.String() + `"`
		}
		requires := python
		if e.old {
			requires = "null"
		}
		b.WriteString(`{"core-metadata":` + meta + `,"data-dist-info-metadata":` + meta +
			`,"filename":"` + e.filename + `","hashes":{"sha256":"` + e.sha256 + `"},"provenance":` + provenance +
			`,"requires-python":` + requires + `,"size":` + strconv.FormatInt(e.size, 10) +
			`,"upload-time":"` + pypiUploadTime + `","url":"` + url(e) + `","yanked":false}`)
	}
	b.WriteString(`],"meta":{"_last-serial":1,"api-version":"1.1"},"name":"` + p.project +
		`","project-status":{"status":"active"},"versions":[`)
	for i, v := range p.versions {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v + `"`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// pypiMetadataDoc is a wheel's core metadata (the METADATA file of its
// .dist-info) of size bytes: the fields an installer reads, then a
// description to the size. A size smaller than the fields gives the fields.
func pypiMetadataDoc(project, version string, size int64) []byte {
	var b bytes.Buffer
	b.WriteString("Metadata-Version: 2.4\nName: " + project + "\nVersion: " + version +
		"\nSummary: A project of the KissMirror bench\nRequires-Python: >=3.9\n" +
		"Description-Content-Type: text/plain\n\n")
	for b.Len() < int(size) {
		b.WriteString(npmLorem[:min(len(npmLorem), int(size)-b.Len())])
	}
	return b.Bytes()
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/pypi_profile_test.go test/bench/loadgen/profiles/pypi-small.json test/bench/loadgen/profiles/pypi.json test/bench/loadgen/pypi_profile.go
git commit -F - <<'EOF'
feat(bench): the pypi profile and generator: ten projects recorded from pypi.org on 2026-09-25 (files and versions on the PEP 691 page, the page's size, the latest release's wheel for py3-none-any or cp312 manylinux x86_64 with the sizes of the wheel and its .metadata) and five of them as pypi-small; pages generated to exactly those sizes as pypi.org writes them (compact, keys sorted, sdists and wheels per release, both core-metadata spellings, provenance), one real wheel and .metadata per project, and the page as the mirror will render it (links to files/seed/<project>/, requires-python re-escaped) for a byte-for-byte check

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 8: The pypi upstream

**Files:**
- Create: `test/bench/loadgen/pypi_upstream_test.go`
- Create: `test/bench/loadgen/pypi_upstream.go`

**Interfaces:**
- Consumes: Task 7's tree.
- Produces: `pypiFormat.handler`: PEP 691 JSON or PEP 503 HTML by `Accept`, 301 without the trailing slash, files at `/packages/aa/bb/<hash>/<file>`.

The upstream the mirror's pypi repo points at (`<seed>/simple/`).

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/pypi_upstream_test.go`:

```go
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pypiTinyUpstream generates the tiny profile's warm set and serves it
// through the counting upstream, as the phases do.
func pypiTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writePkgSet(tree, pypiFormat{}, mustPyPIProfile(t, pypiTinyProfile(t, dir)), "pypi-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(pypiFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

// The Accept headers the index sees: pip's own, the mirror's
// (internal/format/pypi, UpstreamAccept), and others.
const (
	pypiPipAccept    = "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html; q=0.1, text/html; q=0.01"
	pypiMirrorAccept = "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.1"
)

// TestThePyPIUpstreamServesPages: the JSON page as it was generated to a
// client that asks for JSON, the HTML form to one that does not, a 301 to
// the slash, a 404 for anything else.
func TestThePyPIUpstreamServesPages(t *testing.T) {
	tr, _, srv, tree := pypiTinyUpstream(t)
	pk := tr.Packages[0]
	page := mustReadFile(t, filepath.Join(tree, pk.Metadata[pypiUpstreamPage].File))
	for _, accept := range []string{pypiPipAccept, pypiMirrorAccept, pypiJSONType, pypiJSONType + ", */*;q=0.5"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", accept)
		if a.status != http.StatusOK || !bytes.Equal(a.body, page) || a.header.Get("Content-Type") != pypiJSONType || a.header.Get("Vary") != "Accept" {
			t.Errorf("Accept %q: %d %s, %d bytes", accept, a.status, a.header.Get("Content-Type"), len(a.body))
		}
	}
	a := npmAsk(t, http.MethodHead, srv.URL+"/simple/"+pk.Name+"/", pypiPipAccept)
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") != "6000" {
		t.Errorf("HEAD: %d, %d bytes, length %q", a.status, len(a.body), a.header.Get("Content-Length"))
	}

	var doc pypiDoc
	if err := json.Unmarshal(page, &doc); err != nil {
		t.Fatal(err)
	}
	anchor := regexp.MustCompile(`<a href="([^"]+)"([^>]*)>([^<]+)</a>`)
	for _, accept := range []string{"", "*/*", "text/html", pypiHTMLv1Type, pypiJSONType + ";q=0.1, text/html"} {
		a := npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", accept)
		links := anchor.FindAllStringSubmatch(string(a.body), -1)
		if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/html") || len(links) != len(doc.Files) {
			t.Fatalf("Accept %q: %d %s, %d anchors for %d files", accept, a.status, a.header.Get("Content-Type"), len(links), len(doc.Files))
		}
		for i, l := range links {
			f := doc.Files[i]
			if l[1] != f.URL+"#sha256="+f.Hashes["sha256"] || l[3] != f.Filename ||
				strings.Contains(l[2], "data-core-metadata") != (string(f.CoreMetadata) != "false") {
				t.Errorf("anchor %q for %+v", l[0], f)
			}
		}
	}
	// The chosen wheel's anchor resolves, against the page, to the wheel.
	wheel := pk.Files[0]
	html := string(npmAsk(t, http.MethodGet, srv.URL+"/simple/"+pk.Name+"/", "").body)
	name := wheel.Path[strings.LastIndex(wheel.Path, "/")+1:]
	m := regexp.MustCompile(`<a href="([^"#]+)#sha256=([0-9a-f]+)" data-requires-python="&gt;=3.9" data-core-metadata="sha256=[0-9a-f]{64}" data-dist-info-metadata="sha256=[0-9a-f]{64}">` +
		regexp.QuoteMeta(name) + `</a>`).FindStringSubmatch(html)
	base, _ := url.Parse(srv.URL + "/simple/" + pk.Name + "/")
	if m == nil {
		t.Fatalf("no anchor for %s in\n%s", name, html)
	}
	if ref, _ := url.Parse(m[1]); base.ResolveReference(ref).Path != wheel.Upstream || "sha256:"+m[2] != wheel.Digest {
		t.Errorf("the wheel's anchor is %s", m[0])
	}

	for path, status := range map[string]int{
		"/simple/" + pk.Name:          http.StatusMovedPermanently,
		"/simple/nothing/":            http.StatusNotFound,
		"/simple/":                    http.StatusNotFound,
		"/simple/" + pk.Name + "/x/":  http.StatusNotFound,
		"/pypi/" + pk.Name + "/json":  http.StatusNotFound,
		"/packages/aa/bb/cc/x.tar.gz": http.StatusNotFound,
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, status)
		}
		if status == http.StatusMovedPermanently && resp.Header.Get("Location") != "/simple/"+pk.Name+"/" {
			t.Errorf("GET %s: Location %q", path, resp.Header.Get("Location"))
		}
	}
}

// TestThePyPIUpstreamServesFiles: the chosen wheel and its .metadata at the
// paths the page gives, with Range and HEAD; a listed file that was never
// generated is a 404; every request counted under its path.
func TestThePyPIUpstreamServesFiles(t *testing.T) {
	tr, up, srv, tree := pypiTinyUpstream(t)
	pk := tr.Packages[1]
	wheel, meta := pk.Files[0], pk.Metadata[pypiCoreMetadata]
	for _, o := range []pkgObject{wheel, meta} {
		body := mustReadFile(t, filepath.Join(tree, o.File))
		if a := npmAsk(t, http.MethodGet, srv.URL+o.Upstream, ""); a.status != http.StatusOK || !bytes.Equal(a.body, body) {
			t.Errorf("GET %s: %d, %d bytes of %d", o.Upstream, a.status, len(a.body), len(body))
		}
	}
	body := mustReadFile(t, filepath.Join(tree, wheel.File))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+wheel.Upstream, nil)
	req.Header.Set("Range", "bytes=10-19")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(part, body[10:20]) {
		t.Errorf("Range: %d, %q", resp.StatusCode, part)
	}
	var doc pypiDoc
	if err := json.Unmarshal(mustReadFile(t, filepath.Join(tree, pk.Metadata[pypiUpstreamPage].File)), &doc); err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(srv.URL + "/simple/" + pk.Name + "/")
	listed, _ := url.Parse(doc.Files[len(doc.Files)-1].URL)
	if a := npmAsk(t, http.MethodGet, base.ResolveReference(listed).String(), ""); a.status != http.StatusNotFound {
		t.Errorf("a file listed and never generated: %d", a.status)
	}
	if a := npmAsk(t, http.MethodPut, srv.URL+wheel.Upstream, ""); a.status != http.StatusMethodNotAllowed || a.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT: %d", a.status)
	}
	counts := up.snapshot()
	if counts["GET "+wheel.Upstream] != 2 || counts["GET "+meta.Upstream] != 1 || counts["PUT "+wheel.Upstream] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

func TestPyPIPrefersJSON(t *testing.T) {
	for accept, want := range map[string]bool{
		"":                                       false,
		"*/*":                                    false,
		"text/html":                              false,
		pypiPipAccept:                            true,
		pypiMirrorAccept:                         true,
		pypiJSONType:                             true,
		pypiJSONType + ";q=0":                    false,
		pypiJSONType + ";q=0.5, text/html;q=0.6": false,
		pypiJSONType + ";q=0.5, text/html;q=0.5": true,
		"application/json":                       false,
	} {
		if got := pypiPrefersJSON(accept); got != want {
			t.Errorf("pypiPrefersJSON(%q) = %v", accept, got)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: pypiFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/pypi_upstream.go`:

```go
package main

import (
	"encoding/json"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The pypi scenario's upstream (bench packages spec §3.2): the read side of
// a simple index over a generated tree, as pypi.org and files.pythonhosted.org
// answer it on one host — GET /simple/<project>/ for a project page, PEP 691
// JSON or PEP 503 HTML by Accept, and GET /packages/…/<file> for a file and
// /packages/…/<file>.metadata for its PEP 658 core metadata — and nothing
// else: no /simple/ listing, no JSON API, no uploads. The mirror asks for
// JSON (internal/format/pypi, UpstreamAccept), which is served from disk as
// it was generated; the HTML form is written from it on request, for a
// mirror or a client that asks for HTML. It is the e2e fixture's index in
// spirit (test/e2e/fixture/pages.go) but serves pages of real sizes from
// disk.

// The media types of PEP 691.
const (
	pypiJSONType   = "application/vnd.pypi.simple.v1+json"
	pypiHTMLv1Type = "application/vnd.pypi.simple.v1+html"
	pypiHTMLType   = "text/html"
)

// pypiUpstream serves every set of a pypi tree.
type pypiUpstream struct {
	tree  string
	pages map[string]pkgObject // the upstream's page, by project
	files map[string]pkgObject // wheels and .metadata, by upstream path
}

func (pypiFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &pypiUpstream{tree: tree, pages: map[string]pkgObject{}, files: map[string]pkgObject{}}
	for _, p := range t.Packages {
		if len(p.Metadata) != 3 || len(p.Files) != 1 {
			continue // not a package this generator wrote
		}
		u.pages[p.Name] = p.Metadata[pypiUpstreamPage]
		meta, wheel := p.Metadata[pypiCoreMetadata], p.Files[0]
		u.files[meta.Upstream] = meta
		u.files[wheel.Upstream] = wheel
	}
	return u
}

func (u *pypiUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the bench's index is read-only", http.StatusMethodNotAllowed)
		return
	}
	if o, ok := u.files[r.URL.Path]; ok {
		serveObject(w, r, u.tree, o, "application/octet-stream")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/simple/")
	name, slash := strings.CutSuffix(rest, "/")
	page, known := u.pages[name]
	switch {
	case !ok || !known:
		http.NotFound(w, r)
	case !slash:
		// As pypi.org does: the project's URL ends in a slash.
		http.Redirect(w, r, "/simple/"+name+"/", http.StatusMovedPermanently)
	case pypiPrefersJSON(r.Header.Get("Accept")):
		w.Header().Set("Vary", "Accept")
		serveObject(w, r, u.tree, page, pypiJSONType)
	default:
		u.serveHTML(w, r, page)
	}
}

// serveHTML answers the PEP 503 form of a page, written from its JSON: an
// anchor per file, with the hash as the fragment and the attributes of PEP
// 503, 658 and 714. The links are the JSON's, relative to the page.
func (u *pypiUpstream) serveHTML(w http.ResponseWriter, r *http.Request, page pkgObject) {
	b, err := os.ReadFile(filepath.Join(u.tree, filepath.FromSlash(page.File)))
	var doc struct {
		Name  string `json:"name"`
		Files []struct {
			Filename       string            `json:"filename"`
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython *string           `json:"requires-python"`
			CoreMetadata   json.RawMessage   `json:"core-metadata"`
		} `json:"files"`
	}
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	if err != nil {
		http.Error(w, "the tree's page "+page.File+" is not readable", http.StatusInternalServerError)
		return
	}
	var s strings.Builder
	s.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"1.1\">\n    <title>Links for ")
	s.WriteString(html.EscapeString(doc.Name) + "</title>\n  </head>\n  <body>\n    <h1>Links for " + html.EscapeString(doc.Name) + "</h1>\n")
	for _, f := range doc.Files {
		s.WriteString(`    <a href="` + html.EscapeString(f.URL+"#sha256="+f.Hashes["sha256"]) + `"`)
		if f.RequiresPython != nil {
			s.WriteString(` data-requires-python="` + html.EscapeString(*f.RequiresPython) + `"`)
		}
		// core-metadata is false or an object of hashes; false leaves no
		// hash, and the anchor says nothing.
		var meta map[string]string
		_ = json.Unmarshal(f.CoreMetadata, &meta)
		if m := meta["sha256"]; m != "" {
			s.WriteString(` data-core-metadata="sha256=` + m + `" data-dist-info-metadata="sha256=` + m + `"`)
		}
		s.WriteString(">" + html.EscapeString(f.Filename) + "</a><br />\n")
	}
	s.WriteString("  </body>\n</html>\n")
	w.Header().Set("Content-Type", pypiHTMLType+"; charset=utf-8")
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Content-Length", strconv.Itoa(s.Len()))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(s.String()))
	}
}

// pypiPrefersJSON is the index's content negotiation (PEP 691): JSON when
// the client names its media type with a quality at least that of either
// HTML form; HTML otherwise, including for no Accept and for */*, as
// pypi.org does for a client that never heard of PEP 691.
func pypiPrefersJSON(accept string) bool {
	qJSON, qHTML := 0.0, 0.0
	for _, part := range strings.Split(accept, ",") {
		params := strings.Split(part, ";")
		media := strings.ToLower(strings.TrimSpace(params[0]))
		q := 1.0
		for _, p := range params[1:] {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.TrimSpace(k) == "q" {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		switch media {
		case pypiJSONType:
			qJSON = max(qJSON, q)
		case pypiHTMLv1Type, pypiHTMLType, "text/*", "*/*":
			qHTML = max(qHTML, q)
		}
	}
	return qJSON > 0 && qJSON >= qHTML
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/pypi_upstream_test.go test/bench/loadgen/pypi_upstream.go
git commit -F - <<'EOF'
feat(bench): the pypi scenario's upstream: GET /simple/<project>/ answers the PEP 691 JSON page from disk as generated to a client that prefers JSON (pip's and the mirror's Accept) and the PEP 503 HTML form written from it otherwise, with a 301 to the slash; the chosen wheel and its .metadata from disk at /packages/<aa>/<bb>/<rest>/<file>, with Range and HEAD; every request counted under its decoded path

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 9: pypi installs and registration

**Files:**
- Create: `test/bench/loadgen/pypi_install_test.go`
- Create: `test/bench/loadgen/pypi_integration_test.go`
- Modify (whole file given): `test/bench/loadgen/pypi_profile_test.go`
- Create: `test/bench/loadgen/pypi_install.go`

**Interfaces:**
- Consumes: Tasks 1, 7, 8.
- Produces: `pypiFormat.install` (pip's `Accept`, page, `.metadata`, wheel at the URLs the page gives), registration of `pypi`, its integration row.

Spec §4.2 and §10.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/pypi_install_test.go`:

```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// pypiProxy is a pypi pull-through cache in a few dozen lines, the way
// KissMirror's pypi format behaves where the bench looks: a project page is
// asked of the upstream once, with the mirror's Accept, and served as the
// mirror renders it (pypiRenderAsMirror); a file or its .metadata is asked
// once, at the URL the held page gives, and a file asked for before its page
// makes the proxy fetch the page first (pypi spec §8.4). With rewrite false
// it serves the upstream's page as it came, the mistake the install must
// catch.
type pypiProxy struct {
	upstream string // http://host:port; the index is at /simple/
	rewrite  bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newPyPIProxy(t *testing.T, upstream string, rewrite bool) *httptest.Server {
	t.Helper()
	p := &pypiProxy{upstream: upstream, rewrite: rewrite, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

// fetch returns what the proxy holds for key, asking the upstream at target
// with accept the first time; state is miss or hit.
func (p *pypiProxy) fetch(key, target, accept string) ([]byte, string, bool) {
	p.mu.Lock()
	fill := p.fills[key]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[key] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, ok := p.held[key]
	p.mu.Unlock()
	if ok {
		return body, "hit", true
	}
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", false
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	p.mu.Lock()
	p.held[key] = body
	p.mu.Unlock()
	return body, "miss", true
}

func (p *pypiProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/pypi/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body []byte
	var state string
	answered := false
	if project, isPage := strings.CutPrefix(path, "simple/"); isPage {
		project = strings.TrimSuffix(project, "/")
		pageURL := p.upstream + "/simple/" + project + "/"
		body, state, answered = p.fetch("page/"+project, pageURL, pypiMirrorAccept)
		if answered && p.rewrite {
			var err error
			body, err = pypiRenderAsMirror(body, pageURL, "seed", project)
			answered = err == nil
		}
		w.Header().Set("Content-Type", pypiJSONType)
	} else if rest, isFile := strings.CutPrefix(path, "files/seed/"); isFile {
		body, state, answered = p.file(rest)
	}
	if !answered {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

// file serves <project>/<file> or <project>/<file>.metadata from the URL
// the project's page gives the file.
func (p *pypiProxy) file(rest string) ([]byte, string, bool) {
	project, name, _ := strings.Cut(rest, "/")
	pageURL := p.upstream + "/simple/" + project + "/"
	page, _, ok := p.fetch("page/"+project, pageURL, pypiMirrorAccept)
	if !ok {
		return nil, "", false
	}
	var doc pypiDoc
	if json.Unmarshal(page, &doc) != nil {
		return nil, "", false
	}
	dist := strings.TrimSuffix(name, metadataExt)
	for _, f := range doc.Files {
		if f.Filename != dist {
			continue
		}
		base, _ := url.Parse(pageURL)
		ref, err := url.Parse(f.URL)
		if err != nil {
			return nil, "", false
		}
		return p.fetch("file/"+rest, base.ResolveReference(ref).String()+strings.TrimPrefix(name, dist), "")
	}
	return nil, "", false
}

func TestPyPIIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("pypi"); !ok || f.name() != "pypi" {
		t.Fatal("pypi is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "pypi", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  pypi:\n    format: pypi\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/simple/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
	if pypiAccept.Get("Accept") != pypiPipAccept {
		t.Errorf("pip's Accept is %q", pypiAccept.Get("Accept"))
	}
}

// TestAPyPIInstallAsPipDoesIt: through a proxy that renders pages as the
// mirror does, an install is the page with pip's Accept, then the chosen
// wheel's .metadata, then the wheel, both at the link the page gave, each
// checked; the proxy fetched each of the three once.
func TestAPyPIInstallAsPipDoesIt(t *testing.T) {
	tr, up, srv, tree := pypiTinyUpstream(t)
	rec := &recorder{h: newPyPIProxy(t, srv.URL, true).Config.Handler}
	mirror := httptest.NewServer(rec)
	defer mirror.Close()
	c := newPkgClient(pkgClientOptions{Mirror: mirror.URL, Prefix: "pypi", Timeout: time.Minute, VerifyFiles: true})
	defer c.close()
	for _, p := range tr.Packages {
		fs := pypiFormat{}.install(context.Background(), c, &p)
		if err := fetchesErr(fs); err != nil || len(fs) != 3 {
			t.Fatalf("%s: %d fetches, %v", p.Name, len(fs), err)
		}
		served, meta, wheel := p.Metadata[pypiServed], p.Metadata[pypiCoreMetadata], p.Files[0]
		if fs[0].Class != classMetadata || fs[0].Path != served.Path || fs[0].N != served.Size || fs[0].Cache != "miss" ||
			fs[1].Class != classMetadata || fs[1].Path != meta.Path || fs[1].N != meta.Size ||
			fs[2].Class != classFile || fs[2].Path != wheel.Path || fs[2].N != wheel.Size {
			t.Errorf("%s: fetches %+v", p.Name, fs)
		}
		if served.Size == int64(len(mustReadFile(t, filepath.Join(tree, p.Metadata[pypiUpstreamPage].File)))) {
			t.Errorf("%s: the served page is the upstream's size: nothing was rewritten", p.Name)
		}
	}
	p := tr.Packages[0]
	want := []string{
		"GET /pypi/simple/" + p.Name + "/ " + pypiPipAccept,
		"GET /pypi/" + p.Metadata[pypiCoreMetadata].Path + " ",
		"GET /pypi/" + p.Files[0].Path + " ",
	}
	if len(rec.seen) != 9 || strings.Join(rec.seen[:3], "\n") != strings.Join(want, "\n") {
		t.Errorf("requests\n%s\nwant first\n%s", strings.Join(rec.seen, "\n"), strings.Join(want, "\n"))
	}
	for path, n := range up.snapshot() {
		if n != 1 {
			t.Errorf("the upstream saw %s %d times", path, n)
		}
	}
	if fs := (pypiFormat{}).install(context.Background(), c, &p); fetchesErr(fs) != nil || fs[0].Cache != "hit" || fs[2].Cache != "hit" {
		t.Errorf("a second install: %+v", fs)
	}
}

// TestAPyPIInstallChecksWhatItIsServed: a mirror that served the upstream's
// page as it came, a page one byte off, a .metadata one byte off and a
// short wheel each fail the install, and say why.
func TestAPyPIInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := pypiTinyUpstream(t)
	p := &tr.Packages[0]
	ask := func(mirror string) error {
		c := newPkgClient(pkgClientOptions{Mirror: mirror, Prefix: "pypi", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(pypiFormat{}.install(context.Background(), c, p))
	}
	good := newPyPIProxy(t, up.URL, true)
	if err := ask(good.URL); err != nil {
		t.Fatalf("through a rendering proxy: %v", err)
	}
	if err := ask(newPyPIProxy(t, up.URL, false).URL); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a proxy that did not rewrite: %v", err)
	}
	tamper := func(change func(path string, b []byte) []byte) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequest(http.MethodGet, good.URL+r.URL.Path, nil)
			req.Header.Set("Accept", r.Header.Get("Accept"))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for what, c := range map[string]struct {
		change func(path string, b []byte) []byte
		want   string
	}{
		"a page one byte off": {func(path string, b []byte) []byte {
			if strings.Contains(path, "/simple/") {
				return bytes.Replace(b, []byte(`"name"`), []byte(`"Name"`), 1)
			}
			return b
		}, "digest is not"},
		"a .metadata one byte off": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, metadataExt) {
				return bytes.Replace(b, []byte("Name:"), []byte("name:"), 1)
			}
			return b
		}, "digest is not"},
		"a short wheel": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".whl") {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
	} {
		if err := ask(tamper(c.change)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestPyPIFileURL(t *testing.T) {
	page := "http://m/pypi/simple/a/"
	body := []byte(`{"files":[{"filename":"a-1.0.tar.gz","hashes":{"sha256":"00"},"url":"../../files/seed/a/a-1.0.tar.gz#sha256=00"},` +
		`{"filename":"a-1.0-py3-none-any.whl","hashes":{"sha256":"11"},"url":"../../files/seed/a/a-1.0-py3-none-any.whl#sha256=11"},` +
		`{"filename":"a-1.1-py3-none-any.whl","url":"https://elsewhere/a-1.1-py3-none-any.whl"}]}`)
	for name, want := range map[string]string{
		"a-1.0-py3-none-any.whl": "http://m/pypi/files/seed/a/a-1.0-py3-none-any.whl",
		"a-1.0.tar.gz":           "http://m/pypi/files/seed/a/a-1.0.tar.gz",
		"a-1.1-py3-none-any.whl": "https://elsewhere/a-1.1-py3-none-any.whl",
		"a-1.0":                  "",
	} {
		if got, ok := pypiFileURL(body, page, name); got != want || ok != (want != "") {
			t.Errorf("pypiFileURL(%s) = %q, %v", name, got, ok)
		}
	}
	c := newPkgClient(pkgClientOptions{Mirror: "http://m", Prefix: "pypi"})
	if u, _ := pypiFileURL(body, page, "a-1.1-py3-none-any.whl"); func() bool { _, under := c.pathOf(u); return under }() {
		t.Error("a link off the mirror reads as the mirror's")
	}
}

// TestPyPIPhasesThroughAProxy: seed, a cold storm and a warm run of the
// tiny profile through the pypi proxy, which behaves as the mirror's pypi
// format does where the phases look: the integration test runs the same
// against the real binary. --lockfile does not apply.
func TestPyPIPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := pypiTinyProfile(t, dir)
	mirror := newPyPIProxy(t, "http://"+listen, true)
	common := []string{"--format", "pypi", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2"}, common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	out := filepath.Join(dir, "cold.json")
	if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out, "--lockfile"}, common...),
		io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--lockfile does not apply") {
		t.Errorf("cold --lockfile: %v", err)
	}
	var log strings.Builder
	if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--out", out}, common...), &log, testLog{t}); err != nil {
		t.Fatalf("cold: %v\n%s", err, log.String())
	}
	var r pkgColdResults
	readJSON(t, out, &r)
	// Three projects: each a page, a .metadata and a wheel the mirror
	// fetched once.
	if r.Installs != 12 || r.Failed != 0 || r.Paths != 9 || r.FetchesPerPath["1"] != 9 {
		t.Errorf("cold = %+v", r)
	}
	out = filepath.Join(dir, "run.json")
	log.Reset()
	if err := runCmd([]string{"--format", "pypi", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	res := readResults(t, out)
	if res.Pkg == nil || res.Pkg.Profile != "pypi-tiny" || res.Pkg.Packages != 6 || res.Total.Errors != 0 || res.Pkg.Installs == 0 ||
		res.Pkg.RenderCache.Documents != 6 || !res.Pkg.RenderCache.Inside || !strings.Contains(res.Pkg.RenderCache.Text, "6 projects") {
		t.Errorf("run = %+v, %+v, errors %v", res, res.Pkg, res.ErrorSamples)
	}
	// Two metadata requests per wheel, and up to two more per client for
	// the installs the end of the window cut short.
	if meta, files := res.Classes[classMetadata].Requests, res.Classes[classFile].Requests; meta < 2*files || meta > 2*files+2*3 {
		t.Errorf("%d metadata and %d file requests: an install is a page, a .metadata and a wheel",
			res.Classes[classMetadata].Requests, res.Classes[classFile].Requests)
	}
}
```

`test/bench/loadgen/pypi_integration_test.go`:

```go
//go:build bench

package main

// pypi's row of the package formats' integration test
// (pkg_integration_test.go): the tiny profile of the unit tests, seeded,
// stormed and run against the real binary.
func init() { pkgIntegrations["pypi"] = pkgIntegration{profile: pypiTinyProfile} }
```

`test/bench/loadgen/pypi_profile_test.go`:

```go
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pypiTinyProfile writes a profile of three projects small enough for a
// unit test: a pure-Python one with its sizes reachable exactly, a binary
// one with more wheels in a release than python and platform pairs (build
// numbers), and one whose recorded page is smaller than its entries.
func pypiTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "pypi-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "projects": [
		{"name": "tiny-requests", "source": "test", "files": 5, "versions": 3, "page": 6000, "wheel_tag": "py3-none-any", "wheel": 4000, "metadata": 900},
		{"name": "native", "source": "test", "files": 70, "versions": 1, "page": 60000, "wheel_tag": "cp312-cp312-manylinux_2_28_x86_64", "wheel": 70000, "metadata": 3000},
		{"name": "small", "source": "test", "files": 2, "versions": 2, "page": 10, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustPyPIProfile(t *testing.T, path string) *pypiProfile {
	t.Helper()
	p, err := pypiFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*pypiProfile)
}

// TestTheCommittedPyPIProfiles: pypi.json has the ten projects of spec
// §3.1, pypi-small.json five of them as they are there, each recorded from
// pypi.org on 2026-09-25, and the embedded copies answer away from the
// repository.
func TestTheCommittedPyPIProfiles(t *testing.T) {
	full := mustPyPIProfile(t, "profiles/pypi.json")
	small := mustPyPIProfile(t, "profiles/pypi-small.json")
	if len(full.Projects) != 10 || len(small.Projects) != 5 {
		t.Fatalf("%d and %d projects, want 10 and 5", len(full.Projects), len(small.Projects))
	}
	byName := map[string]pypiProfileProject{}
	for _, x := range full.Projects {
		byName[x.Name] = x
		if !strings.Contains(x.Source, "recorded 2026-09-25") || !strings.Contains(x.Source, "https://pypi.org/simple/"+x.Name+"/") {
			t.Errorf("%s: source %q", x.Name, x.Source)
		}
	}
	for _, want := range []string{"requests", "urllib3", "numpy", "pandas", "django", "boto3", "botocore", "cryptography", "torch"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("pypi.json has no %s", want)
		}
	}
	if byName["torch"].Wheel < 100<<20 || byName["botocore"].Files < 1000 || byName["boto3"].Files < 1000 {
		t.Errorf("the heavy wheel and the pages of thousands of files are missing: %+v", byName)
	}
	for _, x := range small.Projects {
		if byName[x.Name] != x {
			t.Errorf("pypi-small's %s is not pypi.json's", x.Name)
		}
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"pypi-small", "profiles/pypi-small.json"} {
		if p := mustPyPIProfile(t, name); len(p.Projects) != 5 {
			t.Errorf("%s: the embedded pypi-small has %d projects", name, len(p.Projects))
		}
	}
	if _, err := (pypiFormat{}).readProfile("profiles/npm-small.json"); err == nil {
		t.Error("an npm profile was read as pypi's")
	}
}

func TestAPyPIProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	ok := `"files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1`
	for name, body := range map[string]string{
		"version": `{"v": 2, "projects": [{"name": "a", ` + ok + `}]}`,
		"empty":   `{"v": 1, "projects": []}`,
		"name":    `{"v": 1, "projects": [{"name": "Django", ` + ok + `}]}`,
		"under":   `{"v": 1, "projects": [{"name": "a_b", ` + ok + `}]}`,
		"twice":   `{"v": 1, "projects": [{"name": "a", ` + ok + `}, {"name": "a", ` + ok + `}]}`,
		"tag":     `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3", "wheel": 1, "metadata": 1}]}`,
		"files":   `{"v": 1, "projects": [{"name": "a", "files": 1, "versions": 2, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}]}`,
		"sizes":   `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 0}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (pypiFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

// pypiDoc is what the tests read of a generated page.
type pypiDoc struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
	Meta     struct {
		APIVersion string `json:"api-version"`
	} `json:"meta"`
	Files []struct {
		Filename     string            `json:"filename"`
		URL          string            `json:"url"`
		Hashes       map[string]string `json:"hashes"`
		CoreMetadata json.RawMessage   `json:"core-metadata"`
		DistInfo     json.RawMessage   `json:"data-dist-info-metadata"`
		Size         int64             `json:"size"`
		Yanked       bool              `json:"yanked"`
	} `json:"files"`
}

func readPyPIDoc(t *testing.T, b []byte) pypiDoc {
	t.Helper()
	var d pypiDoc
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// pypiMirrorRender is the mirror's JSON rendering of a JSON upstream's page
// (internal/format/pypi/render.go, RenderJSON), written again from its
// description: the document and each file entry decoded as objects and
// encoded again by Go — keys sorted, compact, <, > and & escaped — with
// each entry's url resolved against the page's URL and replaced by
// ../../files/<upstream>/<project>/<file>#sha256=<hex>. It checks, without
// the binary, that a page's served.json is what the mirror will serve.
func pypiMirrorRender(t *testing.T, upstream []byte, pageURL, upstreamName, project string) []byte {
	t.Helper()
	out, err := pypiRenderAsMirror(upstream, pageURL, upstreamName, project)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// pypiRenderAsMirror is pypiMirrorRender for a handler, which cannot stop
// a test.
func pypiRenderAsMirror(upstream []byte, pageURL, upstreamName, project string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(upstream, &doc); err != nil {
		return nil, err
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(doc["files"], &files); err != nil {
		return nil, err
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		var name, href string
		var hashes map[string]string
		if json.Unmarshal(f["filename"], &name) != nil || json.Unmarshal(f["url"], &href) != nil || json.Unmarshal(f["hashes"], &hashes) != nil {
			return nil, fmt.Errorf("an entry of %s is not readable", project)
		}
		ref, err := url.Parse(href)
		if err != nil || base.ResolveReference(ref).Host != base.Host {
			return nil, fmt.Errorf("%s: url %q is not on the upstream's host", name, href)
		}
		link, _ := json.Marshal("../../files/" + upstreamName + "/" + project + "/" + name + "#sha256=" + hashes["sha256"])
		f["url"] = link
	}
	if doc["files"], err = json.Marshal(files); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// TestTheGeneratedPagesAreValid: each project's upstream page is valid PEP
// 691 JSON of the recorded size, lists the recorded files and versions
// under unique names, quotes the chosen wheel's own sha256 and its
// .metadata's, with a url that resolves to where the upstream keeps it;
// served.json is the mirror's rendering of it; the wheel and the .metadata
// have the recorded sizes.
func TestTheGeneratedPagesAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Packages) != 3 {
		t.Fatalf("%d packages", len(tr.Packages))
	}
	for i, pk := range tr.Packages {
		x := prof.Projects[i]
		served, meta, up, wheel := pk.Metadata[pypiServed], pk.Metadata[pypiCoreMetadata], pk.Metadata[pypiUpstreamPage], pk.Files[0]
		if pk.Name != "bench1-"+x.Name || served.Path != "simple/"+pk.Name+"/" || served.Upstream != "/simple/"+pk.Name+"/" || !served.Rendered ||
			up.Upstream != "" || up.Rendered || meta.Rendered || meta.Path != wheel.Path+".metadata" || meta.Upstream != wheel.Upstream+".metadata" ||
			!strings.HasPrefix(wheel.Path, "files/seed/"+pk.Name+"/") || !strings.HasPrefix(wheel.Upstream, "/packages/") {
			t.Errorf("%s: objects %+v", x.Name, pk)
		}
		if x.Name != "small" && (up.Size != x.Page || meta.Size != x.Metadata) {
			t.Errorf("%s: a page of %d bytes and metadata of %d, the profile says %d and %d", x.Name, up.Size, meta.Size, x.Page, x.Metadata)
		}
		if wheel.Size != x.Wheel {
			t.Errorf("%s: a wheel of %d bytes, want %d", x.Name, wheel.Size, x.Wheel)
		}
		upBody := mustReadFile(t, filepath.Join(tree, up.File))
		d := readPyPIDoc(t, upBody)
		if d.Name != pk.Name || len(d.Files) != x.Files || len(d.Versions) != x.Versions || d.Meta.APIVersion != "1.1" {
			t.Errorf("%s: name %s, %d files, %d versions, api %s", x.Name, d.Name, len(d.Files), len(d.Versions), d.Meta.APIVersion)
		}
		seen := map[string]bool{}
		chosen := 0
		for _, f := range d.Files {
			if seen[f.Filename] || !strings.HasPrefix(f.Filename, strings.ReplaceAll(pk.Name, "-", "_")+"-") || len(f.Hashes["sha256"]) != 64 {
				t.Errorf("%s: entry %s", x.Name, f.Filename)
			}
			seen[f.Filename] = true
			if string(f.CoreMetadata) != string(f.DistInfo) {
				t.Errorf("%s: the two spellings of core-metadata differ", f.Filename)
			}
			if f.Filename != wheel.Path[strings.LastIndex(wheel.Path, "/")+1:] {
				continue
			}
			chosen++
			wb := mustReadFile(t, filepath.Join(tree, wheel.File))
			mb := mustReadFile(t, filepath.Join(tree, meta.File))
			ws, ms := sha256.Sum256(wb), sha256.Sum256(mb)
			if f.Hashes["sha256"] != hex.EncodeToString(ws[:]) || string(f.CoreMetadata) != `{"sha256":"`+hex.EncodeToString(ms[:])+`"}` ||
				f.Size != x.Wheel {
				t.Errorf("%s: the chosen wheel's entry %+v does not describe it", x.Name, f)
			}
			base, _ := url.Parse("http://upstream.test" + served.Upstream)
			ref, _ := url.Parse(f.URL)
			if u := base.ResolveReference(ref); u.Host != "upstream.test" || u.Path != wheel.Upstream {
				t.Errorf("%s: url %s resolves to %s, want %s", x.Name, f.URL, u, wheel.Upstream)
			}
		}
		if chosen != 1 {
			t.Errorf("%s: the chosen wheel is listed %d times", x.Name, chosen)
		}
		want := pypiMirrorRender(t, upBody, "http://upstream.test"+served.Upstream, "seed", pk.Name)
		if got := mustReadFile(t, filepath.Join(tree, served.File)); string(got) != string(want) {
			t.Errorf("%s: served.json is not the mirror's rendering of the page:\n%.300s\n%.300s", x.Name, got, want)
		}
		if !strings.HasPrefix(string(mustReadFile(t, filepath.Join(tree, meta.File))), "Metadata-Version: 2.4\nName: "+pk.Name+"\n") {
			t.Errorf("%s: the .metadata does not start as core metadata does", x.Name)
		}
	}
	docs, bytes := prof.rendered()
	if docs != 3 || bytes != 66010 || prof.packages() != 3 {
		t.Errorf("rendered = %d, %d", docs, bytes)
	}
}

// TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint: the same seed
// gives the same digests, another seed another wheel, and a cold round's
// projects share no name and no digest with the warm set.
func TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string) map[string]string {
		tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", seed, set, 2, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				out[o.File] = o.Digest
			}
		}
		return out
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet)
	b := digests(filepath.Join(dir, "b"), 1, warmSet)
	c := digests(filepath.Join(dir, "c"), 2, warmSet)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1))
	if len(a) != 24 {
		t.Fatalf("%d objects, want 24 (two copies of three projects, four objects each)", len(a))
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if strings.HasSuffix(file, ".whl") && c[file] == d {
			t.Errorf("%s: the same wheel from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

// TestPyPIWorkingSets: the render cache is the mirror's (256 pages, no
// byte bound), and overflow is reached by count: 52 copies of the ten
// projects, 103 of the five small ones.
func TestPyPIWorkingSets(t *testing.T) {
	f := pypiFormat{}
	if rc := f.renderCache(); rc.Documents != 256 || rc.Bytes != 0 || rc.What != "projects" || f.defaultProfile() != "profiles/pypi.json" || f.lockfile() {
		t.Errorf("render cache %+v, profile %s, lockfile %v", rc, f.defaultProfile(), f.lockfile())
	}
	for profile, want := range map[string]int{"profiles/pypi.json": 52, "profiles/pypi-small.json": 103} {
		p := mustPyPIProfile(t, profile)
		if n, err := copiesFor(f, p, workingSetOverflow); n != want || err != nil {
			t.Errorf("%s: overflow at %d copies (%v), want %d", profile, n, err, want)
		}
		if n, _ := copiesFor(f, p, workingSetFit); n != 1 {
			t.Errorf("%s: fit at %d copies", profile, n)
		}
	}
}

// TestTheCommittedPyPIPagesReachTheirSizes: every project of pypi.json
// generates a page of exactly its recorded size, so that the generator's
// entries are no larger than pypi.org's.
func TestTheCommittedPyPIPagesReachTheirSizes(t *testing.T) {
	for _, x := range mustPyPIProfile(t, "profiles/pypi.json").Projects {
		versions := make([]string, x.Versions)
		for i := range versions {
			versions[i] = npmVersion(i)
		}
		project := pypiBenchName(coldSet(10), 99, x.Name)
		wheel := pypiDist(project) + "-" + versions[len(versions)-1] + "-" + x.WheelTag + ".whl"
		p := pypiPage{project: project, versions: versions,
			entries: pypiEntries(project, versions, x, wheel, strings.Repeat("a", 64), x.Wheel, strings.Repeat("b", 64))}
		p.pad(x.Page)
		if n := len(p.render(false)); int64(n) != x.Page || len(p.entries) != x.Files {
			t.Errorf("%s: a page of %d bytes and %d files, want %d and %d", x.Name, n, len(p.entries), x.Page, x.Files)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: pypiFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/pypi_install.go`:

```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// One pypi install (bench packages spec §4.2), as pip does it for a
// requirement it resolves to one wheel: the project page with pip's PEP 691
// Accept, which the mirror answers with its JSON rendering, then the chosen
// wheel's PEP 658 .metadata and the wheel itself, both at the URL the page
// gives. The URL is read from the page as it was served, so an install also
// checks that the mirror's link points at the mirror; the page itself is
// checked byte for byte against the rendering the generator wrote.

func init() { registerPkgFormat(pypiFormat{}) }

// pypiAccept is pip's own Accept for a project page
// (pip/_internal/index/collector.py).
var pypiAccept = http.Header{"Accept": []string{pypiJSONType + ", " + pypiHTMLv1Type + "; q=0.1, " + pypiHTMLType + "; q=0.01"}}

// repoYAML points the bench repo at the upstream's simple index, as a pypi
// upstream is the URL one would give pip as --index-url; the upstream is
// named as the links of the served pages expect it (pypiUpstreamName).
func (pypiFormat) repoYAML(upstream string) string {
	return "format: pypi\nupstreams:\n  - name: " + pypiUpstreamName + "\n    url: \"" + upstream + "simple/\"\n    ttl: 8760h\n"
}

// prepare: pip has nothing to do before its installs.
func (pypiFormat) metadataRow() string {
	return "the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), " +
		"and the wheel's .metadata, sent from the store with sendfile: half the requests each"
}

func (pypiFormat) prepare(context.Context, *pkgClient, []pkgObject) []pkgFetch { return nil }

func (pypiFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	served, meta, wheel := p.Metadata[pypiServed], p.Metadata[pypiCoreMetadata], p.Files[0]
	page := c.url(served.Path)
	f, body := c.metadata(ctx, page, served.Path, pypiAccept)
	verifyBody(&f, body, served)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	name := wheel.Path[strings.LastIndexByte(wheel.Path, '/')+1:]
	u, ok := pypiFileURL(body, page, name)
	if path, under := c.pathOf(u); !ok || !under || path != wheel.Path {
		f.Err = fmt.Errorf("loadgen: get %s: the page's link to %s resolves to %q, not %s: the mirror did not point it at itself",
			served.Path, name, u, c.url(wheel.Path))
		return []pkgFetch{f}
	}
	// PEP 658: the metadata is at the file's URL, without its fragment, and
	// .metadata; the page's core-metadata hash was checked with the page.
	m, body := c.metadata(ctx, u+metadataExt, meta.Path, nil)
	verifyBody(&m, body, meta)
	if m.Err != nil {
		return []pkgFetch{f, m}
	}
	return []pkgFetch{f, m, c.file(ctx, u, wheel)}
}

// pypiFileURL reads the link to the file named name out of a served JSON
// page and resolves it against the page's URL, without its fragment. The
// url of an entry comes after its filename, as the keys are sorted. It
// reads the bytes rather than decoding the page: a warm run asks for
// hundreds of megabytes of pages a second, and the digest has already been
// checked.
func pypiFileURL(body []byte, page, name string) (string, bool) {
	at := bytes.Index(body, []byte(`"filename":"`+name+`"`))
	if at < 0 {
		return "", false
	}
	key := []byte(`"url":"`)
	start := bytes.Index(body[at:], key)
	if start < 0 {
		return "", false
	}
	start += at + len(key)
	end := bytes.IndexByte(body[start:], '"')
	if end < 0 {
		return "", false
	}
	link := string(body[start : start+end])
	base, err := url.Parse(page)
	ref, err2 := url.Parse(link)
	if err != nil || err2 != nil || strings.Contains(link, `\`) {
		return "", false
	}
	u := base.ResolveReference(ref)
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `make build && gofmt -l test/bench/loadgen && go vet -tags bench ./test/bench/loadgen/ && go test -race -count=1 -tags bench ./test/bench/loadgen/`
Expected: `ok` (the integration test's row for this format included).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/pypi_install_test.go test/bench/loadgen/pypi_integration_test.go test/bench/loadgen/pypi_profile_test.go test/bench/loadgen/pypi_install.go
git commit -F - <<'EOF'
feat(bench): pypi installs and the pypi scenario's wiring: the project page with pip's Accept, checked byte for byte against the rendering the generator wrote, then the chosen wheel's .metadata and the wheel at the link the served page gives, which must resolve to the mirror; --lockfile does not apply (the mirror would never fetch the .metadata); pypi registered, with its bench repo for repo-config (upstream seed at <seed>/simple/) and its integration row

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 10: The apt profile and generator

**Files:**
- Create: `test/bench/loadgen/apt_profile_test.go`
- Create: `test/bench/loadgen/apt_profile.go`
- Create: `test/bench/loadgen/profiles/apt-small.json`
- Create: `test/bench/loadgen/profiles/apt.json`

**Interfaces:**
- Consumes: Task 1's driver.
- Produces: `aptFormat` (profile and generate parts), `profiles/apt.json` (noble main amd64), `profiles/apt-small.json`.

Spec §3 and §10: `Packages` plain and gzip, the `Release` SHA256 table, `InRelease` in a clearsigned framing with a placeholder signature, by-hash paths, pool `.deb` files for the sampled packages.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/apt_profile_test.go`:

```go
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1" //nolint:gosec // the SHA1 a stanza quotes
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// aptTinyProfile writes a profile of one suite of twelve stanzas, six of
// them sampled (two installs), small enough for a unit test and with sizes
// the generator reaches exactly.
func aptTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "apt-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "source": "test", "entries": 12,
		"packages_bytes": 14000, "packages_gz_bytes": 4000, "inrelease_bytes": 3000,
		"sample": [
			{"name": "zlib1g", "size": 6000},
			{"name": "libc6", "size": 70000},
			{"name": "tzdata", "size": 1},
			{"name": "python3.12", "size": 30000},
			{"name": "g++", "size": 900},
			{"name": "bash", "size": 12000}
		]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustAPTProfile(t *testing.T, path string) *aptProfile {
	t.Helper()
	p, err := aptFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*aptProfile)
}

// TestTheCommittedAPTProfiles: apt.json is noble's main/binary-amd64 as
// recorded on 2026-09-25 (spec §3.1), with fifty-one .deb sizes spread from
// a couple of kilobytes to tens of megabytes; apt-small.json is the same
// suite at a few hundred stanzas with fifteen of those packages, as they
// are there; the embedded copies answer away from the repository.
func TestTheCommittedAPTProfiles(t *testing.T) {
	full := mustAPTProfile(t, "profiles/apt.json")
	small := mustAPTProfile(t, "profiles/apt-small.json")
	if full.Entries != 6099 || full.PackagesBytes != 7165069 || full.PackagesGzBytes != 1808488 || full.InReleaseBytes != 255850 ||
		len(full.Sample) != 51 || full.packages() != 17 {
		t.Errorf("apt.json = %d entries, %d/%d bytes, InRelease %d, %d sampled", full.Entries, full.PackagesBytes,
			full.PackagesGzBytes, full.InReleaseBytes, len(full.Sample))
	}
	if !strings.Contains(full.Source, "recorded 2026-09-25") || !strings.Contains(full.Source, "archive.ubuntu.com") {
		t.Errorf("apt.json: source %q", full.Source)
	}
	sizes := make([]int64, len(full.Sample))
	byName := map[string]int64{}
	for i, x := range full.Sample {
		sizes[i] = x.Size
		byName[x.Name] = x.Size
	}
	if !slices.IsSorted(sizes) || sizes[0] > 4<<10 || sizes[len(sizes)-1] < 10<<20 {
		t.Errorf("apt.json's sample is not spread from kilobytes to megabytes: %v", sizes)
	}
	if small.Entries < 100 || small.Entries >= 1000 || len(small.Sample) != 15 || small.InReleaseBytes != full.InReleaseBytes ||
		!strings.Contains(small.Source, "2026-09-25") {
		t.Errorf("apt-small.json = %d entries, %d sampled, InRelease %d, source %q", small.Entries, len(small.Sample),
			small.InReleaseBytes, small.Source)
	}
	for _, x := range small.Sample {
		if byName[x.Name] != x.Size {
			t.Errorf("apt-small's %s is not apt.json's", x.Name)
		}
	}
	if f := (aptFormat{}); f.defaultProfile() != "profiles/apt.json" || f.lockfile() || f.renderCache() != (renderCache{}) {
		t.Errorf("profile %s, lockfile %v, render cache %+v", f.defaultProfile(), f.lockfile(), f.renderCache())
	}
	if _, err := copiesFor(aptFormat{}, full, workingSetOverflow); err == nil || !strings.Contains(err.Error(), "no render cache") {
		t.Errorf("an overflow working set of apt: %v", err)
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"apt-small", "profiles/apt-small.json"} {
		if p := mustAPTProfile(t, name); len(p.Sample) != 15 {
			t.Errorf("%s: the embedded apt-small samples %d packages", name, len(p.Sample))
		}
	}
	if _, err := (aptFormat{}).readProfile("profiles/npm-small.json"); err == nil {
		t.Error("an npm profile was read as apt's")
	}
}

func TestAnAPTProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	sample := func(names ...string) string {
		var s []string
		for _, n := range names {
			s = append(s, `{"name": "`+n+`", "size": 10}`)
		}
		return "[" + strings.Join(s, ",") + "]"
	}
	sizes := `"packages_bytes": 1000, "packages_gz_bytes": 100, "inrelease_bytes": 1000`
	for name, body := range map[string]string{
		"version":  `{"v": 2, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"empty":    `{"v": 1, "entries": 3, ` + sizes + `, "sample": []}`,
		"four":     `{"v": 1, "entries": 4, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1", "d1") + `}`,
		"entries":  `{"v": 1, "entries": 2, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"name":     `{"v": 1, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "B1", "c1") + `}`,
		"twice":    `{"v": 1, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "a1", "c1") + `}`,
		"sizes":    `{"v": 1, "entries": 3, "packages_bytes": 1000, "inrelease_bytes": 1000, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"deb size": `{"v": 1, "entries": 3, ` + sizes + `, "sample": [{"name": "a1", "size": 0}, {"name": "b1", "size": 1}, {"name": "c1", "size": 1}]}`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (aptFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

// TestAnAPTInstallIsASmallAMiddlingAndALargeDeb: the sample is dealt into
// installs of three, one from each third of the sizes, every sampled
// package in exactly one install.
func TestAnAPTInstallIsASmallAMiddlingAndALargeDeb(t *testing.T) {
	p := mustAPTProfile(t, "profiles/apt.json")
	installs := p.installs()
	if len(installs) != 17 {
		t.Fatalf("%d installs", len(installs))
	}
	seen := map[string]bool{}
	for i, in := range installs {
		if len(in) != aptDebsPerInstall || in[0].Size > in[1].Size || in[1].Size > in[2].Size {
			t.Errorf("install %d = %v", i, in)
		}
		if i > 0 && installs[i-1][2].Size > in[2].Size {
			t.Errorf("install %d's large .deb is smaller than install %d's", i, i-1)
		}
		for _, x := range in {
			if seen[x.Name] {
				t.Errorf("%s is in two installs", x.Name)
			}
			seen[x.Name] = true
		}
	}
	if len(seen) != len(p.Sample) {
		t.Errorf("%d of %d sampled packages installed", len(seen), len(p.Sample))
	}
}

// aptStanzas parses a Packages index into its stanzas' fields; a
// continuation line is appended to its field.
func aptStanzas(t *testing.T, b []byte) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, para := range strings.Split(strings.TrimSuffix(string(b), "\n\n"), "\n\n") {
		m := map[string]string{}
		last := ""
		for _, line := range strings.Split(para, "\n") {
			if strings.HasPrefix(line, " ") {
				m[last] += "\n" + line
				continue
			}
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				t.Fatalf("a stanza line %q", line)
			}
			m[k], last = v, k
		}
		out = append(out, m)
	}
	return out
}

// aptSigned splits a clearsigned InRelease into its text, undoing the
// dash-escaping, and fails on a framing the mirror would refuse
// (internal/format/apt/release.go, parseInRelease).
func aptSigned(t *testing.T, b []byte) []byte {
	t.Helper()
	head, rest, ok := bytes.Cut(b, []byte("\n\n"))
	sig := bytes.Index(rest, []byte("-----BEGIN PGP SIGNATURE-----\n"))
	if !ok || string(head) != "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512" || sig < 0 ||
		!bytes.HasSuffix(rest, []byte("-----END PGP SIGNATURE-----\n")) {
		t.Fatalf("not a clearsigned message:\n%s", b)
	}
	var text bytes.Buffer
	for _, line := range strings.SplitAfter(string(rest[:sig]), "\n") {
		text.WriteString(strings.TrimPrefix(line, "- "))
	}
	return text.Bytes()
}

func aptFileHashes(t *testing.T, tree string, o pkgObject) (b []byte, s256, s1, s512 string) {
	t.Helper()
	b = mustReadFile(t, filepath.Join(tree, o.File))
	a, c, d := sha256.Sum256(b), sha1.Sum(b), sha512.Sum512(b) //nolint:gosec // as the stanza
	return b, hex.EncodeToString(a[:]), hex.EncodeToString(c[:]), hex.EncodeToString(d[:])
}

// TestTheGeneratedAPTSuitesAreConsistent (spec §8): per copy, a suite whose
// Packages has the recorded number of stanzas and size, whose Packages.gz
// is that text, whose sampled stanzas name each .deb's file, size and
// hashes, whose Release lists both indexes' sizes and sha256 with
// Acquire-By-Hash, and whose InRelease is that Release clearsigned, to the
// recorded size. The manifest names what a client asks for: InRelease,
// the gzipped index by hash, and the .debs by their Filename.
func TestTheGeneratedAPTSuitesAreConsistent(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, warmSet, 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	shared := tr.Sets[warmSet].Shared
	if len(tr.Packages) != 4 || len(shared) != 8 {
		t.Fatalf("%d packages and %d shared objects, want 4 and 8", len(tr.Packages), len(shared))
	}
	for c := 1; c <= 2; c++ {
		suite := fmt.Sprintf("bench%d", c)
		inrel, gzObj, rel, plainObj := shared[4*(c-1)], shared[4*(c-1)+1], shared[4*(c-1)+2], shared[4*(c-1)+3]
		dists := "dists/" + suite + "/"
		if inrel.Path != dists+"InRelease" || inrel.Upstream != "/"+inrel.Path || rel.Path != dists+"Release" || rel.Upstream != "" ||
			plainObj.Path != dists+"main/binary-amd64/Packages" || plainObj.Upstream != "" ||
			gzObj.Path != dists+"main/binary-amd64/by-hash/SHA256/"+strings.TrimPrefix(gzObj.Digest, "sha256:") ||
			gzObj.Upstream != "/"+gzObj.Path || gzObj.File != "apt/"+dists+"main/binary-amd64/Packages.gz" {
			t.Errorf("%s: shared %+v", suite, shared[4*(c-1):4*c])
		}
		plain, _, _, _ := aptFileHashes(t, tree, plainObj)
		if int64(len(plain)) != prof.PackagesBytes {
			t.Errorf("%s: Packages is %d bytes, want %d", suite, len(plain), prof.PackagesBytes)
		}
		zr, err := gzip.NewReader(bytes.NewReader(mustReadFile(t, filepath.Join(tree, gzObj.File))))
		if err != nil {
			t.Fatal(err)
		}
		unzipped, err := io.ReadAll(zr)
		if err != nil || !bytes.Equal(unzipped, plain) {
			t.Errorf("%s: Packages.gz is not Packages (%v)", suite, err)
		}
		stanzas := aptStanzas(t, plain)
		if len(stanzas) != prof.Entries {
			t.Errorf("%s: %d stanzas, want %d", suite, len(stanzas), prof.Entries)
		}
		byName := map[string]map[string]string{}
		for _, s := range stanzas {
			byName[s["Package"]] = s
			if s["Architecture"] != "amd64" || s["Filename"] != aptFilename(s["Package"]) || len(s["SHA256"]) != 64 ||
				len(s["SHA1"]) != 40 || len(s["SHA512"]) != 128 || !strings.HasPrefix(s["Description"], aptSummary) {
				t.Errorf("%s: stanza %v", suite, s)
			}
		}

		// The release file: its table against the indexes, framed.
		rb, _, _, _ := aptFileHashes(t, tree, rel)
		ib, _, _, _ := aptFileHashes(t, tree, inrel)
		if int64(len(ib)) != prof.InReleaseBytes || !bytes.Equal(aptSigned(t, ib), rb) {
			t.Errorf("%s: InRelease of %d bytes (want %d), its text the Release: %v", suite, len(ib), prof.InReleaseBytes,
				bytes.Equal(aptSigned(t, ib), rb))
		}
		_, table, _ := strings.Cut(string(rb), "\nSHA256:\n")
		want := fmt.Sprintf(" %s %16d main/binary-amd64/Packages\n %s %16d main/binary-amd64/Packages.gz\nAcquire-By-Hash: yes\n",
			strings.TrimPrefix(plainObj.Digest, "sha256:"), plainObj.Size, strings.TrimPrefix(gzObj.Digest, "sha256:"), gzObj.Size)
		if table != want || !strings.Contains(string(rb), "\nSuite: "+suite+"\n") || strings.Contains(string(rb), "Valid-Until") {
			t.Errorf("%s: the SHA256 table is\n%s\nwant\n%s", suite, table, want)
		}
		for _, o := range []pkgObject{inrel, rel, plainObj, gzObj} {
			if _, s256, _, _ := aptFileHashes(t, tree, o); "sha256:"+s256 != o.Digest {
				t.Errorf("%s: the manifest's digest is not the file's", o.File)
			}
		}

		// The installs: InRelease and the index, then three .debs.
		for _, pk := range tr.packagesOf(warmSet)[2*(c-1) : 2*c] {
			if len(pk.Metadata) != 2 || pk.Metadata[0].Digest != inrel.Digest || pk.Metadata[1].Path != gzObj.Path || len(pk.Files) != aptDebsPerInstall ||
				pk.Name != suite+"/"+pk.Profile || pk.Copy != c {
				t.Errorf("%s: package %+v", suite, pk)
			}
			for _, deb := range pk.Files {
				b, s256, s1, s512 := aptFileHashes(t, tree, deb)
				s := byName[strings.TrimSuffix(aptLastSegment(deb.Path), "_1.0-1_amd64.deb")]
				if s == nil || s["Filename"] != deb.Path || deb.Upstream != "/"+deb.Path || deb.File != "apt/"+deb.Path ||
					s["Size"] != strconv.Itoa(len(b)) || int64(len(b)) != deb.Size || s["SHA256"] != s256 || "sha256:"+s256 != deb.Digest ||
					s["SHA1"] != s1 || s["SHA512"] != s512 {
					t.Errorf("%s: %s and its stanza %v disagree", suite, deb.Path, s)
				}
			}
		}
	}
	if docs, n := prof.rendered(); docs != 0 || n != 0 || prof.packages() != 2 {
		t.Errorf("rendered %d, %d; %d packages", docs, n, prof.packages())
	}
}

func aptLastSegment(p string) string { return p[strings.LastIndexByte(p, '/')+1:] }

func aptTestRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// TestTheCommittedAPTSuitesHaveTheRecordedSizes: the committed profiles
// generate an index and an InRelease of exactly the recorded sizes, and a
// Packages.gz within 5 % of the recorded one — gzip decides that size, and
// the descriptions' repeated phrases are tuned to bring it there.
func TestTheCommittedAPTSuitesHaveTheRecordedSizes(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the full profile's 47 MB of .debs")
	}
	for _, name := range []string{"profiles/apt.json", "profiles/apt-small.json"} {
		p := mustAPTProfile(t, name)
		tr, err := writePkgSet(t.TempDir(), aptFormat{}, p, name, 1, warmSet, 1, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		s := tr.Sets[warmSet].Shared
		inrel, gz, plain := s[0], s[1], s[3]
		off := float64(gz.Size)/float64(p.PackagesGzBytes) - 1
		if inrel.Size != p.InReleaseBytes || plain.Size != p.PackagesBytes || off < -0.05 || off > 0.05 {
			t.Errorf("%s: InRelease %d (want %d), Packages %d (want %d), Packages.gz %d (recorded %d, %+.1f %%)", name,
				inrel.Size, p.InReleaseBytes, plain.Size, p.PackagesBytes, gz.Size, p.PackagesGzBytes, 100*off)
		}
	}
}

// TestAPTGenerationIsDeterministicAndRoundsAreDisjoint: the same seed gives
// the same digests and a second generation writes nothing, another seed
// gives other .debs, and a cold round's suites share no file and no digest
// with the warm set.
func TestAPTGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string, out io.Writer) map[string]string {
		tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", seed, set, 2, out)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, o := range tr.Sets[set].Shared {
			m[o.File] = o.Digest
		}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				m[o.File] = o.Digest
			}
		}
		return m
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet, io.Discard)
	var again strings.Builder
	a2 := digests(filepath.Join(dir, "a"), 1, warmSet, &again)
	b := digests(filepath.Join(dir, "b"), 1, warmSet, io.Discard)
	c := digests(filepath.Join(dir, "c"), 2, warmSet, io.Discard)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1), io.Discard)
	if len(a) != 2*(4+6) {
		t.Fatalf("%d files, want 20 (two suites of four documents and six .debs)", len(a))
	}
	if !strings.Contains(again.String(), "generated 0 files") {
		t.Errorf("a second generation wrote again: %s", again.String())
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d || a2[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if c[file] == d {
			t.Errorf("%s: the same bytes from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] || !strings.Contains(file, "cold1-bench") {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

func TestAPTDescriptionsAndReleasesAreExact(t *testing.T) {
	var b bytes.Buffer
	for n := -1; n < 300; n++ {
		b.Reset()
		aptDescription(&b, n, aptTestRand())
		if b.Len() != max(n, 0) || strings.HasSuffix(b.String(), " ") || strings.Contains(b.String(), "\n \n") {
			t.Fatalf("aptDescription(%d) = %q (%d bytes)", n, b.String(), b.Len())
		}
	}
	idx := []pkgObject{{File: "apt/dists/s/main/binary-amd64/Packages", Size: 1, Digest: "sha256:" + strings.Repeat("a", 64)}}
	short, _ := aptRelease("s", idx, 0, aptTestRand())
	for size := int64(len(clearsign(short))); size < int64(len(clearsign(short)))+400; size++ {
		if _, in := aptRelease("s", idx, size, aptTestRand()); int64(len(in)) != size {
			t.Fatalf("aptRelease to %d bytes: %d", size, len(in))
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: aptFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/apt_profile.go`:

```go
package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
)

// The apt scenario's suites (bench packages spec §3): generated archives
// shaped by a profile of a real one. The profile records Ubuntu noble's
// main/binary-amd64 — how many packages its Packages index lists, the size
// of that index plain and gzipped, the size of the suite's InRelease — and
// the sizes of about fifty .debs spread across the index's distribution.
// The generator writes, per copy, one suite with an index of that many
// stanzas and that size, an InRelease of that size which lists the index in
// its SHA256 table, and a real .deb of the recorded size for each sampled
// package; the other stanzas are listed and never fetched.
//
// What an apt client asks a mirror for is the suite's InRelease, the index
// that InRelease names by hash, and the .debs: the mirror reads InRelease
// whole on every hit, resolves the index through its table, and serves a
// .deb it holds with sendfile. An install here is what a CI job's `apt-get
// update && apt-get install` does (coordinator's ruling K1): InRelease, the
// index by hash, then aptDebsPerInstall .debs.

// aptFormat is the apt package format of the bench.
type aptFormat struct{}

// aptDebsPerInstall is how many .debs one install fetches: a small, a
// middling and a large one of the sample (aptProfile.installs), as a CI job
// installs a few packages at a time. It is fixed, not a flag.
const aptDebsPerInstall = 3

// The component and architecture of every generated suite (spec §3.2): the
// scenario measures one index, as a client of one architecture reads it.
const (
	aptComponent = "main"
	aptArch      = "amd64"
	aptIndexDir  = aptComponent + "/binary-" + aptArch
	// aptVersion is every generated package's version.
	aptVersion = "1.0-1"
	// aptDate is the Date of every generated release file. There is no
	// Valid-Until: a bench suite never expires.
	aptDate = "Fri, 25 Sep 2026 00:00:00 UTC"
)

func (aptFormat) name() string           { return "apt" }
func (aptFormat) defaultProfile() string { return "profiles/apt.json" }
func (aptFormat) lockfile() bool         { return false }

// renderCache: the apt format has none (spec §6). An InRelease hit is read
// from the store whole each time, and an index or a .deb is sent from its
// file.
func (aptFormat) renderCache() renderCache { return renderCache{} }

// aptProfile is the shape of one real suite.
type aptProfile struct {
	V      int    `json:"v"`
	Source string `json:"source"`
	// Entries is the number of stanzas of the Packages index.
	Entries int `json:"entries"`
	// PackagesBytes and PackagesGzBytes are the sizes of the index, plain
	// and gzipped. The generator writes the plain one to exactly its size;
	// the gzip is what gzip makes of it, which lands near the recorded size
	// (the stanzas carry as many hashes as a real one does).
	PackagesBytes   int64 `json:"packages_bytes"`
	PackagesGzBytes int64 `json:"packages_gz_bytes"`
	// InReleaseBytes is the size of the suite's InRelease.
	InReleaseBytes int64 `json:"inrelease_bytes"`
	// Sample are the packages whose .debs are real files: a name and the
	// .deb's size.
	Sample []aptSampled `json:"sample"`
}

type aptSampled struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// packages is the number of installs one copy holds: the sample, three
// .debs an install.
func (p *aptProfile) packages() int { return len(p.Sample) / aptDebsPerInstall }

// footprint: the index plain and gzipped, Release and InRelease of every
// copy, and each sampled .deb once (the copies of a set share their .debs'
// content, hard-linked).
func (p *aptProfile) footprint(copies int) int64 {
	var files int64
	for _, x := range p.Sample {
		files += x.Size
	}
	return int64(copies)*(p.PackagesBytes+p.PackagesGzBytes+2*p.InReleaseBytes) + files
}

// rendered: nothing goes through a render cache.
func (p *aptProfile) rendered() (int, int64) { return 0, 0 }

// installs deals the sample into installs of aptDebsPerInstall .debs: the
// sample sorted by size is cut into as many bands, and install i takes the
// i-th .deb of each band, so that every install fetches a small, a middling
// and a large one.
func (p *aptProfile) installs() [][]aptSampled {
	sorted := slices.Clone(p.Sample)
	slices.SortStableFunc(sorted, func(a, b aptSampled) int { return cmp.Compare(a.Size, b.Size) })
	n := len(sorted) / aptDebsPerInstall
	out := make([][]aptSampled, n)
	for i := range out {
		for band := range aptDebsPerInstall {
			out[i] = append(out[i], sorted[band*n+i])
		}
	}
	return out
}

// aptName is Debian's grammar of a package name (Debian Policy §5.6.1):
// lower case letters, digits, "+", "-" and ".", at least two characters,
// starting with a letter or a digit.
var aptName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

func (aptFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "apt")
	if err != nil {
		return nil, err
	}
	var p aptProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	switch {
	case len(p.Sample) < aptDebsPerInstall || len(p.Sample)%aptDebsPerInstall != 0:
		return nil, fmt.Errorf("loadgen: profile %s samples %d packages: an install is %d .debs, so the sample is a non-zero multiple of %d",
			path, len(p.Sample), aptDebsPerInstall, aptDebsPerInstall)
	case p.Entries < len(p.Sample):
		return nil, fmt.Errorf("loadgen: profile %s: an index of %d entries cannot list the %d sampled packages", path, p.Entries, len(p.Sample))
	case p.PackagesBytes <= 0 || p.PackagesGzBytes <= 0 || p.InReleaseBytes <= 0:
		return nil, fmt.Errorf("loadgen: profile %s needs the sizes of Packages, Packages.gz and InRelease", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Sample {
		switch {
		case !aptName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not a Debian package name", path, x.Name)
		case seen[x.Name]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case x.Size <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs the size of its .deb", path, x.Name)
		}
		seen[x.Name] = true
	}
	return &p, nil
}

// aptFilename is where the pool keeps a package's .deb, relative to the
// archive's root, as Debian lays it out: pool/<component>/<initial>/
// <source>/<name>_<version>_<arch>.deb, the package being its own source.
func aptFilename(name string) string {
	return "pool/" + aptComponent + "/" + name[:1] + "/" + name + "/" + name + "_" + aptVersion + "_" + aptArch + ".deb"
}

// aptByHash is the by-hash path of an index of the suite, relative to the
// archive's root: what an Acquire-By-Hash client asks for.
func aptByHash(suite, digest string) string {
	return "dists/" + suite + "/" + aptIndexDir + "/by-hash/SHA256/" + strings.TrimPrefix(digest, "sha256:")
}

// aptTree is where the generator writes the archive, under the tree: the
// upstream serves the paths below it as they are.
const aptTree = "apt/"

func (aptFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*aptProfile)
	var packages []pkgPackage
	var shared []pkgObject
	for c := 1; c <= copies; c++ {
		pk, sh, err := aptSuite(g, p, set, c)
		if err != nil {
			return nil, nil, err
		}
		packages, shared = append(packages, pk...), append(shared, sh...)
	}
	return packages, shared, nil
}

// aptSuite writes copy n of the profile as the suite benchStem(set, n):
// the sampled .debs, the index plain and gzipped, Release and InRelease.
// The shared objects are the suite's InRelease and its Packages.gz (asked
// for by hash), which are what an update fetches, then its Release and
// plain Packages, which the upstream also serves and nothing fetches.
func aptSuite(g *pkgGen, p *aptProfile, set string, n int) ([]pkgPackage, []pkgObject, error) {
	suite := benchStem(set, n)
	// The text of the index — the filler stanzas' names and hashes, the
	// descriptions — is a function of the seed and the suite.
	rnd := rand.New(rand.NewPCG(g.seed, pathSeed(aptTree+suite)))

	debs := map[string]pkgObject{}
	var stanzas []aptStanza
	for _, x := range p.Sample {
		name := suite + "-" + x.Name
		file := aptFilename(name)
		// The content's key leaves the copy out: the copies share it
		// (pkgGen.random).
		o, err := g.random(aptTree+file, aptTree+set+"/"+x.Name, x.Size, "sha1", "sha512")
		if err != nil {
			return nil, nil, err
		}
		o.Path, o.Upstream = file, "/"+file
		debs[x.Name] = o
		stanzas = append(stanzas, aptStanza{name: name, size: x.Size,
			sha1: o.Hashes["sha1"], sha256: strings.TrimPrefix(o.Digest, "sha256:"), sha512: o.Hashes["sha512"]})
	}
	for i := range p.Entries - len(p.Sample) {
		// A package listed and never fetched: sizes taken from the sample
		// in turn, hashes of the right form.
		stanzas = append(stanzas, aptStanza{name: fmt.Sprintf("%s-filler%05d", suite, i+1), size: p.Sample[i%len(p.Sample)].Size,
			sha1: randomHex(rnd, 20), sha256: randomHex(rnd, 32), sha512: randomHex(rnd, 64)})
	}
	slices.SortFunc(stanzas, func(a, b aptStanza) int { return strings.Compare(a.name, b.name) })

	plain := aptPackages(stanzas, p.PackagesBytes, rnd)
	gz, err := gzipped(plain)
	if err != nil {
		return nil, nil, err
	}
	dir := aptTree + "dists/" + suite + "/" + aptIndexDir + "/"
	packagesObj, err := g.document(dir+"Packages", plain)
	if err != nil {
		return nil, nil, err
	}
	packagesObj.Path = "dists/" + suite + "/" + aptIndexDir + "/Packages"
	gzObj, err := g.document(dir+"Packages.gz", gz)
	if err != nil {
		return nil, nil, err
	}
	gzObj.Path = aptByHash(suite, gzObj.Digest)
	gzObj.Upstream = "/" + gzObj.Path

	rel, inrel := aptRelease(suite, []pkgObject{packagesObj, gzObj}, p.InReleaseBytes, rnd)
	relObj, err := g.document(aptTree+"dists/"+suite+"/Release", rel)
	if err != nil {
		return nil, nil, err
	}
	relObj.Path = "dists/" + suite + "/Release"
	inrelObj, err := g.document(aptTree+"dists/"+suite+"/InRelease", inrel)
	if err != nil {
		return nil, nil, err
	}
	inrelObj.Path = "dists/" + suite + "/InRelease"
	inrelObj.Upstream = "/" + inrelObj.Path

	var packages []pkgPackage
	for _, install := range p.installs() {
		names := make([]string, len(install))
		files := make([]pkgObject, len(install))
		for i, x := range install {
			names[i], files[i] = x.Name, debs[x.Name]
		}
		profile := strings.Join(names, ", ")
		packages = append(packages, pkgPackage{Set: set, Name: suite + "/" + profile, Profile: profile, Copy: n,
			Metadata: []pkgObject{inrelObj, gzObj}, Files: files})
	}
	return packages, []pkgObject{inrelObj, gzObj, relObj, packagesObj}, nil
}

// randomHex is n random bytes in hex.
func randomHex(rnd *rand.Rand, n int) string {
	b := make([]byte, n)
	fillRandom(b, rnd)
	return hex.EncodeToString(b)
}

// gzipped is b compressed as an archive compresses its indexes: gzip -9,
// with no name and no time in the header, so that the same text gives the
// same bytes.
func gzipped(b []byte) ([]byte, error) {
	var out bytes.Buffer
	w, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if _, err := w.Write(b); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	return out.Bytes(), nil
}

// aptStanza is one package of the index.
type aptStanza struct {
	name                 string
	size                 int64
	sha1, sha256, sha512 string
}

// head is the stanza up to its Description: the fields an apt client and
// the mirror read (Package, Architecture, Filename, Size, SHA256) and the
// others a real stanza carries, its three hashes among them, which are most
// of what keeps a real index from compressing.
func (s *aptStanza) head() string {
	return "Package: " + s.name + "\nArchitecture: " + aptArch + "\nVersion: " + aptVersion +
		"\nPriority: optional\nSection: misc\nMaintainer: KissMirror bench <bench@kissmirror.invalid>" +
		fmt.Sprintf("\nInstalled-Size: %d", (s.size*3+1023)/1024) +
		"\nFilename: " + aptFilename(s.name) + fmt.Sprintf("\nSize: %d", s.size) +
		"\nSHA1: " + s.sha1 + "\nSHA256: " + s.sha256 + "\nSHA512: " + s.sha512 + "\nDescription: "
}

// aptSummary is the first line of every description, and the whole of one
// when the index has no room for more.
const aptSummary = "a package of the KissMirror bench"

// aptPackages writes the index to size bytes, or to the size of its
// stanzas with the shortest descriptions when that is larger: each stanza
// is its head, a description, and the blank line that ends it; the bytes
// the heads leave are spread over the descriptions, as a real index's
// long descriptions make most of it.
func aptPackages(stanzas []aptStanza, size int64, rnd *rand.Rand) []byte {
	heads := make([]string, len(stanzas))
	base := int64(0)
	for i := range stanzas {
		heads[i] = stanzas[i].head()
		base += int64(len(heads[i]) + len(aptSummary) + len("\n\n"))
	}
	extra := spread(size-base, len(stanzas))
	var b bytes.Buffer
	b.Grow(int(max(size, base)))
	for i := range stanzas {
		b.WriteString(heads[i])
		b.WriteString(aptSummary)
		aptDescription(&b, extra[i], rnd)
		b.WriteString("\n\n")
	}
	return b.Bytes()
}

// aptWords are what the long descriptions are made of, drawn at random:
// enough of them that the text compresses about as a real index's English
// does, few enough that it still compresses.
var aptWords = strings.Fields(`package library data files support tool tools for the and with of
a an to in is this that it provides contains development headers module modules plugin
plugins documentation runtime shared static binary binaries python perl ruby java rust go
server client daemon utility utilities program programs command line interface system
network kernel driver drivers font fonts theme icons language pack translations config
configuration service services test tests example examples manual pages html api bindings
extension extensions framework toolkit graphical desktop gnome kde xfce qt gtk web http
database sql storage file filesystem archive compression image audio video media stream
parser generator compiler debugger profiler editor viewer backend frontend core common
extra dev doc dbg transitional dummy metapackage version upstream debian ubuntu using
from by on or as be can used which also other more new all its such provide allows
implementation standard format formats based written simple fast small high level low
security crypto ssl tls key keys certificate authentication user users group access
cloud virtual machine container image images openstack hardware firmware boot loader`)

// aptPhrase is the chance, in percent, that a description's next word is
// the one after the last in aptWords rather than one drawn at random: the
// phrases a real index repeats from one description to another, which is
// what brings the generated index's gzip near the recorded size.
const aptPhrase = 45

// aptDescription writes n more bytes of a description after its summary:
// continuation lines of words, each line starting with a space, the last
// word cut to fit. Nothing when n is not positive.
func aptDescription(b *bytes.Buffer, n int, rnd *rand.Rand) {
	const width = 72
	if n <= 0 {
		return
	}
	// The first continuation line starts a new line; a byte short of that
	// goes on the summary line.
	if n < 3 {
		b.WriteString(strings.Repeat("x", n))
		return
	}
	b.WriteString("\n ")
	n -= 2
	line, at := 1, rnd.IntN(len(aptWords))
	for n > 0 {
		if rnd.IntN(100) < aptPhrase {
			at = (at + 1) % len(aptWords)
		} else {
			at = rnd.IntN(len(aptWords))
		}
		w := aptWords[at]
		sep := " "
		if line == 1 {
			sep = ""
		} else if line+1+len(w) > width && n > 3 {
			sep = "\n "
		}
		if len(sep)+len(w) > n {
			// The last word: cut to what is left, or, with no room for a
			// separator and a letter, the previous word lengthened.
			if n > len(sep) {
				b.WriteString(sep + w[:n-len(sep)])
			} else {
				b.WriteString(strings.Repeat("x", n))
			}
			return
		}
		b.WriteString(sep + w)
		n -= len(sep) + len(w)
		if sep == "\n " {
			line = 1 + len(w)
		} else {
			line += len(sep) + len(w)
		}
	}
}

// aptRelease writes the suite's Release and InRelease, InRelease being
// Release inside a clearsigned framing with a fixed placeholder signature
// (spec §3.2: the mirror checks the framing only, and no key exists). The
// SHA256 table lists the indexes, with Acquire-By-Hash: yes, so that the
// mirror fills by hash. InRelease is brought to size bytes as a real one is
// large: by an MD5Sum section of padding lines, which the mirror does not
// read (it reads SHA256 and SHA512 only), and the few bytes left by a
// longer Description.
func aptRelease(suite string, indexes []pkgObject, size int64, rnd *rand.Rand) (release, inRelease []byte) {
	var table strings.Builder
	table.WriteString("SHA256:\n")
	for _, o := range indexes {
		rel := strings.TrimPrefix(o.File, aptTree+"dists/"+suite+"/")
		fmt.Fprintf(&table, " %s %16d %s\n", strings.TrimPrefix(o.Digest, "sha256:"), o.Size, rel)
	}
	table.WriteString("Acquire-By-Hash: yes\n")
	head := "Origin: KissMirror bench\nLabel: KissMirror bench\nSuite: " + suite + "\nCodename: " + suite +
		"\nDate: " + aptDate + "\nArchitectures: " + aptArch + "\nComponents: " + aptComponent +
		"\nDescription: the KissMirror bench's suite " + suite
	build := func(padding int, more int) []byte {
		var b bytes.Buffer
		b.WriteString(head)
		b.WriteString(strings.Repeat(".", more))
		b.WriteString("\n")
		if padding > 0 {
			b.WriteString("MD5Sum:\n")
			for i := range padding {
				fmt.Fprintf(&b, " %s %16d main/bench-padding/%05d\n", randomHex(rnd, 16), 0, i+1)
			}
		}
		b.WriteString(table.String())
		return b.Bytes()
	}
	// One padding line is aptPadLine bytes, and the section's header 8.
	const aptPadLine = 1 + 32 + 1 + 16 + 1 + len("main/bench-padding/00000") + 1
	short := int64(len(clearsign(build(0, 0))))
	deficit := size - short
	lines := 0
	if deficit >= int64(len("MD5Sum:\n")+aptPadLine) {
		lines = int((deficit - int64(len("MD5Sum:\n"))) / int64(aptPadLine))
		deficit -= int64(len("MD5Sum:\n") + lines*aptPadLine)
	}
	release = build(lines, int(max(deficit, 0)))
	return release, clearsign(release)
}

// aptSignature is the placeholder signature block of every InRelease: the
// armour of a detached signature with text that is none, which the mirror
// passes through without reading (apt spec §2) and no bench client checks.
const aptSignature = `-----BEGIN PGP SIGNATURE-----

S2lzc01pcnJvciBiZW5jaDogdGhpcyBpcyBhIHBsYWNlaG9sZGVyLCBub3QgYSBzaWduYXR1cmUu
IE5vIGtleSBzaWduZWQgdGhpcyBzdWl0ZSwgYW5kIG5vIGNsaWVudCBvZiB0aGUgYmVuY2ggY2hl
Y2tzIGl0Lg==
=AAAA
-----END PGP SIGNATURE-----
`

// clearsign wraps a release file in the clearsigned framing of RFC 4880
// §7: the header, a blank line, the text dash-escaped, and the signature.
func clearsign(release []byte) []byte {
	var b bytes.Buffer
	b.WriteString("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n")
	for _, line := range strings.SplitAfter(string(release), "\n") {
		if strings.HasPrefix(line, "-") {
			b.WriteString("- ")
		}
		b.WriteString(line)
	}
	b.WriteString(aptSignature)
	return b.Bytes()
}
```

`test/bench/loadgen/profiles/apt-small.json`:

```json
{
  "v": 1,
  "source": "apt.json scaled to 300 stanzas (Packages sizes in proportion, the same InRelease) with 15 of its 51 sampled packages, spread from the smallest to the largest; derived 2026-09-25",
  "entries": 300,
  "packages_bytes": 352438,
  "packages_gz_bytes": 88957,
  "inrelease_bytes": 255850,
  "sample": [
    {
      "name": "cloud-utils",
      "size": 1628
    },
    {
      "name": "dns-root-data",
      "size": 4450
    },
    {
      "name": "libxkbregistry-dev",
      "size": 8072
    },
    {
      "name": "libmnl0",
      "size": 12272
    },
    {
      "name": "libapache2-mod-auth-pgsql",
      "size": 17798
    },
    {
      "name": "python-pyxattr-doc",
      "size": 28718
    },
    {
      "name": "libsmbclient-dev",
      "size": 40482
    },
    {
      "name": "zlib1g",
      "size": 62784
    },
    {
      "name": "libsereal-decoder-perl",
      "size": 99470
    },
    {
      "name": "ubuntu-mono",
      "size": 150904
    },
    {
      "name": "libidn2-doc",
      "size": 243648
    },
    {
      "name": "xkb-data",
      "size": 395132
    },
    {
      "name": "zlib1g-dev",
      "size": 894096
    },
    {
      "name": "python-openstackclient-doc",
      "size": 1771920
    },
    {
      "name": "libwebkitgtk-6.0-4",
      "size": 22457226
    }
  ]
}
```

`test/bench/loadgen/profiles/apt.json`:

```json
{
  "v": 1,
  "source": "Ubuntu noble main binary-amd64, recorded 2026-09-25 from http://archive.ubuntu.com/ubuntu/dists/noble/ (InRelease and main/binary-amd64/Packages.gz): 6099 stanzas, Packages 7165069 bytes plain and 1808488 gzip, InRelease 255850 bytes; the sample is the Size: of the middle package of each of 51 equal-count bins of the sizes sorted (the index lists 8860888494 bytes of .debs, median 62750, largest 475433818, linux-firmware)",
  "entries": 6099,
  "packages_bytes": 7165069,
  "packages_gz_bytes": 1808488,
  "inrelease_bytes": 255850,
  "sample": [
    {
      "name": "cloud-utils",
      "size": 1628
    },
    {
      "name": "language-pack-it",
      "size": 1896
    },
    {
      "name": "language-pack-gnome-mk",
      "size": 1924
    },
    {
      "name": "libwhoopsie-preferences-dev",
      "size": 3126
    },
    {
      "name": "dns-root-data",
      "size": 4450
    },
    {
      "name": "libteam-dev",
      "size": 5588
    },
    {
      "name": "libemail-date-format-perl",
      "size": 6772
    },
    {
      "name": "libxkbregistry-dev",
      "size": 8072
    },
    {
      "name": "lockfile-progs",
      "size": 8522
    },
    {
      "name": "linux-tools-virtual-hwe-24.04-edge",
      "size": 9892
    },
    {
      "name": "libcolord-gtk-headers",
      "size": 10916
    },
    {
      "name": "libmnl0",
      "size": 12272
    },
    {
      "name": "libfile-sharedir-perl",
      "size": 14032
    },
    {
      "name": "librte-telemetry24",
      "size": 15814
    },
    {
      "name": "libapache2-mod-auth-pgsql",
      "size": 17798
    },
    {
      "name": "grub-legacy-ec2",
      "size": 20126
    },
    {
      "name": "python3-netplan",
      "size": 22502
    },
    {
      "name": "librte-mbuf24",
      "size": 25682
    },
    {
      "name": "python-pyxattr-doc",
      "size": 28718
    },
    {
      "name": "linux-azure-cloud-tools-6.8.0-1007",
      "size": 32202
    },
    {
      "name": "ruby-ethon",
      "size": 36202
    },
    {
      "name": "libsmbclient-dev",
      "size": 40482
    },
    {
      "name": "libnetfilter-conntrack3",
      "size": 45218
    },
    {
      "name": "bubblewrap",
      "size": 49886
    },
    {
      "name": "python3-arrow",
      "size": 55732
    },
    {
      "name": "zlib1g",
      "size": 62784
    },
    {
      "name": "hyphen-is",
      "size": 69604
    },
    {
      "name": "libgexiv2-2",
      "size": 78600
    },
    {
      "name": "nvme-stas",
      "size": 88274
    },
    {
      "name": "libsereal-decoder-perl",
      "size": 99470
    },
    {
      "name": "libavahi-core-dev",
      "size": 115360
    },
    {
      "name": "cdrkit-doc",
      "size": 131104
    },
    {
      "name": "ubuntu-mono",
      "size": 150904
    },
    {
      "name": "python3-oslo.vmware",
      "size": 169060
    },
    {
      "name": "ibus-mozc",
      "size": 189526
    },
    {
      "name": "python3-neutron-lib",
      "size": 214404
    },
    {
      "name": "libidn2-doc",
      "size": 243648
    },
    {
      "name": "python3-designate",
      "size": 280444
    },
    {
      "name": "libcups2-dev",
      "size": 324050
    },
    {
      "name": "xkb-data",
      "size": 395132
    },
    {
      "name": "ovn-doc",
      "size": 495684
    },
    {
      "name": "hunspell-ar",
      "size": 620096
    },
    {
      "name": "libvirt-daemon-driver-qemu",
      "size": 739748
    },
    {
      "name": "zlib1g-dev",
      "size": 894096
    },
    {
      "name": "sphinx-rtd-theme-common",
      "size": 1012210
    },
    {
      "name": "language-pack-gnome-be-base",
      "size": 1283720
    },
    {
      "name": "python-openstackclient-doc",
      "size": 1771920
    },
    {
      "name": "sphinx-doc",
      "size": 2358280
    },
    {
      "name": "linux-headers-6.8.0-1005-ibm",
      "size": 3446836
    },
    {
      "name": "john-data",
      "size": 9141002
    },
    {
      "name": "libwebkitgtk-6.0-4",
      "size": 22457226
    }
  ]
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/apt_profile_test.go test/bench/loadgen/apt_profile.go test/bench/loadgen/profiles/apt-small.json test/bench/loadgen/profiles/apt.json
git commit -F - <<'EOF'
feat(bench): the apt profile and generator: Ubuntu noble main/binary-amd64 recorded from archive.ubuntu.com on 2026-09-25 (6099 stanzas, Packages 7165069 bytes plain and 1808488 gzip, InRelease 255850, 51 .deb sizes at the midpoints of equal-count bins) and apt-small at 300 stanzas with 15 of them; one suite per copy with an index of exactly the recorded size whose gzip lands within 1 %, an InRelease of exactly the recorded size that clearsigns the Release and its SHA256 table with Acquire-By-Hash and a fixed placeholder signature, and a real .deb per sampled package; an install is three .debs, a small, a middling and a large one

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 11: The apt upstream

**Files:**
- Create: `test/bench/loadgen/apt_upstream_test.go`
- Create: `test/bench/loadgen/apt_upstream.go`

**Interfaces:**
- Consumes: Task 10's tree.
- Produces: `aptFormat.handler`: `dists/<suite>/InRelease`, `Release`, indexes plain, gzipped and by hash, pool files.

The archive layout the mirror's apt repo expects.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/apt_upstream_test.go`:

```go
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// aptTinyUpstream serves the tiny profile's warm set and cold round 1, one
// copy each, through the counting upstream.
func aptTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	if _, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, coldSet(1), 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(aptFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

func aptAsk(t *testing.T, method, url string, header http.Header) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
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
	return answer{status: resp.StatusCode, header: resp.Header, body: body}
}

// TestTheAPTUpstreamServesAnUpdate: as apt-get update and the mirror read
// the archive — for the warm suite and the cold round's — the InRelease is
// clearsigned, and every index its SHA256 table lists is served at its path
// and at its by-hash name with the listed size and sha256.
func TestTheAPTUpstreamServesAnUpdate(t *testing.T) {
	_, _, srv, _ := aptTinyUpstream(t)
	for _, suite := range []string{"bench1", "cold1-bench1"} {
		a := aptAsk(t, http.MethodGet, srv.URL+"/dists/"+suite+"/InRelease", nil)
		if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/plain") {
			t.Fatalf("%s: InRelease %d %s", suite, a.status, a.header.Get("Content-Type"))
		}
		text := aptSigned(t, a.body)
		if r := aptAsk(t, http.MethodGet, srv.URL+"/dists/"+suite+"/Release", nil); r.status != http.StatusOK || !bytes.Equal(r.body, text) {
			t.Errorf("%s: Release %d is not the InRelease's text", suite, r.status)
		}
		_, table, _ := strings.Cut(string(text), "\nSHA256:\n")
		listed := 0
		for _, line := range strings.Split(table, "\n") {
			f := strings.Fields(line)
			if !strings.HasPrefix(line, " ") || len(f) != 3 {
				continue
			}
			listed++
			dir := "/dists/" + suite + "/" + filepath.Dir(f[2])
			for _, p := range []string{"/dists/" + suite + "/" + f[2], dir + "/by-hash/SHA256/" + f[0]} {
				r := aptAsk(t, http.MethodGet, srv.URL+p, nil)
				sum := sha256.Sum256(r.body)
				if r.status != http.StatusOK || strconv.Itoa(len(r.body)) != f[1] || hex.EncodeToString(sum[:]) != f[0] {
					t.Errorf("GET %s: %d, %d bytes, not the %s bytes of %s the table lists", p, r.status, len(r.body), f[1], f[0])
				}
			}
		}
		if listed != 2 || !strings.Contains(table, "Acquire-By-Hash: yes") {
			t.Errorf("%s: the table lists %d indexes:\n%s", suite, listed, table)
		}
	}
	gz := aptAsk(t, http.MethodHead, srv.URL+"/dists/bench1/main/binary-amd64/Packages.gz", nil)
	if gz.status != http.StatusOK || len(gz.body) != 0 || gz.header.Get("Content-Type") != "application/gzip" || gz.header.Get("Content-Length") == "" {
		t.Errorf("HEAD Packages.gz: %d, %s, length %q", gz.status, gz.header.Get("Content-Type"), gz.header.Get("Content-Length"))
	}
}

// TestTheAPTUpstreamServesThePool: the sampled .debs, whatever their name
// holds ("g++"), by the Filename the index gives, with Range; what the
// archive does not hold answers 404 — a stanza listed and never sampled, a
// by-hash name of no index, Release.gpg, a listing — and a write 405.
// Every request is counted under its decoded path.
func TestTheAPTUpstreamServesThePool(t *testing.T) {
	tr, up, srv, tree := aptTinyUpstream(t)
	var deb pkgObject
	for _, p := range tr.packagesOf(warmSet) {
		for _, o := range p.Files {
			if strings.Contains(o.Path, "g++") {
				deb = o
			}
		}
	}
	if deb.Path != "pool/main/b/bench1-g++/bench1-g++_1.0-1_amd64.deb" || deb.Upstream != "/"+deb.Path {
		t.Fatalf("the g++ .deb is %+v", deb)
	}
	body := mustReadFile(t, filepath.Join(tree, deb.File))
	for _, p := range []string{deb.Path, strings.ReplaceAll(deb.Path, "+", "%2B")} {
		a := aptAsk(t, http.MethodGet, srv.URL+"/"+p, nil)
		if a.status != http.StatusOK || !bytes.Equal(a.body, body) || a.header.Get("Content-Type") != "application/vnd.debian.binary-package" {
			t.Errorf("GET %s: %d %s, %d bytes of %d", p, a.status, a.header.Get("Content-Type"), len(a.body), len(body))
		}
	}
	a := aptAsk(t, http.MethodGet, srv.URL+"/"+deb.Path, http.Header{"Range": {"bytes=10-19"}})
	if a.status != http.StatusPartialContent || !bytes.Equal(a.body, body[10:20]) {
		t.Errorf("Range: %d, %q", a.status, a.body)
	}
	for _, p := range []string{
		"/" + aptFilename("bench1-filler00001"),
		"/dists/bench1/main/binary-amd64/by-hash/SHA256/" + strings.Repeat("0", 64),
		"/dists/bench1/Release.gpg",
		"/dists/bench1/main/binary-amd64/Packages.xz",
		"/dists/bench2/InRelease",
		"/pool/main/b/",
	} {
		if a := aptAsk(t, http.MethodGet, srv.URL+p, nil); a.status != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, a.status)
		}
	}
	if a := aptAsk(t, http.MethodPost, srv.URL+"/dists/bench1/InRelease", nil); a.status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", a.status)
	}
	counts := up.snapshot()
	if counts["GET /"+deb.Path] != 3 || counts["GET /dists/bench1/Release.gpg"] != 1 || counts["POST /dists/bench1/InRelease"] != 1 {
		t.Errorf("counts = %v", counts)
	}
	a = aptAsk(t, http.MethodGet, srv.URL+countsPath, nil)
	var published map[string]int
	if err := json.Unmarshal(a.body, &published); err != nil || published["GET /"+deb.Path] != 3 {
		t.Errorf("/_seed/counts = %s, %v", a.body, err)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: aptFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/apt_upstream.go`:

```go
package main

import (
	"io"
	"net/http"
	"path"
	"strings"
)

// The apt scenario's upstream (bench packages spec §3.2): an archive laid
// out as Ubuntu's is, over a generated tree — dists/<suite>/InRelease and
// Release, the suite's index plain, gzipped and by hash under
// main/binary-amd64/by-hash/SHA256/<hex> (the release files say
// Acquire-By-Hash: yes, so the mirror fills its indexes by hash), and the
// sampled .debs under pool/. Nothing else: no Release.gpg (the InRelease
// carries its placeholder signature), no xz, no Sources, no directory
// listings; the stanzas the index lists and the sample does not are never
// files, and answer 404 as a pruned pool would.

// aptUpstream serves every set of an apt tree.
type aptUpstream struct {
	tree  string
	files map[string]aptServed // by decoded upstream path
}

// aptServed is one object of the tree and the Content-Type it goes out
// with.
type aptServed struct {
	o           pkgObject
	contentType string
}

func (aptFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &aptUpstream{tree: tree, files: map[string]aptServed{}}
	add := func(o pkgObject) {
		rest, ok := strings.CutPrefix(o.File, aptTree)
		if !ok {
			return // not an object this generator wrote
		}
		p := "/" + rest
		name := path.Base(p)
		u.files[p] = aptServed{o, aptContentType(name)}
		if strings.HasPrefix(name, "Packages") {
			// The index's by-hash name, which is what the mirror asks for;
			// the name says nothing of the compression, as on the archives.
			byHash := path.Dir(p) + "/by-hash/SHA256/" + strings.TrimPrefix(o.Digest, "sha256:")
			u.files[byHash] = aptServed{o, "application/octet-stream"}
		}
	}
	for _, s := range t.Sets {
		for _, o := range s.Shared {
			add(o)
		}
	}
	for _, p := range t.Packages {
		for _, o := range p.Files {
			add(o)
		}
	}
	return u
}

// aptContentType is what the archive labels a file with, by its name.
func aptContentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".deb"):
		return "application/vnd.debian.binary-package"
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	}
	return "text/plain; charset=utf-8" // InRelease, Release, Packages
}

// ServeHTTP answers GET and HEAD of a path of the archive, by its decoded
// form, with Range as a file host answers it.
func (u *aptUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		aptError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	f, ok := u.files[r.URL.Path]
	if !ok {
		aptError(w, http.StatusNotFound, "Not Found")
		return
	}
	serveObject(w, r, u.tree, f.o, f.contentType)
}

// aptError is an archive's plain error page.
func aptError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n")
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go vet -tags bench ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (raw and oci tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/apt_upstream_test.go test/bench/loadgen/apt_upstream.go
git commit -F - <<'EOF'
feat(bench): the apt scenario's upstream: an archive laid out as Ubuntu's over the generated tree, dists/<suite>/InRelease and Release, the index plain, gzipped and under main/binary-amd64/by-hash/SHA256/<hex>, the sampled .debs under pool/ with Range and HEAD; a stanza listed and never sampled, Release.gpg, xz and listings answer 404; every request counted under its decoded path

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 12: apt installs, the update and registration

**Files:**
- Create: `test/bench/loadgen/apt_install_test.go`
- Create: `test/bench/loadgen/apt_integration_test.go`
- Modify (whole file given): `test/bench/loadgen/oci_run_test.go`
- Create: `test/bench/loadgen/apt_install.go`

**Interfaces:**
- Consumes: Tasks 1, 10, 11.
- Produces: `aptFormat.prepare` (the update, once per client per phase), `aptFormat.install` (`InRelease`, the `Packages.gz` by-hash index, three `.deb`s), registration of `apt`, its integration row, `TestAPTNeedsTheUpdateFirstAgainstTheBinary`, and `TestRunOCIRefuses` using an unregistered name.

Spec §4.3 and §10: the update-first rule proven across a restart.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/apt_install_test.go`:

```go
package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// aptProxy is an apt pull-through cache in a few dozen lines, the way
// KissMirror's apt format behaves where the bench looks: an InRelease and
// an index by hash are fetched once and served from then on; a .deb is
// fetched once and stored only when an index that lists it was served since
// the proxy started — its suite's InRelease, then its index — and is
// otherwise proxied, uncached, every time (internal/format/apt/lookup.go,
// readable). A suite's .debs are the ones whose package starts with the
// suite's name, as the generator names them. restart forgets what was
// served and keeps what is stored, as a new process on the same data does;
// with store false, the proxy never stores a .deb, as a mirror would that
// no update ever reached.
type aptProxy struct {
	upstream string
	store    bool

	mu       sync.Mutex
	held     map[string][]byte
	fills    map[string]*sync.Mutex
	released map[string]bool // suites whose InRelease was served
	updated  map[string]bool // and then their index
}

func newAPTProxy(t *testing.T, upstream string, store bool) (*aptProxy, *httptest.Server) {
	t.Helper()
	p := &aptProxy{upstream: upstream, store: store, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	p.restart()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return p, srv
}

func (p *aptProxy) restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released, p.updated = map[string]bool{}, map[string]bool{}
}

// get asks the upstream for a path.
func (p *aptProxy) get(path string) ([]byte, bool) {
	resp, err := http.Get(p.upstream + "/" + path)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return body, err == nil && resp.StatusCode == http.StatusOK
}

// fetch returns what the proxy holds for path, asking the upstream once.
func (p *aptProxy) fetch(path string) ([]byte, string, bool) {
	p.mu.Lock()
	fill := p.fills[path]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[path] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, ok := p.held[path]
	p.mu.Unlock()
	if ok {
		return body, "hit", true
	}
	if body, ok = p.get(path); !ok {
		return nil, "", false
	}
	p.mu.Lock()
	p.held[path] = body
	p.mu.Unlock()
	return body, "miss", true
}

func (p *aptProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/apt/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	segs := strings.Split(path, "/")
	var body []byte
	state := ""
	switch {
	case segs[0] == "dists" && len(segs) > 2:
		suite := segs[1]
		body, state, ok = p.fetch(path)
		p.mu.Lock()
		if ok && segs[len(segs)-1] == "InRelease" {
			p.released[suite] = true
		} else if ok && p.released[suite] && strings.Contains(path, "/by-hash/") {
			p.updated[suite] = true
		}
		p.mu.Unlock()
	case segs[0] == "pool" && len(segs) == 5:
		p.mu.Lock()
		_, held := p.held[path]
		listed := false
		for suite := range p.updated {
			listed = listed || strings.HasPrefix(segs[3], suite+"-")
		}
		p.mu.Unlock()
		if held || (listed && p.store) {
			body, state, ok = p.fetch(path)
		} else {
			body, ok = p.get(path)
			state = "passthrough"
		}
	default:
		ok = false
	}
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

func TestAPTIsRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("apt"); !ok || f.name() != "apt" {
		t.Fatal("apt is not a registered package format")
	}
	var out strings.Builder
	if err := repoConfigCmd([]string{"--format", "apt", "--upstream", "http://127.0.0.1:19080/"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "repos:\n  apt:\n    format: apt\n    upstreams:\n      - name: seed\n        url: \"http://127.0.0.1:19080/\"\n        ttl: 8760h\n"
	if out.String() != want {
		t.Errorf("repo-config =\n%s", out.String())
	}
}

// TestAnAPTInstallAsAptGetDoesIt: against the upstream itself, prepare is
// the update of every suite of the set — InRelease, then the index by hash
// — and an install is its suite's update again, then its three .debs by
// their Filename, each request classed and of the tree's size.
func TestAnAPTInstallAsAptGetDoesIt(t *testing.T) {
	tr, _, _, tree := aptTinyUpstream(t)
	rec := &recorder{h: aptFormat{}.handler(tree, tr)}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Timeout: time.Minute, VerifyFiles: true})
	defer c.close()

	shared := append(append([]pkgObject{}, tr.Sets[warmSet].Shared...), tr.Sets[coldSet(1)].Shared...)
	fs := aptFormat{}.prepare(context.Background(), c, shared)
	if err := fetchesErr(fs); err != nil || len(fs) != 4 {
		t.Fatalf("prepare: %d fetches, %v", len(fs), err)
	}
	for i, want := range []pkgObject{shared[0], shared[1], shared[4], shared[5]} {
		if fs[i].Class != classMetadata || fs[i].Path != want.Path || fs[i].N != want.Size {
			t.Errorf("prepare's fetch %d = %+v, want %s", i, fs[i], want.Path)
		}
	}
	if !strings.HasSuffix(fs[0].Path, "bench1/InRelease") || !strings.Contains(fs[1].Path, "bench1/main/binary-amd64/by-hash/SHA256/") {
		t.Errorf("prepare asked %s then %s", fs[0].Path, fs[1].Path)
	}

	rec.seen = nil
	p := &tr.Packages[0]
	fs = aptFormat{}.install(context.Background(), c, p)
	if err := fetchesErr(fs); err != nil || len(fs) != 5 {
		t.Fatalf("install: %d fetches, %v", len(fs), err)
	}
	for i, o := range append(append([]pkgObject{}, p.Metadata...), p.Files...) {
		class := classFile
		if i < 2 {
			class = classMetadata
		}
		if fs[i].Class != class || fs[i].Path != o.Path || fs[i].N != o.Size || !strings.HasPrefix(rec.seen[i], "GET /"+o.Path+" ") {
			t.Errorf("install's fetch %d = %+v, asked %q; want %s %s", i, fs[i], rec.seen[i], class, o.Path)
		}
	}
}

// TestAnAPTInstallChecksWhatItIsServed: an InRelease one byte off, a short
// index and a short .deb each fail the install, and say why.
func TestAnAPTInstallChecksWhatItIsServed(t *testing.T) {
	tr, _, up, _ := aptTinyUpstream(t)
	p := &tr.Packages[0]
	tamper := func(change func(path string, b []byte) []byte) error {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resp, err := http.Get(up.URL + strings.TrimPrefix(r.URL.Path, "/apt"))
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			w.Header().Set(cacheHeader, "hit")
			_, _ = w.Write(change(r.URL.Path, b))
		}))
		defer srv.Close()
		c := newPkgClient(pkgClientOptions{Mirror: srv.URL, Prefix: "apt", Timeout: time.Minute, VerifyFiles: true})
		defer c.close()
		return fetchesErr(aptFormat{}.install(context.Background(), c, p))
	}
	if err := tamper(func(_ string, b []byte) []byte { return b }); err != nil {
		t.Fatalf("an honest proxy: %v", err)
	}
	for name, c := range map[string]struct {
		change func(path string, b []byte) []byte
		want   string
	}{
		"InRelease one byte off": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, "/InRelease") {
				return []byte(strings.Replace(string(b), "Suite:", "suite:", 1))
			}
			return b
		}, "digest"},
		"a short index": {func(path string, b []byte) []byte {
			if strings.Contains(path, "/by-hash/") {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
		"a short .deb": {func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".deb") && len(b) > 1 {
				return b[:len(b)-1]
			}
			return b
		}, "bytes, want"},
	} {
		if err := tamper(c.change); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAPTPhasesThroughAProxy: seed, a cold storm and a cold spread, the
// proxy restarted, and a warm run of the tiny profile through the apt
// proxy, which behaves as the mirror's apt format does where the phases
// look: the integration test runs the same against the real binary. The
// update comes first in every phase, so the restarted proxy stores what it
// is asked for, and a warm run is all hits.
func TestAPTPhasesThroughAProxy(t *testing.T) {
	dir := t.TempDir()
	tree, listen := filepath.Join(dir, "tree"), freeAddr(t)
	profile := aptTinyProfile(t, dir)
	proxy, mirror := newAPTProxy(t, "http://"+listen, true)
	common := []string{"--format", "apt", "--profile", profile, "--tree", tree, "--mirror", mirror.URL}
	seedOut := filepath.Join(dir, "seed.json")
	if err := seedCmd(append([]string{"--listen", listen, "--concurrency", "2", "--copies", "2", "--verify-sample", "2", "--out", seedOut},
		common...), testLog{t}, testLog{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var seed struct {
		Packages int           `json:"packages"`
		Fill     pkgFillReport `json:"fill"`
	}
	readJSON(t, seedOut, &seed)
	if seed.Packages != 4 || seed.Fill.Installs != 4 || seed.Fill.Files != 12 || seed.Fill.Misses != 12 || seed.Fill.Verified != 2 {
		t.Errorf("seed = %+v", seed)
	}
	for _, shape := range []string{shapeStorm, shapeSpread} {
		proxy.restart()
		out := filepath.Join(dir, "cold.json")
		var log strings.Builder
		if err := coldCmd(append([]string{"--listen", listen, "--clients", "4", "--no-metrics", "--shape", shape, "--out", out}, common...),
			&log, testLog{t}); err != nil {
			t.Fatalf("cold %s: %v\n%s", shape, err, log.String())
		}
		var r pkgColdResults
		readJSON(t, out, &r)
		// Two installs of one suite: its InRelease, its index and six .debs,
		// each fetched once however many clients asked.
		installs := 8
		if shape == shapeSpread {
			installs = 2
		}
		if r.Installs != installs || r.Failed != 0 || r.Paths != 8 || r.FetchesPerPath["1"] != 8 {
			t.Errorf("cold %s = %+v", shape, r)
		}
	}
	if err := coldCmd(append([]string{"--listen", listen, "--lockfile", "--no-metrics"}, common...), io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "--lockfile does not apply") {
		t.Errorf("cold --lockfile: %v", err)
	}
	proxy.restart()
	out := filepath.Join(dir, "run.json")
	var log strings.Builder
	if err := runCmd([]string{"--format", "apt", "--tree", tree, "--mirror", mirror.URL, "--clients", "3", "--duration", "300ms",
		"--no-metrics", "--out", out}, &log, testLog{t}); err != nil {
		t.Fatalf("run: %v\n%s", err, log.String())
	}
	r := readResults(t, out)
	if r.Pkg == nil || r.Pkg.Profile != "apt-tiny" || r.Pkg.Packages != 4 || r.Total.Errors != 0 || r.Pkg.Installs == 0 ||
		r.Classes[classMetadata].Requests < 2*r.Pkg.Installs || r.Classes[classFile].Requests < 3*r.Pkg.Installs ||
		r.Pkg.RenderCache.Documents != 0 || !strings.Contains(r.Pkg.RenderCache.Text, "no render cache") {
		t.Errorf("run = %+v, %+v, errors %v", r, r.Pkg, r.ErrorSamples)
	}
	// Two copies: the table folds them by profile entry (review 1 M8).
	if !strings.Contains(log.String(), "`g++, bash, libc6` × 2") {
		t.Errorf("the report names no package:\n%s", log.String())
	}
}

// TestAnAPTFillMustBeStored: a mirror that proxies the .debs without
// storing them — as one does that no update reached — fails the seed
// instead of passing for a fill: a proxied answer is neither a miss nor a
// hit.
func TestAnAPTFillMustBeStored(t *testing.T) {
	dir := t.TempDir()
	listen := freeAddr(t)
	_, mirror := newAPTProxy(t, "http://"+listen, false)
	err := seedCmd([]string{"--format", "apt", "--profile", aptTinyProfile(t, dir), "--tree", filepath.Join(dir, "tree"),
		"--listen", listen, "--mirror", mirror.URL}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), `answered "passthrough", not a cached copy`) {
		t.Errorf("seed through a proxy that stores no .deb: %v", err)
	}
}
```

`test/bench/loadgen/apt_integration_test.go`:

```go
//go:build bench

// The apt scenario against the real binary (bench packages spec §8): its
// row of TestPackageFormatsAgainstTheBinary — the tiny profile seeded,
// stormed, the mirror restarted on the same data and a warm run of hits
// only — and the update-first rule itself, which the row relies on without
// showing it. Run with:
//
//	go test -tags bench ./test/bench/...
package main

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() { pkgIntegrations["apt"] = pkgIntegration{profile: aptTinyProfile} }

// TestAPTNeedsTheUpdateFirstAgainstTheBinary (spec §4.3): a .deb asked for
// before its suite's InRelease and index went through the mirror is proxied
// and not stored, on a new mirror and on one restarted on the same data;
// after the update, the same request fills the cache; and a .deb the store
// holds is a hit on the restarted mirror with no update at all. This is why
// every phase's clients update first, and why a hit needs nothing.
func TestAPTNeedsTheUpdateFirstAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writePkgSet(tree, aptFormat{}, mustAPTProfile(t, aptTinyProfile(t, dir)), "apt-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(aptFormat{}.handler(tree, tr))
	seed := httptest.NewServer(up)
	defer seed.Close()
	var repo strings.Builder
	if err := repoConfigCmd([]string{"--format", "apt", "--upstream", seed.URL + "/"}, &repo, testWriter{t}); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`# Generated by the loadgen apt integration test.
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
%s`, filepath.Join(dir, "data"), repo.String())
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	shared := tr.Sets[warmSet].Shared
	first, second := tr.Packages[0].Files[0], tr.Packages[1].Files[0]

	client := func(mirror string) *pkgClient {
		return newPkgClient(pkgClientOptions{Mirror: mirror, Prefix: "apt", Timeout: time.Minute, VerifyFiles: true})
	}
	// ask fetches a .deb until the mirror's answer is want, for as long as
	// a fill takes to be committed after its last byte (cacheSettle), and
	// fails with the last answer.
	ask := func(t *testing.T, mirror string, deb pkgObject, want string) {
		t.Helper()
		c := client(mirror)
		defer c.close()
		deadline := time.Now().Add(cacheSettle)
		for {
			f := c.file(context.Background(), deb.Path, deb)
			if f.Err == nil && f.Cache == want {
				return
			}
			if time.Now().After(deadline) || want != "hit" {
				t.Fatalf("%s: %q (%v), want %q", deb.Path, f.Cache, f.Err, want)
			}
			time.Sleep(cacheInterval)
		}
	}
	update := func(t *testing.T, mirror string) {
		t.Helper()
		c := client(mirror)
		defer c.close()
		fs := aptFormat{}.prepare(context.Background(), c, shared)
		if err := fetchesErr(fs); err != nil || len(fs) != 2 {
			t.Fatalf("update: %d requests, %v", len(fs), err)
		}
	}

	t.Run("a new mirror", func(t *testing.T) {
		mirror := "http://" + serveConfig(t, bin, cfgPath, cfg)
		ask(t, mirror, first, "passthrough")
		update(t, mirror)
		ask(t, mirror, first, "miss")
		ask(t, mirror, first, "hit")
	})
	if t.Failed() {
		return
	}
	t.Run("the same data, restarted", func(t *testing.T) {
		mirror := "http://" + serveConfig(t, bin, cfgPath, cfg)
		ask(t, mirror, first, "hit")
		ask(t, mirror, second, "passthrough")
		update(t, mirror)
		ask(t, mirror, second, "miss")
		ask(t, mirror, second, "hit")
	})
	// Each .deb reached the upstream twice: proxied once, filled once.
	counts := up.snapshot()
	for _, deb := range []pkgObject{first, second} {
		if n := counts[countKey("GET", deb.Upstream)]; n != 2 {
			t.Errorf("GET %s reached the upstream %d times, want 2 (proxied, then filled)", deb.Upstream, n)
		}
	}
}
```

`test/bench/loadgen/oci_run_test.go`:

```go
package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readResults(t *testing.T, path string) *results {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r results
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

// TestRunOCIMeasuresPulls: after a seed, `run --format oci` pulls warm images
// through the mirror's prefix for the duration with no upstream running, and
// reports manifest and blob rows, whole pulls, the format and the profile.
func TestRunOCIMeasuresPulls(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	if _, err := f.seed(t, "--prefix", "bench-oci"); err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux/amd64", "any"} {
		out := filepath.Join(f.dir, "results.json")
		var log strings.Builder
		err := runCmd([]string{"--format", "oci", "--tree", f.tree, "--mirror", f.mirror.URL, "--prefix", "bench-oci",
			"--clients", "3", "--duration", "300ms", "--platform", platform, "--no-metrics", "--label", "unit", "--out", out},
			&log, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		r := readResults(t, out)
		o := r.OCI
		if r.Format != formatOCI || o == nil || o.Profile != "tiny" || o.Platform != platform || o.Prefix != "bench-oci" {
			t.Fatalf("%s: results say format %q, oci %+v", platform, r.Format, o)
		}
		m, b := r.Classes[classManifest], r.Classes[classBlob]
		if m == nil || b == nil || m.Requests == 0 || b.Requests == 0 || r.Total.Errors != 0 {
			t.Fatalf("%s: rows %+v %+v, errors %v", platform, m, b, r.ErrorSamples)
		}
		if o.Pulls == 0 || o.PullsPerSecond <= 0 || b.Bytes == 0 || o.PullEquivalentsPerSecond <= 0 || o.MeanPullBytes <= 0 {
			t.Errorf("%s: %d pulls, %.1f pulls/s, %.1f pull-equivalents/s of %.0f B, %d blob bytes",
				platform, o.Pulls, o.PullsPerSecond, o.PullEquivalentsPerSecond, o.MeanPullBytes, b.Bytes)
		}
		// Every pull asks the tag, so there are at least as many manifest
		// requests as pulls.
		if m.Requests < o.Pulls {
			t.Errorf("%s: %d manifest requests for %d pulls", platform, m.Requests, o.Pulls)
		}
		var perImage int64
		for _, im := range o.PerImage {
			perImage += im.Pulls
			if im.Pulls > 0 && (im.MeanSeconds <= 0 || im.P95Seconds <= 0 || im.Bytes <= 0) {
				t.Errorf("%s: per image %+v", platform, im)
			}
		}
		if len(o.PerImage) != 2 || perImage != o.Pulls || o.Warnings == nil {
			t.Errorf("%s: per image %+v (sum %d, pulls %d), warnings %v", platform, o.PerImage, perImage, o.Pulls, o.Warnings)
		}
		body := mustRead(t, out)
		if !strings.Contains(body, `"warnings": [`) || !strings.Contains(body, `"pulls":`) {
			t.Errorf("%s: warnings and pulls are always in an oci result", platform)
		}
		if strings.Contains(mustRead(t, out), `"mix"`) {
			t.Errorf("%s: an oci result carries raw's mix", platform)
		}
		for _, want := range []string{"| manifest |", "| blob |", "pull-equivalents/s", "pulls/s", "| image | pulls |",
			"| `warm/solo-1` |", "profile `tiny`", "prefix `bench-oci`"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("%s: the table does not hold %q:\n%s", platform, want, log.String())
			}
		}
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

// TestRunOCIRefuses: --mix has no meaning for pulls, a format is raw or oci,
// a tree must be an oci tree with a warm set, and a cache that was never
// filled is caught by the probe before the measurement.
func TestRunOCIRefuses(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newOCIFixture(t, "", false)
	base := []string{"--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "1", "--duration", "100ms", "--no-metrics"}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"mix":    {append([]string{"--format", "oci", "--mix", "50:50"}, base...), "--mix does not apply"},
		"format": {append([]string{"--format", "deb"}, base...), "raw or oci"},
		"tree":   {append([]string{"--format", "oci"}, base...), "manifest.json"},
		"repo":   {append([]string{"--format", "oci"}, append(append([]string{}, base...), "--mirror", f.mirror.URL+"/bench/")...), "has a path"},
	} {
		if err := runCmd(c.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// A tree generated and never pulled: the probe finds the cache empty (the
	// proxy's upstream is not running, so the pull fails outright).
	if _, err := writeSet(f.tree, mustProfile(t, f.profile), 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(append([]string{"--format", "oci"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "seed the cache first") {
		t.Errorf("an unfilled cache: %v", err)
	}
	if err := runCmd(append([]string{"--format", "oci", "--platform", "linux/s390x"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no warm image has") {
		t.Errorf("a platform no image has: %v", err)
	}
}

func TestOCIResultsMarkdown(t *testing.T) {
	r := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: "http", Mirror: "http://host:8080",
		StartedAt: time.Unix(0, 0).UTC(), Seconds: 10, Clients: 50,
		Classes: map[string]*classResult{
			classManifest: {Clients: 50, Requests: 840, RequestsPerSecond: 84, P50Seconds: 0.001},
			classBlob:     {Clients: 50, Requests: 2100, RequestsPerSecond: 210, Bytes: 10 << 30, BytesPerSecond: 1 << 30, P50Seconds: 0.1, Cut: 3},
		},
		Total: &classResult{Clients: 50, Requests: 2940, Bytes: 10 << 30, Cut: 3},
		OCI: &ociRunResults{
			Profile: "oci-small", Platform: "linux/amd64", Images: 3, Pulls: 420, PullsPerSecond: 42,
			PullEquivalentsPerSecond: 25.6, MeanPullBytes: 40 << 20,
			PerImage: []imageResult{{Image: "warm/alpine-1", Pulls: 420, MeanSeconds: 0.01, P95Seconds: 0.02, Bytes: 1 << 30},
				{Image: "warm/cuda-runtime-1", Pulls: 0, Bytes: 9 << 30}},
			Warnings: []string{"warm/cuda-runtime-1 completed no pull in 10 s"},
		},
	}
	md := r.Markdown()
	for _, want := range []string{
		"KissMirror load generator, oci — http", "the mirror's default OCI repo", "profile `oci-small`",
		"| manifest | 840 | 84 |", "| blob | 2100 | 210 |", "MB/s", "**25.6 pull-equivalents/s**", "40.00 MiB",
		"42.0 pulls/s (420 in", "| `warm/cuda-runtime-1` | 0 |", "**Warning**: warm/cuda-runtime-1 completed no pull", "cut there",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the oci table does not hold %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "| small |") {
		t.Error("the oci table has raw's rows")
	}
}

// TestTheRunSaysWhenTheFigureIsBiased: an image that completed no pull and
// cut transfers above a tenth of the blob bytes are warnings; the headline
// pull-equivalents/s is the blob throughput over the mean pull of the set.
func TestTheRunSaysWhenTheFigureIsBiased(t *testing.T) {
	small := ociImage{Repository: "warm/small-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 900}}},
		{Platform: "linux/arm64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 1900}}}}}
	large := ociImage{Repository: "warm/large-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 1000}, Layers: []ociBlob{{Size: 8000}, {Size: 1000}}}}}
	images := []ociImage{small, large}
	if got := meanPullBytes(images, "linux/amd64"); got != (1000+10000)/2.0 {
		t.Errorf("mean pull on amd64 = %v", got)
	}
	if got := meanPullBytes(images, "any"); got != (1500+10000)/2.0 {
		t.Errorf("mean pull on any = %v", got)
	}

	c := newOCIClient()
	c.bytes[classBlob] = 20000
	c.requests[classBlob] = 10
	c.image("warm/small-1").pulls = 5
	c.image("warm/small-1").times.add(time.Millisecond)
	c.image("warm/large-1").bytes = 9000
	c.cutBytes = 9000
	res := assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), 2*time.Second, nil, nil)
	o := res.OCI
	if o.Pulls != 5 || len(o.Warnings) != 2 || !strings.Contains(o.Warnings[0], "warm/large-1 completed no pull") ||
		!strings.Contains(o.Warnings[1], "45 % of the blob bytes") {
		t.Errorf("pulls %d, warnings %q", o.Pulls, o.Warnings)
	}
	if want := 10000.0 / 5500; o.PullEquivalentsPerSecond < want-1e-9 || o.PullEquivalentsPerSecond > want+1e-9 {
		t.Errorf("pull-equivalents/s = %v, want %v", o.PullEquivalentsPerSecond, want)
	}
}

// The mirror answers a tag it served stale with X-KissMirror-Cache: hit, so
// the clients cannot see it; its own counters can. A warm run whose window
// holds any oci result other than hit is not the pure-hit figure it claims to
// be (final review I1: a bench repo with the default 30 s tag ttl).
func TestTheRunWarnsWhenTheMirrorDidNotOnlyHit(t *testing.T) {
	images := []ociImage{{Repository: "warm/a-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 10}, Layers: []ociBlob{{Size: 90}}}}}}
	c := newOCIClient()
	c.image("warm/a-1").pulls = 1
	c.image("warm/a-1").times.add(time.Millisecond)
	series := func(result string) string {
		return `kissmirror_client_requests_total{format="oci",repo="bench",result="` + result + `"}`
	}
	before := snapshot{series("hit"): 10, series("stale"): 1, `kissmirror_client_requests_total{format="raw",repo="files",result="miss"}`: 0}
	after := snapshot{series("hit"): 110, series("stale"): 8, series("revalidated"): 2,
		`kissmirror_client_requests_total{format="raw",repo="files",result="miss"}`: 5}
	res := assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), time.Second, before, after)
	var got string
	for _, w := range res.OCI.Warnings {
		if strings.Contains(w, "not only hits") {
			got = w
		}
	}
	if !strings.Contains(got, "9 of 109") || !strings.Contains(got, "stale 7") || !strings.Contains(got, "revalidated 2") ||
		!strings.Contains(got, "ttl") {
		t.Errorf("warning = %q, in %q", got, res.OCI.Warnings)
	}

	hitsOnly := snapshot{series("hit"): 50}
	res = assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), time.Second, snapshot{series("hit"): 1}, hitsOnly)
	for _, w := range res.OCI.Warnings {
		if strings.Contains(w, "not only hits") {
			t.Errorf("hits only, yet warned: %q", w)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: aptFormat` or a neighbouring symbol of this task).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/apt_install.go`:

```go
package main

import (
	"context"
	"path"
	"strings"
)

// One apt install (bench packages spec §4.3, as ruled by the coordinator,
// K1), as a CI job's `apt-get update && apt-get install` does it in a fresh
// container: the suite's InRelease, then the Packages.gz its SHA256 table
// lists, by hash (the suite says Acquire-By-Hash: yes), then three .debs at
// the Filename the index gives. The update's two requests are measured with
// the install, in the metadata row: apt's figure is InRelease and index
// service under load (spec §6), next to .deb throughput in the file row.
//
// prepare is the same update, of every suite of the set, once per client at
// the start of each phase and unmeasured: the mirror stores a .deb it does
// not hold only once its suite's InRelease and index were served since it
// started (internal/format/apt/lookup.go, readable), and the cloud bench
// restarts the mirror between legs. A package asked for before that is
// proxied and not stored; hits need nothing.

func init() { registerPkgFormat(aptFormat{}) }

func (aptFormat) repoYAML(upstream string) string {
	return "format: apt\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

// aptUpdate is apt-get update of one suite through the mirror: the
// InRelease, then the index by hash. Both must be the tree's bytes: the
// mirror serves a release file and an index as it stored them. The index's
// by-hash name is the manifest's, which is the one the InRelease lists
// (the generator writes it from the same digest), so the InRelease served,
// once it is the tree's, needs no parsing.
func aptUpdate(ctx context.Context, c *pkgClient, inRelease, index pkgObject) []pkgFetch {
	f, body := c.metadata(ctx, inRelease.Path, inRelease.Path, nil)
	verifyBody(&f, body, inRelease)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	g, body := c.metadata(ctx, index.Path, index.Path, nil)
	verifyBody(&g, body, index)
	return []pkgFetch{f, g}
}

// aptSuiteUpdate is the pair of objects one suite's update fetches.
type aptSuiteUpdate struct{ inRelease, index pkgObject }

// aptUpdates finds, among a set's shared objects, each suite's InRelease
// and the index it is updated with: the object of the same suite that the
// mirror fetches by hash.
func aptUpdates(shared []pkgObject) []aptSuiteUpdate {
	var out []aptSuiteUpdate
	for _, in := range shared {
		if path.Base(in.Path) != "InRelease" {
			continue
		}
		dists := path.Dir(in.Path) + "/"
		for _, ix := range shared {
			if strings.HasPrefix(ix.Path, dists) && strings.Contains(ix.Path, "/by-hash/") {
				out = append(out, aptSuiteUpdate{in, ix})
				break
			}
		}
	}
	return out
}

// prepare updates every suite of the set, in order, and stops at the first
// failure.
func (aptFormat) metadataRow() string {
	return "the suite's InRelease, read whole from the store on every hit, and its Packages.gz by hash, " +
		"sent from the store with sendfile: an update, half the requests each"
}

func (aptFormat) prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch {
	var out []pkgFetch
	for _, u := range aptUpdates(shared) {
		fs := aptUpdate(ctx, c, u.inRelease, u.index)
		out = append(out, fs...)
		if fetchesErr(fs) != nil {
			break
		}
	}
	return out
}

// install is the update of the package's suite (its Metadata: InRelease,
// then the index), then its three .debs, each checked for its length and,
// in seed and cold, its sha256.
func (aptFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	fs := aptUpdate(ctx, c, p.Metadata[0], p.Metadata[1])
	if fetchesErr(fs) != nil {
		return fs
	}
	for _, deb := range p.Files {
		f := c.file(ctx, deb.Path, deb)
		fs = append(fs, f)
		if f.Err != nil {
			break
		}
	}
	return fs
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `make build && gofmt -l test/bench/loadgen && go vet -tags bench ./test/bench/loadgen/ && go test -race -count=1 -tags bench ./test/bench/loadgen/`
Expected: `ok` (the integration test's row for this format included).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/apt_install_test.go test/bench/loadgen/apt_integration_test.go test/bench/loadgen/oci_run_test.go test/bench/loadgen/apt_install.go
git commit -F - <<'EOF'
feat(bench): apt installs and the apt scenario's wiring: an install is what a CI job's apt-get update && apt-get install does, the suite's InRelease and its Packages.gz by hash (checked byte for byte against the tree, measured in the metadata row) then three .debs by their Filename; prepare is the same update of every suite of the set, once per client at the start of each phase, because a mirror stores a .deb only once its suite's InRelease and index were served since it started; apt registered, with its bench repo for repo-config and its integration row, and the update-first rule shown against the binary on a new mirror and on one restarted on the same data

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

## After the last task

- `go test -race -count=1 -tags bench ./test/bench/...`, `make vet` and `go test ./...` pass on the branch.
- `make bench SCENARIO=pypi BENCH_DURATION=10s`, with `WORKING_SET=overflow`, and `make bench SCENARIO=apt BENCH_DURATION=10s` exit 0 (draft machine: pypi about 14000 then 1000 metadata requests/s, p99 17 then 506 ms; apt about 16500, p99 12.5 ms).
- The first cloud runs are started by the user (they bill two POP2-HC-48C-96G machines, about EUR 2.50 an hour).
