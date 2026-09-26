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
